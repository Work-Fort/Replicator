package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
)

// maintRig is the lifetime counter and the maintenance reminder over one
// store, the way the daemon wires them, with a clock the test moves.
type maintRig struct {
	store    domain.Store
	history  *fakeHistory
	posts    *announcements
	lifetime *LifetimeService
	svc      *MaintenanceService

	mu  sync.Mutex
	now time.Time
}

// newMaintRig is the rig with the interval set to interval hours (0: none
// set).
func newMaintRig(t *testing.T, interval int) *maintRig {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, testPrinter)
	r := &maintRig{store: store, history: &fakeHistory{}, posts: &announcements{}, now: verifiedAt.Add(24 * time.Hour)}
	r.restart()
	if interval > 0 {
		r.setInterval(t, interval)
	}
	return r
}

func (r *maintRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *maintRig) setNow(t time.Time) {
	r.mu.Lock()
	r.now = t
	r.mu.Unlock()
}

// restart is the daemon started again: new services over the same store.
// Milestones are off, so the posts are the reminder's only.
func (r *maintRig) restart() {
	r.lifetime = NewLifetimeService(LifetimeConfig{
		Store: r.store, PrinterID: testPrinter, History: r.history, Announce: r.posts.add, Now: r.clock,
		LiveCheck: time.Millisecond,
	})
	r.svc = NewMaintenanceService(MaintenanceConfig{
		Store: r.store, PrinterID: testPrinter, Lifetime: r.lifetime, Announce: r.posts.add,
		Now: r.clock, Location: time.UTC,
	})
	r.lifetime.Follow(r.svc.Check)
}

func (r *maintRig) setLifetime(t *testing.T, seconds int64, at time.Time) {
	t.Helper()
	if _, err := r.lifetime.Set(t.Context(), seconds, at); err != nil {
		t.Fatalf("lifetime Set: %v", err)
	}
}

func (r *maintRig) setInterval(t *testing.T, hours int) *MaintenanceReport {
	t.Helper()
	rep, err := r.svc.SetInterval(t.Context(), hours)
	if err != nil {
		t.Fatalf("SetInterval: %v", err)
	}
	return rep
}

// done records a service; figure < 0: not given.
func (r *maintRig) done(t *testing.T, at time.Time, figure int64, note string) *MaintenanceDone {
	t.Helper()
	var f *int64
	if figure >= 0 {
		f = &figure
	}
	res, err := r.svc.Done(t.Context(), at, f, note)
	if err != nil {
		t.Fatalf("Done: %v", err)
	}
	return res
}

func (r *maintRig) report(t *testing.T) *MaintenanceReport {
	t.Helper()
	rep, err := r.svc.Report(t.Context())
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	return rep
}

func (r *maintRig) checkLive(t *testing.T) {
	t.Helper()
	if err := r.lifetime.CheckLive(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// printed adds a finished job of dur seconds that ended a minute before now.
func (r *maintRig) printed(id string, dur int64) {
	end := r.clock().Unix() - 60
	r.history.mu.Lock()
	r.history.tasks = append(r.history.tasks, domain.HistoryTask{TaskID: id, BeginTime: end - dur, EndTime: end, TaskStatus: 1})
	r.history.mu.Unlock()
}

func (r *maintRig) messages() []string {
	var out []string
	for _, p := range r.posts.all() {
		out = append(out, p.Message)
	}
	return out
}

func (r *maintRig) sync(t *testing.T) {
	t.Helper()
	if err := r.lifetime.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The values below are made up: interval 100 h, services at 230 h and so on.

const notNow = -1 // no figure given

// No interval set: the reminder is off; nothing is due or posted.
func TestMaintenanceOff(t *testing.T) {
	r := newMaintRig(t, 0)
	r.setLifetime(t, 10*hour, verifiedAt)
	r.done(t, time.Time{}, notNow, "")
	r.printed("a", 500*hour)
	r.setNow(r.clock().Add(600 * time.Hour))
	r.sync(t)
	rep := r.report(t)
	if rep.IntervalH != 0 || !rep.IntervalSetAt.IsZero() || rep.Last == nil || rep.SinceS != 500*hour || rep.Due || rep.DueAtH != 0 || rep.LeftS != 0 {
		t.Errorf("off: %+v", rep)
	}
	// Set, then off again: 0 is off.
	r.setInterval(t, 100)
	rep = r.setInterval(t, 0)
	if rep.IntervalH != 0 || rep.IntervalSetAt.IsZero() || rep.Due {
		t.Errorf("off again: %+v", rep)
	}
	if posts := r.posts.all(); len(posts) != 1 {
		t.Errorf("posts: %+v; want only the one when the interval was set", posts)
	}
	if _, err := r.svc.SetInterval(t.Context(), -5); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("SetInterval -5: %v", err)
	}
}

// Before any service: the next mark above the live figure the reminder
// started at is due, and posted when the live figure reaches it; each
// further mark too.
func TestMaintenanceNoService(t *testing.T) {
	r := newMaintRig(t, 100)
	if rep := r.report(t); rep.LifetimeSet || rep.Last != nil || rep.IntervalH != 100 || rep.Due || rep.DueAtH != 0 {
		t.Errorf("lifetime not set: %+v", rep)
	}
	r.setLifetime(t, 230*hour, verifiedAt)
	rep := r.report(t)
	if rep.Last != nil || rep.DueAtH != 300 || rep.LeftS != 70*hour || rep.Due || rep.FirstReminder == nil || rep.FirstReminder.MarkH != 200 || rep.FirstReminder.Notified {
		t.Errorf("no service: %+v", rep)
	}
	r.printed("a", 69*hour)
	r.sync(t)
	if n := len(r.posts.all()); n != 0 {
		t.Fatalf("at 299 h: %d posts", n)
	}
	r.printed("b", 2*hour)
	r.sync(t)
	r.sync(t)
	want := []string{"Maintenance due: the printer has reached 300 h of printing (no service recorded)."}
	if got := r.messages(); !slices.Equal(got, want) {
		t.Fatalf("posts %q, want %q", got, want)
	}
	if rep := r.report(t); !rep.Due || rep.DueAtH != 300 || rep.LeftS != -hour || rep.LastReminder.MarkH != 300 {
		t.Errorf("due: %+v", rep)
	}
	r.printed("c", 100*hour)
	r.sync(t)
	r.restart()
	r.sync(t)
	want = append(want, "Maintenance due: the printer has reached 400 h of printing (no service recorded).")
	if got := r.messages(); !slices.Equal(got, want) {
		t.Fatalf("posts %q, want %q", got, want)
	}
}

// A service needs a figure: given, or the lifetime print time; one in the
// future is refused.
func TestMaintenanceDoneRefused(t *testing.T) {
	r := newMaintRig(t, 100)
	if _, err := r.svc.Done(t.Context(), time.Time{}, nil, ""); !errors.Is(err, domain.ErrInvalidInput) || !strings.Contains(err.Error(), "replicator lifetime set") {
		t.Errorf("Done before the lifetime is set: %v", err)
	}
	r.setLifetime(t, 10*hour, verifiedAt)
	if _, err := r.svc.Done(t.Context(), r.clock().Add(time.Hour), nil, ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Done in the future: %v", err)
	}
	if _, err := r.svc.Done(t.Context(), time.Time{}, nil, strings.Repeat("x", MaxMaintenanceNote+1)); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Done with a long note: %v", err)
	}
	neg := int64(-1)
	if _, err := r.svc.Done(t.Context(), time.Time{}, &neg, ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Done with a negative figure: %v", err)
	}
	if rep := r.report(t); len(rep.Records) != 0 {
		t.Errorf("records: %+v", rep.Records)
	}
}

// The due mark is the next multiple of the interval above the last
// service: a late service covers the mark it is past, an early one does not
// (there is no grace margin).
func TestMaintenanceMarks(t *testing.T) {
	r := newMaintRig(t, 100)
	r.setLifetime(t, 230*hour+10*60, verifiedAt)
	res := r.done(t, time.Time{}, notNow, "  rods greased  ")
	rec := res.Record
	if rec.LifetimeS != 230*hour+10*60 || rec.Basis != domain.MaintenanceBasisLive || !rec.DoneAt.Equal(r.clock()) || rec.Note != "rods greased" || rec.ID == 0 {
		t.Errorf("record: %+v", rec)
	}
	if rep := res.Report; rep.Last == nil || rep.Last.ID != rec.ID || rep.SinceS != 0 || rep.DueAtH != 300 || rep.LeftS != 69*hour+50*60 || rep.Due {
		t.Errorf("serviced at 230 h: %+v", rep)
	}
	// 38 h printed since: due in 31 h 50 min.
	r.printed("a", 38*hour)
	r.sync(t)
	if rep := r.report(t); rep.SinceS != 38*hour || rep.LeftS != 31*hour+50*60 || rep.Due {
		t.Errorf("after a print: %+v", rep)
	}
	for _, tc := range []struct {
		figure int64
		due    int
	}{
		{305 * hour, 400}, // late: covers 300
		{390 * hour, 400}, // early: does not cover 400
		{400 * hour, 500}, // on the mark
		{99 * hour, 100},
	} {
		if rep := r.done(t, time.Time{}, tc.figure, "").Report; rep.DueAtH != tc.due {
			t.Errorf("service at %d h: due at %d h, want %d h", tc.figure/hour, rep.DueAtH, tc.due)
		}
	}
	if posts := r.posts.all(); len(posts) != 1 || posts[0].Message != "Maintenance due: the printer has reached 200 h of printing (last service at 99 h on 2025-03-05)." {
		t.Errorf("posts: %+v; want one, for the service at 99 h", posts)
	}
}

// The live figure reaches the due mark mid-print: posted then, once; not
// again as the print goes on, when it ends, nor after a restart. A further
// mark is posted once more; a service clears it.
func TestMaintenanceDueMidPrint(t *testing.T) {
	r := newMaintRig(t, 100)
	r.setLifetime(t, 230*hour, verifiedAt)
	r.done(t, time.Time{}, notNow, "belts")
	// 69 h 30 min of printing since the service.
	r.setNow(r.clock().Add(100 * time.Hour))
	r.printed("long", 69*hour+30*60)
	r.sync(t)
	if rep := r.report(t); rep.SinceS != 69*hour+30*60 || rep.Due {
		t.Fatalf("before the print: %+v", rep)
	}

	begin := r.clock()
	r.lifetime.observe(printingStatus("job-1"))
	r.history.mu.Lock()
	r.history.tasks = append(r.history.tasks, running("job-1", begin))
	r.history.mu.Unlock()
	r.sync(t)
	r.setNow(begin.Add(29 * time.Minute))
	r.checkLive(t)
	if posts := r.posts.all(); len(posts) != 0 {
		t.Fatalf("at 299 h 59 min: %+v", posts)
	}
	r.setNow(begin.Add(31 * time.Minute))
	r.checkLive(t)
	r.setNow(begin.Add(40 * time.Minute))
	r.checkLive(t)
	posts := r.posts.all()
	want := "Maintenance due: the printer has reached 300 h of printing (last service at 230 h on 2025-03-05)."
	if len(posts) != 1 || posts[0].Kind != domain.NotifyMaintenanceDue || posts[0].Title != "Maintenance due" || posts[0].Message != want || posts[0].Priority != 4 {
		t.Fatalf("posts: %+v\nwant one: %q", posts, want)
	}
	if rep := r.report(t); !rep.Due || rep.DueAtH != 300 || rep.LeftS != -10*60 || rep.LastReminder == nil || rep.LastReminder.MarkH != 300 || !rep.LastReminder.Notified {
		t.Errorf("due: %+v", rep)
	}

	// The print ends; then a restart. Nothing more.
	r.setNow(begin.Add(time.Hour))
	r.lifetime.observe(idleStatus())
	r.history.mu.Lock()
	r.history.tasks[len(r.history.tasks)-1] = domain.HistoryTask{TaskID: "job-1", BeginTime: begin.Unix(), EndTime: r.clock().Unix(), TaskStatus: 1}
	r.history.mu.Unlock()
	r.sync(t)
	r.restart()
	r.sync(t)
	r.checkLive(t)
	if n := len(r.posts.all()); n != 1 {
		t.Fatalf("after the end and a restart: %d posts, want 1", n)
	}

	// Still not serviced at 400 h: posted once more.
	r.setNow(r.clock().Add(101 * time.Hour))
	r.printed("job-2", 100*hour)
	r.sync(t)
	r.sync(t)
	if got := r.messages(); len(got) != 2 || !strings.HasPrefix(got[1], "Maintenance due: the printer has reached 400 h of printing") {
		t.Fatalf("at 400 h: %q", got)
	}

	// A service clears it: the next mark is 500 h.
	res := r.done(t, time.Time{}, notNow, "")
	if rep := res.Report; rep.Due || rep.SinceS != 0 || rep.DueAtH != 500 || len(rep.Records) != 2 {
		t.Errorf("after the service: %+v", rep)
	}
	r.sync(t)
	if n := len(r.posts.all()); n != 2 {
		t.Errorf("after the service: %d posts, want 2", n)
	}
}

// The worker checks the live figure on the status pushes while printing,
// without a history read: here the history cannot be read, and the figure
// comes from the status's elapsed time.
func TestMaintenanceWorkerLiveCheck(t *testing.T) {
	r := newMaintRig(t, 100)
	r.setLifetime(t, 100*hour, verifiedAt)
	r.done(t, time.Time{}, notNow, "")
	r.history.mu.Lock()
	r.history.err = errors.New("history unreadable")
	r.history.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.lifetime.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	st := printingStatus("job-1")
	st.PrintStatus.PrintDuration = 100*hour + 60
	r.lifetime.Observe(st)
	deadline := time.Now().Add(5 * time.Second)
	for len(r.posts.all()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := r.messages(); len(got) != 1 || !strings.HasPrefix(got[0], "Maintenance due: the printer has reached 200 h of printing") {
		t.Fatalf("posts: %q", got)
	}
}

// A service done earlier: its figure given, or worked out from the
// baseline and the recorded prints, forward from a reading before it, or
// back from the earliest reading after it; a print running across it counts
// up to it. The newest record is the one in use.
func TestMaintenanceDoneInPast(t *testing.T) {
	r := newMaintRig(t, 100)
	r.history.set(
		task("before", -30*60, hour, 1), // ran from -1 h 30 min to -30 min
		task("a", 2*hour, hour, 1),      // +1 h to +2 h
		task("b", 6*hour, 2*hour, 1),    // +4 h to +6 h
	)
	// Given, before the lifetime print time is set.
	res := r.done(t, verifiedAt.Add(-2*time.Hour), 95*hour+15*60, "rods")
	if res.Record.LifetimeS != 95*hour+15*60 || res.Record.Basis != domain.MaintenanceBasisGiven || !res.Record.DoneAt.Equal(verifiedAt.Add(-2*time.Hour)) {
		t.Errorf("given: %+v", res.Record)
	}
	if rep := res.Report; rep.LifetimeSet || rep.Due || rep.DueAtH != 0 || rep.Last.ID != res.Record.ID {
		t.Errorf("given, lifetime not set: %+v", rep)
	}
	r.setLifetime(t, 100*hour, verifiedAt)
	if rep := r.report(t); rep.DueAtH != 100 || rep.LiveS != 103*hour || rep.SinceS != 7*hour+45*60 || !rep.Due {
		t.Errorf("after the lifetime is set: %+v", rep)
	}

	for _, tc := range []struct {
		name string
		at   time.Duration
		want int64
	}{
		{"after a", 3 * time.Hour, 101 * hour},
		{"mid b", 5 * time.Hour, 102 * hour},
		{"after b", 7 * time.Hour, 103 * hour},
		{"before the reading", -2 * time.Hour, 99 * hour},
		{"mid before", -time.Hour, 99*hour + 30*60},
	} {
		got, err := r.lifetime.FigureAt(t.Context(), verifiedAt.Add(tc.at))
		if err != nil || got != tc.want {
			t.Errorf("%s: FigureAt = %d, %v; want %d", tc.name, got, err, tc.want)
		}
	}

	// A correction, worked out from the prints: it is the one in use.
	res = r.done(t, verifiedAt.Add(5*time.Hour), notNow, "")
	if res.Record.LifetimeS != 102*hour || res.Record.Basis != domain.MaintenanceBasisPrints {
		t.Errorf("record: %+v", res.Record)
	}
	if rep := res.Report; rep.Last.ID != res.Record.ID || rep.SinceS != hour || rep.DueAtH != 200 || rep.LeftS != 97*hour || rep.Due || len(rep.Records) != 2 {
		t.Errorf("report: %+v", rep)
	}
	// A second, later reading: one done after it counts from it.
	r.setLifetime(t, 110*hour, verifiedAt.Add(8*time.Hour))
	got, err := r.lifetime.FigureAt(t.Context(), verifiedAt.Add(9*time.Hour))
	if err != nil || got != 110*hour {
		t.Errorf("after the second reading: %d, %v; want 110 h", got, err)
	}
}

// The due mark follows the interval: a new interval puts it at the next
// multiple of the new one above the last service, and a mark the live
// figure is already past is posted at once.
func TestMaintenanceIntervalChange(t *testing.T) {
	r := newMaintRig(t, 100)
	r.setLifetime(t, 230*hour, verifiedAt)
	r.done(t, time.Time{}, notNow, "")
	r.printed("a", 15*hour)
	r.sync(t)
	if rep := r.report(t); rep.DueAtH != 300 || rep.LeftS != 55*hour || rep.Due {
		t.Fatalf("every 100 h: %+v", rep)
	}
	if rep := r.setInterval(t, 80); rep.IntervalH != 80 || rep.DueAtH != 240 || !rep.Due {
		t.Errorf("every 80 h: %+v", rep)
	}
	if got := r.messages(); len(got) != 1 || got[0] != "Maintenance due: the printer has reached 240 h of printing (last service at 230 h on 2025-03-05)." {
		t.Errorf("posts: %q", got)
	}
	if rep := r.setInterval(t, 50); rep.DueAtH != 250 || rep.LeftS != 5*hour || rep.Due {
		t.Errorf("every 50 h: %+v", rep)
	}
	if n := len(r.posts.all()); n != 1 {
		t.Errorf("%d posts, want 1", n)
	}
}

// The routine log: entries are separate from the services and never move the
// reminder; the report carries the latest of each task.
func TestMaintenanceLog(t *testing.T) {
	r := newMaintRig(t, 100)
	ctx := t.Context()
	if _, err := r.svc.LogEntry(ctx, time.Time{}, nil, "grease rods", ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("LogEntry before the lifetime is set: %v", err)
	}
	r.setLifetime(t, 230*hour, verifiedAt)
	r.done(t, time.Time{}, notNow, "service")
	before := r.report(t)

	for _, bad := range []struct {
		at   time.Time
		fig  int64
		task string
		note string
	}{
		{time.Time{}, 0, "  ", ""},
		{time.Time{}, 0, strings.Repeat("x", MaxMaintenanceTask+1), ""},
		{time.Time{}, 0, "grease rods", strings.Repeat("x", MaxMaintenanceNote+1)},
		{r.clock().Add(48 * time.Hour), 0, "grease rods", ""},
		{time.Time{}, -1, "grease rods", ""},
	} {
		var f *int64
		if bad.fig < 0 {
			f = &bad.fig
		}
		if _, err := r.svc.LogEntry(ctx, bad.at, f, bad.task, bad.note); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("LogEntry %+v: %v, want invalid", bad, err)
		}
	}

	rods, err := r.svc.LogEntry(ctx, time.Time{}, nil, " Grease rods ", " lithium ")
	if err != nil || rods.Task != "Grease rods" || rods.Note != "lithium" || rods.Basis != domain.MaintenanceBasisLive || rods.LifetimeS != 230*hour {
		t.Fatalf("LogEntry: %+v, %v", rods, err)
	}
	r.printed("a", 12*hour)
	r.sync(t)
	fig := 200 * hour
	belts, err := r.svc.LogEntry(ctx, r.clock().Add(-72*time.Hour), &fig, "tension belts", "")
	if err != nil || belts.Basis != domain.MaintenanceBasisGiven || belts.LifetimeS != 200*hour {
		t.Fatalf("LogEntry given: %+v, %v", belts, err)
	}
	old, err := r.svc.LogEntry(ctx, r.clock().Add(-96*time.Hour), &fig, "grease rods", "earlier")
	if err != nil {
		t.Fatal(err)
	}

	all, err := r.svc.Log(ctx, "", 0)
	if err != nil || len(all) != 3 || all[0].ID != rods.ID || all[1].ID != belts.ID || all[2].ID != old.ID {
		t.Fatalf("Log: %+v, %v; want newest done first", all, err)
	}
	if got, _ := r.svc.Log(ctx, "GREASE RODS", 0); len(got) != 2 || got[0].ID != rods.ID {
		t.Errorf("Log by task: %+v", got)
	}
	if got, _ := r.svc.Log(ctx, "", 1); len(got) != 1 || got[0].ID != rods.ID {
		t.Errorf("Log limit 1: %+v", got)
	}
	if got, err := r.svc.Log(ctx, "no such task", 0); err != nil || got == nil || len(got) != 0 {
		t.Errorf("Log of an unknown task: %v, %v", got, err)
	}
	if _, err := r.svc.Log(ctx, "", -1); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("Log limit -1: %v", err)
	}

	rep := r.report(t)
	if len(rep.Routine) != 2 || rep.Routine[0].Entry.ID != rods.ID || rep.Routine[0].SinceS != 12*hour ||
		rep.Routine[1].Entry.ID != belts.ID || rep.Routine[1].SinceS != 42*hour {
		t.Errorf("Routine: %+v", rep.Routine)
	}
	// Entries leave the reminder alone.
	if rep.Last == nil || before.Last == nil || rep.Last.ID != before.Last.ID || rep.DueAtH != before.DueAtH || rep.Due != before.Due || len(rep.Records) != len(before.Records) {
		t.Errorf("reminder moved by the log: %+v, was %+v", rep, before)
	}
	if n := len(r.posts.all()); n != 0 {
		t.Errorf("posts: %d", n)
	}

	if _, err := r.svc.DeleteLogEntry(ctx, 9999); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("DeleteLogEntry of none: %v", err)
	}
	if e, err := r.svc.DeleteLogEntry(ctx, rods.ID); err != nil || e.ID != rods.ID {
		t.Fatalf("DeleteLogEntry: %+v, %v", e, err)
	}
	rep = r.report(t)
	if len(rep.Routine) != 2 || rep.Routine[1].Entry.ID != old.ID {
		t.Errorf("Routine after a delete: %+v", rep.Routine)
	}
}
