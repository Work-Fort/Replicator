//go:build linux

package e2e_test

import (
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// usageLine is the first line of a command's usage text.
const usageLine = "Usage:"

// pushLayer4 is the status push that takes the print to layer 4.
const pushLayer4 = `{"print_status":{"current_layer":4}}`

// waiter is a daemon connected to a fake printer, for `replicator wait` to follow.
type waiter struct {
	t  *testing.T
	fp *fakePrinter
	sb *sandbox
	d  *daemon
	// tap is in front of the daemon: wait is pointed at it, and the test
	// sees when wait follows the status feed.
	tap *tap
}

// newWaiter starts a fake printer whose status is status and a daemon, and
// waits until the daemon is connected and has the printer's full status.
func newWaiter(t *testing.T, status string) *waiter {
	t.Helper()
	w := &waiter{t: t, fp: newPrinter(t, status)}
	w.sb = newSandbox(t).usePrinter(w.fp)
	w.d = startDaemon(t, w.sb)
	w.d.awaitConnected()
	w.tap = w.d.tap()
	return w
}

// start runs `replicator wait` with args against the daemon, through the tap.
func (w *waiter) start(args ...string) *proc {
	w.t.Helper()
	return w.sb.start(append([]string{"wait", "--url", w.tap.URL}, args...)...)
}

// TestWaitReached covers the waits that end with exit 0 and the line the
// README shows for each.
func TestWaitReached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string // the printer's status when replicator wait starts
		args   []string
		push   string // the status push that meets the target ("" = met at once)
		want   string
	}{
		{
			name: "layer", status: statusPrinting, args: []string{"--layer", "4"},
			push: pushLayer4,
			want: "layer 4 of 50 reached (bracket.gcode)",
		},
		{
			name: "layer already passed", status: statusPrinting, args: []string{"--layer", "1"},
			want: "layer 2 of 50 reached (bracket.gcode)",
		},
		{
			name: "state finished", status: statusPrinting, args: []string{"--state", "finished"},
			push: deltaCompleted,
			want: "print finished (bracket.gcode)",
		},
		{
			name: "idle already", status: statusIdle, args: []string{"--idle"},
			want: "printer idle",
		},
		{
			name: "idle after homing", status: strings.Replace(statusIdle, `"status":1,`, `"status":10,`, 1), args: []string{"--idle"},
			push: `{"machine_status":{"status":1}}`,
			want: "printer idle",
		},
		{
			name: "bed below already", status: strings.Replace(statusIdle, `"temperature":24`, `"temperature":34.8`, 1), args: []string{"--bed-below", "35"},
			want: "bed 34.8 °C (≤ 35)",
		},
		{
			name: "bed below", status: statusPrinting, args: []string{"--bed-below", "35"},
			push: `{"heater_bed":{"temperature":34.8}}`,
			want: "bed 34.8 °C (≤ 35)",
		},
		{
			name: "bed above", status: statusIdle, args: []string{"--bed-above", "55"},
			push: `{"heater_bed":{"temperature":55.2}}`,
			want: "bed 55.2 °C (≥ 55)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWaiter(t, tc.status)
			p := w.start(append(tc.args, "--timeout", "1m")...)
			if tc.push != "" {
				// The wait is under way when the printer gets there.
				w.tap.awaitFollowing()
				w.fp.push(tc.push)
			}
			r := p.finish()
			r.wantExit(t, 0)
			r.wantStdout(t, tc.want)
			if r.stderr != "" {
				t.Errorf("stderr: %q, want none", r.stderr)
			}
		})
	}
}

// TestWaitNotReached covers the waits that end with exit 1: the print ended
// some other way first, there is no print, or the timeout passed.
func TestWaitNotReached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  string
		args    []string
		push    string // "" = the first status decides, or the timeout does
		want    string
		timeout string
	}{
		{
			name: "stopped first", status: statusPrinting, args: []string{"--layer", "4"},
			push: `{"machine_status":{"sub_status":2503}}`,
			want: "print stopped at layer 2 (bracket.gcode)",
		},
		{
			name: "paused first", status: statusPrinting, args: []string{"--layer", "4"},
			push: deltaPause,
			want: "print paused at layer 2 (bracket.gcode)",
		},
		{
			name: "finished before the layer", status: statusPrinting, args: []string{"--layer", "4"},
			push: `{"machine_status":{"sub_status":2077,"progress":100},"print_status":{"current_layer":3}}`,
			want: "print finished at layer 3 before layer 4 (bracket.gcode)",
		},
		{
			name: "exception first", status: statusPrinting, args: []string{"--layer", "4"},
			push: `{"machine_status":{"exception_status":[109]}}`,
			want: "printer exception Filament runout (code 109) at layer 2 (bracket.gcode)",
		},
		{
			name: "emergency stop", status: statusPrinting, args: []string{"--state", "finished"},
			push: `{"machine_status":{"status":14}}`,
			want: "emergency stop at layer 2 (bracket.gcode)",
		},
		{
			name: "stopped before finished", status: statusPrinting, args: []string{"--state", "finished"},
			push: `{"machine_status":{"sub_status":2504}}`,
			want: "print stopped at layer 2 (bracket.gcode)",
		},
		{
			name: "idle with no print", status: statusIdle, args: []string{"--layer", "4"},
			want: "printer idle, no print running",
		},
		{
			name: "timeout", status: statusPrinting, args: []string{"--layer", "4"}, timeout: "2s",
			want: "timeout at layer 2 (bracket.gcode)",
		},
		{
			name: "idle timeout", status: statusPrinting, args: []string{"--idle"}, timeout: "2s",
			want: "timeout at layer 2 (bracket.gcode)",
		},
		{
			name: "bed timeout", status: strings.Replace(statusPrinting, `"temperature":80,"target":80`, `"temperature":42.1,"target":0`, 1),
			args: []string{"--bed-below", "35"}, timeout: "2s",
			want: "timeout: bed 42.1 °C, waiting for ≤ 35",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWaiter(t, tc.status)
			timeout := tc.timeout
			if timeout == "" {
				timeout = "1m"
			}
			p := w.start(append(tc.args, "--timeout", timeout)...)
			if tc.push != "" {
				w.tap.awaitFollowing()
				w.fp.push(tc.push)
			}
			r := p.finish()
			r.wantExit(t, 1)
			r.wantStdout(t, tc.want)
			if r.stderr != "" {
				t.Errorf("stderr: %q, want none", r.stderr)
			}
		})
	}
}

// TestWaitInterrupted: SIGTERM ends a wait with exit 1 and a line.
func TestWaitInterrupted(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)
	p := w.start("--layer", "4")
	w.tap.awaitFollowing()
	if code := p.stop(); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	got := lines(p.stdoutText())
	if len(got) != 1 || !strings.HasPrefix(got[0], "interrupted") {
		t.Errorf("stdout %q, want one line starting with \"interrupted\"", got)
	}
}

// TestWaitSendsNoCommand: a wait only reads, and only through the daemon.
// The printer sees no connection besides the daemon's, and on it only the
// requests for the status, for the file list (the layer total), and for the
// file's detail and the Canvas (the daemon's own spool tracking reads the
// print's filament weight and which spool is active) and for the history
// (the daemon's lifetime counter): all of them reads.
func TestWaitSendsNoCommand(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)
	r := w.start("--layer", "1").finish()
	r.wantExit(t, 0)
	r.wantStdout(t, "layer 2 of 50 reached (bracket.gcode)")
	for _, req := range w.fp.Requests() {
		if req.Method != methodStatus && req.Method != methodFileList && req.Method != methodFileDetail && req.Method != methodCanvas &&
			req.Method != methodHistory {
			t.Errorf("the printer was sent method %d: %s", req.Method, req.Raw)
		}
	}
	// The layer total came from the printer's file list, through the daemon.
	if n := len(w.fp.RequestsFor(methodFileList)); n == 0 {
		t.Error("the printer was not asked for its file list")
	}
	if n := len(w.fp.Connects()); n != 1 {
		t.Errorf("%d connections to the printer, want 1: the daemon's", n)
	}
	// What the wait asked the daemon: its status and the file list.
	for _, u := range w.tap.requests() {
		if u.Path != "/v1/status" && u.Path != "/v1/files" {
			t.Errorf("the wait asked the daemon for %s", u)
		}
	}
}

// newUncalled returns the URL of a stand-in for a daemon and a check that
// nothing was asked of it.
func newUncalled(t *testing.T) (url string, check func()) {
	t.Helper()
	// A tap on a daemon that is not there records what it is asked.
	tp := (&daemon{t: t, url: closedURL(t)}).tap()
	return tp.URL, func() {
		t.Helper()
		if reqs := tp.requests(); len(reqs) != 0 {
			t.Errorf("the daemon was asked %d time(s), want none: %v", len(reqs), reqs)
		}
	}
}

// TestWaitUsage covers the command lines that are refused with exit 2, the
// message and the usage on stderr, before any daemon is asked.
func TestWaitUsage(t *testing.T) {
	t.Parallel()
	const (
		needTarget = "replicator wait: --layer N (N >= 1), --state finished, --idle, --bed-below N or --bed-above N is required"
		oneBed     = "replicator wait: --bed-below / --bed-above: give only one, and not with --layer, --state or --idle"
	)
	for _, tc := range []struct {
		name string
		args []string
		want string // a line of stderr; "" = any message
	}{
		{"no target", nil, needTarget},
		{"layer zero", []string{"--layer", "0"}, needTarget},
		{"negative layer", []string{"--layer", "-3"}, needTarget},
		{"layer not a number", []string{"--layer", "four"}, ""},
		{"unknown state", []string{"--state", "paused"}, "replicator wait: give --layer N, --state finished, --idle, --bed-below N or --bed-above N"},
		{"idle with layer", []string{"--idle", "--layer", "4"}, "replicator wait: --idle excludes --layer and --state"},
		{"idle with state", []string{"--idle", "--state", "finished"}, "replicator wait: --idle excludes --layer and --state"},
		{"both bed flags", []string{"--bed-below", "35", "--bed-above", "55"}, oneBed},
		{"bed with layer", []string{"--bed-below", "35", "--layer", "4"}, oneBed},
		{"bed with state", []string{"--bed-above", "55", "--state", "finished"}, oneBed},
		{"bed with idle", []string{"--bed-below", "35", "--idle"}, oneBed},
		{"bed not a number", []string{"--bed-below", "warm"}, ""},
		{"bad timeout", []string{"--layer", "4", "--timeout", "soon"}, ""},
		{"unknown flag", []string{"--layer", "4", "--bogus"}, "replicator wait: unknown flag: --bogus"},
		{"flag without a value", []string{"--layer"}, "replicator wait: flag needs an argument: --layer"},
		{"an argument that is not a flag", []string{"--layer", "4", "now"}, `replicator wait: unexpected argument "now"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			url, uncalled := newUncalled(t)
			r := newSandbox(t).run(append([]string{"wait", "--url", url}, tc.args...)...)
			r.wantExit(t, 2)
			r.wantStdout(t)
			if tc.want != "" {
				r.wantStderrLine(t, tc.want)
			}
			if got := lines(r.stderr); len(got) == 0 || !strings.HasPrefix(got[0], "replicator wait: ") {
				t.Errorf("stderr does not start with a \"replicator wait: \" message:\n%s", r.stderr)
			}
			r.wantStderrLine(t, usageLine)
			uncalled()
		})
	}
}

// TestWaitSingleDashFlags: the long flags are also taken with one dash, as
// cc2-wait took them before it used cobra.
func TestWaitSingleDashFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args func(host string) []string
		want string
	}{
		{"layer", func(string) []string { return []string{"-layer", "1"} }, "layer 2 of 50 reached (bracket.gcode)"},
		{"layer with equals", func(string) []string { return []string{"-layer=2", "-timeout=1m"} }, "layer 2 of 50 reached (bracket.gcode)"},
		{"state", func(string) []string { return []string{"-state", "finished", "-timeout", "1m"} }, ""},
		{"host", func(host string) []string { return []string{"-host", host, "-layer", "2"} }, "layer 2 of 50 reached (bracket.gcode)"},
		{"bed", func(string) []string { return []string{"-bed-above", "55"} }, "bed 80.0 °C (≥ 55)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWaiter(t, statusPrinting)
			// -url with one dash too.
			p := w.sb.start(append([]string{"wait", "-url", w.tap.URL}, tc.args(w.fp.Host)...)...)
			if tc.want == "" {
				w.tap.awaitFollowing()
				w.fp.push(deltaCompleted)
				tc.want = "print finished (bracket.gcode)"
			}
			r := p.finish()
			r.wantExit(t, 0)
			r.wantStdout(t, tc.want)
		})
	}
}

// TestWaitHost: --host does not choose a printer any more, the daemon has
// one. It makes the wait refuse a daemon whose printer is another one.
func TestWaitHost(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)
	for _, tc := range []struct {
		name string
		host string
		code int
		want string // the line on stdout (exit 0) or stderr (exit 2)
	}{
		{"the daemon's printer", w.fp.Host, 0, "layer 2 of 50 reached (bracket.gcode)"},
		{"the daemon's printer with its port", w.fp.addr(), 0, "layer 2 of 50 reached (bracket.gcode)"},
		{"another printer", "192.0.2.9", 2, "replicator wait: the daemon's printer is " + w.fp.Host + ", not 192.0.2.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := w.start("--layer", "1", "--host", tc.host).finish()
			r.wantExit(t, tc.code)
			if tc.code == 0 {
				r.wantStdout(t, tc.want)
			} else {
				r.wantStdout(t)
				r.wantStderrLine(t, tc.want)
			}
		})
	}
}

// TestWaitHelp: --help prints the usage with every flag and exits 0 without
// asking a daemon.
func TestWaitHelp(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--help", "-help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			url, uncalled := newUncalled(t)
			r := newSandbox(t).set("REPLICATOR_URL", url).run("wait", arg)
			r.wantExit(t, 0)
			for _, want := range []string{usageLine, "replicator wait", "--layer", "--state", "--idle", "--bed-below", "--bed-above", "--timeout", "--host", "--url"} {
				if !strings.Contains(r.stdout, want) {
					t.Errorf("help does not mention %q:\n%s", want, r.stdout)
				}
			}
			if r.stderr != "" {
				t.Errorf("stderr: %q, want none", r.stderr)
			}
			uncalled()
		})
	}
}

// TestWaitNoConnection covers exit 2 for a wait that has nothing to follow:
// no daemon, or a daemon without a printer connection.
func TestWaitNoConnection(t *testing.T) {
	t.Parallel()

	t.Run("no daemon running", func(t *testing.T) {
		t.Parallel()
		url := closedURL(t)
		r := newSandbox(t).run("wait", "--layer", "4", "--url", url)
		r.wantExit(t, 2)
		r.wantStdout(t)
		if got, want := lines(r.stderr), "replicator wait: the replicator daemon is not reachable at "+url+"; start it with `replicator daemon` (or its systemd unit)"; len(got) != 1 || got[0] != want {
			t.Errorf("stderr:\n%s\nwant the line %q", r.stderr, want)
		}
	})

	// connecting runs a wait against a daemon started in sb, whose printer
	// connection is down, and checks the one line it says.
	connecting := func(t *testing.T, sb *sandbox, reason, want string, secrets ...string) {
		t.Helper()
		d := startDaemon(t, sb)
		d.awaitDown(reason)
		r := sb.run("wait", "--layer", "4", "--url", d.url)
		r.wantExit(t, 2)
		r.wantStdout(t)
		if got := lines(r.stderr); len(got) != 1 || got[0] != "replicator wait: connecting: "+want {
			t.Errorf("stderr:\n%s\nwant the line %q", r.stderr, "replicator wait: connecting: "+want)
		}
		for _, secret := range secrets {
			if strings.Contains(r.stderr, secret) {
				t.Errorf("stderr holds an access code: %s", r.stderr)
			}
		}
	}

	t.Run("no host and no printer list", func(t *testing.T) {
		t.Parallel()
		connecting(t, newSandbox(t), "no_printer", errNoPrinterHost)
	})

	t.Run("two printers in the list and no host", func(t *testing.T) {
		t.Parallel()
		sb := newSandbox(t)
		a, b := printerEntry{Host: "192.0.2.10", AccessCode: "codeAA", SerialNumber: "SN-A", PrinterModel: cc2Model},
			printerEntry{Host: "192.0.2.11", AccessCode: "codeBB", SerialNumber: "SN-B", PrinterModel: cc2Model}
		sb.set("REPLICATOR_PRINTER_LIST", sb.writeList(filepath.Join(sb.dir, "list.json"), a, b))
		connecting(t, sb, "no_printer", errNoPrinterHost, a.AccessCode, b.AccessCode)
	})

	t.Run("no access code", func(t *testing.T) {
		t.Parallel()
		connecting(t, newSandbox(t).set("REPLICATOR_HOST", "printer.example"), "no_printer", errNoAccessCode)
	})

	t.Run("nothing listening", func(t *testing.T) {
		t.Parallel()
		sb := newSandbox(t)
		host := net.JoinHostPort("127.0.0.1", strconv.Itoa(closedPort(t)))
		list := sb.writeList(filepath.Join(sb.dir, "list.json"), printerEntry{Host: "127.0.0.1", AccessCode: printertest.AccessCode, SerialNumber: printertest.SerialNumber, PrinterModel: cc2Model})
		connecting(t, sb.set("REPLICATOR_HOST", host, "REPLICATOR_PRINTER_LIST", list), "unreachable", "the printer cannot be reached")
	})

	t.Run("wrong access code", func(t *testing.T) {
		t.Parallel()
		const wrong = "Wr0ngC"
		fp := newPrinter(t, statusPrinting)
		connecting(t, newSandbox(t).usePrinter(fp).set("REPLICATOR_ACCESS_CODE", wrong), "unauthorized", errUnauthorized, wrong, printertest.AccessCode)
	})

	t.Run("too many clients", func(t *testing.T) {
		t.Parallel()
		fp := newPrinter(t, statusPrinting)
		fp.SetRegisterReply("too many clients")
		sb := newSandbox(t).usePrinter(fp)
		d := startDaemon(t, sb)
		d.awaitDown("too_many_clients")
		// This one is waited out: a registration frees up when another
		// client leaves. Until --timeout.
		r := sb.run("wait", "--layer", "4", "--timeout", "1s", "--url", d.url)
		r.wantExit(t, 2)
		r.wantStdout(t)
		r.wantStderrLine(t, "replicator wait: the printer has too many clients registered; close another client (a slicer, pycentauri) and retry")
	})
}

// TestWaitRetriesTooManyClients: while the printer answers "too many
// clients" the daemon keeps trying, with the same client ID, and a wait
// started meanwhile waits for it until --timeout: it gets through once a
// registration is free.
func TestWaitRetriesTooManyClients(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, statusPrinting)
	fp.SetRegisterReply("too many clients")
	sb := newSandbox(t).usePrinter(fp)
	d := startDaemon(t, sb)
	d.awaitDown("too_many_clients")
	tp := d.tap()
	p := sb.start("wait", "--layer", "1", "--timeout", "1m", "--url", tp.URL)
	// The wait has seen the refusal and waits for the link to change.
	tp.awaitFollowing()
	if p.exited() {
		t.Fatalf("replicator wait gave up with exit %d:\n%s", p.code, p.stderrText())
	}
	fp.SetRegisterReply("ok")
	r := p.finish()
	r.wantExit(t, 0)
	r.wantStdout(t, "layer 2 of 50 reached (bracket.gcode)")
	// Every attempt used the same client ID.
	regs := fp.Registers()
	if len(regs) < 2 {
		t.Errorf("%d registration attempt(s), want at least 2", len(regs))
	}
	for _, reg := range regs {
		if reg["client_id"] != regs[0]["client_id"] {
			t.Errorf("registrations with different client IDs: %v", regs)
			break
		}
	}
}

// TestWaitsShareTheDaemonConnection: a wait takes no registration of its own
// at the printer, which allows only a few. Any number of waits
// together cause exactly one printer connection, the daemon's, with
// a client ID in Elegoo's scheme that is the same after a daemon restart.
func TestWaitsShareTheDaemonConnection(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)

	const waits = 4
	var procs []*proc
	for range waits {
		procs = append(procs, w.start("--layer", "4", "--timeout", "1m"))
	}
	// Every wait is following the feed; then the printer reaches the layer.
	eventually(t, "every wait to follow the status feed", func() bool {
		n := 0
		for _, u := range w.tap.requests() {
			if u.Path == "/v1/status" && u.Query().Get("after") != "" {
				n++
			}
		}
		return n >= waits
	})
	w.fp.push(pushLayer4)
	for _, p := range procs {
		r := p.finish()
		r.wantExit(t, 0)
		r.wantStdout(t, "layer 4 of 50 reached (bracket.gcode)")
	}

	ids := w.fp.clientIDs()
	if len(ids) != 1 {
		t.Fatalf("%d connections to the printer %q, want 1: the daemon's", len(ids), ids)
	}
	if !strings.HasPrefix(ids[0], "1_PC_") || len(ids[0]) != len("1_PC_")+10 {
		t.Errorf("client ID %q, want 1_PC_ and 10 digits", ids[0])
	}
	if regs := w.fp.Registers(); len(regs) != 1 || regs[0]["client_id"] != ids[0] {
		t.Errorf("registrations %v, want one, of %s", regs, ids[0])
	}

	// A daemon started later takes the same registration.
	w.d.stopClean()
	d2 := startDaemon(t, w.sb)
	d2.awaitConnected()
	if got := w.fp.clientIDs(); len(got) != 2 || got[1] != ids[0] {
		t.Errorf("client IDs %q: the restarted daemon should reuse %s", got, ids[0])
	}
}
