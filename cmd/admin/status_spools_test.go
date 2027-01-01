package admin_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// fourSpools is a Canvas with Spool 2 active and near its end, and Spool 3
// the same filament.
func fourSpools() []service.SpoolTally {
	return []service.SpoolTally{
		{Spool: 1, TrayID: 0, State: "ready", Material: "PLA", Color: "#FF0000", CapacityG: 1000, RemainingG: 1000},
		{Spool: 2, TrayID: 1, State: "loaded", Active: true, Material: "PETG", Color: "#000000", CapacityG: 1000, UsedG: 950.4, RemainingG: 49.6, EstimatedG: 310},
		{Spool: 3, TrayID: 2, State: "ready", Material: "PETG", Color: "#000000", CapacityG: 1000, UsedG: 120, RemainingG: 880},
		{Spool: 4, TrayID: 3, State: "empty", CapacityG: 750, UsedG: 745, RemainingG: 5, EstimatedG: 745, Finished: true},
	}
}

// statusHead is what `replicator status` prints before the material lines for
// printing(4, 8).
const statusHead = "daemon        v-test at {url}\n" +
	"notifier      yes\n" +
	"printer       prt_test (Workshop)\n" +
	"link          up since {time}\n" +
	"status        fresh, observed {time}\n" +
	"state         printing\n" +
	"file          bracket.gcode, layer 4, 8 %\n" +
	"nozzle        210 / 215 °C\n" +
	"bed           60 / 60 °C\n"

func TestStatusMaterial(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     *domain.Status
		report     service.SpoolReport
		outlook    service.FallbackOutlook
		wantStdout string // {url} is the daemon's URL
	}{
		{
			name:   "printing, armed",
			status: printing(4, 8),
			report: service.SpoolReport{ActiveSpool: 2, Spools: fourSpools(),
				Print: &service.PrintUsage{File: "bracket.gcode", TotalG: 200, Tracked: true, Progress: 40, RemainingG: 120}},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, Armed: true, FromSpool: 2, ToSpool: 3, Backups: []int{3}},
			wantStdout: statusHead +
				"spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active\n" +
				"print         bracket.gcode, 40 % accounted, about 120 of 200 g still needed\n" +
				"jam fallback  armed: spool 2 → spool 3 (within 10 % of the capacity, on exception 1263)\n" +
				"next          spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready\n" +
				"backup        spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready\n",
		},
		{
			name:   "printing, not armed with the reason and the last change",
			status: printing(4, 8),
			report: service.SpoolReport{ActiveSpool: 2, Spools: fourSpools(),
				Print: &service.PrintUsage{File: "bracket.gcode"}},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 2, ToSpool: 3, Backups: []int{3},
				Reason: "Spool 2 is not near its end",
				Last: &domain.JamFallback{State: domain.FallbackDone, FromTray: 0, ToTray: 1,
					UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}},
			wantStdout: statusHead +
				"spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active\n" +
				"print         bracket.gcode, not accounted (the file's filament weight is unknown)\n" +
				"jam fallback  not armed: Spool 2 is not near its end\n" +
				"next          spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready\n" +
				"backup        spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready\n" +
				"last          2026-01-02T03:04:05Z, done, spool 1 → spool 2\n",
		},
		{
			name:    "printing, not armed and nothing to change to",
			status:  printing(4, 8),
			report:  service.SpoolReport{ActiveSpool: 1, Spools: fourSpools()},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 1, Reason: "no other spool holds PLA #FF0000"},
			wantStdout: statusHead +
				"spool 1       0 of 1000 g used, 1000 g left (none), PLA #FF0000, ready\n" +
				"jam fallback  not armed: no other spool holds PLA #FF0000\n" +
				"backup        none\n",
		},
		{
			name:    "no active spool",
			status:  printing(4, 8),
			report:  service.SpoolReport{Spools: fourSpools()},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, Reason: "no spool is active"},
			wantStdout: statusHead +
				"spool         none active\n" +
				"jam fallback  not armed: no spool is active\n",
		},
		{
			name:    "an active spool without a tally",
			status:  printing(4, 8),
			report:  service.SpoolReport{ActiveSpool: 4},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 4, Reason: "Spool 4 is not near its end"},
			wantStdout: statusHead +
				"spool 4       active, no tally yet\n" +
				"jam fallback  not armed: Spool 4 is not near its end\n" +
				"backup        none\n",
		},
		{
			name:    "not printing: no print line, the change still shown",
			status:  idle(25),
			report:  service.SpoolReport{ActiveSpool: 3, Spools: fourSpools()},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 3, ToSpool: 2, Reason: "Spool 3 is not near its end"},
			wantStdout: "daemon        v-test at {url}\n" +
				"notifier      yes\n" +
				"printer       prt_test (Workshop)\n" +
				"link          up since {time}\n" +
				"status        fresh, observed {time}\n" +
				"state         idle\n" +
				"nozzle        25 / 0 °C\n" +
				"bed           25 / 0 °C\n" +
				"spool 3       120 of 1000 g used, 880 g left (set), PETG #000000, ready\n" +
				"jam fallback  not armed: Spool 3 is not near its end\n" +
				"next          spool 2: 950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active\n" +
				"backup        none\n",
		},
		{
			name:    "a change in progress: no next line",
			status:  printing(4, 8),
			report:  service.SpoolReport{ActiveSpool: 2, Spools: fourSpools()},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 2, ToSpool: 3, InProgress: "loading", Backups: []int{3}},
			wantStdout: statusHead +
				"spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active\n" +
				"jam fallback  in progress (loading)\n" +
				"backup        spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			d.Spools.report, d.Spools.outlook = tc.report, tc.outlook
			d.up()
			d.Feed.Observe(tc.status)
			r := run(t, admin.NewStatusCmd(), "--url", d.URL)
			r.check(t, exit.OK, strings.ReplaceAll(tc.wantStdout, "{url}", d.URL), "")
		})
	}
}

// backupSpools is a Canvas with Spool 2 active and far from its end, and
// Spools 3 and 4 fresh spools of the same filament.
func backupSpools() []service.SpoolTally {
	return []service.SpoolTally{
		{Spool: 1, TrayID: 0, State: "ready", Material: "PLA", Color: "#FF0000", CapacityG: 1000, RemainingG: 1000},
		{Spool: 2, TrayID: 1, State: "loaded", Active: true, Material: "PETG", Color: "#898989", CapacityG: 1000, UsedG: 268, RemainingG: 732, EstimatedG: 268},
		{Spool: 3, TrayID: 2, State: "ready", Material: "PETG", Color: "#898989", CapacityG: 1000, RemainingG: 1000},
		{Spool: 4, TrayID: 3, State: "ready", Material: "PETG", Color: "#898989", CapacityG: 750, UsedG: 100, RemainingG: 650},
	}
}

// The backup lines: every spool the daemon says the change could load for
// the active spool, armed or not. Which spools qualify is the daemon's rule
// (domain.JamFallbackBackups, tested there); status prints what it reports.
func TestStatusBackups(t *testing.T) {
	notNear := "Spool 2 is not near its end by its tally: 268 g of 1000 g used, and the fallback needs 900 g (within 10 % of the capacity)"
	head := statusHead +
		"spool 2       268 of 1000 g used, 732 g left (estimated), PETG #898989, loaded, active\n" +
		"jam fallback  not armed: " + notNear + "\n"
	outlook := func(backups []int) service.FallbackOutlook {
		return service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, FromSpool: 2, Reason: notNear, Backups: backups}
	}
	for _, tc := range []struct {
		name       string
		report     service.SpoolReport
		outlook    service.FallbackOutlook
		wantStdout string
	}{
		{
			name:    "one backup, not armed",
			report:  service.SpoolReport{ActiveSpool: 2, Spools: backupSpools()},
			outlook: outlook([]int{3}),
			wantStdout: head +
				"backup        spool 3: 0 of 1000 g used, 1000 g left (none), PETG #898989, ready\n",
		},
		{
			name:    "several backups, lowest first",
			report:  service.SpoolReport{ActiveSpool: 2, Spools: backupSpools()},
			outlook: outlook([]int{3, 4}),
			wantStdout: head +
				"backup        spool 3: 0 of 1000 g used, 1000 g left (none), PETG #898989, ready\n" +
				"backup        spool 4: 100 of 750 g used, 650 g left (set), PETG #898989, ready\n",
		},
		{
			name:       "none qualifies",
			report:     service.SpoolReport{ActiveSpool: 2, Spools: backupSpools()},
			outlook:    outlook(nil),
			wantStdout: head + "backup        none\n",
		},
		{
			name:    "a backup without a tally",
			report:  service.SpoolReport{ActiveSpool: 2, Spools: backupSpools()[:3]},
			outlook: outlook([]int{3, 4}),
			wantStdout: head +
				"backup        spool 3: 0 of 1000 g used, 1000 g left (none), PETG #898989, ready\n" +
				"backup        spool 4: no tally yet\n",
		},
		{
			name:    "no active spool: no backup line",
			report:  service.SpoolReport{Spools: backupSpools()},
			outlook: service.FallbackOutlook{Enabled: true, MarginPct: 10, Exceptions: []int{1263}, Reason: "the Canvas reports no active spool"},
			wantStdout: statusHead +
				"spool         none active\n" +
				"jam fallback  not armed: the Canvas reports no active spool\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			d := newFakeDaemon(t)
			d.Spools.report, d.Spools.outlook = tc.report, tc.outlook
			d.up()
			d.Feed.Observe(printing(4, 8))
			r := run(t, admin.NewStatusCmd(), "--url", d.URL)
			r.check(t, exit.OK, strings.ReplaceAll(tc.wantStdout, "{url}", d.URL), "")
		})
	}
}

// The spool report failing does not fail the status: the rest is printed,
// with a line that says why the spools are missing.
func TestStatusMaterialUnreadable(t *testing.T) {
	t.Run("the daemon fails the report", func(t *testing.T) {
		isolate(t)
		d := newFakeDaemon(t)
		d.Spools.reportErr = errors.New("the store broke")
		d.up()
		d.Feed.Observe(printing(4, 8))
		r := run(t, admin.NewStatusCmd(), "--url", d.URL)
		r.check(t, exit.OK, strings.ReplaceAll(statusHead, "{url}", d.URL)+
			"spools        could not be read: the daemon answered HTTP 500: "+domain.InternalMessage+"\n", "")
	})

	t.Run("a daemon without spool tracking", func(t *testing.T) {
		isolate(t)
		feed := service.NewStatusFeed()
		t.Cleanup(feed.Close)
		mux := http.NewServeMux()
		httpapi.Register(mux, httpapi.Config{
			Version: "v-test", Feed: feed, Printers: testPrinters(t, feed), PrinterID: "prt_test", Status: noPrinter{}, Canvas: noPrinter{},
			Files: &stubFiles{}, Notifier: true,
		})
		srv := httptest.NewServer(httpapi.WithAccess(noTokens(t), mux))
		t.Cleanup(srv.Close)
		feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"})
		feed.Observe(printing(4, 8))
		r := run(t, admin.NewStatusCmd(), "--url", srv.URL)
		r.check(t, exit.OK, strings.ReplaceAll(statusHead, "{url}", srv.URL)+
			"spools        could not be read: the daemon has no spool tracking (an older build?)\n", "")
	})
}
