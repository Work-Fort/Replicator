package admin_test

import (
	"encoding/json"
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
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
	"github.com/Work-Fort/Replicator/internal/service"
)

// maintenanceDaemon serves the real REST routes over the real lifetime
// counter and maintenance reminder (interval hours; 0: none set), as
// lifetimeDaemon does.
func maintenanceDaemon(t *testing.T, h *stubHistory, interval int) (string, *service.LifetimeService) {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, storetest.PrinterID)
	lt := service.NewLifetimeService(service.LifetimeConfig{Store: store, PrinterID: storetest.PrinterID, History: h})
	m := service.NewMaintenanceService(service.MaintenanceConfig{Store: store, PrinterID: storetest.PrinterID, Lifetime: lt})
	lt.Follow(m.Check)
	if interval > 0 {
		if _, err := m.SetInterval(t.Context(), interval); err != nil {
			t.Fatal(err)
		}
	}
	feed := service.NewStatusFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"})
	feed.Observe(idle(25))
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-test", Feed: feed, Printers: testPrinters(t, feed), PrinterID: "prt_test", Status: noPrinter{}, Canvas: noPrinter{},
		Files: &stubFiles{}, Notifier: true,
		Spools: &stubSpools{}, JamFallback: &stubSpools{}, Lifetime: lt, Maintenance: m,
	})
	srv := httptest.NewServer(httpapi.WithAccess(noTokens(t), mux))
	t.Cleanup(srv.Close)
	return srv.URL, lt
}

// The values are made up.

func TestMaintenanceCommand(t *testing.T) {
	isolate(t)
	h := &stubHistory{}
	url, lt := maintenanceDaemon(t, h, 0)

	// Not set up.
	r := run(t, admin.NewMaintenanceCmd(), "--url", url)
	if r.code() != 0 || r.stdout != "last      no service recorded (replicator maintenance done)\nnext due  reminder off (replicator maintenance interval <hours>)\n" {
		t.Errorf("not set up: exit %d, stdout %q", r.code(), r.stdout)
	}
	r = run(t, admin.NewMaintenanceCmd(), "--json", "--url", url)
	var m httpapi.Maintenance
	if err := json.Unmarshal([]byte(r.stdout), &m); err != nil || m.Recorded || m.Last != nil || m.IntervalH != 0 || m.IntervalSetAt != "" || m.LifetimeSet || len(m.Services) != 0 {
		t.Errorf("not set up --json: %v, %s", err, r.stdout)
	}
	r = run(t, admin.NewMaintenanceCmd(), "done", "--url", url)
	if r.code() != exit.Failure || !strings.Contains(r.stderr, "replicator lifetime set") {
		t.Errorf("done before the lifetime is set: exit %d, stderr %q", r.code(), r.stderr)
	}

	// The interval.
	r = run(t, admin.NewMaintenanceCmd(), "interval", "100h", "--url", url)
	if r.code() != 0 || r.stdout != "last      no service recorded (replicator maintenance done)\nnext due  unknown: the lifetime print time is not set (replicator lifetime set)\n" {
		t.Errorf("interval: exit %d, stdout %q", r.code(), r.stdout)
	}
	for _, bad := range []string{"often", "5x", "1.5h"} {
		r = run(t, admin.NewMaintenanceCmd(), "interval", bad, "--url", url)
		if ue := (*exit.UsageError)(nil); !errors.As(r.err, &ue) {
			t.Errorf("interval %s: %v, want a usage error", bad, r.err)
		}
	}

	if _, err := lt.Set(t.Context(), 230*3600+10*60, lifetimeAt); err != nil {
		t.Fatal(err)
	}
	r = run(t, admin.NewMaintenanceCmd(), "--url", url)
	if r.code() != 0 || r.stdout != "last      no service recorded (replicator maintenance done)\nnext due  at 300 h, in 69 h 50 min (every 100 h)\n" {
		t.Errorf("no service: exit %d, stdout %q", r.code(), r.stdout)
	}
	r = run(t, admin.NewMaintenanceCmd(), "done", "--note", "rods greased", "--url", url)
	today := time.Now().Format("2006-01-02")
	if r.code() != 0 || !strings.HasPrefix(r.stdout, "recorded  "+today+" ") ||
		!strings.Contains(r.stdout, ", at 230 h 10 min: rods greased\nlast      "+today+" ") ||
		!strings.HasSuffix(r.stdout, "since     0 h 00 min of printing\nnext due  at 300 h, in 69 h 50 min (every 100 h)\n") {
		t.Errorf("done: exit %d, stdout\n%s", r.code(), r.stdout)
	}

	// 38 h printed since.
	h.mu.Lock()
	h.tasks = []domain.HistoryTask{{TaskID: "a", BeginTime: time.Now().Unix() - 38*3600 - 60, EndTime: time.Now().Unix() - 60, TaskStatus: 1}}
	h.mu.Unlock()
	if err := lt.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	r = run(t, admin.NewMaintenanceCmd(), "--url", url)
	if r.code() != 0 || !strings.HasSuffix(r.stdout, "since     38 h 00 min of printing\nnext due  at 300 h, in 31 h 50 min (every 100 h)\n") {
		t.Errorf("maintenance: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	r = run(t, admin.NewMaintenanceCmd(), "--json", "--url", url)
	m = httpapi.Maintenance{}
	if err := json.Unmarshal([]byte(r.stdout), &m); err != nil || !m.Recorded || m.Last == nil || m.Last.Note != "rods greased" || m.Last.Basis != "live" ||
		m.Last.LifetimeS != 230*3600+10*60 || m.SinceS != 38*3600 || m.DueAtH != 300 || m.LeftS != 31*3600+50*60 || m.Due ||
		m.Since != "38 h 00 min" || m.IntervalH != 100 || m.IntervalSetAt == "" || len(m.Services) != 1 {
		t.Errorf("--json: %v, %s", err, r.stdout)
	}

	// A correction, back-dated with its figure: the one in use.
	r = run(t, admin.NewMaintenanceCmd(), "done", "--at", "2025-02-20 09:30", "--hours", "212:40", "--url", url)
	if r.code() != 0 || r.stdout != "recorded  2025-02-20 09:30, at 212 h 40 min (given)\n"+
		"last      2025-02-20 09:30, at 212 h 40 min (given)\n"+
		"since     55 h 30 min of printing\n"+
		"next due  at 300 h, in 31 h 50 min (every 100 h)\n" {
		t.Errorf("done --hours: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	// Done earlier, the figure from the baseline and the prints.
	r = run(t, admin.NewMaintenanceCmd(), "done", "--at", lifetimeAt.Add(time.Hour).Format("2006-01-02 15:04"), "--json", "--url", url)
	var res httpapi.MaintenanceDoneResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil || res.Service.Basis != "prints" || res.Service.LifetimeS != 230*3600+10*60 ||
		len(res.Services) != 3 || res.Last.Basis != "prints" {
		t.Errorf("done --at --json: %v, %s", err, r.stdout)
	}

	// Refused: a time in the future, one that is not a time, a figure that
	// is not one.
	r = run(t, admin.NewMaintenanceCmd(), "done", "--at", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04"), "--url", url)
	if r.code() != exit.Failure || !strings.Contains(r.stderr, "in the future") {
		t.Errorf("done in the future: exit %d, stderr %q", r.code(), r.stderr)
	}
	for _, args := range [][]string{{"--at", "yesterday"}, {"--hours", "lots"}} {
		r = run(t, admin.NewMaintenanceCmd(), append(append([]string{"done"}, args...), "--url", url)...)
		if ue := (*exit.UsageError)(nil); !errors.As(r.err, &ue) {
			t.Errorf("done %v: %v, want a usage error", args, r.err)
		}
	}
	// A daemon without the reminder.
	r = run(t, admin.NewMaintenanceCmd(), "--url", newFakeDaemon(t).URL)
	if r.code() != exit.Usage || !strings.Contains(r.stderr, "has no maintenance reminder") {
		t.Errorf("an older daemon: exit %d, stderr %q", r.code(), r.stderr)
	}
}

func TestStatusMaintenance(t *testing.T) {
	isolate(t)
	h := &stubHistory{}
	url, lt := maintenanceDaemon(t, h, 100)
	if _, err := lt.Set(t.Context(), 230*3600+10*60, lifetimeAt); err != nil {
		t.Fatal(err)
	}
	lifetime := "lifetime      230 h 10 min live, 230 h 10 min on screen (verified 2025-03-04 20:15, +0 prints)\n"

	r := run(t, admin.NewStatusCmd(), "--url", url)
	if !strings.Contains(r.stdout, lifetime+"maintenance   due at 300 h, in 70 h (no service recorded: replicator maintenance done)\nstate         idle\n") {
		t.Errorf("no service:\n%s", r.stdout)
	}
	if r = run(t, admin.NewMaintenanceCmd(), "done", "--url", url); r.code() != 0 {
		t.Fatalf("done: %d %s", r.code(), r.stderr)
	}
	today := time.Now().Format("2006-01-02")
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if !strings.Contains(r.stdout, "\nmaintenance   due at 300 h, in 70 h (last 230 h on "+today+")\nstate         idle\n") {
		t.Errorf("just serviced:\n%s", r.stdout)
	}
	// 72 h 20 min printed since: due.
	h.mu.Lock()
	h.tasks = []domain.HistoryTask{{TaskID: "a", BeginTime: time.Now().Unix() - 72*3600 - 20*60 - 60, EndTime: time.Now().Unix() - 60, TaskStatus: 1}}
	h.mu.Unlock()
	if err := lt.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if !strings.Contains(r.stdout, "\nmaintenance   DUE at 300 h, now 302 h (last 230 h on "+today+")\nstate         idle\n") {
		t.Errorf("due:\n%s", r.stdout)
	}
	// A shorter interval: the next multiple of it above the service.
	r = run(t, admin.NewMaintenanceCmd(), "interval", "40", "--url", url)
	if r.code() != 0 || !strings.HasSuffix(r.stdout, "next due  DUE at 240 h, 62 h 30 min over (every 40 h)\n") {
		t.Errorf("interval 40: exit %d\n%s", r.code(), r.stdout)
	}

	// Off: no line.
	r = run(t, admin.NewMaintenanceCmd(), "interval", "off", "--url", url)
	if r.code() != 0 || !strings.HasSuffix(r.stdout, "next due  reminder off (replicator maintenance interval <hours>)\n") {
		t.Errorf("interval off: exit %d\n%s", r.code(), r.stdout)
	}
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if strings.Contains(r.stdout, "maintenance") {
		t.Errorf("off:\n%s", r.stdout)
	}
}

func TestMaintenanceLogCommand(t *testing.T) {
	isolate(t)
	h := &stubHistory{}
	url, lt := maintenanceDaemon(t, h, 100)
	if _, err := lt.Set(t.Context(), 230*3600+10*60, lifetimeAt); err != nil {
		t.Fatal(err)
	}
	logCmd := func(args ...string) result {
		return run(t, admin.NewMaintenanceCmd(), append(append([]string{"log"}, args...), "--url", url)...)
	}

	if r := logCmd(); r.code() != 0 || r.stdout != "no routine maintenance logged (replicator maintenance log add <task>)\n" {
		t.Errorf("empty: exit %d, stdout %q", r.code(), r.stdout)
	}
	r := logCmd("add", "grease", "rods", "--note", "lithium")
	today := time.Now().Format("2006-01-02")
	if r.code() != 0 || !strings.HasPrefix(r.stdout, "recorded  #1  "+today+" ") || !strings.HasSuffix(r.stdout, ", at 230 h 10 min  grease rods: lithium\n") {
		t.Errorf("add: exit %d, stdout %q", r.code(), r.stdout)
	}
	r = logCmd("add", "tension belts", "--at", "2025-06-01 18:30", "--hours", "212:40")
	if r.code() != 0 || r.stdout != "recorded  #2  2025-06-01 18:30, at 212 h 40 min (given)  tension belts\n" {
		t.Errorf("add --at --hours: exit %d, stdout %q", r.code(), r.stdout)
	}
	r = logCmd()
	if r.code() != 0 || !strings.HasPrefix(r.stdout, "#1  "+today+" ") || !strings.HasSuffix(r.stdout, "\n#2  2025-06-01 18:30, at 212 h 40 min (given)  tension belts\n") {
		t.Errorf("list: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	if r = logCmd("--task", "GREASE RODS"); r.code() != 0 || strings.Count(r.stdout, "\n") != 1 || !strings.Contains(r.stdout, "grease rods") {
		t.Errorf("list --task: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	if r = logCmd("--limit", "1"); r.code() != 0 || strings.Count(r.stdout, "\n") != 1 {
		t.Errorf("list --limit: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	r = logCmd("--json")
	var l httpapi.MaintenanceLogList
	if err := json.Unmarshal([]byte(r.stdout), &l); err != nil || len(l.Entries) != 2 || l.Entries[0].Task != "grease rods" {
		t.Errorf("list --json: %v, %s", err, r.stdout)
	}

	// The service reminder is unaffected; both tasks show, one line each.
	r = run(t, admin.NewMaintenanceCmd(), "--url", url)
	if r.code() != 0 || !strings.HasPrefix(r.stdout, "last      no service recorded (replicator maintenance done)\nnext due  at 300 h, in 69 h 50 min (every 100 h)\nroutine   grease rods: 0 h 00 min since, last "+today+" at 230 h 10 min\n") ||
		!strings.HasSuffix(r.stdout, "routine   tension belts: 17 h 30 min since, last 2025-06-01 at 212 h 40 min\n") {
		t.Errorf("maintenance: exit %d, stdout\n%s", r.code(), r.stdout)
	}
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if !strings.Contains(r.stdout, "\nroutine       grease rods: 0 h 00 min since, last "+today+" at 230 h 10 min\nroutine       tension belts: 17 h 30 min since, last 2025-06-01 at 212 h 40 min\n") {
		t.Errorf("status: exit %d, stdout\n%s", r.code(), r.stdout)
	}

	// Delete, by id with or without #.
	if r = logCmd("delete", "#1"); r.code() != 0 || !strings.HasPrefix(r.stdout, "deleted   #1  ") {
		t.Errorf("delete: exit %d, stdout %q", r.code(), r.stdout)
	}
	if r = logCmd("delete", "1"); r.code() != exit.Failure || !strings.Contains(r.stderr, "no routine maintenance entry 1") {
		t.Errorf("delete again: exit %d, stderr %q", r.code(), r.stderr)
	}
	for _, args := range [][]string{{"delete", "x"}, {"delete"}, {"add"}, {"add", "x", "--at", "yesterday"}, {"add", "x", "--hours", "lots"}, {"--limit", "-1"}} {
		r = logCmd(args...)
		if ue := (*exit.UsageError)(nil); !errors.As(r.err, &ue) {
			t.Errorf("log %v: %v, want a usage error", args, r.err)
		}
	}
	if r = logCmd("add", "x", "--at", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04")); r.code() != exit.Failure || !strings.Contains(r.stderr, "in the future") {
		t.Errorf("add in the future: exit %d, stderr %q", r.code(), r.stderr)
	}
	// Routine entries alone show in replicator status though the reminder is off.
	run(t, admin.NewMaintenanceCmd(), "interval", "off", "--url", url)
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if strings.Contains(r.stdout, "maintenance ") || !strings.Contains(r.stdout, "routine       tension belts") {
		t.Errorf("status, reminder off:\n%s", r.stdout)
	}
	r = run(t, admin.NewMaintenanceCmd(), "log", "--url", newFakeDaemon(t).URL)
	if r.code() != exit.Usage || !strings.Contains(r.stderr, "has no maintenance reminder") {
		t.Errorf("old daemon: exit %d, stderr %q", r.code(), r.stderr)
	}
}
