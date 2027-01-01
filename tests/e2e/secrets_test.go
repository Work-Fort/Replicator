//go:build linux

package e2e_test

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// Why the daemon has no printer connection, as the API and the commands say it.
const (
	errNoPrinterHost = "no printer host: set host in the config file (or REPLICATOR_HOST), or add exactly one Centauri Carbon 2 in ElegooSlicer"
	errNoAccessCode  = "no access code: set access.code in the secrets file (or REPLICATOR_ACCESS_CODE), or add the printer in ElegooSlicer"
	errUnauthorized  = "the printer rejected the access code"
)

// TestNoPrinterConfigured: a missing printer host or access code is no
// reason for the daemon to exit: it runs and reports its printer connection
// down, with what to set.
func TestNoPrinterConfigured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"no host", []string{"REPLICATOR_ACCESS_CODE", "codeAA"}, errNoPrinterHost},
		{"no access code", []string{"REPLICATOR_HOST", "printer.example"}, errNoAccessCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := startDaemon(t, newSandbox(t).set(tc.env...))
			link := d.awaitDown("no_printer")
			if link.Connected || link.Message != tc.want {
				t.Errorf("link: %+v\nwant the message %q", link, tc.want)
			}
			if info := d.info(); info.Printer != link || info.Features.Notifier {
				t.Errorf("/v1/info: %+v, want the printer %+v and no notifier", info, link)
			}
			d.stopClean()
			if out := d.stdoutText() + d.stderrText(); strings.Contains(out, "codeAA") {
				t.Errorf("the output holds the access code:\n%s", out)
			}
		})
	}
}

// TestStopsWhilePrinterUnreachable: a failed dial does not end the daemon: it
// logs it and waits to retry, and SIGTERM ends it with exit 0 meanwhile.
func TestStopsWhilePrinterUnreachable(t *testing.T) {
	t.Parallel()
	sb := newSandbox(t)
	host := net.JoinHostPort("127.0.0.1", strconv.Itoa(closedPort(t)))
	list := sb.writeList(filepath.Join(sb.dir, "list.json"), printerEntry{Host: "127.0.0.1", AccessCode: printertest.AccessCode, SerialNumber: printertest.SerialNumber, PrinterModel: cc2Model})
	d := startDaemon(t, sb.set("REPLICATOR_HOST", host, "REPLICATOR_PRINTER_LIST", list))
	d.awaitLog("connecting to the printer failed")
	d.awaitLog("reconnecting")
	if link := d.awaitDown("unreachable"); link.Message != "the printer cannot be reached" {
		t.Errorf("link: %+v", link)
	}
	if d.exited() {
		t.Fatalf("the daemon exited on a failed dial with code %d", d.code)
	}
	d.stopClean()
	d.wantLog("INFO", "daemon stopped")
}

// secretsEndpoints are the REST endpoints a secret must never show in.
var secretsEndpoints = []string{
	"/v1/info", "/v1/status", "/v1/status?refresh=true", "/v1/files", "/v1/canvas", "/v1/files/detail?name=bracket.gcode",
	"/openapi.json", "/v1/health", "/v1/printers", "/ui/health",
}

// wantNoSecrets checks that none of secrets shows in what the daemon's REST
// API answers.
func wantNoSecrets(t *testing.T, d *daemon, secrets ...string) {
	t.Helper()
	for _, path := range secretsEndpoints {
		r := d.get(path)
		for _, secret := range secrets {
			if strings.Contains(r.body, secret) || strings.Contains(fmt.Sprint(r.header), secret) {
				t.Errorf("GET %s holds %q:\n%s", path, secret, r.body)
			}
		}
	}
}

// TestSecretsStayOutOfTheOutput: the access code never shows in the log or in
// what the REST API answers, at the most verbose log level, connected or
// refused by the printer.
func TestSecretsStayOutOfTheOutput(t *testing.T) {
	t.Parallel()
	const wrong = "Wr0ngC"
	for _, tc := range []struct{ name, code string }{{"connected", printertest.AccessCode}, {"wrong access code", wrong}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fp := newPrinter(t, statusIdle)
			d := startDaemon(t, newSandbox(t).usePrinter(fp).set("REPLICATOR_ACCESS_CODE", tc.code, "REPLICATOR_LOG_LEVEL", "debug"))
			if tc.code == wrong {
				d.awaitLog("connecting to the printer failed")
				if link := d.awaitDown("unauthorized"); link.Message != errUnauthorized {
					t.Errorf("link: %+v", link)
				}
			} else {
				d.awaitConnected()
			}
			wantNoSecrets(t, d, wrong, printertest.AccessCode)
			d.stopClean()
			out := d.stdoutText() + d.stderrText()
			for _, secret := range []string{wrong, printertest.AccessCode} {
				if strings.Contains(out, secret) {
					t.Errorf("output holds %q:\n%s", secret, out)
				}
			}
			// What is not secret is logged: which printer.
			if starting := d.logged("server starting"); len(starting) != 1 || starting[0].str("printer") != fp.addr() {
				t.Errorf("the start line does not name the printer:\n%s", out)
			}
		})
	}
}

// TestSecretsFile: the access code is read from the secrets file,
// $XDG_CONFIG_HOME/replicator/secrets.yaml, which must be readable by its
// owner only.
func TestSecretsFile(t *testing.T) {
	t.Parallel()
	const secrets = "access:\n  code: " + printertest.AccessCode + "\n"

	// setup is a daemon environment that holds no right access code: the
	// printer list's is a wrong one.
	setup := func(t *testing.T) (*fakePrinter, *sandbox) {
		fp, sb := newPrinter(t, statusIdle), newSandbox(t)
		stale := entryFor(fp)
		stale.AccessCode = "Wr0ngC"
		list := sb.writeList(filepath.Join(sb.dir, "list.json"), stale)
		return fp, sb.set("REPLICATOR_HOST", fp.addr(), "REPLICATOR_PRINTER_LIST", list, "REPLICATOR_LOG_LEVEL", "debug")
	}

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, sb *sandbox)
	}{
		{"mode 0600", func(_ *testing.T, sb *sandbox) { sb.writeSecrets(secrets) }},
		{"REPLICATOR_SECRETS_FILE", func(t *testing.T, sb *sandbox) {
			path := filepath.Join(sb.dir, "elsewhere.yaml")
			if err := os.WriteFile(path, []byte(secrets), 0o600); err != nil {
				t.Fatal(err)
			}
			sb.set("REPLICATOR_SECRETS_FILE", path)
		}},
		{"the environment beats the file", func(_ *testing.T, sb *sandbox) {
			sb.writeSecrets("access:\n  code: Wr0ngD\n").set("REPLICATOR_ACCESS_CODE", printertest.AccessCode)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, sb := setup(t)
			tc.setup(t, sb)
			d := startDaemon(t, sb)
			d.awaitConnected() // with the right access code
			wantNoSecrets(t, d, printertest.AccessCode)
			d.stopClean()
			if out := d.stdoutText(); strings.Contains(out, printertest.AccessCode) {
				t.Errorf("the log holds the access code:\n%s", out)
			}
		})
	}

	for _, tc := range []struct {
		name, file string
		mode       os.FileMode
	}{
		{"secrets file with mode 0644", "secrets.yaml", 0o644},
		{"secrets file with mode 0640", "secrets.yaml", 0o640},
		{"config file with a secret and mode 0644", "config.yaml", 0o644},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fp, sb := setup(t)
			path := sb.writeConfigFile(tc.file, secrets, tc.mode)
			r := runDaemon(t, sb)
			r.wantExit(t, 1)
			r.wantStdout(t)
			got := lines(r.stderr)
			if len(got) != 1 || !strings.HasPrefix(got[0], "replicator daemon: config file "+path+" holds a secret") || !strings.Contains(got[0], "chmod 600") {
				t.Errorf("stderr:\n%s\nwant one line that names %s and chmod 600", r.stderr, path)
			}
			if strings.Contains(r.stderr, printertest.AccessCode) {
				t.Errorf("stderr holds the access code:\n%s", r.stderr)
			}
			if c := len(fp.Connects()); c != 0 {
				t.Errorf("%d connection(s) to the printer, want none", c)
			}
		})
	}
}
