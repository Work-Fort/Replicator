//go:build linux

package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// reportLines returns the lines of a versions report by their labels
// (client, daemon, printer, mismatch).
func reportLines(text string) map[string]string {
	out := map[string]string{}
	for _, line := range lines(text) {
		label, rest, _ := strings.Cut(line, " ")
		out[strings.TrimSuffix(label, ":")] = strings.TrimSpace(rest)
	}
	return out
}

// TestVersions: `replicator version --all` reports the
// client's version, the daemon's and the printer's in one go, and report
// instead of failing when the daemon is not there, when it has no printer,
// and when it is another version than the client.
func TestVersions(t *testing.T) {
	t.Parallel()
	version := buildVersion(t)

	t.Run("the daemon and its printer", func(t *testing.T) {
		t.Parallel()
		fp := newPrinter(t, statusIdle)
		server := newSandbox(t).usePrinter(fp)
		d := startDaemon(t, server)
		d.awaitConnected()
		// The client has neither the printer's address nor its access code.
		client := newSandbox(t)
		r := client.run("version", "--all", "--url", d.url)
		r.wantExit(t, 0)
		got := reportLines(r.stdout)
		if len(got) != 3 || !strings.HasPrefix(got["client"], version) || !strings.HasPrefix(got["daemon"], version) || !strings.HasSuffix(got["daemon"], " at "+d.url) ||
			got["printer"] != `Centauri Carbon 2 "CC2-e2e", firmware 01.02.03, MCU mcu-4, SOC soc-5, hardware hw-2, protocol 1.0` {
			t.Errorf("replicator version --all:\n%s", r.stdout)
		}
		if strings.Contains(r.stdout+r.stderr, printertest.SerialNumber) || r.stderr != "" {
			t.Errorf("replicator version --all: stdout %q, stderr %q", r.stdout, r.stderr)
		}
	})

	t.Run("no daemon", func(t *testing.T) {
		t.Parallel()
		nowhere := closedURL(t)
		client := newSandbox(t)
		r := client.run("version", "--all", "--url", nowhere)
		r.wantExit(t, 0)
		got := reportLines(r.stdout)
		if !strings.HasPrefix(got["client"], version) || got["daemon"] != "not reachable: "+unreachable(nowhere) || got["printer"] != "unknown: the daemon could not be asked" {
			t.Errorf("replicator version --all:\n%s", r.stdout)
		}
	})

	t.Run("the daemon has no printer", func(t *testing.T) {
		t.Parallel()
		sb := newSandbox(t)
		d := startDaemon(t, sb)
		d.awaitDown("no_printer")
		r := sb.run("version", "--all", "--url", d.url)
		r.wantExit(t, 0)
		if got := reportLines(r.stdout); got["printer"] != "not connected: "+errNoPrinterHost {
			t.Errorf("replicator version --all:\n%s", r.stdout)
		}
	})

	// A daemon of another version: a stand-in that answers the versions
	// route as a replicator daemon of that version would, and one that is too old
	// to have the route and says its version in /v1/info only.
	for name, old := range map[string]bool{"the daemon is another version": false, "the daemon is of a build without the versions route": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const other = "v0.0.0-other"
			const link = `{"state":"up","connected":true,"host":"printer.example"}`
			var srv *httptest.Server
			listening(func() {
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch {
					case r.URL.Path == "/v1/versions" && !old:
						_, _ = w.Write([]byte(`{"daemon":{"version":"` + other + `"},"link":` + link + `,"printer":{"model":"Centauri Carbon 2","name":"CC2-e2e","firmware":"01.02.03"}}`))
					case r.URL.Path == "/v1/info":
						_, _ = w.Write([]byte(`{"version":"` + other + `","printer":` + link + `,"features":{"notifier":false}}`))
					default:
						w.Header().Set("Content-Type", "application/problem+json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"title":"Not Found","status":404}`))
					}
				}))
			})
			t.Cleanup(srv.Close)
			client := newSandbox(t)
			r := client.run("version", "--all", "--url", srv.URL)
			r.wantExit(t, 0)
			if got := reportLines(r.stdout); !strings.HasPrefix(got["mismatch"], "the client is replicator "+version+" and the daemon is replicator "+other) {
				t.Errorf("replicator version --all:\n%s", r.stdout)
			}
		})
	}
}

// unreachable is what a command that needs the daemon says when no daemon
// runs at url.
func unreachable(url string) string {
	return "the replicator daemon is not reachable at " + url + "; start it with `replicator daemon` (or its systemd unit), or set url to where it runs"
}
