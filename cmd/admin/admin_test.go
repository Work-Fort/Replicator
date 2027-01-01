package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// isolate points HOME and the XDG directories at temporary directories,
// removes every variable the configuration reads and loads the (empty)
// configuration the commands read.
func isolate(t *testing.T) {
	t.Helper()
	base := t.TempDir()
	t.Setenv("HOME", filepath.Join(base, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "REPLICATOR_") || name == "ELEGOO_SLICER" {
			// Setenv registers the restore; the variable itself must be gone.
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	loadConfig(t)
}

func loadConfig(t *testing.T) {
	t.Helper()
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
}

// stubFiles is the printer's files as the REST API reads them, with a fixed
// list.
type stubFiles struct {
	mu    sync.Mutex
	files []domain.FileInfo
	err   error
	calls []domain.FileListParams
}

func (s *stubFiles) ListFiles(_ context.Context, p domain.FileListParams) (*domain.FileList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, p)
	if s.err != nil {
		return nil, s.err
	}
	return &domain.FileList{Files: s.files, Offset: p.Offset, Total: len(s.files)}, nil
}

func (s *stubFiles) called() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// FileDetail is not asked for by these commands.
func (s *stubFiles) FileDetail(context.Context, domain.Storage, string, string) (*domain.FileDetail, error) {
	return nil, domain.ErrFileNotFound
}

// noPrinter is the printer ports of the REST API these commands never
// reach (the full status, the Canvas): a
// call is answered as by a daemon without a printer.
type noPrinter struct{}

func (noPrinter) Status(context.Context) (*domain.Status, error) {
	return nil, domain.ErrNotConnected
}
func (noPrinter) LatestStatus(context.Context) *domain.Status { return nil }
func (noPrinter) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	return nil, domain.ErrNotConnected
}

// fakeDaemon stands in for the daemon: the real REST handlers over a status
// feed and a file list the test controls.
type fakeDaemon struct {
	URL   string
	Feed  *service.StatusFeed
	Files *stubFiles
	// LongPolls gets a token for every status request that is a long poll
	// (it carries "after"), when it arrives.
	LongPolls chan struct{}
	// Version is the version the daemon reports in its versions report
	// (GET /v1/info always says v-test).
	Version string
	// Spools is the spool tracking: no tally and the change off, unless
	// a test sets its report and outlook.
	Spools *stubSpools
}

// DaemonVersions is the daemon's side of a versions report, from the real
// service over the fake's feed and a printer that says what it is.
func (d *fakeDaemon) DaemonVersions(ctx context.Context) (*domain.DaemonVersions, error) {
	return service.NewDaemonVersionService(service.DaemonVersionsConfig{
		Build: domain.BuildInfo{Version: d.Version, Revision: "0123456789abcdef"}, Link: d.Feed, Printer: fakeAttributes{},
	}).DaemonVersions(ctx)
}

type fakeAttributes struct{}

func (fakeAttributes) Attributes(context.Context) (*domain.Attributes, error) {
	return &domain.Attributes{
		MachineModel: "Centauri Carbon 2", Hostname: "CC2", SerialNumber: "SERIAL-NOT-TO-SHOW", HardwareVersion: "hw-2",
		SoftwareVersion: domain.SoftwareVersion{OTAVersion: "01.02.03", MCUVersion: "mcu-4"},
	}, nil
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{
		Feed: service.NewStatusFeed(),
		Files: &stubFiles{files: []domain.FileInfo{
			{Filename: "other.gcode", Type: "file", Layer: 12},
			{Filename: "bracket.gcode", Type: "file", Layer: 50},
		}},
		LongPolls: make(chan struct{}, 64),
		Version:   "v-test",
		Spools:    &stubSpools{},
	}
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-test", Feed: d.Feed, Printers: testPrinters(t, d.Feed), PrinterID: "prt_test", Files: d.Files,
		Status: noPrinter{}, Canvas: noPrinter{},
		Spools: d.Spools, JamFallback: d.Spools,
		Notifier: true,
		Versions: d,
	})
	handler := httpapi.WithAccess(noTokens(t), mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" && r.URL.Query().Get("after") != "" {
			select {
			case d.LongPolls <- struct{}{}:
			default:
			}
		}
		handler.ServeHTTP(w, r)
	}))
	// Cleanups run last first: release the held long polls, then close.
	t.Cleanup(srv.Close)
	t.Cleanup(d.Feed.Close)
	d.URL = srv.URL
	return d
}

// awaitLongPoll blocks until a command is holding a status request.
func (d *fakeDaemon) awaitLongPoll(t *testing.T) {
	t.Helper()
	select {
	case <-d.LongPolls:
	case <-time.After(10 * time.Second):
		t.Fatal("no long poll arrived")
	}
}

func (d *fakeDaemon) up() {
	d.Feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"})
}

func (d *fakeDaemon) down(err error) {
	d.Feed.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: err})
}

// unusedURL is the URL of a loopback port nothing listens on.
func unusedURL(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

func printing(layer, progress int) *domain.Status {
	st := &domain.Status{}
	st.MachineStatus.Status = domain.StatePrinting
	st.MachineStatus.Progress = progress
	st.PrintStatus.Filename = "bracket.gcode"
	st.PrintStatus.UUID = "job-1"
	st.PrintStatus.CurrentLayer = layer
	st.Extruder.Temperature, st.Extruder.Target = 210, 215
	st.HeaterBed.Temperature, st.HeaterBed.Target = 60, 60
	st.Reported = reported("machine_status.progress", "print_status.current_layer")
	return st
}

func idle(bed float64) *domain.Status {
	st := &domain.Status{}
	st.MachineStatus.Status = domain.StateIdle
	st.Extruder.Temperature = 25
	st.HeaterBed.Temperature = bed
	st.Reported = reported()
	return st
}

// reported marks the temperatures and the named fields as sent by the
// printer.
func reported(fields ...string) map[string]any {
	out := map[string]any{}
	for _, f := range append(fields, "extruder.temperature", "extruder.target", "heater_bed.temperature", "heater_bed.target") {
		section, key, _ := strings.Cut(f, ".")
		m, _ := out[section].(map[string]any)
		if m == nil {
			m = map[string]any{}
			out[section] = m
		}
		m[key] = 1.0
	}
	return out
}

// testPrinters is a registry with one printer, whose status is feed's.
func testPrinters(t *testing.T, feed *service.StatusFeed) *service.PrinterRegistry {
	t.Helper()
	r := service.NewPrinterRegistry(noTokens(t), time.Hour)
	if err := r.Add(domain.PrinterInfo{ID: "prt_test", DisplayName: "Workshop", Driver: domain.DriverElegooCC2}, feed); err != nil {
		t.Fatal(err)
	}
	return r
}

// noTokens is the access control of a daemon without tokens.
func noTokens(t *testing.T) *service.AccessControl {
	t.Helper()
	a, err := service.NewAccessControl("", nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// statusTimes are the times of the link and status lines, which run turns
// into {time}.
var statusTimes = regexp.MustCompile(`(since|observed) \d{4}-\d\d-\d\dT[0-9:]+Z`)

// result is what one run of a command gave.
type result struct {
	stdout, stderr string
	err            error
}

// code is the exit code the command asked for: 0 without an error, the code
// of an exit.Error, -1 for any other error.
func (r result) code() int {
	if r.err == nil {
		return exit.OK
	}
	var ee *exit.Error
	if errors.As(r.err, &ee) {
		return ee.Code
	}
	return -1
}

// run executes sub under a root named replicator, as the binary does, with args.
func run(t *testing.T, sub *cobra.Command, args ...string) result {
	t.Helper()
	root := &cobra.Command{Use: "replicator", Version: "v-root", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(sub)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(append([]string{sub.Name()}, args...))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	err := root.ExecuteContext(ctx)
	return result{stdout: statusTimes.ReplaceAllString(stdout.String(), "$1 {time}"), stderr: stderr.String(), err: err}
}

// runAsync is run in a goroutine; the result arrives on the channel.
func runAsync(t *testing.T, sub *cobra.Command, args ...string) <-chan result {
	t.Helper()
	out := make(chan result, 1)
	go func() { out <- run(t, sub, args...) }()
	return out
}

func await(t *testing.T, ch <-chan result) result {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("the command did not return")
		return result{}
	}
}

func (r result) check(t *testing.T, wantCode int, wantStdout, wantStderr string) {
	t.Helper()
	if got := r.code(); got != wantCode {
		t.Errorf("exit code %d (err %v), want %d", got, r.err, wantCode)
	}
	if r.stdout != wantStdout {
		t.Errorf("stdout %q, want %q", r.stdout, wantStdout)
	}
	if r.stderr != wantStderr {
		t.Errorf("stderr %q, want %q", r.stderr, wantStderr)
	}
}

const unreachableHint = "; start it with `replicator daemon` (or its systemd unit)\n"

// Waits whose answer is in the daemon's first reading.
func TestWaitVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     *domain.Status
		args       []string
		wantCode   int
		wantStdout string
		// wantLookups: whether the file list was asked for the layer total.
		wantLookup bool
	}{
		{"layer reached, with the total from the file list", printing(4, 8), []string{"--layer", "4"},
			exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", true},
		{"layer already passed", printing(7, 14), []string{"--layer", "4"},
			exit.OK, "layer 7 of 50 reached (bracket.gcode)\n", true},
		{"printer idle before the layer", idle(25), []string{"--layer", "4"},
			exit.Failure, "printer idle, no print running\n", false},
		{"layer not reached before the timeout", printing(2, 4), []string{"--layer", "4", "--timeout", "300ms"},
			exit.Failure, "timeout at layer 2 (bracket.gcode)\n", false},
		{"idle reached", idle(25), []string{"--idle"}, exit.OK, "printer idle\n", false},
		{"idle not reached before the timeout", printing(2, 4), []string{"--idle", "--timeout", "300ms"},
			exit.Failure, "timeout at layer 2 (bracket.gcode)\n", false},
		{"bed below reached", idle(30), []string{"--bed-below", "35"}, exit.OK, "bed 30.0 °C (≤ 35)\n", false},
		{"bed above reached", printing(1, 0), []string{"--bed-above", "55"}, exit.OK, "bed 60.0 °C (≥ 55)\n", false},
		{"bed below not reached before the timeout", printing(1, 0), []string{"--bed-below", "35", "--timeout", "300ms"},
			exit.Failure, "timeout: bed 60.0 °C, waiting for ≤ 35\n", false},
		{"state finished: idle with no print", idle(25), []string{"--state", "finished"},
			exit.Failure, "printer idle, no print running\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			d.up()
			d.Feed.Observe(tc.status)
			r := run(t, admin.NewWaitCmd(), append(tc.args, "--url", d.URL)...)
			r.check(t, tc.wantCode, tc.wantStdout, "")
			if got := d.Files.called() > 0; got != tc.wantLookup {
				t.Errorf("file list asked: %v, want %v", got, tc.wantLookup)
			}
		})
	}
}

// The layer total is left out when the daemon cannot list the files or does
// not have the file.
func TestWaitLayerTotalUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*stubFiles)
	}{
		{"file list fails", func(s *stubFiles) { s.err = domain.ErrConnectionLost }},
		{"file not listed", func(s *stubFiles) { s.files = s.files[:1] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			tc.set(d.Files)
			d.up()
			d.Feed.Observe(printing(4, 8))
			r := run(t, admin.NewWaitCmd(), "--layer", "4", "--url", d.URL)
			r.check(t, exit.OK, "layer 4 reached (bracket.gcode)\n", "")
		})
	}
}

// A wait that starts before its target follows the daemon's feed: each
// change arrives over the long poll.
func TestWaitFollowsTheFeed(t *testing.T) {
	isolate(t)
	d := newFakeDaemon(t)
	d.up()
	d.Feed.Observe(printing(2, 4))
	res := runAsync(t, admin.NewWaitCmd(), "--layer", "4", "--url", d.URL)

	d.awaitLongPoll(t)
	d.Feed.Observe(printing(3, 6))
	d.awaitLongPoll(t)
	d.Feed.Observe(printing(4, 8))
	await(t, res).check(t, exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", "")
}

// The print finishes while a wait for its end is following it.
func TestWaitStateFinished(t *testing.T) {
	isolate(t)
	d := newFakeDaemon(t)
	d.up()
	d.Feed.Observe(printing(49, 98))
	res := runAsync(t, admin.NewWaitCmd(), "--state", "finished", "--url", d.URL)

	d.awaitLongPoll(t)
	done := printing(50, 100)
	done.MachineStatus.SubStatus = 2077 // print completed
	d.Feed.Observe(done)
	await(t, res).check(t, exit.OK, "print finished (bracket.gcode)\n", "")
}

// The daemon's URL comes from the configuration when --url is not given.
func TestWaitURLFromConfig(t *testing.T) {
	isolate(t)
	d := newFakeDaemon(t)
	d.up()
	d.Feed.Observe(printing(4, 8))
	t.Setenv("REPLICATOR_URL", d.URL+"/")
	loadConfig(t)
	run(t, admin.NewWaitCmd(), "--layer", "4").check(t, exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", "")
}

func TestWaitDaemonUnreachable(t *testing.T) {
	isolate(t)
	url := unusedURL(t)
	for _, args := range [][]string{
		{"--layer", "4"},
		{"--layer", "4", "--timeout", "30s"},
		{"--idle"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			r := run(t, admin.NewWaitCmd(), append(args, "--url", url)...)
			r.check(t, exit.Usage, "", "replicator wait: the replicator daemon is not reachable at "+url+unreachableHint)
		})
	}
}

// A daemon whose printer connection is down ends the wait at once, with the
// public reason and nothing else of the error.
func TestWaitLinkDown(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantStderr string
	}{
		{"unauthorized", errors.Join(errors.New("dial 192.0.2.10:1883"), domain.ErrUnauthorized),
			"replicator wait: connecting: the printer rejected the access code\n"},
		{"no printer", &domain.Error{Kind: domain.ErrNoPrinter, Msg: "no printer host: set host"},
			"replicator wait: connecting: no printer host: set host\n"},
		{"printer unreachable", errors.New("dial tcp 192.0.2.10:1883: connect: no route to host"),
			"replicator wait: connecting: the printer cannot be reached\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			d.down(tc.err)
			r := run(t, admin.NewWaitCmd(), "--layer", "4", "--url", d.URL)
			r.check(t, exit.Usage, "", tc.wantStderr)
			if strings.Contains(r.stderr, "192.0.2.10") {
				t.Errorf("stderr %q holds the printer's address", r.stderr)
			}
		})
	}
}

// "Too many clients" is waited out: the daemon keeps retrying. It ends the
// wait only when it lasted until the timeout.
func TestWaitTooManyClients(t *testing.T) {
	tooMany := errors.Join(errors.New("register"), domain.ErrTooManyClients)

	t.Run("until the timeout", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.down(tooMany)
		r := run(t, admin.NewWaitCmd(), "--layer", "4", "--timeout", "300ms", "--url", d.URL)
		r.check(t, exit.Usage, "",
			"replicator wait: the printer has too many clients registered; close another client (a slicer, pycentauri) and retry\n")
	})

	t.Run("a slot frees up", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.down(tooMany)
		res := runAsync(t, admin.NewWaitCmd(), "--layer", "4", "--url", d.URL)
		d.awaitLongPoll(t)
		d.up()
		d.Feed.Observe(printing(4, 8))
		await(t, res).check(t, exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", "")
	})

	t.Run("then refused for good", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.down(tooMany)
		res := runAsync(t, admin.NewWaitCmd(), "--layer", "4", "--url", d.URL)
		d.awaitLongPoll(t)
		d.down(domain.ErrUnauthorized)
		await(t, res).check(t, exit.Usage, "", "replicator wait: connecting: the printer rejected the access code\n")
	})
}

// A daemon that is still on its first dial is waited for, until the timeout.
func TestWaitConnecting(t *testing.T) {
	t.Run("until the timeout", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		r := run(t, admin.NewWaitCmd(), "--layer", "4", "--timeout", "300ms", "--url", d.URL)
		r.check(t, exit.Usage, "", "replicator wait: connecting: the daemon has no printer connection yet\n")
	})

	t.Run("then connected", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		res := runAsync(t, admin.NewWaitCmd(), "--idle", "--url", d.URL)
		d.awaitLongPoll(t)
		d.up()
		d.Feed.Observe(idle(25))
		await(t, res).check(t, exit.OK, "printer idle\n", "")
	})
}

// --host only checks which printer the daemon is connected to.
func TestWaitHost(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"same host", "printer.example", exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", ""},
		{"same host with a port", "printer.example:1883", exit.OK, "layer 4 of 50 reached (bracket.gcode)\n", ""},
		{"another host", "other.example", exit.Usage, "",
			"replicator wait: the daemon's printer is printer.example, not other.example\n"},
		{"another address", "192.0.2.99", exit.Usage, "",
			"replicator wait: the daemon's printer is printer.example, not 192.0.2.99\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			d.up()
			d.Feed.Observe(printing(4, 8))
			r := run(t, admin.NewWaitCmd(), "--layer", "4", "--host", tc.host, "--url", d.URL)
			r.check(t, tc.wantCode, tc.wantStdout, tc.wantStderr)
		})
	}
}

// Mistakes on the command line are usage errors, found before the daemon is
// asked anything.
func TestWaitUsage(t *testing.T) {
	const (
		required = "--layer N (N >= 1), --state finished, --idle, --bed-below N or --bed-above N is required"
		bedOnly  = "--bed-below / --bed-above: give only one, and not with --layer, --state or --idle"
		oneOf    = "give --layer N, --state finished, --idle, --bed-below N or --bed-above N"
	)
	for _, tc := range []struct {
		name    string
		args    []string
		wantMsg string
	}{
		{"no target", nil, required},
		{"layer 0", []string{"--layer", "0"}, required},
		{"negative layer", []string{"--layer", "-1"}, required},
		{"only a timeout", []string{"--timeout", "1h"}, required},
		{"unknown state", []string{"--state", "paused"}, oneOf},
		{"state and layer", []string{"--state", "finished", "--layer", "4"}, oneOf},
		{"idle and layer", []string{"--idle", "--layer", "4"}, "--idle excludes --layer and --state"},
		{"idle and state", []string{"--idle", "--state", "finished"}, "--idle excludes --layer and --state"},
		{"both bed targets", []string{"--bed-below", "35", "--bed-above", "55"}, bedOnly},
		{"bed and layer", []string{"--bed-below", "35", "--layer", "4"}, bedOnly},
		{"bed and idle", []string{"--bed-above", "55", "--idle"}, bedOnly},
		{"bed and state", []string{"--bed-above", "55", "--state", "finished"}, bedOnly},
		{"an argument", []string{"--layer", "4", "extra"}, `unexpected argument "extra"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			// Nothing listens here: a command that got past its flags would
			// report the daemon instead.
			r := run(t, admin.NewWaitCmd(), append(tc.args, "--url", unusedURL(t))...)
			var ue *exit.UsageError
			if !errors.As(r.err, &ue) {
				t.Fatalf("err %v (%T), want a usage error", r.err, r.err)
			}
			if ue.Msg != tc.wantMsg {
				t.Errorf("message %q, want %q", ue.Msg, tc.wantMsg)
			}
			// The root prints the message and the usage.
			if r.stdout != "" || r.stderr != "" {
				t.Errorf("the command printed stdout %q stderr %q", r.stdout, r.stderr)
			}
		})
	}
}

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		// set puts the daemon in its state.
		set        func(d *fakeDaemon)
		wantCode   int
		wantStdout string // {url} is the daemon's URL
	}{
		{
			name: "up, printing",
			set: func(d *fakeDaemon) {
				d.up()
				d.Feed.Observe(printing(4, 8))
			},
			wantCode: exit.OK,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          up since {time}\n" +
				"status        fresh, observed {time}\n" +
				"state         printing\n" +
				"file          bracket.gcode, layer 4, 8 %\n" +
				"nozzle        210 / 215 °C\n" +
				"bed           60 / 60 °C\n" +
				"spool         none active\n" +
				"jam fallback  off\n",
		},
		{
			name: "up, paused with an exception",
			set: func(d *fakeDaemon) {
				d.up()
				st := printing(4, 8)
				st.MachineStatus.SubStatus = 2502
				st.MachineStatus.ExceptionStatus = []int{exceptionCode}
				d.Feed.Observe(st)
			},
			wantCode: exit.OK,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          up since {time}\n" +
				"status        fresh, observed {time}\n" +
				"state         paused\n" +
				"file          bracket.gcode, layer 4, 8 %\n" +
				"nozzle        210 / 215 °C\n" +
				"bed           60 / 60 °C\n" +
				"spool         none active\n" +
				"jam fallback  off\n" +
				"exception     " + exceptionLine + "\n",
		},
		{
			name: "up, idle",
			set: func(d *fakeDaemon) {
				d.up()
				d.Feed.Observe(idle(25))
			},
			wantCode: exit.OK,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          up since {time}\n" +
				"status        fresh, observed {time}\n" +
				"state         idle\n" +
				"nozzle        25 / 0 °C\n" +
				"bed           25 / 0 °C\n" +
				"spool         none active\n" +
				"jam fallback  off\n",
		},
		{
			name:     "up, no status yet",
			set:      func(d *fakeDaemon) { d.up() },
			wantCode: exit.OK,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          up since {time}\n" +
				"status        unavailable\n" +
				"state         unknown\n" +
				"spool         none active\n" +
				"jam fallback  off\n",
		},
		{
			name:     "connecting",
			set:      func(*fakeDaemon) {},
			wantCode: exit.Failure,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          connecting since {time}\n" +
				"status        unavailable\n" +
				"state         offline\n",
		},
		{
			name:     "down: unauthorized",
			set:      func(d *fakeDaemon) { d.down(errors.Join(errors.New("dial 192.0.2.10:1883"), domain.ErrUnauthorized)) },
			wantCode: exit.Failure,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          down (unauthorized) since {time}\n" +
				"status        unavailable\n" +
				"state         offline\n",
		},
		{
			// The status of the connection before is there, and said to be old.
			name: "down after a status",
			set: func(d *fakeDaemon) {
				d.up()
				d.Feed.Observe(printing(4, 8))
				d.down(errors.New("read tcp 192.0.2.10:1883: connection reset"))
			},
			wantCode: exit.Failure,
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          down (disconnected) since {time}\n" +
				"status        stale, observed {time}\n" +
				"state         offline\n" +
				"file          bracket.gcode, layer 4, 8 %\n" +
				"nozzle        210 / 215 °C\n" +
				"bed           60 / 60 °C\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			tc.set(d)
			r := run(t, admin.NewStatusCmd(), "--url", d.URL)
			r.check(t, tc.wantCode, strings.ReplaceAll(tc.wantStdout, "{url}", d.URL), "")
		})
	}
}

// An exception the domain has a name for.
const exceptionCode = 103

var exceptionLine = "103: " + domain.ExceptionName(exceptionCode)

func TestStatusDaemonUnreachable(t *testing.T) {
	isolate(t)
	url := unusedURL(t)
	for _, args := range [][]string{nil, {"--json"}} {
		r := run(t, admin.NewStatusCmd(), append(args, "--url", url)...)
		r.check(t, exit.Usage, "", "replicator status: the replicator daemon is not reachable at "+url+unreachableHint)
	}
}

// Something that answers, but not as the daemon does.
func TestStatusDaemonAnswersAnError(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"title":"Internal Server Error","status":500,"detail":"internal error"}`))
	}))
	t.Cleanup(srv.Close)
	r := run(t, admin.NewStatusCmd(), "--url", srv.URL)
	r.check(t, exit.Usage, "", "replicator status: the replicator daemon at "+srv.URL+" answered HTTP 500: internal error\n")
}

func TestStatusUsage(t *testing.T) {
	isolate(t)
	r := run(t, admin.NewStatusCmd(), "extra", "--url", unusedURL(t))
	var ue *exit.UsageError
	if !errors.As(r.err, &ue) || ue.Msg != `unexpected argument "extra"` {
		t.Errorf("err %v, want the usage error for an argument", r.err)
	}
}

func TestVersion(t *testing.T) {
	// No isolate: the command neither reads the configuration nor creates
	// a directory.
	r := run(t, admin.NewVersionCmd())
	r.check(t, exit.OK, "v-root\n", "")

	r = run(t, admin.NewVersionCmd(), "extra")
	var ue *exit.UsageError
	if !errors.As(r.err, &ue) {
		t.Errorf("err %v, want a usage error for an argument", r.err)
	}
}

// `replicator version --all`: this binary's version, the daemon's and the
// printer's. It is a report: exit 0 whatever it finds.
func TestVersionAll(t *testing.T) {
	const mismatch = "mismatch  the client is replicator v-root and the daemon is replicator v-test; they are one binary and should be the same build on both machines\n"
	for _, tc := range []struct {
		name string
		set  func(d *fakeDaemon)
		want string // {url} is the daemon's URL
	}{
		{
			name: "the same version, connected",
			set:  func(d *fakeDaemon) { d.Version = "v-root"; d.up() },
			want: "client    v-root\n" +
				"daemon    v-root (0123456789ab) at {url}\n" +
				"printer   Centauri Carbon 2 \"CC2\", firmware 01.02.03, MCU mcu-4, hardware hw-2\n",
		},
		{
			name: "another version",
			set:  func(d *fakeDaemon) { d.up() },
			want: "client    v-root\n" +
				"daemon    v-test (0123456789ab) at {url}\n" +
				"printer   Centauri Carbon 2 \"CC2\", firmware 01.02.03, MCU mcu-4, hardware hw-2\n" + mismatch,
		},
		{
			name: "the daemon has no printer",
			set:  func(d *fakeDaemon) { d.Version = "v-root"; d.down(domain.ErrUnauthorized) },
			want: "client    v-root\n" +
				"daemon    v-root (0123456789ab) at {url}\n" +
				"printer   not connected: the printer rejected the access code\n",
		},
		{
			name: "the daemon is still connecting",
			set:  func(d *fakeDaemon) { d.Version = "v-root" },
			want: "client    v-root\n" +
				"daemon    v-root (0123456789ab) at {url}\n" +
				"printer   connecting\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			tc.set(d)
			r := run(t, admin.NewVersionCmd(), "--all", "--url", d.URL)
			r.check(t, exit.OK, strings.ReplaceAll(tc.want, "{url}", d.URL), "")
			if strings.Contains(r.stdout, "SERIAL") {
				t.Errorf("the report holds the serial number: %s", r.stdout)
			}
		})
	}

	t.Run("no daemon", func(t *testing.T) {
		isolate(t)
		url := unusedURL(t)
		r := run(t, admin.NewVersionCmd(), "--all", "--url", url)
		r.check(t, exit.OK, "client    v-root\n"+
			"daemon    not reachable: the replicator daemon is not reachable at "+url+"; start it with `replicator daemon` (or its systemd unit), or set url to where it runs\n"+
			"printer   unknown: the daemon could not be asked\n", "")
	})

	t.Run("as JSON", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.up()
		r := run(t, admin.NewVersionCmd(), "--json", "--url", d.URL)
		var doc struct {
			Client struct {
				Version   string `json:"version"`
				GoVersion string `json:"go_version"`
			} `json:"client"`
			URL    string `json:"url"`
			Daemon struct {
				Daemon struct {
					Version string `json:"version"`
				} `json:"daemon"`
				Link struct {
					State string `json:"state"`
					Host  string `json:"host"`
				} `json:"link"`
				Printer struct {
					Model    string `json:"model"`
					Firmware string `json:"firmware"`
				} `json:"printer"`
			} `json:"daemon"`
			Mismatch bool `json:"version_mismatch"`
		}
		if r.code() != exit.OK || json.Unmarshal([]byte(r.stdout), &doc) != nil {
			t.Fatalf("exit %d, stdout %s", r.code(), r.stdout)
		}
		if doc.Client.Version != "v-root" || doc.Client.GoVersion == "" || doc.URL != d.URL || doc.Daemon.Daemon.Version != "v-test" ||
			doc.Daemon.Link.State != "up" || doc.Daemon.Link.Host != "printer.example" ||
			doc.Daemon.Printer.Model != "Centauri Carbon 2" || doc.Daemon.Printer.Firmware != "01.02.03" || !doc.Mismatch {
			t.Errorf("JSON %s", r.stdout)
		}

		r = run(t, admin.NewVersionCmd(), "--json", "--url", unusedURL(t))
		var down struct {
			Daemon json.RawMessage `json:"daemon"`
			Error  string          `json:"daemon_error"`
		}
		if r.code() != exit.OK || json.Unmarshal([]byte(r.stdout), &down) != nil || down.Daemon != nil ||
			!strings.HasPrefix(down.Error, "the replicator daemon is not reachable at ") {
			t.Errorf("without a daemon: exit %d, stdout %s", r.code(), r.stdout)
		}
	})
}
