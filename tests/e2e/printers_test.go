//go:build linux

package e2e_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// The tokens of TestPrinterAccess.
const (
	operatorToken = "e2e-operator-0123456789-0123456789"
	readerToken   = "e2e-reader-0123456789-0123456789-01"
)

// readPrinter asks for one printer's status, which must be answered.
func (d *daemon) readPrinter(id string) *replicatorv1.PrinterStatus {
	d.t.Helper()
	r := d.get("/v1/printers/" + id + "/status")
	if r.status != http.StatusOK {
		d.t.Fatalf("status of %s: HTTP %d %s", id, r.status, r.body)
	}
	return decodeStatus(d.t, r.body)
}

// TestPrinterReconnect: the status contract over a lost connection. What was
// observed stays, offline and stale; after the reconnect a new observation is
// fresh. The printer keeps its ID when the daemon restarts.
func TestPrinterReconnect(t *testing.T) {
	t.Parallel()
	const (
		fresh = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
		stale = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_STALE
	)
	fp := newPrinter(t, statusPrinting)
	sb := newSandbox(t).usePrinter(fp)
	d := startDaemon(t, sb)
	d.awaitConnected()
	var list replicatorv1.ListPrintersResponse
	if err := protojson.Unmarshal([]byte(d.get("/v1/printers").body), &list); err != nil || len(list.GetPrinters()) != 1 {
		t.Fatalf("printers %v, %v", &list, err)
	}
	id := list.GetPrinters()[0].GetPrinterId()
	before := d.readPrinter(id)
	if before.GetFreshness() != fresh || before.GetState() != replicatorv1.PrinterState_PRINTER_STATE_PRINTING {
		t.Errorf("connected: %v", before)
	}

	fp.setStatus(statusIdle)
	fp.Kick(fp.clientIDs()[0])
	d.awaitLog("printer connection lost")
	down := d.readPrinter(id)
	if down.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_DOWN || down.GetLink().GetReason() != "disconnected" ||
		down.GetFreshness() != stale || down.GetState() != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE ||
		down.GetProgress().GetPercent() != 37 || down.GetObservedAt().AsTime().After(down.GetLink().GetSince().AsTime()) {
		t.Errorf("lost: %v", down)
	}
	fp.awaitConnects(2)
	eventually(t, "a fresh status", func() bool { return d.readPrinter(id).GetFreshness() == fresh })
	after := d.readPrinter(id)
	if after.GetState() != replicatorv1.PrinterState_PRINTER_STATE_IDLE || after.GetObservedAt().AsTime().Before(after.GetLink().GetSince().AsTime()) {
		t.Errorf("reconnected: %v", after)
	}
	d.stopClean()

	d = startDaemon(t, sb)
	if got := d.readPrinter(id); got.GetPrinterId() != id {
		t.Errorf("after a restart: %v", got)
	}
	d.stopClean()
	fp.wantOnlyReads()
}

// TestPrinterIdentity: the ID an earlier version kept in a file goes into the
// database once. From then on the database has it, and the daemon refuses to
// start with another one.
func TestPrinterIdentity(t *testing.T) {
	t.Parallel()
	sb := newSandbox(t).usePrinter(newPrinter(t, statusIdle))
	file := filepath.Join(sb.env["XDG_STATE_HOME"], "replicator", "printer-id")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("prt_kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		d := startDaemon(t, sb)
		if got := d.readPrinter("prt_kept"); got.GetPrinterId() != "prt_kept" {
			t.Errorf("the printer: %v", got)
		}
		sb.run("lifetime", "set", "120h", "--url", d.url, "--printer", "prt_kept").wantExit(t, 0)
		sb.run("lifetime", "--url", d.url, "--printer", "prt_other").wantExit(t, 2)
		d.stopClean()
		if err := os.WriteFile(file, []byte("prt_changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := sb.fork().set("REPLICATOR_PRINTER_ID", "prt_other").run("daemon", "--port", "0")
	if r.code == 0 || !strings.Contains(r.stdout+r.stderr, "printer identity conflict") {
		t.Errorf("another printer.id: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}
}

// TestPrinterAccess: with tokens configured, a status reader sees the one
// printer it was given and nothing else, over the API and with `replicator
// status`, and no token shows in the log.
func TestPrinterAccess(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, statusIdle)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_PRINTER_ID", "prt_real", "REPLICATOR_FAKE_PRINTERS", "prt_a,prt_b", "REPLICATOR_LOG_LEVEL", "debug")
	sb.writeSecrets(fmt.Sprintf("operator:\n  token: %s\nstatus:\n  readers:\n    dashboard:\n      token: %s\n      printers: [prt_a]\n", operatorToken, readerToken))
	d := startDaemon(t, sb)
	as := func(token, path string) response { return d.get(path, "Authorization", "Bearer "+token) }

	if r := d.get("/v1/printers"); r.status != http.StatusUnauthorized {
		t.Errorf("no token: HTTP %d %s", r.status, r.body)
	}
	var list replicatorv1.ListPrintersResponse
	if err := protojson.Unmarshal([]byte(as(readerToken, "/v1/printers?page_size=1").body), &list); err != nil ||
		len(list.GetPrinters()) != 1 || list.GetPrinters()[0].GetPrinterId() != "prt_a" || list.GetNextPageToken() != "" {
		t.Errorf("the reader's list: %v, %v", &list, err)
	}
	other, unknown := as(readerToken, "/v1/printers/prt_b/status"), as(readerToken, "/v1/printers/prt_nonexistent/status")
	if other.status != http.StatusNotFound || unknown.status != http.StatusNotFound || other.body != unknown.body {
		t.Errorf("not granted: HTTP %d %s; unknown: HTTP %d %s", other.status, other.body, unknown.status, unknown.body)
	}
	if r := as(readerToken, "/v1/files"); r.status != http.StatusForbidden {
		t.Errorf("the reader read the files: HTTP %d %s", r.status, r.body)
	}
	if r := as(operatorToken, "/v1/printers/prt_b/status"); r.status != http.StatusOK {
		t.Errorf("the operator: HTTP %d %s", r.status, r.body)
	}

	client := newSandbox(t).set("REPLICATOR_URL", d.url, "REPLICATOR_TOKEN", readerToken)
	r := client.run("status", "--json")
	r.wantExit(t, 0)
	if st := decodeStatus(t, r.stdout); st.GetPrinterId() != "prt_a" || st.GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE {
		t.Errorf("replicator status: %s", r.stdout)
	}
	client.run("status", "--printer", "prt_b").wantExit(t, 2)
	d.stopClean()
	if out := d.stdoutText() + d.stderrText(); strings.Contains(out, operatorToken) || strings.Contains(out, readerToken) {
		t.Errorf("a token is in the log:\n%s", out)
	}
	fp.wantOnlyReads()
}
