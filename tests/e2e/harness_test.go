//go:build linux

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// Limits of the harness. They bound a test that has gone wrong; no test
// waits for one of them to pass.
const (
	// exitTimeout is how long a command may take to exit on its own.
	exitTimeout = 60 * time.Second
	// stopTimeout is how long a command gets after SIGTERM before SIGKILL.
	stopTimeout = 15 * time.Second
	// eventTimeout is how long an expected event (a log line, a
	// connection) may take. A reconnect or a retry alone takes 5 s.
	eventTimeout = 45 * time.Second
	// pollInterval is how often a condition is checked again.
	pollInterval = 20 * time.Millisecond
)

// ---- child processes ----

// proc is one command run as a child process, with the orphan-process
// hardening every part of which is needed: its own process group (Setpgid),
// signals sent to the whole group, stdout and stderr on files instead of
// pipes, and WaitDelay.
type proc struct {
	t      *testing.T
	cmd    *exec.Cmd
	pgid   int
	stdout string // path of the captured stdout
	stderr string // path of the captured stderr
	done   chan struct{}
	code   int // exit code, valid once done is closed
}

// sandbox is the environment a command runs in: nothing of the caller's
// environment, and every directory a command may read or write inside one
// temporary directory. In particular no REPLICATOR_* variable is inherited, HOME holds no ElegooSlicer printer list unless the
// test writes one, and PATH holds no slicer.
//
// REPLICATOR_BIND and REPLICATOR_PORT are not set: the environment beats the flags, and
// the harness gives the daemon its address with --bind and --port.
type sandbox struct {
	t   *testing.T
	dir string
	env map[string]string
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	dir := t.TempDir()
	sb := &sandbox{t: t, dir: dir, env: map[string]string{}}
	for _, d := range []string{"home", filepath.Join("home", ".config"), "state", "run", "tmp", "path"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sb.env["HOME"] = filepath.Join(dir, "home")
	sb.env["XDG_CONFIG_HOME"] = filepath.Join(dir, "home", ".config")
	sb.env["XDG_STATE_HOME"] = filepath.Join(dir, "state")
	sb.env["XDG_RUNTIME_DIR"] = filepath.Join(dir, "run")
	sb.env["TMPDIR"] = filepath.Join(dir, "tmp")
	// An empty directory: no installed slicer can be found and started.
	sb.env["PATH"] = filepath.Join(dir, "path")
	return sb
}

// fork returns a sandbox with the same directories and a copy of the
// environment, for a command that runs beside the daemon with variables of
// its own.
func (sb *sandbox) fork() *sandbox {
	out := &sandbox{t: sb.t, dir: sb.dir, env: make(map[string]string, len(sb.env))}
	for k, v := range sb.env {
		out.env[k] = v
	}
	return out
}

// set sets environment variables (key, value, key, value, ...).
func (sb *sandbox) set(kv ...string) *sandbox {
	for i := 0; i+1 < len(kv); i += 2 {
		sb.env[kv[i]] = kv[i+1]
	}
	return sb
}

func (sb *sandbox) environ() []string {
	out := make([]string, 0, len(sb.env))
	for k, v := range sb.env {
		out = append(out, k+"="+v)
	}
	return out
}

// printerEntry is one entry of ElegooSlicer's printer_list.json.
type printerEntry struct {
	Host         string `json:"host"`
	AccessCode   string `json:"accessCode"`
	SerialNumber string `json:"serialNumber"`
	PrinterName  string `json:"printerName"`
	PrinterModel string `json:"printerModel"`
}

const cc2Model = "Elegoo Centauri Carbon 2"

// entryFor is the printer-list entry of a fake printer.
func entryFor(fp *fakePrinter) printerEntry {
	return printerEntry{
		// The bare host: the daemon looks the serial number up by it.
		Host: fp.Host, AccessCode: printertest.AccessCode, SerialNumber: printertest.SerialNumber,
		PrinterName: "Test printer", PrinterModel: cc2Model,
	}
}

// writeList writes a printer list to path, creating its directory.
func (sb *sandbox) writeList(path string, entries ...printerEntry) string {
	sb.t.Helper()
	list := map[string]printerEntry{}
	for i, e := range entries {
		list["printer-"+strconv.Itoa(i)] = e
	}
	b, err := json.Marshal(list)
	if err != nil {
		sb.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		sb.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		sb.t.Fatal(err)
	}
	return path
}

// defaultListPath is where ElegooSlicer keeps its printer list, under the
// sandbox's HOME (~/.config/ElegooSlicer/user/printer_list.json).
func (sb *sandbox) defaultListPath() string {
	return filepath.Join(sb.env["HOME"], ".config", "ElegooSlicer", "user", "printer_list.json")
}

// usePrinter points the daemon at a fake printer the documented way:
// REPLICATOR_HOST (host:port), REPLICATOR_ACCESS_CODE and a printer list
// (REPLICATOR_PRINTER_LIST) that holds the serial number.
func (sb *sandbox) usePrinter(fp *fakePrinter) *sandbox {
	sb.t.Helper()
	list := sb.writeList(filepath.Join(sb.dir, "printer_list.json"), entryFor(fp))
	return sb.set("REPLICATOR_HOST", fp.addr(), "REPLICATOR_ACCESS_CODE", printertest.AccessCode, "REPLICATOR_PRINTER_LIST", list)
}

// configDir is the daemon's configuration directory, $XDG_CONFIG_HOME/replicator.
func (sb *sandbox) configDir() string { return filepath.Join(sb.env["XDG_CONFIG_HOME"], "replicator") }

// writeConfigFile writes a file in the configuration directory, which is
// the owner's only, as the commands create it.
func (sb *sandbox) writeConfigFile(name, content string, mode os.FileMode) string {
	sb.t.Helper()
	if err := os.MkdirAll(sb.configDir(), 0o700); err != nil {
		sb.t.Fatal(err)
	}
	path := filepath.Join(sb.configDir(), name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		sb.t.Fatal(err)
	}
	// WriteFile's mode is subject to the umask.
	if err := os.Chmod(path, mode); err != nil {
		sb.t.Fatal(err)
	}
	return path
}

// writeConfig writes config.yaml.
func (sb *sandbox) writeConfig(yaml string) *sandbox {
	sb.t.Helper()
	sb.writeConfigFile("config.yaml", yaml, 0o644)
	return sb
}

// writeSecrets writes secrets.yaml, readable by its owner only.
func (sb *sandbox) writeSecrets(yaml string) *sandbox {
	sb.t.Helper()
	sb.writeConfigFile("secrets.yaml", yaml, 0o600)
	return sb
}

// start runs replicator in the sandbox with stdout and stderr captured to files.
func (sb *sandbox) start(args ...string) *proc {
	sb.t.Helper()
	return sb.spawn(replicatorBin, args...)
}

func (sb *sandbox) spawn(bin string, args ...string) *proc {
	t := sb.t
	t.Helper()
	p := &proc{t: t, done: make(chan struct{})}
	// The harness ends the command itself, by signalling its process group;
	// no context does.
	cmd := exec.CommandContext(context.Background(), bin, args...)
	cmd.Env = sb.environ()
	cmd.Dir = sb.dir
	// The four parts of the hardening; see proc.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 10 * time.Second

	var closeAfterStart []*os.File
	mkfile := func(name string) *os.File {
		f, err := os.CreateTemp(sb.dir, name+"-*")
		if err != nil {
			t.Fatal(err)
		}
		closeAfterStart = append(closeAfterStart, f)
		return f
	}
	name := filepath.Base(bin)
	if len(args) > 0 {
		name += "-" + args[0]
	}
	errFile := mkfile(name + "-stderr")
	p.stderr = errFile.Name()
	cmd.Stderr = errFile
	outFile := mkfile(name + "-stdout")
	p.stdout = outFile.Name()
	cmd.Stdout = outFile

	err := cmd.Start()
	for _, f := range closeAfterStart {
		_ = f.Close()
	}
	if err != nil {
		t.Fatalf("starting %s: %v", bin, err)
	}
	p.cmd, p.pgid = cmd, cmd.Process.Pid // pgid == pid because of Setpgid
	go func() {
		err := cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
			p.code = 0
		case errors.As(err, &ee):
			p.code = ee.ExitCode()
		default:
			p.code = -1
		}
		close(p.done)
	}()
	t.Cleanup(p.cleanup)
	return p
}

// cleanup ends whatever is left of the process group and fails the test if
// the command reported a data race.
func (p *proc) cleanup() {
	p.kill()
	stdout, stderr := p.stdoutText(), p.stderrText()
	if strings.Contains(stderr, "DATA RACE") || strings.Contains(stdout, "DATA RACE") {
		p.t.Errorf("%s: data race detected:\nstdout:\n%s\nstderr:\n%s", p.name(), stdout, stderr)
	} else if p.t.Failed() {
		p.t.Logf("%s\nexit %d\nstdout:\n%s\nstderr:\n%s", p.name(), p.code, stdout, stderr)
	}
}

// name is the command line, for messages.
func (p *proc) name() string {
	return filepath.Base(p.cmd.Path) + " " + strings.Join(p.cmd.Args[1:], " ")
}

// signal sends sig to the command's process group.
func (p *proc) signal(sig syscall.Signal) { _ = syscall.Kill(-p.pgid, sig) }

// kill ends the process group for good and waits for the command.
func (p *proc) kill() {
	select {
	case <-p.done:
	default:
		p.signal(syscall.SIGKILL)
		<-p.done
	}
	// Whatever the command left behind in its group goes too.
	p.signal(syscall.SIGKILL)
}

// exited reports whether the command has exited.
func (p *proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// wait waits for the command to exit on its own and returns its exit code.
func (p *proc) wait() int {
	p.t.Helper()
	select {
	case <-p.done:
		return p.code
	case <-time.After(exitTimeout):
		p.kill()
		p.t.Fatalf("%s did not exit within %s", p.name(), exitTimeout)
		return -1
	}
}

// stop sends SIGTERM to the process group and returns the exit code.
func (p *proc) stop() int {
	p.t.Helper()
	p.signal(syscall.SIGTERM)
	select {
	case <-p.done:
		return p.code
	case <-time.After(stopTimeout):
		p.kill()
		p.t.Fatalf("%s did not exit within %s of SIGTERM", p.name(), stopTimeout)
		return -1
	}
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func (p *proc) stdoutText() string { return readFile(p.stdout) }
func (p *proc) stderrText() string { return readFile(p.stderr) }

// finish waits for the command to exit on its own and returns its result.
func (p *proc) finish() result {
	p.t.Helper()
	code := p.wait()
	return result{code: code, stdout: p.stdoutText(), stderr: p.stderrText()}
}

// result is a finished command.
type result struct {
	code           int
	stdout, stderr string
}

// run runs replicator to its end.
func (sb *sandbox) run(args ...string) result {
	sb.t.Helper()
	return sb.start(args...).finish()
}

// lines splits output into its lines.
func lines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// wantExit checks a finished command's exit code.
func (r result) wantExit(t *testing.T, code int) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit code %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, code, r.stdout, r.stderr)
	}
}

// wantStdout checks that stdout is exactly the given lines.
func (r result) wantStdout(t *testing.T, want ...string) {
	t.Helper()
	if got := lines(r.stdout); !equal(got, want) {
		t.Errorf("stdout:\n got %q\nwant %q\nstderr:\n%s", got, want, r.stderr)
	}
}

// wantStderrLine checks that stderr has the given line.
func (r result) wantStderrLine(t *testing.T, want string) {
	t.Helper()
	for _, l := range lines(r.stderr) {
		if l == want {
			return
		}
	}
	t.Errorf("stderr has no line %q:\n%s", want, r.stderr)
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// eventually polls cond until it holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(eventTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(pollInterval)
	}
}

// ---- the fake printer ----

// Each fake printer listens on a free port of 127.0.0.1 and the daemon is
// given its address as host:port. Nothing leaves the machine, and the
// printer's standard MQTT port is never bound.

// Statuses the fake printer starts with.
const (
	statusIdle = `{"machine_status":{"status":1,"sub_status":0,"progress":0,"exception_status":[]},
"print_status":{"filename":"","uuid":"","current_layer":0},
"extruder":{"temperature":25,"target":0},"heater_bed":{"temperature":24,"target":0},
"led":{"status":1},"gcode_move":{"speed_mode":1},"tool_head":{"homed_axes":"xyz"},
"external_device":{"u_disk":false,"camera":true,"type":"1"}}`

	// Printing bracket.gcode (job-1), layer 2 of 50, at 37 %.
	statusPrinting = `{"machine_status":{"status":2,"sub_status":2075,"progress":37,"exception_status":[]},
"print_status":{"filename":"bracket.gcode","uuid":"job-1","current_layer":2,"print_duration":600,"remaining_time_sec":900,"state":"printing"},
"extruder":{"temperature":240,"target":240},"heater_bed":{"temperature":80,"target":80},
"led":{"status":1},"gcode_move":{"speed_mode":1},"tool_head":{"homed_axes":"xyz"},
"external_device":{"u_disk":false,"camera":true,"type":"1"}}`

	// What the printer says it is.
	attributes = `{"machine_model":"Centauri Carbon 2","sn":"` + printertest.SerialNumber + `","hostname":"CC2-e2e","protocol_version":"1.0",
"hardware_version":"hw-2","ip":"127.0.0.1","software_version":{"ota_version":"01.02.03","mcu_version":"mcu-4","soc_version":"soc-5"}}`

	// What a status push that starts bracket.gcode (job-1) carries.
	deltaStart = `{"machine_status":{"status":2,"sub_status":2075,"progress":37},
"print_status":{"filename":"bracket.gcode","uuid":"job-1","current_layer":2}}`

	// What the push that completes the print carries.
	deltaCompleted = `{"machine_status":{"sub_status":2077,"progress":100}}`

	// What a push that pauses the print carries.
	deltaPause = `{"machine_status":{"sub_status":2502}}`

	fileList = `{"file_list":[
{"filename":"bracket.gcode","type":"file","size":2048,"layer":50,"print_time":3600,"create_time":1700000000},
{"filename":"second.gcode","type":"file","size":4096,"layer":80,"print_time":7200,"create_time":1700000100}],
"offset":0,"total":2}`

	// Spool 1 PLA+ ready, Spool 2 Rapid PETG loaded, Spools 3 and 4 empty.
	canvasInfo = `{"active_canvas_id":0,"active_tray_id":1,"auto_refill":false,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
{"tray_id":0,"brand":"ELEGOO","filament_type":"PLA","filament_name":"PLA+","filament_color":"#FF0000","min_nozzle_temp":190,"max_nozzle_temp":230,"status":1},
{"tray_id":1,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","min_nozzle_temp":230,"max_nozzle_temp":260,"status":2},
{"tray_id":2,"status":0},{"tray_id":3,"status":0}]}]}`
)

// Method numbers of the printer protocol the fake answers.
const (
	methodAttributes = 1001
	methodStatus     = 1002
	methodResume     = 1023
	methodFileList   = 1044
	methodFileDetail = 1046
	methodLoad       = 2001
	methodCanvas     = 2005
)

// fakePrinter is a fake printer with a scripted state: the full status it
// answers with, and the status pushes the test sends.
type fakePrinter struct {
	*printertest.Printer
	t *testing.T

	mu     sync.Mutex
	status string
	pushID int64
	// canvas is what the printer answers a Canvas read with.
	canvas string
	// detail is what it answers a file-detail read with; "" is the bare
	// {"error_code":0} of a printer that knows nothing about the file.
	detail string
	// answers are the test's own answers to methods the fake does not
	// script itself (the history, building a timelapse video).
	answers map[int]func(params json.RawMessage) map[string]any
}

// newPrinter starts a fake printer whose full status is status.
func newPrinter(t *testing.T, status string) *fakePrinter {
	t.Helper()
	f := &fakePrinter{t: t, status: status, canvas: canvasInfo}
	listening(func() { f.Printer = printertest.New(t) })
	f.SetResponder(f.respond)
	return f
}

// addr is the printer's address as the daemon takes it: host:port.
func (f *fakePrinter) addr() string { return net.JoinHostPort(f.Host, strconv.Itoa(f.Port)) }

func (f *fakePrinter) respond(method int, params json.RawMessage) map[string]any {
	f.mu.Lock()
	canvas, detail, answer := f.canvas, f.detail, f.answers[method]
	f.mu.Unlock()
	if answer != nil {
		return answer(params)
	}
	var doc string
	switch method {
	case methodStatus:
		f.mu.Lock()
		doc = f.status
		f.mu.Unlock()
	case methodAttributes:
		doc = attributes
	case methodFileList:
		doc = fileList
	case methodCanvas:
		doc = `{"canvas_info":` + canvas + `}`
	case methodFileDetail:
		if detail == "" {
			return nil
		}
		doc = detail
	default:
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		panic(err)
	}
	return m
}

// answer has the printer answer a method with what fn returns (nil:
// {"error_code":0}), from now on.
func (f *fakePrinter) answer(method int, fn func(params json.RawMessage) map[string]any) {
	f.mu.Lock()
	if f.answers == nil {
		f.answers = map[int]func(json.RawMessage) map[string]any{}
	}
	f.answers[method] = fn
	f.mu.Unlock()
}

// setCanvas sets what the printer answers a Canvas read with from now on.
func (f *fakePrinter) setCanvas(canvas string) {
	f.mu.Lock()
	f.canvas = canvas
	f.mu.Unlock()
}

// setDetail sets what the printer answers a file-detail read with.
func (f *fakePrinter) setDetail(detail string) {
	f.mu.Lock()
	f.detail = detail
	f.mu.Unlock()
}

// become moves the printer to a new state: status is what it answers a
// status read with from now on, and delta the push that tells its clients.
func (f *fakePrinter) become(status, delta string) {
	f.setStatus(status)
	f.push(delta)
}

// setStatus sets the full status the printer answers with from now on, i.e.
// what a client sees first on its next connection.
func (f *fakePrinter) setStatus(status string) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

// push sends one status push, numbered in sequence as the printer does.
func (f *fakePrinter) push(delta string) {
	f.mu.Lock()
	f.pushID++
	id := f.pushID
	f.mu.Unlock()
	f.Push(id, compact(f.t, delta))
}

// pushCount is how many status pushes the test has sent.
func (f *fakePrinter) pushCount() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pushID
}

// pushUntil sends the same status push again and again until done holds. A
// client merges a push only once it has the full status, and the fake cannot
// see when that is, so the first push after a connection is repeated until
// its effect shows. A repeated push changes nothing: it sets the same values.
func (f *fakePrinter) pushUntil(what, delta string, done func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(eventTimeout)
	for !done() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timed out waiting for %s", what)
		}
		f.push(delta)
		time.Sleep(pollInterval)
	}
}

// clientIDs returns the client IDs that connected, in order.
func (f *fakePrinter) clientIDs() []string {
	var out []string
	for _, c := range f.Connects() {
		out = append(out, c.ClientID)
	}
	return out
}

// awaitConnects waits until n connections were made in total.
func (f *fakePrinter) awaitConnects(n int) {
	f.t.Helper()
	eventually(f.t, strconv.Itoa(n)+" printer connection(s)", func() bool { return len(f.Connects()) >= n })
}

func compact(t *testing.T, doc string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(doc)); err != nil {
		t.Fatalf("bad JSON %s: %v", doc, err)
	}
	return b.String()
}
