package service

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

var t0 = time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)

func in(d time.Duration) time.Time { return t0.Add(d) }

// When a print began and ended is stored as far as it is known, and otherwise not.
func TestTrack(t *testing.T) {
	const attempt = "attempt_1"
	seen := func(running, now time.Duration, layer int, elapsed time.Duration) printSeen {
		return printSeen{attemptID: attempt, layer: layer, elapsed: elapsed, running: in(running), over: in(now), now: in(now.Truncate(time.Hour) + 3*time.Hour)}
	}
	other := seen(0, time.Hour, 9, time.Hour)
	other.attemptID = "attempt_2"
	at := func(s domain.JobStatus) domain.JobState {
		return domain.JobState{Status: s, AttemptID: attempt, UpdatedAt: t0}
	}
	begun := func(s domain.JobStatus) domain.JobState {
		out := at(s)
		out.StartedAt = t0
		return out
	}
	idle := begun(domain.JobDispatchUnknown)
	idle.FenceReason = fenceIdle
	over := idle
	over.EndedAt = in(time.Hour)
	for name, c := range map[string]struct {
		before     domain.JobState
		status     domain.JobStatus
		fence      string
		seen       printSeen
		start, end time.Time
		layer      int
	}{
		"accepted":                {before: at(domain.JobDispatching), status: domain.JobPrinting, start: in(time.Hour)},
		"refused":                 {before: at(domain.JobDispatching), status: domain.JobFailed},
		"not sent":                {before: at(domain.JobDispatching), status: domain.JobQueued},
		"never started":           {before: at(domain.JobQueued), status: domain.JobCancelled},
		"completed":               {before: begun(domain.JobPrinting), status: domain.JobCompleted, seen: seen(59*time.Minute, time.Hour, 50, 0), start: t0, end: in(time.Hour), layer: 50},
		"stopped":                 {before: begun(domain.JobPaused), status: domain.JobCancelled, seen: seen(59*time.Minute, time.Hour, 7, 0), start: t0, end: in(time.Hour), layer: 7},
		"ended unseen":            {before: begun(domain.JobPrinting), status: domain.JobCompleted, seen: seen(time.Minute, time.Hour, 50, 0), start: t0, layer: 50},
		"ended unseen, with time": {before: begun(domain.JobPrinting), status: domain.JobCompleted, seen: seen(time.Minute, time.Hour, 50, 30*time.Minute), start: t0, end: in(30 * time.Minute), layer: 50},
		"time of the future":      {before: begun(domain.JobPrinting), status: domain.JobCompleted, seen: seen(time.Minute, time.Hour, 0, 9*time.Hour), start: t0, end: in(4 * time.Hour)},
		"stands still":            {before: begun(domain.JobPrinting), status: domain.JobDispatchUnknown, fence: fenceIdle, seen: seen(59*time.Minute, time.Hour, 3, 0), start: t0, end: in(time.Hour), layer: 3},
		"link lost":               {before: begun(domain.JobPrinting), status: domain.JobDispatchUnknown, fence: "link_lost", start: t0},
		"another print":           {before: begun(domain.JobPrinting), status: domain.JobCompleted, seen: other, start: t0},
		"it runs after all":       {before: over, status: domain.JobPrinting, start: t0},
		"a person: not running":   {before: over, status: domain.JobFailed, start: t0, end: in(time.Hour)},
		"reply lost, it runs":     {before: at(domain.JobDispatchUnknown), status: domain.JobPrinting, seen: seen(time.Hour, time.Hour, 1, 10*time.Minute), start: in(50 * time.Minute)},
		"reply lost, no time":     {before: at(domain.JobDispatchUnknown), status: domain.JobPrinting, seen: seen(time.Hour, time.Hour, 1, 0), start: t0},
		"of before":               {before: at(domain.JobPrinting), status: domain.JobCompleted, seen: seen(59*time.Minute, time.Hour, 5, time.Hour)},
		"of before, paused":       {before: at(domain.JobPrinting), status: domain.JobPaused, seen: seen(time.Hour, time.Hour, 5, time.Hour)},
	} {
		j := &domain.PrintJob{JobState: c.before}
		j.Status, j.FenceReason = c.status, c.fence
		track(c.before, j, c.seen, in(time.Hour), 2*time.Minute)
		if !j.StartedAt.Equal(c.start) || !j.EndedAt.Equal(c.end) || j.LastLayer != c.layer {
			t.Errorf("%s: began %v, ended %v, layer %d; want %v, %v, %d", name, j.StartedAt, j.EndedAt, j.LastLayer, c.start, c.end, c.layer)
		}
	}
}

func TestPrintSeen(t *testing.T) {
	layer := func(n int32, s int64) *domain.PrintProgress {
		return &domain.PrintProgress{CurrentLayer: &n, ElapsedS: &s}
	}
	printing := domain.DriverObservation{Condition: domain.ConditionPrinting, AttemptID: "a"}
	var s printSeen
	s.see(printing, layer(3, 60), t0)
	s.see(printing, layer(5, 90), in(time.Second))
	s.see(domain.DriverObservation{Condition: domain.ConditionStopped, AttemptID: "a"}, layer(0, 0), in(2*time.Second))
	want := printSeen{attemptID: "a", layer: 5, elapsed: 90 * time.Second, running: in(time.Second), over: in(2 * time.Second), now: in(2 * time.Second)}
	if s != want {
		t.Errorf("seen %+v, want %+v", s, want)
	}
	s.see(domain.DriverObservation{Condition: domain.ConditionIdle}, nil, in(3*time.Second))
	if want.now = in(3 * time.Second); s != want {
		t.Errorf("at rest: %+v, want %+v", s, want)
	}
	s.see(domain.DriverObservation{Condition: domain.ConditionPrinting, AttemptID: "b"}, layer(1, 2), in(4*time.Second))
	if want = (printSeen{attemptID: "b", layer: 1, elapsed: 2 * time.Second, running: in(4 * time.Second), now: in(4 * time.Second)}); s != want {
		t.Errorf("the next print: %+v, want %+v", s, want)
	}
}

// A day begins at the first moment that has its date, also where there is no
// midnight or there are two.
func TestDayStart(t *testing.T) {
	for _, c := range []struct {
		zone  string
		day   int
		month time.Month
		year  int
		want  string
		hours float64
	}{
		{"UTC", 1, time.January, 2027, "2027-01-01T00:00:00Z", 24},
		{"America/Chicago", 8, time.March, 2026, "2026-03-08T06:00:00Z", 23},
		{"America/Chicago", 1, time.November, 2026, "2026-11-01T05:00:00Z", 25},
		{"America/Sao_Paulo", 4, time.November, 2018, "2018-11-04T03:00:00Z", 23},  // no midnight
		{"America/Sao_Paulo", 17, time.February, 2018, "2018-02-17T02:00:00Z", 25}, // 23:00 twice
		{"Africa/Cairo", 24, time.April, 2026, "2026-04-23T22:00:00Z", 23},         // no midnight
		{"Australia/Lord_Howe", 5, time.April, 2026, "2026-04-04T13:00:00Z", 24.5}, // half an hour
		{"Pacific/Kiritimati", 1, time.January, 2027, "2026-12-31T10:00:00Z", 24},  // UTC+14
		{"Pacific/Pago_Pago", 31, time.December, 2026, "2026-12-31T11:00:00Z", 24}, // UTC-11
		{"Asia/Kathmandu", 32, time.December, 2026, "2026-12-31T18:15:00Z", 24},    // the next month
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		from, to := dayStart(c.year, c.month, c.day, loc), dayStart(c.year, c.month, c.day+1, loc)
		if got := from.UTC().Format(time.RFC3339); got != c.want || to.Sub(from).Hours() != c.hours {
			t.Errorf("%s %d-%d-%d begins %s and has %v, want %s and %v h", c.zone, c.year, c.month, c.day, got, to.Sub(from), c.want, c.hours)
		}
	}
	for _, name := range []string{"Local", "Nowhere/Land", "../UTC", "/etc/passwd", "UTC\n"} {
		if _, err := statsZone(name); err == nil {
			t.Errorf("%q is a time zone", name)
		}
	}
}

// Every print is known since the first one, until more of them were missed than
// the history holds.
func TestKnownSince(t *testing.T) {
	var jobs []*domain.LifetimeJob
	add := func(n int, begin int64, recorded time.Duration) {
		for i := range n {
			jobs = append(jobs, &domain.LifetimeJob{BeginTime: begin + int64(i), RecordedAt: in(recorded + time.Duration(i)*time.Millisecond)})
		}
	}
	check := func(what string, want int64) {
		t.Helper()
		if got := knownSince(jobs); got.Unix() != want {
			t.Errorf("%s: since %d, want %d", what, got.Unix(), want)
		}
	}
	if got := knownSince(nil); !got.IsZero() {
		t.Errorf("without prints: %v", got)
	}
	add(3, 1000, 0)
	check("a history that was not full", 1000)
	add(1, 2000, time.Hour)
	add(20, 3000, 2*time.Hour)
	check("no gap", 1000)
	add(50, 9000, 72*time.Hour)
	check("a gap", 9000)
	add(1, 9900, 73*time.Hour)
	check("after the gap", 9000)
}

// A history that had a gap moves the beginning on, and nothing else does.
func TestHistoryCoverage(t *testing.T) {
	r := newLifetimeRig(t, 0)
	r.svc.cfg.Coverage = r.store
	read := func(tasks ...domain.HistoryTask) time.Time {
		t.Helper()
		r.history.tasks = tasks
		if err := r.svc.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
		c, err := r.store.StatsCoverage(t.Context(), testPrinter)
		if err != nil {
			t.Fatal(err)
		}
		return c.PrintsSince
	}
	if got := read(); !got.Equal(r.now) {
		t.Errorf("a printer that never printed counts since %v, want %v", got, r.now)
	}
	begin := r.now.Unix() + 100
	job := domain.HistoryTask{TaskID: "one", BeginTime: begin, EndTime: begin + 60, TaskStatus: 1}
	for range 2 {
		if got := read(job); !got.Equal(r.now) {
			t.Errorf("after a print it counts since %v, want %v", got, r.now)
		}
	}
	var many []domain.HistoryTask
	for i := range int64(historyLimit) {
		many = append(many, domain.HistoryTask{TaskID: string(rune('A' + i)), BeginTime: begin + 1000 + i*100, EndTime: begin + 1050 + i*100, TaskStatus: 1})
	}
	for range 2 {
		if got := read(many...); got.Unix() != begin+1000 {
			t.Errorf("after a gap it counts since %d, want %d", got.Unix(), begin+1000)
		}
	}
}

// The service is due at its mark, and whoever does it makes it due at the next one.
func TestMaintenanceTasks(t *testing.T) {
	r := newMaintRig(t, 100)
	ctx := t.Context()
	set := func(hours int64) {
		t.Helper()
		if _, err := r.lifetime.Set(ctx, hours*3600, r.now); err != nil {
			t.Fatal(err)
		}
	}
	one := func() MaintenanceTask {
		t.Helper()
		tasks, err := r.svc.Tasks(ctx)
		if err != nil || len(tasks) != 1 || tasks[0].ID != serviceTaskID {
			t.Fatalf("tasks %+v, %v", tasks, err)
		}
		return tasks[0]
	}
	if got := one(); got.DueNow || got.DueInH != nil {
		t.Errorf("without the printer's hours: %+v", got)
	}
	kim := domain.Actor{Issuer: "https://id.example.com", Subject: "usr_kim", Type: domain.ActorHuman}
	if _, err := r.svc.MarkDone(ctx, kim, serviceTaskID, ""); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("done without the printer's hours: %v", err)
	}
	set(90)
	if _, err := r.svc.MarkDone(ctx, kim, serviceTaskID, ""); err != nil {
		t.Fatal(err)
	}
	if got := one(); got.DueNow || got.DueInH == nil || *got.DueInH != 10 {
		t.Errorf("at 90 h: %+v", got)
	}
	set(130)
	if got := one(); !got.DueNow || got.DueInH != nil {
		t.Errorf("at 130 h: %+v", got)
	}
	got, err := r.svc.MarkDone(ctx, kim, serviceTaskID, "  greased ")
	if err != nil || got.DueNow || got.DueInH == nil || *got.DueInH != 70 || !got.LastDoneAt.Equal(r.now.Truncate(time.Second)) {
		t.Errorf("done: %+v, %v", got, err)
	}
	if rec, err := r.store.LatestMaintenanceRecord(ctx, testPrinter); err != nil || rec.Note != "greased" {
		t.Errorf("record %+v, %v", rec, err)
	}
	if _, err := r.svc.MarkDone(ctx, kim, "none", ""); !errors.Is(err, domain.ErrPrinterNotFound) {
		t.Errorf("no such task: %v", err)
	}
}
