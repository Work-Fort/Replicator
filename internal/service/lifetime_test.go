package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
)

// fakeHistory is the printer's history, as the test sets it.
type fakeHistory struct {
	mu    sync.Mutex
	tasks []domain.HistoryTask
	err   error
	reads int
}

func (h *fakeHistory) History(context.Context) (*domain.History, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	if h.err != nil {
		return nil, h.err
	}
	return &domain.History{Tasks: append([]domain.HistoryTask(nil), h.tasks...)}, nil
}

func (h *fakeHistory) set(tasks ...domain.HistoryTask) {
	h.mu.Lock()
	h.tasks = tasks
	h.mu.Unlock()
}

func (h *fakeHistory) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

// all is every notification handed over so far.
func (a *announcements) all() []domain.Notification {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]domain.Notification(nil), a.sent...)
}

// The reading the tests set: made-up values.
var verifiedAt = time.Date(2025, 3, 4, 20, 15, 0, 0, time.UTC)

const hour = int64(3600)

// task is a history entry that ended end seconds after verifiedAt and took
// dur seconds.
func task(id string, end, dur int64, status int) domain.HistoryTask {
	e := verifiedAt.Unix() + end
	return domain.HistoryTask{TaskID: id, TaskName: id + ".gcode", BeginTime: e - dur, EndTime: e, TaskStatus: status}
}

type lifetimeRig struct {
	store   domain.Store
	history *fakeHistory
	posts   *announcements
	svc     *LifetimeService
	now     time.Time
}

func newLifetimeRig(t *testing.T, step int) *lifetimeRig {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, testPrinter)
	r := &lifetimeRig{store: store, history: &fakeHistory{}, posts: &announcements{}, now: verifiedAt.Add(24 * time.Hour)}
	r.restart(step)
	return r
}

// restart is a new service over the same store: the daemon started again.
func (r *lifetimeRig) restart(step int) {
	r.svc = NewLifetimeService(LifetimeConfig{
		Store: r.store, PrinterID: testPrinter, History: r.history, Announce: r.posts.add,
		MilestoneStepH: step,
		Now:            func() time.Time { return r.now },
	})
}

func (r *lifetimeRig) set(t *testing.T, seconds int64, at time.Time) *LifetimeSet {
	t.Helper()
	res, err := r.svc.Set(t.Context(), seconds, at)
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	return res
}

func (r *lifetimeRig) report(t *testing.T) *LifetimeReport {
	t.Helper()
	rep, err := r.svc.Report(t.Context())
	if err != nil {
		t.Fatalf("Report: %v", err)
	}
	return rep
}

func TestLifetimeNotSet(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.history.set(task("a", 60, hour, 1))
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	rep := r.report(t)
	if rep.Set || rep.TotalS != 0 || len(r.posts.all()) != 0 {
		t.Errorf("before a baseline: %+v, posts %v; want not set, nothing posted", rep, r.posts.all())
	}
}

func TestLifetimeBaselineOnly(t *testing.T) {
	r := newLifetimeRig(t, 50)
	res := r.set(t, 120*hour+40*60, verifiedAt)
	rep := res.Report
	if res.BackfillErr != nil || res.Backfilled != 0 {
		t.Errorf("backfill: %d, %v; want 0, nil", res.Backfilled, res.BackfillErr)
	}
	if !rep.Set || rep.TotalS != 120*hour+40*60 || rep.BaselineS != rep.TotalS || len(rep.Prints) != 0 || !rep.VerifiedAt.Equal(verifiedAt) {
		t.Errorf("report: %+v", rep)
	}
	if got := domain.FormatLifetime(rep.TotalS); got != "120 h 40 min" {
		t.Errorf("FormatLifetime = %q", got)
	}
	if rep.NextMilestoneH != 150 {
		t.Errorf("next milestone %d, want 150", rep.NextMilestoneH)
	}
	if len(r.posts.all()) != 0 {
		t.Errorf("posts: %v, want none", r.posts.all())
	}
}

// The counter adds a print when it ends: one that ended before the reading
// is in the baseline, one that ended after it is added. Failed and cancelled
// jobs count; a job that has not ended does not.
func TestLifetimeBeforeAndAfter(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.history.set(
		task("before", -60, 2*hour, 1),
		task("at", 0, hour, 1),
		task("after", 90, 3*hour+5*60, 1),
		task("cancelled", 7200, 20*60, 3),
		domain.HistoryTask{TaskID: "running", TaskName: "running.gcode", BeginTime: verifiedAt.Unix() + 9000},
	)
	res := r.set(t, 10*hour, verifiedAt)
	if res.Backfilled != 4 {
		t.Errorf("backfilled %d, want 4 (every job that ended)", res.Backfilled)
	}
	rep := res.Report
	want := 10*hour + 3*hour + 5*60 + 20*60
	if rep.TotalS != want || len(rep.Prints) != 2 || rep.Prints[0].TaskID != "after" || rep.Prints[1].TaskID != "cancelled" {
		t.Errorf("total %d (%s), prints %+v; want %d with after and cancelled", rep.TotalS, domain.FormatLifetime(rep.TotalS), rep.Prints, want)
	}
}

// A job recorded once is counted after the history has dropped it.
func TestLifetimeJobDropsOffTheHistory(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 10*hour, verifiedAt)
	r.history.set(task("first", 3600, hour, 1))
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.history.set(task("second", 7200, 2*hour, 1)) // "first" is gone
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rep := r.report(t); rep.TotalS != 13*hour || len(rep.Prints) != 2 {
		t.Errorf("total %s with %d prints, want 13 h 00 min with 2", domain.FormatLifetime(rep.TotalS), len(rep.Prints))
	}
}

// Setting the baseline again replaces it: the prints before the new reading
// are in it now. The earlier reading stays as a calibration.
func TestLifetimeReset(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.history.set(task("first", 3600, hour, 1), task("second", 7200, 2*hour, 1))
	if rep := r.set(t, 10*hour, verifiedAt).Report; rep.TotalS != 13*hour {
		t.Fatalf("first reading: total %s, want 13 h 00 min", domain.FormatLifetime(rep.TotalS))
	}
	rep := r.set(t, 12*hour+30*60, verifiedAt.Add(5000*time.Second)).Report
	if rep.BaselineS != 12*hour+30*60 || rep.TotalS != 14*hour+30*60 || len(rep.Prints) != 1 || rep.Prints[0].TaskID != "second" {
		t.Errorf("after the second reading: %+v", rep)
	}
	if len(rep.Calibrations) != 2 || rep.Calibrations[0].Seconds != 12*hour+30*60 || rep.Calibrations[1].Seconds != 10*hour {
		t.Errorf("calibrations: %+v", rep.Calibrations)
	}
}

func TestLifetimeSetChecks(t *testing.T) {
	r := newLifetimeRig(t, 50)
	if _, err := r.svc.Set(t.Context(), -1, verifiedAt); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("a negative baseline: %v, want ErrInvalidInput", err)
	}
	if _, err := r.svc.Set(t.Context(), hour, r.now.Add(time.Hour)); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("a time in the future: %v, want ErrInvalidInput", err)
	}
	// Without a time the reading is of now.
	if rep := r.set(t, hour, time.Time{}).Report; !rep.VerifiedAt.Equal(r.now) {
		t.Errorf("verified at %v, want now %v", rep.VerifiedAt, r.now)
	}
	// The printer is not connected: the baseline is set, the backfill waits.
	r.history.err = domain.ErrNotConnected
	res := r.set(t, 2*hour, time.Time{})
	if !errors.Is(res.BackfillErr, domain.ErrNotConnected) || res.Report.BaselineS != 2*hour {
		t.Errorf("set while not connected: %+v", res)
	}
}

// Passing a multiple of the step posts one notification, once, also after
// a restart. Setting the baseline past one is a calibration and posts
// nothing.
func TestLifetimeMilestone(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 249*hour+30*60, verifiedAt)
	if len(r.posts.all()) != 0 {
		t.Fatalf("posts after the set: %v", r.posts.all())
	}
	r.history.set(task("long", 3600, hour, 1))
	for range 2 {
		if err := r.svc.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := domain.Notification{
		Kind: domain.NotifyPrintMilestone, Title: "Print-time milestone", Message: "The printer has passed 250 h of printing: 250 h 30 min in total.",
		Priority: 3, Tags: []string{"tada"},
	}
	posts := r.posts.all()
	if len(posts) != 1 || posts[0].Kind != want.Kind || posts[0].Title != want.Title || posts[0].Message != want.Message || posts[0].Priority != 3 {
		t.Fatalf("posts: %+v, want one: %+v", posts, want)
	}
	r.restart(50)
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.posts.all()); n != 1 {
		t.Errorf("after a restart: %d posts, want still 1", n)
	}
	rep := r.report(t)
	if rep.LastMilestone == nil || rep.LastMilestone.Hours != 250 || !rep.LastMilestone.Notified || rep.NextMilestoneH != 300 {
		t.Errorf("report: last %+v, next %d", rep.LastMilestone, rep.NextMilestoneH)
	}

	// A correction upwards past 300 is recorded without a post.
	r.set(t, 305*hour, verifiedAt.Add(2*time.Hour))
	if n := len(r.posts.all()); n != 1 {
		t.Errorf("after a set past 300 h: %d posts, want still 1", n)
	}
	if rep := r.report(t); rep.LastMilestone == nil || rep.LastMilestone.Hours != 300 || rep.LastMilestone.Notified {
		t.Errorf("last milestone after the set: %+v, want 300 h, not notified", rep.LastMilestone)
	}
}

func TestLifetimeNoMilestones(t *testing.T) {
	r := newLifetimeRig(t, 0)
	r.set(t, 249*hour+30*60, verifiedAt)
	r.history.set(task("long", 3600, hour, 1))
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rep := r.report(t); len(r.posts.all()) != 0 || rep.LastMilestone != nil || rep.NextMilestoneH != 0 {
		t.Errorf("with milestones off: posts %v, report %+v", r.posts.all(), rep)
	}
}

func printingStatus(job string) *domain.Status {
	st := &domain.Status{}
	st.MachineStatus.Status = domain.StatePrinting
	st.MachineStatus.SubStatus = 2075
	st.PrintStatus.UUID, st.PrintStatus.Filename = job, job+".gcode"
	return st
}

func idleStatus() *domain.Status {
	st := &domain.Status{}
	st.MachineStatus.Status = domain.StateIdle
	return st
}

// The worker reads the history when the connection has its first status,
// and again after a print ends; the print running now is not recorded,
// whatever its history entry says.
func TestLifetimeWorker(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 10*hour, verifiedAt)
	r.svc = NewLifetimeService(LifetimeConfig{
		Store: r.store, PrinterID: testPrinter, History: r.history, MilestoneStepH: 50,
		EndDelays: []time.Duration{10 * time.Millisecond}, SyncInterval: time.Hour,
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.svc.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// The running print already has an end time in its entry.
	r.history.set(task("job-1", 3600, hour, 0))
	reads := r.history.readCount()
	r.svc.Observe(printingStatus("job-1"))
	waitFor(t, "the history read on connecting", func() bool { return r.history.readCount() > reads })
	if rep := r.report(t); len(rep.Prints) != 0 {
		t.Fatalf("the running print was recorded: %+v", rep.Prints)
	}
	r.history.set(task("job-1", 3600, hour, 1))
	r.svc.Observe(idleStatus())
	waitFor(t, "the print to be recorded", func() bool { return len(r.report(t).Prints) == 1 })
	if rep := r.report(t); rep.TotalS != 11*hour {
		t.Errorf("total %s, want 11 h 00 min", domain.FormatLifetime(rep.TotalS))
	}

	// A lost connection: the next one reads the history at once.
	r.svc.Reset()
	r.history.set(task("job-1", 3600, hour, 1), task("job-2", 7200, 30*60, 1))
	r.svc.Observe(idleStatus())
	waitFor(t, "the history read on reconnecting", func() bool { return len(r.report(t).Prints) == 2 })
}

func pausedStatus(job string) *domain.Status {
	st := printingStatus(job)
	st.MachineStatus.SubStatus = domain.SubPaused
	return st
}

// running is the history entry of a print in progress: started, no end.
func running(id string, begin time.Time) domain.HistoryTask {
	return domain.HistoryTask{TaskID: id, TaskName: id + ".gcode", BeginTime: begin.Unix()}
}

func (r *lifetimeRig) sync(t *testing.T) {
	t.Helper()
	if err := r.svc.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// The live figure: the total while idle; the total plus the time since the
// print's start while printing, growing, and through a pause; the status's
// print_duration while the start is not known.
func TestLifetimeLive(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 10*hour, verifiedAt)
	r.svc.observe(idleStatus())
	if rep := r.report(t); rep.LiveS != rep.TotalS || rep.InProgressS != 0 {
		t.Errorf("idle: live %d, total %d; want equal", rep.LiveS, rep.TotalS)
	}

	// Printing; the start is not known yet: the status's elapsed time.
	st := printingStatus("job-1")
	st.PrintStatus.PrintDuration = 600
	r.svc.observe(st)
	if rep := r.report(t); rep.LiveS != 10*hour+600 || rep.TotalS != 10*hour {
		t.Errorf("printing, start unknown: live %d, total %d; want %d, %d", rep.LiveS, rep.TotalS, 10*hour+600, 10*hour)
	}

	// The history gives the start: 20 min ago. It grows with the clock.
	r.history.set(running("job-1", r.now.Add(-20*time.Minute)))
	r.sync(t)
	if rep := r.report(t); rep.LiveS != 10*hour+20*60 || rep.TotalS != 10*hour || len(rep.Prints) != 0 {
		t.Errorf("printing: live %d, total %d, prints %d; want %d, %d, 0", rep.LiveS, rep.TotalS, len(rep.Prints), 10*hour+20*60, 10*hour)
	}
	r.now = r.now.Add(10 * time.Minute)
	if rep := r.report(t); rep.LiveS != 10*hour+30*60 {
		t.Errorf("10 min later: live %d, want %d", rep.LiveS, 10*hour+30*60)
	}

	// Paused: it keeps counting.
	r.svc.observe(pausedStatus("job-1"))
	r.now = r.now.Add(15 * time.Minute)
	if rep := r.report(t); rep.LiveS != 10*hour+45*60 || rep.TotalS != 10*hour {
		t.Errorf("paused: live %d, total %d; want %d, %d", rep.LiveS, rep.TotalS, 10*hour+45*60, 10*hour)
	}

	// A lost connection: the print is not counted until it is seen again.
	r.svc.observe(nil)
	if rep := r.report(t); rep.LiveS != rep.TotalS {
		t.Errorf("disconnected: live %d, total %d; want equal", rep.LiveS, rep.TotalS)
	}
}

// The live figure does not jump when the print ends: just before the end,
// between the end and its history entry, and after the entry is recorded.
func TestLifetimeLiveAtFinish(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 10*hour, verifiedAt)
	begin := r.now
	r.svc.observe(printingStatus("job-1"))
	r.history.set(running("job-1", begin))
	r.sync(t)

	r.now = begin.Add(2*time.Hour - time.Second)
	before := r.report(t).LiveS
	r.now = begin.Add(2 * time.Hour)
	r.svc.observe(idleStatus())
	r.now = r.now.Add(3 * time.Second) // the printer writes the entry a moment later
	between := r.report(t)
	end := domain.HistoryTask{TaskID: "job-1", TaskName: "job-1.gcode", BeginTime: begin.Unix(), EndTime: begin.Add(2 * time.Hour).Unix(), TaskStatus: 1}
	r.history.set(end)
	r.sync(t)
	after := r.report(t)
	if before != 12*hour-1 || between.LiveS != 12*hour || between.TotalS != 10*hour || after.TotalS != 12*hour || after.LiveS != 12*hour {
		t.Errorf("before %d; between live %d total %d; after live %d total %d; want %d, %d/%d, %d/%d",
			before, between.LiveS, between.TotalS, after.LiveS, after.TotalS, 12*hour-1, 12*hour, 10*hour, 12*hour, 12*hour)
	}
	// The ended print is not counted twice later either.
	r.now = r.now.Add(time.Hour)
	r.sync(t)
	if rep := r.report(t); rep.LiveS != 12*hour {
		t.Errorf("an hour later: live %d, want %d", rep.LiveS, 12*hour)
	}
}

// An ended print whose history entry never comes is dropped from the live
// figure once its last history read is past.
func TestLifetimeLiveEntryNeverComes(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 10*hour, verifiedAt)
	st := printingStatus("job-1")
	st.PrintStatus.PrintDuration = 600
	r.svc.observe(st)
	r.svc.observe(idleStatus())
	if rep := r.report(t); rep.LiveS != 10*hour+600 {
		t.Errorf("just ended: live %d, want %d", rep.LiveS, 10*hour+600)
	}
	r.now = r.now.Add(10 * time.Minute)
	r.sync(t)
	if rep := r.report(t); rep.LiveS != 10*hour {
		t.Errorf("after the last read: live %d, want %d", rep.LiveS, 10*hour)
	}
}

// A milestone the live figure passes mid-print is posted then, once: not
// again when the print ends and the total passes it, nor after a restart.
func TestLifetimeLiveMilestone(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 249*hour+30*60, verifiedAt)
	begin := r.now
	r.svc.observe(printingStatus("job-1"))
	r.history.set(running("job-1", begin))
	r.sync(t)
	if n := len(r.posts.all()); n != 0 {
		t.Fatalf("at the start: %d posts", n)
	}
	// 29 min in: not yet. 31 min in, a status push: posted.
	r.now = begin.Add(29 * time.Minute)
	r.svc.observe(printingStatus("job-1"))
	if err := r.svc.CheckLive(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.posts.all()); n != 0 {
		t.Fatalf("at 249 h 59 min: %d posts", n)
	}
	r.now = begin.Add(31 * time.Minute)
	if err := r.svc.CheckLive(t.Context()); err != nil {
		t.Fatal(err)
	}
	posts := r.posts.all()
	if len(posts) != 1 || posts[0].Message != "The printer has passed 250 h of printing: 250 h 01 min in total." {
		t.Fatalf("posts: %+v", posts)
	}
	if rep := r.report(t); rep.TotalS != 249*hour+30*60 || rep.NextMilestoneH != 300 || rep.LastMilestone == nil || rep.LastMilestone.Hours != 250 {
		t.Errorf("mid-print: %+v", rep)
	}

	// The print ends: the total passes 250 h now. Nothing more.
	r.now = begin.Add(time.Hour)
	r.svc.observe(idleStatus())
	r.history.set(domain.HistoryTask{TaskID: "job-1", BeginTime: begin.Unix(), EndTime: r.now.Unix(), TaskStatus: 1})
	r.sync(t)
	r.restart(50)
	r.sync(t)
	if n := len(r.posts.all()); n != 1 {
		t.Errorf("after the end and a restart: %d posts, want 1", n)
	}
	if rep := r.report(t); rep.TotalS != 250*hour+30*60 {
		t.Errorf("total %d, want %d", rep.TotalS, 250*hour+30*60)
	}
}

// The worker checks the live figure on a status push while printing, at
// most every LiveCheck.
func TestLifetimeWorkerLive(t *testing.T) {
	r := newLifetimeRig(t, 50)
	r.set(t, 249*hour+55*60, verifiedAt)
	r.svc = NewLifetimeService(LifetimeConfig{
		Store: r.store, PrinterID: testPrinter, History: r.history, Announce: r.posts.add, MilestoneStepH: 50,
		SyncInterval: time.Hour, LiveCheck: time.Millisecond,
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.svc.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	st := printingStatus("job-1")
	st.PrintStatus.PrintDuration = 4 * 60
	r.svc.Observe(st)
	time.Sleep(20 * time.Millisecond)
	if n := len(r.posts.all()); n != 0 {
		t.Fatalf("at 249 h 59 min: %d posts", n)
	}
	st = printingStatus("job-1")
	st.PrintStatus.PrintDuration = 6 * 60
	r.svc.Observe(st)
	waitFor(t, "the milestone", func() bool { return len(r.posts.all()) == 1 })
}
