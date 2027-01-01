//go:build linux

package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestHealthEndpoint: GET /v1/health answers 200 {"status":"healthy"} while
// the daemon is connected to the printer and 503 {"status":"unhealthy"}
// while it is not, as JSON either way.
func TestHealthEndpoint(t *testing.T) {
	t.Parallel()

	check := func(t *testing.T, d *daemon, code int, status string) {
		t.Helper()
		r := d.get("/v1/health")
		if r.status != code {
			t.Errorf("HTTP %d, want %d", r.status, code)
		}
		if ct := r.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type %q, want application/json", ct)
		}
		var body map[string]string
		if err := json.Unmarshal([]byte(r.body), &body); err != nil {
			t.Fatalf("decoding %q: %v", r.body, err)
		}
		if len(body) != 1 || body["status"] != status {
			t.Errorf("body %v, want only status %q", body, status)
		}
	}

	t.Run("connected", func(t *testing.T) {
		t.Parallel()
		fp := newPrinter(t, statusIdle)
		d := startDaemon(t, newSandbox(t).usePrinter(fp))
		d.awaitConnected()
		check(t, d, http.StatusOK, "healthy")

		// The connection is lost: unhealthy until the daemon is back.
		fp.Kick(fp.clientIDs()[0])
		d.awaitLog("printer connection lost")
		check(t, d, http.StatusServiceUnavailable, "unhealthy")
		fp.awaitConnects(2)
		d.awaitConnected()
		check(t, d, http.StatusOK, "healthy")
		// It takes the same registration at the printer again.
		if ids := fp.clientIDs(); ids[0] != ids[1] {
			t.Errorf("client ID changed over the reconnect: %q", ids)
		}
	})

	t.Run("no printer", func(t *testing.T) {
		t.Parallel()
		d := startDaemon(t, newSandbox(t))
		d.awaitDown("no_printer")
		check(t, d, http.StatusServiceUnavailable, "unhealthy")
	})

	t.Run("printer unreachable", func(t *testing.T) {
		t.Parallel()
		fp := newPrinter(t, statusIdle)
		d := startDaemon(t, newSandbox(t).usePrinter(fp).set("REPLICATOR_ACCESS_CODE", "Wr0ngC"))
		d.awaitDown("unauthorized")
		check(t, d, http.StatusServiceUnavailable, "unhealthy")
	})
}
