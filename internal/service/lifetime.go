package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultLifetimeSyncInterval is how often the lifetime counter reads the
// history while the printer is connected, besides on connecting and after a
// print ends: a backstop for a history entry written late.
const DefaultLifetimeSyncInterval = 10 * time.Minute

// defaultLifetimeEndDelays are when the history is read after a print
// ended: the printer may write the entry a moment after the status shows the
// end.
var defaultLifetimeEndDelays = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// DefaultLifetimeLiveCheck is how often, at most, the live figure is checked
// against the next milestone while a print runs. The check follows the
// status pushes; there is no timer of its own.
const DefaultLifetimeLiveCheck = time.Minute

// futureSlack is how far in the future a baseline's time may be: clocks of
// two machines differ a little.
const futureSlack = 2 * time.Minute

// LifetimeConfig configures a LifetimeService. Store and History are
// required.
type LifetimeConfig struct {
	// Store keeps the baselines, the finished jobs and the milestones.
	Store domain.LifetimeStore
	// Coverage, if set, keeps since when every print is known.
	Coverage domain.StatsStore
	// PrinterID is the printer whose records these are. Required.
	PrinterID string
	// History reads the printer's history (method 1036).
	History domain.HistoryReader
	// Announce, if set, takes the milestone notifications.
	Announce func(domain.Notification)
	// MilestoneStepH is the hours between milestones (a notification each
	// time the total passes a multiple of it); 0 or less: no milestones.
	MilestoneStepH int
	// SyncInterval is how often the history is read while connected
	// (default DefaultLifetimeSyncInterval).
	SyncInterval time.Duration
	// EndDelays are when the history is read after a print ended, and after
	// a print started (for its start time); default 5 s, 30 s and 2 min after.
	EndDelays []time.Duration
	// LiveCheck is how often, at most, a status push while printing checks
	// the live figure against the milestones (default
	// DefaultLifetimeLiveCheck).
	LiveCheck time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// Logger defaults to discard.
	Logger *slog.Logger
}

// LifetimeService keeps the printer's lifetime print time. The printer's
// screen shows a lifetime counter that its LAN protocol does not expose, so
// the service keeps a baseline read off the screen (with the time the
// reading covers) and adds the duration of every job of the history that
// ended after that time: finished, failed and cancelled ones alike.
//
// The history holds only the last 50 jobs, so every finished job is recorded
// in the store as it is seen, and the total is summed from the store. The
// history is read when the printer connects, a few times after a print ends,
// every SyncInterval while connected, and when the baseline is set.
//
// The live figure is the total plus the print in progress: the time since
// its start (the begin_time of its history entry, which the printer writes
// when the print starts), or the status's print_duration while the start is
// not known. It keeps counting through a pause, as the finished job's
// duration does. A print that has ended counts at its final elapsed time
// until its history entry is recorded, so the figure does not jump at the
// end. Milestones follow the live figure.
//
// It is a StatusObserver: it follows the status stream on a worker of its
// own (Run).
type LifetimeService struct {
	cfg LifetimeConfig
	log *slog.Logger
	q   *statusQueue

	// The worker's own state.
	connected bool
	wasActive bool
	prevJob   string
	due       []time.Time
	periodic  time.Time
	nextLive  time.Time // the earliest the next live check may run
	liveDue   bool      // a status while printing asks for a live check

	mu sync.Mutex
	// run is the print in progress, nil if none; ended are prints that have
	// ended and are not recorded yet.
	run   *liveJob
	ended []liveJob

	// syncMu makes a history read and what follows from it one step, for
	// the worker and Set alike.
	syncMu sync.Mutex

	// followers are called with the counter after each check of the live
	// figure (see Follow).
	followers []func(context.Context, *LifetimeReport) error
}

// Follow adds f to what is called with the counter each time the live
// figure is checked against the milestones: after each history read, on
// the status pushes while printing (at most every LiveCheck) and after a
// baseline is set. The maintenance reminder follows the figure this way.
// Call it before Run.
func (s *LifetimeService) Follow(f func(context.Context, *LifetimeReport) error) {
	s.followers = append(s.followers, f)
}

// NewLifetimeService returns a LifetimeService over cfg's ports.
func NewLifetimeService(cfg LifetimeConfig) *LifetimeService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.SyncInterval <= 0 {
		cfg.SyncInterval = DefaultLifetimeSyncInterval
	}
	if cfg.EndDelays == nil {
		cfg.EndDelays = defaultLifetimeEndDelays
	}
	if cfg.LiveCheck <= 0 {
		cfg.LiveCheck = DefaultLifetimeLiveCheck
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &LifetimeService{cfg: cfg, log: cfg.Logger, q: newStatusQueue()}
}

// Observe queues one merged status for the worker.
func (s *LifetimeService) Observe(st *domain.Status) {
	if st != nil {
		s.q.push(st)
	}
}

// Reset marks a lost connection: the history is read again once the next
// one has its first status.
func (s *LifetimeService) Reset() { s.q.push(nil) }

// Run follows the statuses and reads the history when it is due, until ctx
// is done.
func (s *LifetimeService) Run(ctx context.Context) {
	for {
		for {
			st, ok := s.q.pop()
			if !ok {
				break
			}
			s.observe(st)
		}
		if s.liveDue {
			// A status while printing: the live figure has grown.
			s.liveDue = false
			if err := s.CheckLive(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("lifetime: checking the live figure failed", "error", err)
			}
		}
		if now := s.cfg.Now(); s.connected && s.dueBy(now) {
			if err := s.Sync(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("lifetime: reading the history failed; it is read again later", "error", err)
			}
			continue
		}
		var timer *time.Timer
		var fire <-chan time.Time
		if at, ok := s.nextDue(); ok && s.connected {
			timer = time.NewTimer(max(at.Sub(s.cfg.Now()), 0))
			fire = timer.C
		}
		select {
		case <-s.q.wake:
		case <-fire:
		case <-ctx.Done():
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// liveJob is a print the live figure counts: the one in progress, or one
// that has ended and is not recorded yet.
type liveJob struct {
	// key is the status's job (UUID, or the file without one); taskID the
	// UUID, which is the history's task_id.
	key, taskID string
	// file is what it prints.
	file string
	// begin is the history entry's begin_time (unix seconds), 0 while not
	// known; statusS the status's print_duration, last reported.
	begin, statusS int64
	// endedAt is when the status showed the end (zero while running); an
	// ended job is dropped at the first history read after until.
	endedAt, until time.Time
}

// elapsed is the job's time so far at now: since its start, or as the status
// reported it while the start is not known. An ended job stays at its end.
func (j *liveJob) elapsed(now time.Time) int64 {
	if j.begin <= 0 {
		return max(j.statusS, 0)
	}
	if !j.endedAt.IsZero() {
		now = j.endedAt
	}
	return max(now.Unix()-j.begin, 0)
}

// observe takes one status (nil: a reset) into the worker's state and
// schedules the history reads it calls for.
func (s *LifetimeService) observe(st *domain.Status) {
	if st == nil {
		s.connected, s.wasActive, s.prevJob, s.due = false, false, "", nil
		// The printer cannot be seen: the print in progress is not counted
		// until it can (the history read on connecting finds its start).
		s.mu.Lock()
		s.run = nil
		s.mu.Unlock()
		return
	}
	now := s.cfg.Now()
	if !s.connected {
		// The first status of a connection: whatever ended meanwhile is in
		// the history now.
		s.connected = true
		s.due = append(s.due, now)
		s.periodic = now.Add(s.cfg.SyncInterval)
	}
	job := st.Job()
	active := st.MachineStatus.Status == domain.StatePrinting && job != "" && !printEnded(st)
	s.mu.Lock()
	if s.run != nil && (!active || s.run.key != job) {
		s.endRun(now)
	}
	if active {
		if s.run == nil {
			s.run = &liveJob{key: job, taskID: st.PrintStatus.UUID, file: st.PrintStatus.Filename}
			if s.run.taskID != "" {
				// The history has the print's entry from its start: read it
				// for the start time.
				for _, d := range s.cfg.EndDelays {
					s.due = append(s.due, now.Add(d))
				}
			}
		}
		s.run.statusS = st.PrintStatus.PrintDuration
		if !now.Before(s.nextLive) {
			s.liveDue, s.nextLive = true, now.Add(s.cfg.LiveCheck)
		}
	}
	s.mu.Unlock()
	if s.wasActive && (!active || job != s.prevJob) {
		for _, d := range s.cfg.EndDelays {
			s.due = append(s.due, now.Add(d))
		}
	}
	s.wasActive, s.prevJob = active, job
}

// endRun moves the print in progress to the ended ones; s.mu is held.
func (s *LifetimeService) endRun(now time.Time) {
	j := *s.run
	j.endedAt = now
	var last time.Duration
	for _, d := range s.cfg.EndDelays {
		last = max(last, d)
	}
	j.until = now.Add(last)
	s.ended = append(s.ended, j)
	s.run = nil
}

func (s *LifetimeService) currentJob() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil {
		return ""
	}
	return s.run.taskID
}

// dueBy reports whether a history read is due at now, and takes the reads
// that are off the schedule.
func (s *LifetimeService) dueBy(now time.Time) bool {
	due := false
	s.due = slices.DeleteFunc(s.due, func(t time.Time) bool {
		if !t.After(now) {
			due = true
			return true
		}
		return false
	})
	if !s.periodic.After(now) {
		due = true
		s.periodic = now.Add(s.cfg.SyncInterval)
	}
	return due
}

// nextDue is the time of the next history read.
func (s *LifetimeService) nextDue() (time.Time, bool) {
	next := s.periodic
	for _, t := range s.due {
		if t.Before(next) {
			next = t
		}
	}
	return next, !next.IsZero()
}

// Sync reads the history, records every job in it that has ended, and posts
// a milestone the live figure has passed.
func (s *LifetimeService) Sync(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if _, err := s.record(ctx); err != nil {
		return err
	}
	return s.check(ctx, false)
}

// record reads the history and records the jobs that have ended. The print
// running now is left out, whatever its entry says; its start time is taken
// from the entry. It returns how many jobs were new.
func (s *LifetimeService) record(ctx context.Context) (int, error) {
	h, err := s.cfg.History.History(ctx)
	if err != nil {
		return 0, err
	}
	cur, added := s.currentJob(), 0
	firstNew := int64(0)
	for _, t := range h.Tasks {
		if cur != "" && t.TaskID == cur {
			s.setBegin(cur, t.BeginTime)
			continue
		}
		j, ok := domain.LifetimeJobOf(t)
		if !ok {
			continue
		}
		isNew, err := s.cfg.Store.SaveLifetimeJob(ctx, s.cfg.PrinterID, &j)
		if err != nil {
			return added, err
		}
		if isNew {
			added++
			if firstNew == 0 || j.BeginTime < firstNew {
				firstNew = j.BeginTime
			}
			s.log.Info("lifetime: job recorded", "task_id", j.TaskID, "file", j.Name, "duration_s", j.DurationS, "status", j.Status)
		}
	}
	if added < fullHistory {
		firstNew = 0
	}
	if err := s.cover(ctx, h, firstNew); err != nil {
		return added, err
	}
	// The ended prints are in the store now, or dropped once their entry is
	// overdue (or they have no task ID to find it by).
	now := s.cfg.Now()
	s.mu.Lock()
	s.ended = slices.DeleteFunc(s.ended, func(e liveJob) bool {
		return e.taskID == "" || now.After(e.until) || slices.ContainsFunc(h.Tasks, func(t domain.HistoryTask) bool {
			_, done := domain.LifetimeJobOf(t)
			return done && t.TaskID == e.taskID
		})
	})
	s.mu.Unlock()
	return added, nil
}

const (
	// historyLimit is how many jobs the printer's history holds.
	historyLimit = 50
	// fullHistory is how many new ones may mean that there were more: some of those
	// in the history can be the print in progress, or have no end.
	fullHistory = historyLimit * 4 / 5
)

// cover keeps since when every print is known. The history has the last ones
// only, so more prints than that which the daemon did not see leave a gap, and it
// is known again only since the end of it. The caller has recorded h. after is when
// the first print after such a gap began, 0 without one.
func (s *LifetimeService) cover(ctx context.Context, h *domain.History, after int64) error {
	if s.cfg.Coverage == nil {
		return nil
	}
	c, err := s.cfg.Coverage.StatsCoverage(ctx, s.cfg.PrinterID)
	if err != nil {
		return err
	}
	if !c.PrintsSince.IsZero() {
		if after <= c.PrintsSince.Unix() {
			return nil
		}
		return s.cfg.Coverage.SetPrintsSince(ctx, s.cfg.PrinterID, time.Unix(after, 0).UTC())
	}
	jobs, err := s.cfg.Store.LifetimeJobsEndedAfter(ctx, s.cfg.PrinterID, 0)
	if err != nil {
		return err
	}
	since := knownSince(jobs)
	if since.IsZero() { // not a single print has ended
		since = s.cfg.Now()
		for _, t := range h.Tasks {
			if t.BeginTime > 0 && time.Unix(t.BeginTime, 0).Before(since) {
				since = time.Unix(t.BeginTime, 0)
			}
		}
	}
	return s.cfg.Coverage.SetPrintsSince(ctx, s.cfg.PrinterID, since.UTC())
}

// knownSince is when the first print began after which none is missing in jobs,
// zero without jobs. They may be of before this was kept. A history that was full of
// new jobs when it was read may have lost some before them.
func knownSince(jobs []*domain.LifetimeJob) time.Time {
	if len(jobs) == 0 {
		return time.Time{}
	}
	jobs = slices.Clone(jobs)
	slices.SortStableFunc(jobs, func(a, b *domain.LifetimeJob) int { return a.RecordedAt.Compare(b.RecordedAt) })
	from := 0
	for i := 0; i < len(jobs); {
		n := i + 1 // those of one reading are recorded one right after the other
		for n < len(jobs) && jobs[n].RecordedAt.Sub(jobs[n-1].RecordedAt) < 2*time.Second {
			n++
		}
		if n-i >= fullHistory {
			from = i
		}
		i = n
	}
	first := slices.MinFunc(jobs[from:], func(a, b *domain.LifetimeJob) int { return cmp.Compare(a.BeginTime, b.BeginTime) })
	return time.Unix(first.BeginTime, 0)
}

// LiveRun is a print that runs, or has ended and is not recorded yet.
type LiveRun struct {
	// TaskID is the history's, and Name the file. Empty: not known.
	TaskID, Name string
	Begin, End   time.Time
	Running      bool
}

// Live returns the prints that the live figure counts beside the recorded ones.
func (s *LifetimeService) Live() []LiveRun {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LiveRun, 0, len(s.ended)+1)
	add := func(j liveJob) {
		r := LiveRun{TaskID: j.taskID, Name: j.file, End: j.endedAt, Running: j.endedAt.IsZero()}
		if r.Running {
			r.End = now
		}
		r.Begin = r.End.Add(-time.Duration(j.elapsed(now)) * time.Second)
		out = append(out, r)
	}
	for _, j := range s.ended {
		add(j)
	}
	if s.run != nil {
		add(*s.run)
	}
	return out
}

// setBegin records the start time of the print in progress, from its
// history entry. The Sync that read it checks the milestones next.
func (s *LifetimeService) setBegin(taskID string, begin int64) {
	if begin <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run != nil && s.run.taskID == taskID {
		s.run.begin = begin
	}
}

// CheckLive posts a milestone the live figure has passed, and hands the
// counter to the followers. The worker runs it on the status pushes while a
// print runs (at most every LiveCheck).
func (s *LifetimeService) CheckLive(ctx context.Context) error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	return s.check(ctx, false)
}

// check reads the counter, records a milestone it has reached (silent: the
// baseline was just set) and hands it to the followers; s.syncMu is held.
func (s *LifetimeService) check(ctx context.Context, silent bool) error {
	r, err := s.Report(ctx)
	if err != nil {
		return err
	}
	if err := s.milestone(ctx, r, silent); err != nil {
		return err
	}
	for _, f := range s.followers {
		if err := f(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// milestone records the highest multiple of the step the live figure has
// reached, if it is above the last one recorded, and posts it unless silent
// (the baseline was just set: that is a calibration, not progress).
func (s *LifetimeService) milestone(ctx context.Context, r *LifetimeReport, silent bool) error {
	step := s.cfg.MilestoneStepH
	if step <= 0 || !r.Set {
		return nil
	}
	reached := int(r.LiveS/3600) / step * step
	if reached <= 0 {
		return nil
	}
	last, err := s.cfg.Store.LatestLifetimeMilestone(ctx, s.cfg.PrinterID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		return err
	case reached <= last.Hours:
		return nil
	}
	m := domain.LifetimeMilestone{Hours: reached, TotalS: r.LiveS, Notified: !silent && s.cfg.Announce != nil}
	ok, err := s.cfg.Store.AddLifetimeMilestone(ctx, s.cfg.PrinterID, &m)
	if err != nil || !ok {
		return err
	}
	s.log.Info("lifetime: milestone reached", "hours", reached, "live_s", r.LiveS, "notified", m.Notified)
	if m.Notified {
		s.cfg.Announce(domain.Notification{
			Kind:     domain.NotifyPrintMilestone,
			Title:    "Print-time milestone",
			Message:  fmt.Sprintf("The printer has passed %d h of printing: %s in total.", reached, domain.FormatLifetime(r.LiveS)),
			Priority: 3, Tags: []string{"tada"},
		})
	}
	return nil
}

// LifetimeReport is the lifetime counter.
type LifetimeReport struct {
	// Set is false before the first baseline: there is no total then.
	Set bool
	// TotalS is BaselineS plus PrintsS: the figure the printer's screen
	// shows, which adds a print when it ends.
	TotalS int64
	// LiveS is TotalS plus InProgressS, the print in progress (and one that
	// has ended and is not recorded yet) at its elapsed time.
	LiveS       int64
	InProgressS int64
	BaselineS   int64
	// VerifiedAt is the time the baseline covers; SetAt when it was set.
	VerifiedAt time.Time
	SetAt      time.Time
	// Prints are the jobs that ended after VerifiedAt, oldest first, and
	// PrintsS their durations together.
	Prints  []domain.LifetimeJob
	PrintsS int64
	// StepH is the milestone step (0: none); NextMilestoneH the next
	// multiple of it above LiveS; LastMilestone the highest one recorded.
	StepH          int
	NextMilestoneH int
	LastMilestone  *domain.LifetimeMilestone
	// Calibrations are every baseline set, newest first.
	Calibrations []domain.LifetimeBaseline
}

// Report returns the counter as it stands in the store.
func (s *LifetimeService) Report(ctx context.Context) (*LifetimeReport, error) {
	out := &LifetimeReport{StepH: max(s.cfg.MilestoneStepH, 0)}
	last, err := s.cfg.Store.LatestLifetimeMilestone(ctx, s.cfg.PrinterID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		out.LastMilestone = last
	}
	b, err := s.cfg.Store.LatestLifetimeBaseline(ctx, s.cfg.PrinterID)
	if errors.Is(err, domain.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	jobs, err := s.cfg.Store.LifetimeJobsEndedAfter(ctx, s.cfg.PrinterID, b.VerifiedAt.Unix())
	if err != nil {
		return nil, err
	}
	out.Set, out.BaselineS, out.VerifiedAt, out.SetAt = true, b.Seconds, b.VerifiedAt, b.CreatedAt
	for _, j := range jobs {
		out.Prints = append(out.Prints, *j)
		out.PrintsS += j.DurationS
	}
	out.TotalS = out.BaselineS + out.PrintsS
	out.InProgressS = s.inProgress(out.Prints)
	out.LiveS = out.TotalS + out.InProgressS
	if out.StepH > 0 {
		out.NextMilestoneH = (int(out.LiveS/3600)/out.StepH + 1) * out.StepH
	}
	list, err := s.cfg.Store.ListLifetimeBaselines(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		out.Calibrations = append(out.Calibrations, *c)
	}
	return out, nil
}

// inProgress is the elapsed time of the print in progress and of the ended
// prints that are not recorded yet.
func (s *LifetimeService) inProgress(recorded []domain.LifetimeJob) int64 {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum int64
	if s.run != nil {
		sum += s.run.elapsed(now)
	}
	for _, e := range s.ended {
		if !slices.ContainsFunc(recorded, func(j domain.LifetimeJob) bool { return j.TaskID == e.taskID }) {
			sum += e.elapsed(now)
		}
	}
	return sum
}

// LifetimeSet is the result of setting the baseline.
type LifetimeSet struct {
	Report *LifetimeReport
	// BackfillErr is why the history could not be read just now (the printer
	// is not connected): the jobs are recorded when it is read next.
	BackfillErr error
	// Backfilled is how many jobs of the history were new to the store.
	Backfilled int
}

// Set records a new baseline: seconds as read off the printer's screen, at
// the time the reading covers (zero: now). It replaces the one in use; the
// earlier ones stay as the record of the calibrations. The history is read
// at once, so the jobs it still holds are recorded. A milestone the live
// figure is past now is recorded without a notification.
func (s *LifetimeService) Set(ctx context.Context, seconds int64, at time.Time) (*LifetimeSet, error) {
	now := s.cfg.Now()
	if seconds < 0 {
		return nil, domain.Invalidf("baseline %d s: want 0 or more", seconds)
	}
	if at.IsZero() {
		at = now
	}
	if at.After(now.Add(futureSlack)) {
		return nil, domain.Invalidf("verified at %s is in the future", at.Format(time.RFC3339))
	}
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	b := domain.LifetimeBaseline{Seconds: seconds, VerifiedAt: at.Truncate(time.Second)}
	if err := s.cfg.Store.AddLifetimeBaseline(ctx, s.cfg.PrinterID, &b); err != nil {
		return nil, err
	}
	s.log.Info("lifetime: baseline set", "baseline_s", seconds, "verified_at", b.VerifiedAt)
	out := &LifetimeSet{}
	out.Backfilled, out.BackfillErr = s.record(ctx)
	if out.BackfillErr != nil {
		s.log.Info("lifetime: the history could not be read for the backfill; it is read when the printer is connected", "error", out.BackfillErr)
	}
	if err := s.check(ctx, true); err != nil {
		return nil, err
	}
	r, err := s.Report(ctx)
	if err != nil {
		return nil, err
	}
	out.Report = r
	return out, nil
}

// FigureAt works out the live figure at a time in the past (at is not after
// now): what the screen showed then, plus the print running then at its
// elapsed time. It counts from the baseline whose reading is the latest at
// or before at, adding the recorded prints that ended between the two; at
// before every reading, it counts back from the earliest one, taking off the
// prints that ended between. A print that ran across at counts up to at. It
// is only as good as the record: a print that left the history before the
// daemon saw it is not in it. ErrNotFound before the first baseline.
func (s *LifetimeService) FigureAt(ctx context.Context, at time.Time) (int64, error) {
	list, err := s.cfg.Store.ListLifetimeBaselines(ctx, s.cfg.PrinterID)
	if err != nil {
		return 0, err
	}
	if len(list) == 0 {
		return 0, fmt.Errorf("lifetime baseline: %w", domain.ErrNotFound)
	}
	// The list is newest first: among readings that cover the same time,
	// the newest wins.
	var base *domain.LifetimeBaseline
	for _, b := range list {
		if !b.VerifiedAt.After(at) && (base == nil || b.VerifiedAt.After(base.VerifiedAt)) {
			base = b
		}
	}
	forward := base != nil
	if !forward {
		for _, b := range list {
			if base == nil || b.VerifiedAt.Before(base.VerifiedAt) {
				base = b
			}
		}
	}
	atS, v := at.Unix(), base.VerifiedAt.Unix()
	jobs, err := s.cfg.Store.LifetimeJobsEndedAfter(ctx, s.cfg.PrinterID, min(atS, v))
	if err != nil {
		return 0, err
	}
	figure := base.Seconds
	for _, j := range jobs {
		switch {
		case forward && j.EndTime <= atS:
			figure += j.DurationS
		case !forward && j.EndTime <= v:
			figure -= j.DurationS
		}
		if j.BeginTime < atS && j.EndTime > atS {
			figure += atS - j.BeginTime
		}
	}
	// The print in progress, and prints that ended and are not recorded yet.
	now := s.cfg.Now()
	s.mu.Lock()
	live := append([]liveJob(nil), s.ended...)
	if s.run != nil {
		live = append(live, *s.run)
	}
	s.mu.Unlock()
	for _, e := range live {
		if e.begin <= 0 || e.begin >= atS || slices.ContainsFunc(jobs, func(j *domain.LifetimeJob) bool { return j.TaskID == e.taskID }) {
			continue
		}
		end := now
		if !e.endedAt.IsZero() {
			end = e.endedAt
		}
		switch {
		case end.Unix() > atS:
			figure += atS - e.begin
		case forward && end.Unix() > v:
			figure += end.Unix() - e.begin
		}
	}
	return max(figure, 0), nil
}
