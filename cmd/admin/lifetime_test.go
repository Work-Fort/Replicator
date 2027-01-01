package admin_test

import (
	"context"
	"encoding/json"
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
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
	"github.com/Work-Fort/Replicator/internal/service"
)

// stubHistory is the printer's history.
type stubHistory struct {
	mu    sync.Mutex
	tasks []domain.HistoryTask
}

func (h *stubHistory) History(context.Context) (*domain.History, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return &domain.History{Tasks: append([]domain.HistoryTask(nil), h.tasks...)}, nil
}

// lifetimeDaemon serves the real REST routes over the real lifetime
// counter, with a store in memory and the history given, and a printer
// connection that is up with the printer idle.
func lifetimeDaemon(t *testing.T, h *stubHistory) (string, *service.LifetimeService) {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, storetest.PrinterID)
	lt := service.NewLifetimeService(service.LifetimeConfig{Store: store, PrinterID: storetest.PrinterID, History: h, MilestoneStepH: 50})
	feed := service.NewStatusFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"})
	feed.Observe(idle(25))
	mux := http.NewServeMux()
	httpapi.Register(mux, httpapi.Config{
		Version: "v-test", Feed: feed, Printers: testPrinters(t, feed), PrinterID: "prt_test", Status: noPrinter{}, Canvas: noPrinter{},
		Files: &stubFiles{}, Notifier: true,
		Spools: &stubSpools{}, JamFallback: &stubSpools{}, Lifetime: lt,
	})
	srv := httptest.NewServer(httpapi.WithAccess(noTokens(t), mux))
	t.Cleanup(srv.Close)
	return srv.URL, lt
}

// The reading of these tests, in local time as --at takes it.
var lifetimeAt = time.Date(2025, 3, 4, 20, 15, 0, 0, time.Local)

// endedAfter is a history entry that ended after the reading.
func endedAfter(id string, after, dur time.Duration, status int) domain.HistoryTask {
	end := lifetimeAt.Add(after).Unix()
	return domain.HistoryTask{TaskID: id, TaskName: id + ".gcode", BeginTime: end - int64(dur/time.Second), EndTime: end, TaskStatus: status}
}

func TestLifetimeCommand(t *testing.T) {
	isolate(t)
	h := &stubHistory{tasks: []domain.HistoryTask{
		endedAfter("before", -time.Minute, 2*time.Hour, 1),
		endedAfter("after", time.Hour, 13*time.Hour+30*time.Minute, 1),
		endedAfter("cancelled", 20*time.Hour, 15*time.Minute, 3),
	}}
	url, _ := lifetimeDaemon(t, h)

	r := run(t, admin.NewLifetimeCmd(), "--url", url)
	if r.code() != 0 || r.stdout != "lifetime  not set: read the counter off the printer's screen and run `replicator lifetime set <duration> [--at <time>]`\n" {
		t.Fatalf("before a baseline: exit %d, stdout %q, stderr %q", r.code(), r.stdout, r.stderr)
	}

	r = run(t, admin.NewLifetimeCmd(), "set", "120h40m", "--at", "2025-03-04 20:15", "--url", url)
	want := "lifetime  134 h 25 min (screen)\n" +
		"live      134 h 25 min (incl. print in progress)\n" +
		"baseline  120 h 40 min, verified 2025-03-04 20:15\n" +
		"since     +2 prints, 13 h 45 min\n" +
		"milestone next at 150 h, last 100 h\n" +
		"history   read: 3 prints new to the daemon\n"
	if r.code() != 0 || r.stdout != want {
		t.Fatalf("set: exit %d, stderr %q, stdout\n%s\nwant\n%s", r.code(), r.stderr, r.stdout, want)
	}

	r = run(t, admin.NewLifetimeCmd(), "--url", url)
	if r.code() != 0 || r.stdout != strings.TrimSuffix(want, "history   read: 3 prints new to the daemon\n") {
		t.Errorf("lifetime: exit %d, stdout\n%s", r.code(), r.stdout)
	}

	r = run(t, admin.NewLifetimeCmd(), "--json", "--url", url)
	var got httpapi.Lifetime
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || r.code() != 0 {
		t.Fatalf("--json: %v, exit %d: %s", err, r.code(), r.stdout)
	}
	if !got.Set || got.Total != "134 h 25 min" || got.TotalS != (134*60+25)*60 || got.Live != got.Total || got.LiveS != got.TotalS || got.BaselineS != (120*60+40)*60 ||
		got.VerifiedAt != lifetimeAt.UTC().Format(time.RFC3339) || got.PrintsSince != 2 || got.PrintsSinceS != (13*60+45)*60 ||
		len(got.Prints) != 2 || got.Prints[0].TaskID != "after" || got.Prints[1].Status != 3 ||
		got.MilestoneStepH != 50 || got.NextMilestoneH != 150 || len(got.Calibrations) != 1 {
		t.Errorf("--json: %+v", got)
	}

	// Set again: the newer reading replaces the baseline; both are kept.
	r = run(t, admin.NewLifetimeCmd(), "set", "121:00", "--at", "2025-03-04T21:30", "--json", "--url", url)
	var res httpapi.LifetimeSetResult
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil || r.code() != 0 {
		t.Fatalf("set --json: %v, exit %d: %s", err, r.code(), r.stdout)
	}
	if res.Total != "121 h 15 min" || res.PrintsSince != 1 || len(res.Calibrations) != 2 || res.Backfilled != 0 || res.BackfillError != "" {
		t.Errorf("set again: %+v", res)
	}
}

func TestLifetimeSetUsage(t *testing.T) {
	isolate(t)
	url, _ := lifetimeDaemon(t, &stubHistory{})
	for _, args := range [][]string{
		{"set"}, {"set", "lots"}, {"set", "1h", "2h"}, {"set", "--", "-5h"}, {"set", "10:75"},
		{"set", "10h", "--at", "yesterday"},
	} {
		r := run(t, admin.NewLifetimeCmd(), append(args, "--url", url)...)
		var ue *exit.UsageError
		if !errors.As(r.err, &ue) {
			t.Errorf("%v: err %v, want a usage error", args, r.err)
		}
	}
	// The daemon refuses a reading in the future.
	r := run(t, admin.NewLifetimeCmd(), "set", "10h", "--at", time.Now().Add(48*time.Hour).Format("2006-01-02 15:04"), "--url", url)
	if r.code() != exit.Failure || !strings.Contains(r.stderr, "in the future") {
		t.Errorf("a reading in the future: exit %d, stderr %q", r.code(), r.stderr)
	}
	// A daemon without the counter.
	r = run(t, admin.NewLifetimeCmd(), "--url", newFakeDaemon(t).URL)
	if r.code() != exit.Usage || !strings.Contains(r.stderr, "has no lifetime counter") {
		t.Errorf("an older daemon: exit %d, stderr %q", r.code(), r.stderr)
	}
}

func TestStatusLifetime(t *testing.T) {
	isolate(t)
	h := &stubHistory{tasks: []domain.HistoryTask{endedAfter("after", time.Hour, 13*time.Hour+30*time.Minute, 1)}}
	url, lt := lifetimeDaemon(t, h)
	head := "daemon        v-test at " + url + "\nnotifier      yes\nprinter       prt_test (Workshop)\nlink          up since {time}\nstatus        fresh, observed {time}\n"

	r := run(t, admin.NewStatusCmd(), "--url", url)
	if !strings.HasPrefix(r.stdout, head+"lifetime      not set (replicator lifetime set)\nstate         idle\n") {
		t.Errorf("before a baseline:\n%s", r.stdout)
	}
	if _, err := lt.Set(t.Context(), (120*60+40)*60, lifetimeAt); err != nil {
		t.Fatal(err)
	}
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if r.code() != 0 || !strings.HasPrefix(r.stdout, head+"lifetime      134 h 10 min live, 134 h 10 min on screen (verified 2025-03-04 20:15, +1 print)\nstate         idle\n") {
		t.Errorf("status: exit %d\n%s", r.code(), r.stdout)
	}

	// A daemon from before the counter: no line.
	d := newFakeDaemon(t)
	d.up()
	d.Feed.Observe(idle(25))
	r = run(t, admin.NewStatusCmd(), "--url", d.URL)
	if strings.Contains(r.stdout, "lifetime") {
		t.Errorf("an older daemon:\n%s", r.stdout)
	}
}

// While a print runs, the live figure adds it: here the status's elapsed
// time, as the history has no entry for it.
func TestLifetimeLiveOutput(t *testing.T) {
	isolate(t)
	h := &stubHistory{tasks: []domain.HistoryTask{endedAfter("after", time.Hour, 13*time.Hour+30*time.Minute, 1)}}
	url, lt := lifetimeDaemon(t, h)
	if _, err := lt.Set(t.Context(), (120*60+40)*60, lifetimeAt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { lt.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	st := printing(2, 37)
	st.PrintStatus.PrintDuration = 2*3600 + 5*60
	lt.Observe(st)
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err := lt.Report(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if r.LiveS > r.TotalS {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the live figure never took the print in")
		}
		time.Sleep(5 * time.Millisecond)
	}

	r := run(t, admin.NewLifetimeCmd(), "--url", url)
	want := "lifetime  134 h 10 min (screen)\n" +
		"live      136 h 15 min (incl. print in progress)\n" +
		"baseline  120 h 40 min, verified 2025-03-04 20:15\n" +
		"since     +1 print, 13 h 30 min\n" +
		"milestone next at 150 h, last 100 h\n"
	if r.code() != 0 || r.stdout != want {
		t.Errorf("lifetime: exit %d, stdout\n%s\nwant\n%s", r.code(), r.stdout, want)
	}
	r = run(t, admin.NewLifetimeCmd(), "--json", "--url", url)
	var got httpapi.Lifetime
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.LiveS != (136*60+15)*60 || got.Live != "136 h 15 min" || got.TotalS != (134*60+10)*60 {
		t.Errorf("--json: %v: %s", err, r.stdout)
	}
	r = run(t, admin.NewStatusCmd(), "--url", url)
	if want := "\nlifetime      136 h 15 min live, 134 h 10 min on screen (verified 2025-03-04 20:15, +1 print)\n"; !strings.Contains(r.stdout, want) {
		t.Errorf("status lacks %q:\n%s", want, r.stdout)
	}
}

// A daemon from before the live figure sends no live_s: the total stands in.
func TestLifetimeLiveOlderDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"set":true,"total":"10 h 00 min","total_s":36000,"baseline_s":36000,"verified_at":"2025-03-04T20:15:00Z","prints_since":0,"prints_since_s":0,"prints":[],"milestone_step_h":0,"calibrations":[]}`))
	}))
	t.Cleanup(srv.Close)
	isolate(t)
	r := run(t, admin.NewLifetimeCmd(), "--url", srv.URL)
	if !strings.Contains(r.stdout, "live      10 h 00 min (incl. print in progress)\n") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
}

// --printer names the printer whose records are meant: the daemon refuses
// another one's.
func TestRecordsPrinterFlag(t *testing.T) {
	url, _ := lifetimeDaemon(t, &stubHistory{})
	for _, tc := range []struct {
		printer string
		code    int
		stderr  string
	}{
		{"prt_test", 0, ""},
		{"prt_other", exit.Usage, "keeps no records of that printer"},
		{"prt_legacy_default", exit.Failure, "reserved"},
	} {
		r := run(t, admin.NewLifetimeCmd(), "set", "100h", "--url", url, "--printer", tc.printer)
		if r.code() != tc.code || !strings.Contains(r.stderr, tc.stderr) {
			t.Errorf("--printer %s: exit %d, stderr %q; want %d, %q", tc.printer, r.code(), r.stderr, tc.code, tc.stderr)
		}
	}
}
