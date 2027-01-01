package admin_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// `replicator status --json` prints the PrinterStatusResponse, in snake_case
// ProtoJSON.
func TestStatusJSON(t *testing.T) {
	read := func(t *testing.T, r result) *replicatorv1.PrinterStatus {
		t.Helper()
		var got replicatorv1.PrinterStatusResponse
		// Strict: a field that is not of the contract fails.
		if err := protojson.Unmarshal([]byte(r.stdout), &got); err != nil {
			t.Fatalf("stdout is not a PrinterStatusResponse: %v\n%s", err, r.stdout)
		}
		return got.GetStatus()
	}
	t.Run("up", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.up()
		d.Feed.Observe(printing(4, 8))
		r := run(t, admin.NewStatusCmd(), "--json", "--url", d.URL)
		if r.code() != exit.OK || r.stderr != "" {
			t.Fatalf("exit %d, stderr %q", r.code(), r.stderr)
		}
		st := read(t, r)
		if st.GetPrinterId() != "prt_test" || st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_UP ||
			st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH || st.GetObservedAt() == nil ||
			st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_PRINTING || st.GetProgress().GetPercent() != 8 || st.GetBedTemp().GetTargetC() != 60 {
			t.Errorf("status %v", st)
		}
		if !strings.Contains(r.stdout, `"printer_id"`) || strings.Contains(r.stdout, "printer.example") {
			t.Errorf("want snake_case and no host:\n%s", r.stdout)
		}
	})
	t.Run("down", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.down(errors.Join(errors.New("register at 192.0.2.10"), domain.ErrTooManyClients))
		r := run(t, admin.NewStatusCmd(), "--json", "--printer", "prt_test", "--url", d.URL)
		if r.code() != exit.Failure || r.stderr != "" {
			t.Fatalf("exit %d, stderr %q", r.code(), r.stderr)
		}
		st := read(t, r)
		if st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_DOWN || st.GetLink().GetReason() != "too_many_clients" ||
			st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE || st.GetObservedAt() != nil || strings.Contains(r.stdout, "192.0.2.10") {
			t.Errorf("status %s", r.stdout)
		}
	})
}

// Which printer `replicator status` shows, and what a status reader sees.
func TestStatusPrinters(t *testing.T) {
	isolate(t)
	const operatorToken, readerToken = "operator-token-0123456789-0123456789", "reader-token-0123456789-0123456789"
	access, err := service.NewAccessControl(operatorToken, []service.StatusReader{{Name: "one", Token: readerToken, Printers: []string{"prt_b"}}})
	if err != nil {
		t.Fatal(err)
	}
	printers, feed := service.NewPrinterRegistry(access, time.Hour), service.NewStatusFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp})
	feed.Observe(idle(25))
	for _, id := range []string{"prt_a", "prt_b"} {
		if err := printers.Add(domain.PrinterInfo{ID: id, Driver: domain.DriverElegooCC2}, feed); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{Version: "v-test", Feed: feed, Printers: printers, PrinterID: "prt_test", Status: noPrinter{}, Canvas: noPrinter{}, Files: &stubFiles{}})
	srv := httptest.NewServer(httpapi.WithAccess(access, mux))
	t.Cleanup(srv.Close)

	answered := "replicator status: the replicator daemon at " + srv.URL + " answered HTTP "
	run(t, admin.NewStatusCmd(), "--url", srv.URL).check(t, exit.Usage, "", answered+"401: a valid token is required\n")

	t.Setenv("REPLICATOR_TOKEN", operatorToken)
	loadConfig(t)
	run(t, admin.NewStatusCmd(), "--url", srv.URL).check(t, exit.Usage, "", "replicator status: there are several printers; choose one with --printer: prt_a, prt_b\n")
	if r := run(t, admin.NewStatusCmd(), "--printer", "prt_a", "--url", srv.URL); r.code() != exit.OK || !strings.Contains(r.stdout, "daemon        v-test") {
		t.Errorf("operator: exit %d\n%s%s", r.code(), r.stdout, r.stderr)
	}

	// The reader's one printer needs no choice, and shows the status alone.
	t.Setenv("REPLICATOR_TOKEN", readerToken)
	loadConfig(t)
	run(t, admin.NewStatusCmd(), "--url", srv.URL).check(t, exit.OK, "printer       prt_b\nlink          up since {time}\nstatus        fresh, observed {time}\n"+
		"state         idle\nnozzle        25 / 0 °C\nbed           25 / 0 °C\n", "")
	for _, id := range []string{"prt_a", "prt_none"} {
		run(t, admin.NewStatusCmd(), "--printer", id, "--url", srv.URL).check(t, exit.Usage, "", answered+"404: no such printer\n")
	}
}
