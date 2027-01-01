package admin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// stubSpools is the daemon's spool tracking: a fixed report and outlook,
// and a record of what was set.
type stubSpools struct {
	report  service.SpoolReport
	outlook service.FallbackOutlook
	setErr  error
	// reportErr fails the report.
	reportErr error

	mu   sync.Mutex
	sets []service.SpoolUpdate
}

func (s *stubSpools) Report(context.Context) (*service.SpoolReport, error) {
	if s.reportErr != nil {
		return nil, s.reportErr
	}
	return &s.report, nil
}
func (s *stubSpools) Outlook(context.Context) (*service.FallbackOutlook, error) {
	return &s.outlook, nil
}
func (s *stubSpools) Set(_ context.Context, spool int, upd service.SpoolUpdate) (*service.SpoolTally, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return nil, s.setErr
	}
	s.sets = append(s.sets, upd)
	t := service.SpoolTally{Spool: spool, TrayID: spool - 1, CapacityG: 1000, State: "loaded", Active: true, Material: "PETG", Color: "#000000"}
	if upd.UsedG != nil {
		t.UsedG = *upd.UsedG
	}
	if upd.CapacityG != nil && *upd.CapacityG > 0 {
		t.CapacityG = *upd.CapacityG
	}
	t.RemainingG = t.CapacityG - t.UsedG
	return &t, nil
}

// spoolDaemon serves the real REST routes over the stub.
func spoolDaemon(t *testing.T, s *stubSpools) string {
	t.Helper()
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-test", Feed: service.NewStatusFeed(), Status: noPrinter{}, Canvas: noPrinter{},
		Files: &stubFiles{}, Spools: s, JamFallback: s,
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestSpools(t *testing.T) {
	isolate(t)
	stub := &stubSpools{
		report: service.SpoolReport{
			ActiveSpool: 2,
			Spools: []service.SpoolTally{
				{Spool: 1, TrayID: 0, State: "ready", Material: "PLA", Color: "#FF0000", CapacityG: 1000, RemainingG: 1000},
				{Spool: 2, TrayID: 1, State: "loaded", Active: true, Material: "PETG", Color: "#000000", CapacityG: 1000, UsedG: 950.4, RemainingG: 49.6, EstimatedG: 310},
				{Spool: 3, TrayID: 2, State: "ready", Material: "PETG", Color: "#000000", CapacityG: 1000, UsedG: 120, RemainingG: 880},
				{Spool: 4, TrayID: 3, State: "empty", CapacityG: 750, UsedG: 745, RemainingG: 5, EstimatedG: 745, Finished: true},
			},
			Print: &service.PrintUsage{File: "bracket.gcode", TotalG: 200, Tracked: true, Progress: 40, RemainingG: 120},
		},
		outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, Armed: true, FromSpool: 2, ToSpool: 3},
	}
	url := spoolDaemon(t, stub)

	r := run(t, admin.NewSpoolsCmd(), "--url", url)
	r.check(t, exit.OK, strings.Join([]string{
		"spool 1       0 of 1000 g used, 1000 g left (none), PLA #FF0000, ready",
		"spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active",
		"spool 3       120 of 1000 g used, 880 g left (set), PETG #000000, ready",
		"spool 4       745 of 750 g used, 5 g left (estimated), empty, finished",
		"print         bracket.gcode, 40 % accounted, about 120 of 200 g still needed",
		"jam fallback  armed: spool 2 → spool 3 (within 10 % of the capacity, on exception 1263)",
		"",
	}, "\n"), "")

	// Not armed, with the reason and the last change.
	stub.outlook = service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 2, Reason: "Spool 2 is not near its end",
		Last: &domain.JamFallback{State: domain.FallbackFailed, FromTray: 1, ToTray: 2, Reason: "Loading Spool 3 failed.", UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}}
	stub.report.Print = &service.PrintUsage{File: "odd.gcode"}
	r = run(t, admin.NewSpoolsCmd(), "--url", url)
	if r.err != nil {
		t.Fatal(r.err)
	}
	for _, line := range []string{
		"print         odd.gcode, not accounted (the file's filament weight is unknown)\n",
		"jam fallback  not armed: Spool 2 is not near its end\n",
		"last          2026-01-02T03:04:05Z, failed, spool 2 → spool 3: Loading Spool 3 failed.\n",
	} {
		if !strings.Contains(r.stdout, line) {
			t.Errorf("stdout lacks %q:\n%s", line, r.stdout)
		}
	}

	// Off, with nothing tracked.
	stub.report, stub.outlook = service.SpoolReport{}, service.FallbackOutlook{}
	r = run(t, admin.NewSpoolsCmd(), "--url", url)
	r.check(t, exit.OK, "no spool has a tally yet\njam fallback  off\n", "")

	r = run(t, admin.NewSpoolsCmd(), "--json", "--url", url)
	if r.err != nil || !strings.Contains(r.stdout, `"spools": []`) || !strings.Contains(r.stdout, `"enabled": false`) {
		t.Errorf("--json: %v\n%s", r.err, r.stdout)
	}
}

func TestSpoolsSet(t *testing.T) {
	isolate(t)
	stub := &stubSpools{}
	url := spoolDaemon(t, stub)

	r := run(t, admin.NewSpoolsCmd(), "set", "2", "--used", "640", "--url", url)
	r.check(t, exit.OK, "spool 2       640 of 1000 g used, 360 g left (set), PETG #000000, loaded, active\n", "")
	r = run(t, admin.NewSpoolsCmd(), "set", "3", "--reset", "--capacity", "750", "--url", url)
	r.check(t, exit.OK, "spool 3       0 of 750 g used, 750 g left (none), PETG #000000, loaded, active\n", "")
	r = run(t, admin.NewSpoolsCmd(), "set", "1", "--capacity", "0", "--json", "--url", url)
	if r.err != nil || !strings.Contains(r.stdout, `"spool": 1`) {
		t.Errorf("--json: %v\n%s", r.err, r.stdout)
	}
	if len(stub.sets) != 3 {
		t.Fatalf("sets: %+v", stub.sets)
	}
	if s := stub.sets[0]; s.Reset || s.UsedG == nil || *s.UsedG != 640 || s.CapacityG != nil {
		t.Errorf("first set: %+v", s)
	}
	if s := stub.sets[1]; !s.Reset || s.UsedG != nil || s.CapacityG == nil || *s.CapacityG != 750 {
		t.Errorf("second set: %+v", s)
	}
	if s := stub.sets[2]; s.Reset || s.UsedG != nil || s.CapacityG == nil || *s.CapacityG != 0 {
		t.Errorf("third set: %+v", s)
	}

	// Mistakes on the command line never reach the daemon.
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"set"}, "want one argument: the spool, 1-4"},
		{[]string{"set", "2", "3"}, "want one argument: the spool, 1-4"},
		{[]string{"set", "5", "--reset"}, `spool "5": want 1-4`},
		{[]string{"set", "two", "--reset"}, `spool "two": want 1-4`},
		{[]string{"set", "2"}, "nothing to set: give --used, --capacity or --reset"},
		{[]string{"set", "2", "--used", "-1"}, "--used -1: want 0 or more grams"},
		{[]string{"set", "2", "--capacity", "-1"}, "--capacity -1: want a weight in grams, or 0 for the configured capacity"},
		{[]string{"extra"}, `unexpected argument "extra"`},
	} {
		r := run(t, admin.NewSpoolsCmd(), append(tc.args, "--url", url)...)
		var ue *exit.UsageError
		if !errors.As(r.err, &ue) || ue.Msg != tc.msg {
			t.Errorf("%v: err %v, want the usage error %q", tc.args, r.err, tc.msg)
		}
	}
	if len(stub.sets) != 3 {
		t.Errorf("a refused command reached the daemon: %+v", stub.sets)
	}

	// The daemon's refusal: its message, exit 1.
	stub.setErr = domain.Invalidf("spool 2 cannot be set just now")
	r = run(t, admin.NewSpoolsCmd(), "set", "2", "--reset", "--url", url)
	r.check(t, exit.Failure, "", "replicator spools set: spool 2 cannot be set just now\n")
}

func TestSpoolsDaemonTrouble(t *testing.T) {
	isolate(t)
	url := unusedURL(t)
	for _, args := range [][]string{nil, {"set", "2", "--reset"}} {
		r := run(t, admin.NewSpoolsCmd(), append(args, "--url", url)...)
		path := strings.TrimSpace("replicator spools " + strings.Join(args[:min(len(args), 1)], " "))
		r.check(t, exit.Usage, "", path+": the replicator daemon is not reachable at "+url+unreachableHint)
	}

	// A daemon of a build before the spool tracking.
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-old", Feed: service.NewStatusFeed(), Status: noPrinter{}, Canvas: noPrinter{},
		Files: &stubFiles{},
	})
	old := httptest.NewServer(mux)
	t.Cleanup(old.Close)
	r := run(t, admin.NewSpoolsCmd(), "--url", old.URL)
	r.check(t, exit.Usage, "", "replicator spools: the replicator daemon at "+old.URL+" has no spool tracking (an older build?)\n")
}
