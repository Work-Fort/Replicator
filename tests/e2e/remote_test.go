//go:build linux

package e2e_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// beyondLoopback is the warning a daemon logs when it listens on an address
// that is not a loopback one.
const beyondLoopback = "listening beyond loopback: the API has no authentication, so every host that can reach this address can read the printer's status and change the daemon's records; keep it on a private network"

// TestRemoteClient: the daemon listens on another address than the default
// and the clients are told where it is. The address is a loopback one of
// its own (127.x.y.z), which stands for the server's: the daemon listens
// there and not on 127.0.0.1, and `replicator wait` and `replicator status` reach it. The daemon takes the
// address from --bind, REPLICATOR_BIND or the config file, and the clients the URL
// from --url, REPLICATOR_URL or theirs.
//
// A daemon on a loopback address does not warn that it listens beyond
// loopback. The warning itself needs a bind to an address of a real
// interface (or to every address), which the tests never make.
func TestRemoteClient(t *testing.T) {
	t.Parallel()
	version := buildVersion(t)
	for _, tc := range []struct {
		name string
		// daemon starts the daemon in sb on addr.
		daemon func(t *testing.T, sb *sandbox, addr string) *daemon
		// client points the client's sandbox at the daemon and returns the
		// arguments that do so.
		client func(sb *sandbox, url string) []string
	}{
		{"--bind and --url",
			func(t *testing.T, sb *sandbox, addr string) *daemon { return startDaemon(t, sb, withBind(addr)) },
			func(_ *sandbox, url string) []string { return []string{"--url", url} }},
		{"REPLICATOR_BIND and REPLICATOR_URL",
			func(t *testing.T, sb *sandbox, addr string) *daemon {
				return startDaemon(t, sb.set("REPLICATOR_BIND", addr), boundTo(addr))
			},
			func(sb *sandbox, url string) []string { sb.set("REPLICATOR_URL", url); return nil }},
		{"bind and url in the config files",
			func(t *testing.T, sb *sandbox, addr string) *daemon {
				return startDaemon(t, sb.writeConfig(fmt.Sprintf("bind: %q\n", addr)), boundTo(addr))
			},
			func(sb *sandbox, url string) []string { sb.writeConfig(fmt.Sprintf("url: %q\n", url)); return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			addr := loopbackAddr()
			fp := newPrinter(t, statusIdle)
			d := tc.daemon(t, newSandbox(t).usePrinter(fp), addr)
			d.awaitConnected()
			if !strings.HasPrefix(d.url, "http://"+addr+":") {
				t.Fatalf("the daemon's URL is %s, want it at %s", d.url, addr)
			}
			// It listens on that address only.
			if on, err := listens(d.cmd.Process.Pid, "127.0.0.1", d.port); err != nil || on {
				t.Errorf("the daemon listens on 127.0.0.1:%d too (%v)", d.port, err)
			}

			client := newSandbox(t)
			args := tc.client(client, d.url)

			// replicator wait and replicator status.
			r := client.run(append([]string{"wait", "--idle", "--timeout", "1m"}, args...)...)
			r.wantExit(t, 0)
			r.wantStdout(t, "printer idle")
			if r.stderr != "" {
				t.Errorf("replicator wait: stderr %q, want none", r.stderr)
			}
			st := client.run(append([]string{"status"}, args...)...)
			st.wantExit(t, 0)
			statusLines(t, st, "no",
				"daemon        "+version+" at "+d.url,
				"printer       {id}",
				"link          up since {time}",
				"status        fresh, observed {time}",
				"lifetime      not set (replicator lifetime set)",
				"state         idle",
				"nozzle        25 / 0 °C",
				"bed           24 / 0 °C",
				"spool 2       0 of 1000 g used, 1000 g left (none), PETG #000000, loaded, active",
				"jam fallback  off",
				"backup        none",
			)

			// Only the daemon talked to the printer, and no client output
			// holds the access code.
			if ids := fp.clientIDs(); len(ids) != 1 {
				t.Errorf("%d connections to the printer, want 1: the daemon's (%q)", len(ids), ids)
			}
			if out := r.stdout + r.stderr + st.stdout + st.stderr; strings.Contains(out, printertest.AccessCode) {
				t.Errorf("the output of replicator wait and replicator status holds the access code:\n%s", out)
			}

			d.stopClean()
			if warned := d.logged(beyondLoopback); len(warned) != 0 {
				t.Errorf("the daemon on the loopback address %s warned that it listens beyond loopback:\n%s", addr, d.stdoutText())
			}
			starting := d.logged("server starting")
			if len(starting) != 1 || !strings.Contains(fmt.Sprint(starting[0]), addr) {
				t.Errorf("the start line does not name the address %s:\n%s", addr, d.stdoutText())
			}
		})
	}
}
