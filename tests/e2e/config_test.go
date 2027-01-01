//go:build linux

package e2e_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// TestConfigSources covers where the daemon takes its printer from, and
// which source wins: the environment beats the config file, and the config
// file beats the command-line flag, which is only a default. In every case
// the daemon must connect to printer A and leave printer B alone.
func TestConfigSources(t *testing.T) {
	t.Parallel()
	const wrongCode = "Wr0ngC"
	// list writes a printer list that holds the two printers' host (they
	// share it, and differ in their port) and returns its path.
	list := func(sb *sandbox, a *fakePrinter) string {
		return sb.writeList(filepath.Join(sb.dir, "list.json"), entryFor(a))
	}
	// staleList is a printer list with a wrong access code for the host.
	staleList := func(sb *sandbox, a *fakePrinter) string {
		stale := entryFor(a)
		stale.AccessCode = wrongCode
		return sb.writeList(filepath.Join(sb.dir, "list.json"), stale)
	}
	hostFile := func(fp *fakePrinter, listPath string) string {
		return fmt.Sprintf("host: %q\nprinter:\n  list: %q\n", fp.addr(), listPath)
	}
	const codeFile = "access:\n  code: " + printertest.AccessCode + "\n"

	for _, tc := range []struct {
		name string
		// setup configures the sandbox for printers a and b and returns the
		// daemon's arguments.
		setup func(sb *sandbox, a, b *fakePrinter) []string
	}{
		{"environment only: REPLICATOR_HOST, REPLICATOR_ACCESS_CODE and REPLICATOR_PRINTER_LIST", func(sb *sandbox, a, _ *fakePrinter) []string {
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_ACCESS_CODE", printertest.AccessCode, "REPLICATOR_PRINTER_LIST", staleList(sb, a))
			return nil
		}},
		{"config file only: host and printer.list, access.code in the secrets file", func(sb *sandbox, a, _ *fakePrinter) []string {
			sb.writeConfig(hostFile(a, staleList(sb, a))).writeSecrets(codeFile)
			return nil
		}},
		{"flags only: --host and --printer-list", func(sb *sandbox, a, _ *fakePrinter) []string {
			return []string{"--host", a.addr(), "--printer-list", list(sb, a)}
		}},
		{"flags only, with one dash: -host and -printer-list", func(sb *sandbox, a, _ *fakePrinter) []string {
			return []string{"-host=" + a.addr(), "-printer-list", list(sb, a)}
		}},
		{"the environment beats the config file", func(sb *sandbox, a, b *fakePrinter) []string {
			sb.writeConfig(hostFile(b, filepath.Join(sb.dir, "no-such-list.json"))).writeSecrets("access:\n  code: " + wrongCode + "\n")
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_ACCESS_CODE", printertest.AccessCode, "REPLICATOR_PRINTER_LIST", list(sb, a))
			return nil
		}},
		{"the config file beats the flag", func(sb *sandbox, a, b *fakePrinter) []string {
			sb.writeConfig(hostFile(a, list(sb, a)))
			return []string{"--host", b.addr(), "--printer-list", filepath.Join(sb.dir, "no-such-list.json")}
		}},
		{"the environment beats the flag", func(sb *sandbox, a, b *fakePrinter) []string {
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_PRINTER_LIST", list(sb, a))
			return []string{"--host", b.addr(), "--printer-list", filepath.Join(sb.dir, "no-such-list.json")}
		}},
		{"REPLICATOR_ACCESS_CODE overrides the list's access code", func(sb *sandbox, a, _ *fakePrinter) []string {
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_ACCESS_CODE", printertest.AccessCode, "REPLICATOR_PRINTER_LIST", staleList(sb, a))
			return nil
		}},
		{"access.code in the secrets file overrides the list's access code", func(sb *sandbox, a, _ *fakePrinter) []string {
			sb.writeSecrets(codeFile)
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_PRINTER_LIST", staleList(sb, a))
			return nil
		}},
		{"access code from the printer list", func(sb *sandbox, a, _ *fakePrinter) []string {
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_PRINTER_LIST", list(sb, a))
			return nil
		}},
		{"printer list at ElegooSlicer's own location", func(sb *sandbox, a, _ *fakePrinter) []string {
			// ~/.config/ElegooSlicer/user/printer_list.json supplies the
			// access code and the serial number.
			sb.writeList(sb.defaultListPath(), entryFor(a))
			sb.set("REPLICATOR_HOST", a.addr())
			return nil
		}},
		{"REPLICATOR_PRINTER_LIST replaces ElegooSlicer's own printer list", func(sb *sandbox, a, _ *fakePrinter) []string {
			stale := entryFor(a)
			stale.AccessCode = wrongCode
			sb.writeList(sb.defaultListPath(), stale)
			sb.set("REPLICATOR_HOST", a.addr(), "REPLICATOR_PRINTER_LIST", list(sb, a))
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := newPrinter(t, statusPrinting), newPrinter(t, statusPrinting)
			sb := newSandbox(t)
			d := startDaemon(t, sb, withArgs(tc.setup(sb, a, b)...))
			if r := d.awaitConnected(); r.Link.Host != a.Host || r.Status.File != "bracket.gcode" {
				t.Errorf("reading: link %+v, status %+v", r.Link, r.Status)
			}
			if n := len(a.Connects()); n != 1 {
				t.Errorf("%d connection(s) to the configured printer, want 1", n)
			}
			if n := len(b.Connects()); n != 0 {
				t.Errorf("%d connection(s) to the other printer, want none", n)
			}
		})
	}
}

// loopbackHost returns a loopback address of its own for a printer that is
// not there: 127.x.y.z, never 127.0.0.x, where services live. The second
// result is false if something accepts connections on the printer's
// standard MQTT port there (a broker that listens on every address).
func loopbackHost(t *testing.T) (string, bool) {
	t.Helper()
	host := fmt.Sprintf("127.%d.%d.%d", 1+rand.IntN(254), rand.IntN(256), 1+rand.IntN(254))
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", net.JoinHostPort(host, "1883"))
	if err == nil {
		_ = conn.Close()
		return host, false
	}
	return host, true
}

// TestConfigPrinterFromTheList covers a daemon that is given no host: it
// takes the only Centauri Carbon 2 of ElegooSlicer's printer list. A list
// entry holds a bare host, so the daemon dials the printer's standard MQTT
// port (1883) there. The tests bind no such port: the printer is a loopback
// address where nothing listens, and the daemon's log shows what it dialed.
func TestConfigPrinterFromTheList(t *testing.T) {
	t.Parallel()
	other := printerEntry{Host: "192.0.2.20", AccessCode: "codeZZ", SerialNumber: "SN-OTHER", PrinterName: "Another printer", PrinterModel: "Another Model"}
	entry := func(host string) printerEntry {
		return printerEntry{Host: host, AccessCode: printertest.AccessCode, SerialNumber: printertest.SerialNumber, PrinterName: "Test printer", PrinterModel: cc2Model}
	}

	for _, tc := range []struct {
		name string
		// setup configures the sandbox so that the printer at host is the
		// one to take; wrong is a host that must not be dialed. It returns
		// the daemon's arguments.
		setup func(sb *sandbox, host, wrong string) []string
	}{
		{"the only CC2 in ElegooSlicer's own printer list", func(sb *sandbox, host, _ string) []string {
			// Other models in the list do not count.
			sb.writeList(sb.defaultListPath(), other, entry(host))
			return nil
		}},
		{"REPLICATOR_PRINTER_LIST replaces ElegooSlicer's own printer list", func(sb *sandbox, host, wrong string) []string {
			sb.writeList(sb.defaultListPath(), entry(wrong))
			sb.set("REPLICATOR_PRINTER_LIST", sb.writeList(filepath.Join(sb.dir, "list.json"), entry(host)))
			return nil
		}},
		{"printer.list in the config file", func(sb *sandbox, host, wrong string) []string {
			sb.writeList(sb.defaultListPath(), entry(wrong))
			sb.writeConfig(fmt.Sprintf("printer:\n  list: %q\n", sb.writeList(filepath.Join(sb.dir, "list.json"), entry(host))))
			return nil
		}},
		{"--printer-list", func(sb *sandbox, host, wrong string) []string {
			sb.writeList(sb.defaultListPath(), entry(wrong))
			return []string{"--printer-list", sb.writeList(filepath.Join(sb.dir, "list.json"), entry(host))}
		}},
		{"a host without a port", func(sb *sandbox, host, wrong string) []string {
			// The same default port for a host that is configured.
			sb.writeList(sb.defaultListPath(), entry(wrong), entry(host))
			sb.set("REPLICATOR_HOST", host)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host, free := loopbackHost(t)
			wrong, _ := loopbackHost(t)
			if !free {
				t.Skipf("something listens on %s:1883 (a broker on every address?): the test needs the printer's port closed", host)
			}
			sb := newSandbox(t)
			d := startDaemon(t, sb, withArgs(tc.setup(sb, host, wrong)...))
			d.awaitDown("unreachable")
			d.stopClean()
			failed := d.logged("connecting to the printer failed")
			if len(failed) == 0 || !strings.Contains(failed[0].str("err"), net.JoinHostPort(host, "1883")) {
				t.Errorf("the daemon's log does not show a dial of %s:1883:\n%s", host, d.stdoutText())
			}
			if out := d.stdoutText(); strings.Contains(out, wrong) || strings.Contains(out, other.Host) {
				t.Errorf("the daemon's log names a printer it should not have taken:\n%s", out)
			}
			if out := d.stdoutText() + d.stderrText(); strings.Contains(out, printertest.AccessCode) || strings.Contains(out, other.AccessCode) {
				t.Errorf("the output holds an access code:\n%s", out)
			}
		})
	}
}

// clientCommands are the commands that talk to a daemon. Each runs the
// command against the daemon at the URL the configuration gives it and
// returns whether it reached a daemon that is connected to a printer.
var clientCommands = map[string]func(t *testing.T, sb *sandbox, args ...string) bool{
	"wait": func(t *testing.T, sb *sandbox, args ...string) bool {
		r := sb.run(append([]string{"wait", "--layer", "1", "--timeout", "30s"}, args...)...)
		if r.code != 0 && r.code != 2 {
			t.Errorf("replicator wait: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		return r.code == 0
	},
	"status": func(t *testing.T, sb *sandbox, args ...string) bool {
		r := sb.run(append([]string{"status"}, args...)...)
		if r.code != 0 && r.code != 2 {
			t.Errorf("replicator status: exit %d\n%s%s", r.code, r.stdout, r.stderr)
		}
		return r.code == 0
	},
}

// TestConfigClientURL covers where wait and status take the
// daemon's address from: --url, REPLICATOR_URL, url in the config file, or the
// daemon's configured port on this host. The environment beats the config
// file, and the config file beats the flag. In every case the command must
// reach the daemon (which is connected to a printer) and not the address
// where no daemon is.
func TestConfigClientURL(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, statusPrinting)
	d := startDaemon(t, newSandbox(t).usePrinter(fp))
	d.awaitConnected()
	nowhere := closedURL(t)

	for _, tc := range []struct {
		name  string
		setup func(sb *sandbox) []string // returns the command's arguments
		// reaches says whether the configuration leads to the daemon.
		reaches bool
	}{
		{"--url", func(*sandbox) []string { return []string{"--url", d.url} }, true},
		{"--url with a slash at the end", func(*sandbox) []string { return []string{"--url", d.url + "/"} }, true},
		{"REPLICATOR_URL", func(sb *sandbox) []string { sb.set("REPLICATOR_URL", d.url); return nil }, true},
		{"url in the config file", func(sb *sandbox) []string { sb.writeConfig(fmt.Sprintf("url: %q\n", d.url)); return nil }, true},
		{"REPLICATOR_PORT: the daemon's port on this host", func(sb *sandbox) []string { sb.set("REPLICATOR_PORT", fmt.Sprint(d.port)); return nil }, true},
		{"port in the config file", func(sb *sandbox) []string { sb.writeConfig(fmt.Sprintf("port: %d\n", d.port)); return nil }, true},
		{"REPLICATOR_URL beats the config file", func(sb *sandbox) []string {
			sb.writeConfig(fmt.Sprintf("url: %q\n", nowhere)).set("REPLICATOR_URL", d.url)
			return nil
		}, true},
		{"REPLICATOR_URL beats --url", func(sb *sandbox) []string { sb.set("REPLICATOR_URL", d.url); return []string{"--url", nowhere} }, true},
		{"the config file beats --url", func(sb *sandbox) []string {
			sb.writeConfig(fmt.Sprintf("url: %q\n", d.url))
			return []string{"--url", nowhere}
		}, true},
		{"the url beats the port", func(sb *sandbox) []string {
			sb.set("REPLICATOR_URL", nowhere, "REPLICATOR_PORT", fmt.Sprint(d.port))
			return nil
		}, false},
		{"no daemon at the URL", func(*sandbox) []string { return []string{"--url", nowhere} }, false},
	} {
		for name, run := range clientCommands {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				sb := newSandbox(t)
				if got := run(t, sb, tc.setup(sb)...); got != tc.reaches {
					t.Errorf("reached the daemon: %v, want %v", got, tc.reaches)
				}
			})
		}
	}
}

// TestConfigLogLevel covers the log level and each command's default: info
// for the daemon, which logs JSON lines to stdout.
func TestConfigLogLevel(t *testing.T) {
	t.Parallel()

	// daemonLog runs a daemon connected to a printer, asks it one thing and
	// stops it, and returns its log.
	daemonLog := func(t *testing.T, setup func(sb *sandbox) []string) *daemon {
		t.Helper()
		sb := newSandbox(t).usePrinter(newPrinter(t, statusIdle))
		d := startDaemon(t, sb, withArgs(setup(sb)...))
		d.awaitConnected()
		d.info()
		d.stopClean()
		if out := d.stderrText(); out != "" {
			t.Errorf("stderr: %q, want none (the log goes to stdout)", out)
		}
		return d
	}
	levels := func(d *daemon) map[string]int {
		out := map[string]int{}
		for _, l := range d.logLines() {
			out[l.str("level")]++
			if l.str("time") == "" || l.str("msg") == "" {
				t.Errorf("log line without time or msg: %v", l)
			}
		}
		return out
	}

	t.Run("the daemon logs JSON at info by default", func(t *testing.T) {
		t.Parallel()
		d := daemonLog(t, func(*sandbox) []string { return nil })
		for _, msg := range []string{"server starting", "connected to the printer", "shutdown signal received", "daemon stopped"} {
			d.wantLog("INFO", msg)
		}
		if got := levels(d); got["INFO"] == 0 || got["DEBUG"] != 0 {
			t.Errorf("levels %v, want info and no debug", got)
		}
	})

	for _, tc := range []struct {
		name  string
		setup func(sb *sandbox) []string
	}{
		{"REPLICATOR_LOG_LEVEL=warn", func(sb *sandbox) []string { sb.set("REPLICATOR_LOG_LEVEL", "warn"); return nil }},
		{"log.level warn in the config file", func(sb *sandbox) []string { sb.writeConfig("log:\n  level: warn\n"); return nil }},
		{"--log-level warn", func(*sandbox) []string { return []string{"--log-level", "warn"} }},
		{"REPLICATOR_LOG_LEVEL beats the config file", func(sb *sandbox) []string {
			sb.writeConfig("log:\n  level: debug\n").set("REPLICATOR_LOG_LEVEL", "warn")
			return nil
		}},
		{"the config file beats --log-level", func(sb *sandbox) []string {
			sb.writeConfig("log:\n  level: warn\n")
			return []string{"--log-level", "debug"}
		}},
	} {
		t.Run("the daemon at warn: "+tc.name, func(t *testing.T) {
			t.Parallel()
			d := daemonLog(t, tc.setup)
			if out := d.stdoutText(); out != "" {
				t.Errorf("log at warn, want none:\n%s", out)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		setup func(sb *sandbox) []string
	}{
		{"REPLICATOR_LOG_LEVEL=debug", func(sb *sandbox) []string { sb.set("REPLICATOR_LOG_LEVEL", "debug"); return nil }},
		{"log.level debug in the config file", func(sb *sandbox) []string { sb.writeConfig("log:\n  level: debug\n"); return nil }},
		{"--log-level debug", func(*sandbox) []string { return []string{"--log-level", "debug"} }},
	} {
		t.Run("the daemon at debug: "+tc.name, func(t *testing.T) {
			t.Parallel()
			d := daemonLog(t, tc.setup)
			if got := levels(d); got["DEBUG"] == 0 || got["INFO"] == 0 {
				t.Errorf("levels %v, want debug and info", got)
			}
		})
	}

	t.Run("the daemon refuses an unknown level", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			setup func(sb *sandbox) []string
		}{
			{"REPLICATOR_LOG_LEVEL", func(sb *sandbox) []string { sb.set("REPLICATOR_LOG_LEVEL", "loud"); return nil }},
			{"log.level", func(sb *sandbox) []string { sb.writeConfig("log:\n  level: loud\n"); return nil }},
			{"--log-level", func(*sandbox) []string { return []string{"--log-level", "loud"} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				fp := newPrinter(t, statusIdle)
				sb := newSandbox(t).usePrinter(fp)
				r := runDaemon(t, sb, tc.setup(sb)...)
				r.wantExit(t, 1)
				r.wantStdout(t)
				if got := lines(r.stderr); len(got) != 1 || !strings.HasPrefix(got[0], "replicator daemon: log level (log.level, REPLICATOR_LOG_LEVEL): ") {
					t.Errorf("stderr: %s", r.stderr)
				}
				if n := len(fp.Connects()); n != 0 {
					t.Errorf("%d connection(s) to the printer, want none", n)
				}
			})
		}
	})
}

// TestConfigUnknownFlag: every command refuses an unknown flag with exit 2
// and its usage, before it does anything.
func TestConfigUnknownFlag(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"daemon", "wait", "status"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url, uncalled := newUncalled(t)
			r := newSandbox(t).set("REPLICATOR_URL", url).run(name, "--bogus")
			r.wantExit(t, 2)
			r.wantStdout(t)
			r.wantStderrLine(t, "replicator "+name+": unknown flag: --bogus")
			r.wantStderrLine(t, usageLine)
			uncalled()
		})
	}

	t.Run("a command that does not exist", func(t *testing.T) {
		t.Parallel()
		r := newSandbox(t).run("print")
		r.wantExit(t, 2)
		r.wantStdout(t)
		r.wantStderrLine(t, `replicator: unknown command "print" for "replicator"`)
		r.wantStderrLine(t, usageLine)
	})
}

// TestHarnessLeavesNoProcessBehind checks the harness itself: after a
// command is stopped or killed, its process group is empty. It holds for
// each long-running command: the daemon and wait.
func TestHarnessLeavesNoProcessBehind(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name string
		end  func(p *proc)
	}{
		{"stopped with SIGTERM", func(p *proc) { p.stop() }},
		{"killed", func(p *proc) { p.kill() }},
	} {
		for _, cmd := range []struct {
			name string
			// start runs the command against a daemon connected to a
			// printer, far enough that it is at work.
			start func(t *testing.T, w *waiter) *proc
		}{
			{"daemon", func(_ *testing.T, w *waiter) *proc { return w.d.proc }},
			{"wait", func(_ *testing.T, w *waiter) *proc {
				p := w.start("--layer", "4")
				w.tap.awaitFollowing()
				return p
			}},
		} {
			t.Run(cmd.name+" "+end.name, func(t *testing.T) {
				t.Parallel()
				p := cmd.start(t, newWaiter(t, statusPrinting))
				end.end(p)
				if err := syscall.Kill(-p.pgid, 0); !errors.Is(err, syscall.ESRCH) {
					t.Fatalf("kill(-%d, 0) = %v, want ESRCH: the process group is not empty", p.pgid, err)
				}
			})
		}
	}
}
