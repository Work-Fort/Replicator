package service

import (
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

// SpoolLevels is what the jam fallback needs of the spool
// tracking: the slots' tallies, and a way to mark a spool as run out.
type SpoolLevels interface {
	Level(ctx context.Context, canvasID, trayID int) (domain.SpoolLevel, error)
	MarkFinished(ctx context.Context, canvasID, trayID int) error
	// Canvas is the Canvas as the tracking last knew it, nil before that.
	Canvas() *domain.CanvasInfo
}

// PrintResumer resumes a paused print.
type PrintResumer interface {
	ResumePrint(ctx context.Context) error
}

// FilamentLoader loads filament from a Canvas slot into the toolhead.
type FilamentLoader interface {
	LoadFilament(ctx context.Context, canvasID, trayID int) error
}

// JamFallbackConfig configures a JamFallbackService. Every port is required
// to run it (Observe, Run, Handle). Outlook, which only reports, takes no
// more than Store and Spools.
type JamFallbackConfig struct {
	// Enabled turns the automation on. Off, the service watches and sends
	// nothing to the printer.
	Enabled bool
	// MarginPct is how close to its capacity the active spool's tally must
	// be, in percent of the capacity.
	MarginPct float64
	// Exceptions are the exception codes whose pause sets the fallback off.
	Exceptions []int

	Store domain.JamFallbackStore
	// PrinterID is the printer whose fallbacks these are. Required.
	PrinterID string
	Spools    SpoolLevels
	Status    domain.StatusReader
	Canvas    domain.CanvasReader
	Filament  FilamentLoader
	Prints    PrintResumer
	// Announce, if set, takes the service's notifications.
	Announce func(domain.Notification)
	// Logger defaults to discard.
	Logger *slog.Logger

	// PauseWindow is how long after a watched exception is raised the print
	// may take to show as paused (default 2 min). PauseGrace is how long
	// after a pause began an exception may be raised and still count as
	// its cause (default 5 s): the printer may report the two in either
	// order, but an exception raised later in a pause is not why it began.
	PauseWindow, PauseGrace time.Duration
	// SettleTimeout is how long the printer may take to show a step's
	// result once the step's command was answered: the new spool loaded and
	// the print still paused; the print running (default 2 min).
	SettleTimeout time.Duration
	// Now and After are the clock (for tests).
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
}

// JamFallbackService is the jam change fallback ("jam fallback" for short).
// At a spool's end the filament has a kink. Usually the printer pulls the
// kink through the PTFE tube, the Canvas sees the slot run out and its own
// auto-refill switches to the next spool: a clean run-out, which the
// fallback leaves alone. Sometimes the kink jams instead: the end of the
// filament will not feed, the printer pauses with an extrusion exception
// (1263), and the Canvas still shows the slot as loaded, so its auto-refill
// does not switch. Only then does the fallback step in, doing what a person
// would at the printer's screen: it loads the filament from another slot
// that holds the same filament, and resumes the print.
//
// It is a state machine per pause (domain.ConfigureJamFallbackMachine),
// driven by the status stream on a worker of its own (Run), and it sends the
// printer at most one load and one resume per pause. It does nothing unless
// all of this holds:
//
//   - it is enabled;
//   - a watched exception was raised (not merely still listed) while the
//     print was running, or within PauseGrace of the pause;
//   - the print that paused was seen running just before;
//   - the print then shows as paused, and a status read from the printer
//     for the purpose shows it paused, on the same job, with the exception
//     listed;
//   - the active spool's tally is within the margin of its capacity;
//   - another slot holds a spool of the same material and colour that is
//     ready.
//
// A pause without such an exception (the operator's) is never acted on, nor
// is one that was already there when the daemon connected. When a condition
// is not met, or a step fails or does not show its result, the service stops
// there, records why and says so; nothing more is sent to the printer.
//
// The status-only daemon does not run it: it is wired to no status stream
// and is given no port that commands the printer (see NewJamFallbackReport).
type JamFallbackService struct {
	cfg JamFallbackConfig
	log *slog.Logger
	q   *statusQueue

	// The worker's own state (Handle).
	watch       domain.ExceptionWatch
	primed      bool      // a status was seen on this connection
	pausedSince time.Time // when the current pause was first seen; zero while not paused
	handled     bool      // the current pause was dealt with: once only
	latched     int       // the watched exception that was raised, 0 if none
	latchedAt   time.Time
	// runningJob is the print that was last seen running (printing and not
	// paused), "" if the printer was last seen doing something else.
	runningJob string
	// spent: a fallback was run. Until the print is seen running again, or
	// over, nothing sets off another: whatever the printer reports while it
	// sits in that pause (states it passes through, exceptions a failed
	// load raises) belongs to the pause that was dealt with.
	spent bool

	mu      sync.Mutex
	current *domain.JamFallback // the fallback in progress, for Outlook
}

// NewJamFallbackService returns a JamFallbackService for cfg.
func NewJamFallbackService(cfg JamFallbackConfig) *JamFallbackService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.PauseWindow <= 0 {
		cfg.PauseWindow = 2 * time.Minute
	}
	if cfg.PauseGrace <= 0 {
		cfg.PauseGrace = 5 * time.Second
	}
	if cfg.SettleTimeout <= 0 {
		cfg.SettleTimeout = 2 * time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	return &JamFallbackService{cfg: cfg, log: cfg.Logger, q: newStatusQueue()}
}

// NewJamFallbackReport returns a JamFallbackService that only reports
// (Outlook): the automation is off, and it holds nothing it could read the
// printer's status from or command the printer with.
func NewJamFallbackReport(store domain.JamFallbackStore, printerID string, spools SpoolLevels, marginPct float64, exceptions []int) *JamFallbackService {
	return NewJamFallbackService(JamFallbackConfig{Store: store, PrinterID: printerID, Spools: spools, MarginPct: marginPct, Exceptions: exceptions})
}

// Observe queues one merged status for the worker.
func (s *JamFallbackService) Observe(st *domain.Status) {
	if st != nil {
		s.q.push(st)
	}
}

// Reset makes the next status a baseline again, as after a reconnect: what
// happened while the connection was down is not acted on.
func (s *JamFallbackService) Reset() { s.q.push(nil) }

// Run handles every observed status until ctx is done. First it closes a
// fallback that an earlier run of the daemon left in the middle.
func (s *JamFallbackService) Run(ctx context.Context) {
	if err := s.Recover(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("jam fallback: closing the fallback an earlier run left open failed", "error", err)
	}
	for {
		st, ok := s.q.next(ctx, nil)
		if !ok {
			return
		}
		s.Handle(ctx, st)
	}
}

// Recover closes a fallback that was in progress when the daemon last
// stopped: it failed, as far as anyone can tell, and is never taken up
// again.
func (s *JamFallbackService) Recover(ctx context.Context) error {
	c, err := s.cfg.Store.LatestJamFallback(ctx, s.cfg.PrinterID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.State.Terminal() {
		return nil
	}
	run := s.machine(c)
	run.fail(ctx, "failed", fmt.Sprintf("the daemon stopped while the fallback was %s; check the printer", c.State))
	return nil
}

func (s *JamFallbackService) watched(code int) bool { return slices.Contains(s.cfg.Exceptions, code) }

// Handle takes one status (nil: a reset) and, when it shows a pause the
// automation is for, runs the fallback to its end. Run calls it for every
// status, in order; it returns when the fallback is over.
func (s *JamFallbackService) Handle(ctx context.Context, st *domain.Status) {
	trigger, code := s.track(st)
	if !trigger {
		return
	}
	s.handled = true
	if !s.cfg.Enabled {
		s.log.Info("jam fallback: the print paused on a watched exception; the jam fallback is off", "exception", code)
		return
	}
	s.spent = true
	s.fallback(ctx, st, code)
}

// track follows the stream: which exceptions are raised, and whether the
// print is paused. It reports the one moment per pause at which a fallback is
// due, with the exception that caused the pause.
func (s *JamFallbackService) track(st *domain.Status) (trigger bool, code int) {
	if st == nil {
		s.watch.Reset()
		s.primed, s.latched, s.handled, s.pausedSince, s.runningJob = false, 0, false, time.Time{}, ""
		return false, 0
	}
	now := s.cfg.Now()
	raised := s.watch.Observe(st)
	first := !s.primed
	s.primed = true
	if s.spent {
		sub := st.MachineStatus.SubStatus
		running := st.MachineStatus.Status == domain.StatePrinting && (sub == domain.SubPrinting || sub == domain.SubResumed)
		if !running && !printEnded(st) {
			return false, 0
		}
		s.spent = false
	}

	if !st.Paused() {
		s.pausedSince, s.handled = time.Time{}, false
		s.runningJob = ""
		if st.MachineStatus.Status == domain.StatePrinting {
			s.runningJob = st.Job()
		}
		for _, c := range raised {
			if s.watched(c) {
				s.latched, s.latchedAt = c, now
			}
		}
		// A raised exception waits for its pause only so long, and only
		// while the print is there.
		if s.latched != 0 && (st.MachineStatus.Status != domain.StatePrinting || now.Sub(s.latchedAt) > s.cfg.PauseWindow) {
			s.latched = 0
		}
		return false, 0
	}

	began := s.pausedSince.IsZero()
	if began {
		s.pausedSince = now
		// A pause that is already there on the first status is not ours:
		// nobody saw what led to it. Nor is the pause of a print that was
		// not seen running just before.
		s.handled = first || s.runningJob == "" || s.runningJob != st.Job()
	}
	for _, c := range raised {
		if !s.watched(c) || s.handled {
			continue
		}
		if now.Sub(s.pausedSince) > s.cfg.PauseGrace {
			// Raised well into a pause: the pause began for another reason
			// (the operator's, most likely, and what they are doing at the
			// printer raised this).
			s.handled = true
			s.log.Info("jam fallback: not attempted; the exception was raised during a pause that had begun before it", "exception", c)
			if s.cfg.Enabled {
				s.announce("Jam fallback not attempted", fmt.Sprintf(
					"%s (code %d) was raised while the print was already paused, so the pause is not taken as a jam at the end of a spool.",
					domain.ExceptionName(c), c), 4, "warning")
			}
			return false, 0
		}
		s.latched, s.latchedAt = c, now
	}
	if s.handled || s.latched == 0 {
		return false, 0
	}
	code, s.latched = s.latched, 0
	return true, code
}

func (s *JamFallbackService) announce(title, msg string, priority int, tags ...string) {
	if s.cfg.Announce != nil {
		s.cfg.Announce(domain.Notification{Title: title, Message: msg, Priority: priority, Tags: tags})
	}
}

// fallbackRun is one fallback on its way through the state machine.
type fallbackRun struct {
	s   *JamFallbackService
	rec *domain.JamFallback
	// fire moves the machine; it fails when the machine does not permit
	// the trigger or a guard says no.
	fire func(ctx context.Context, trigger domain.FallbackTrigger, args ...any) error
}

// machine connects a fallback's record to its state machine.
func (s *JamFallbackService) machine(rec *domain.JamFallback) *fallbackRun {
	sm := domain.ConfigureJamFallbackMachine(
		s.cfg.Store.JamFallbackStateAccessor(s.cfg.PrinterID, rec.ID),
		s.cfg.Store.JamFallbackStateMutator(s.cfg.PrinterID, rec.ID),
		func(ctx context.Context, from, to domain.FallbackState, trigger domain.FallbackTrigger) {
			rec.State = to
			s.log.Debug("jam fallback: transition", "id", rec.ID, "from", from.String(), "to", to.String(), "trigger", trigger.String())
			if err := s.cfg.Store.LogTransition(ctx, s.cfg.PrinterID, "spool_change", rec.ID, from, to, trigger, domain.DaemonActor); err != nil {
				s.log.Warn("jam fallback: logging a transition failed", "error", err)
			}
		})
	return &fallbackRun{s: s, rec: rec, fire: func(ctx context.Context, trigger domain.FallbackTrigger, args ...any) error {
		return sm.FireCtx(ctx, trigger, args...)
	}}
}

// fail ends the fallback: it is recorded with its reason and told, and
// nothing more is sent to the printer. outcome is "not attempted" (no
// command was sent) or "failed".
func (r *fallbackRun) fail(ctx context.Context, outcome, reason string) {
	s := r.s
	// The record must reach the store even if ctx is just being cancelled.
	ctx = context.WithoutCancel(ctx)
	r.rec.Reason = reason
	if err := s.cfg.Store.UpdateJamFallback(ctx, s.cfg.PrinterID, r.rec); err != nil {
		s.log.Warn("jam fallback: recording the reason failed", "error", err)
	}
	if err := r.fire(ctx, domain.TriggerFail); err != nil {
		s.log.Warn("jam fallback: recording the failure failed", "error", err)
	}
	s.log.Warn("jam fallback: "+outcome, "id", r.rec.ID, "reason", reason)
	s.announce("Jam fallback "+outcome, reason+" Nothing more was sent to the printer.", 5, "warning")
}

// traceStatus logs what a status says, at debug level: the first real jam
// fallback is checked against this trace.
func (s *JamFallbackService) traceStatus(step string, st *domain.Status, cv *domain.CanvasInfo) {
	if st == nil {
		return
	}
	args := []any{"step", step, "state", int(st.MachineStatus.Status), "sub_status", st.MachineStatus.SubStatus,
		"reason_code", st.MachineStatus.SubStatusReasonCode, "progress", st.MachineStatus.Progress,
		"exceptions", st.ExceptionCodes(), "job", st.Job(),
		"nozzle", st.Extruder.Temperature, "nozzle_target", st.Extruder.Target}
	if cv == nil {
		cv = st.CanvasInfo
	}
	if cv != nil {
		trays := map[int]int{}
		for _, c := range cv.CanvasList {
			for _, t := range c.TrayList {
				trays[t.TrayID] = t.Status
			}
		}
		args = append(args, "active_tray", cv.ActiveTrayID, "tray_status", fmt.Sprint(trays), "auto_refill", cv.AutoRefill)
	}
	s.log.Debug("jam fallback: printer status", args...)
}

// fallback runs one fallback from the pause to its end.
func (s *JamFallbackService) fallback(ctx context.Context, seen *domain.Status, code int) {
	job := seen.Job()
	rec := &domain.JamFallback{Job: job, Exception: code, FromTray: -1, ToTray: -1, State: domain.FallbackIdle}
	if err := s.cfg.Store.CreateJamFallback(ctx, s.cfg.PrinterID, rec); err != nil {
		// Without a record there is no state, and without state no fallback.
		s.log.Error("jam fallback: not attempted; recording it failed", "error", err)
		s.announce("Jam fallback not attempted", "The fallback could not be recorded in the daemon's database. Nothing was sent to the printer.", 5, "warning")
		return
	}
	s.setCurrent(rec)
	defer s.setCurrent(nil)
	run := s.machine(rec)
	what := fmt.Sprintf("%s (code %d)", domain.ExceptionName(code), code)
	s.log.Info("jam fallback: the print paused on a watched exception", "id", rec.ID, "exception", code, "job", job)
	s.traceStatus("pause observed", seen, nil)

	// idle -> paused: the printer itself must say, now, that the print is
	// paused, on this job, with the exception listed.
	st, err := s.cfg.Status.Status(ctx)
	if err != nil {
		run.fail(ctx, "not attempted", "Reading the printer's status failed: "+domain.PublicMessage(err)+".")
		return
	}
	s.traceStatus("before the load", st, nil)
	switch {
	case !st.Paused():
		run.fail(ctx, "not attempted", fmt.Sprintf("The print is no longer paused (printer %s, %s).", st.MachineStatus.Status, subName(st)))
		return
	case st.Job() != job:
		run.fail(ctx, "not attempted", "The printer shows another print than the one that paused.")
		return
	case !slices.Contains(st.ExceptionCodes(), code):
		run.fail(ctx, "not attempted", fmt.Sprintf("The printer no longer lists %s.", what))
		return
	}
	if err := run.fire(ctx, domain.TriggerPaused, st); err != nil {
		run.fail(ctx, "not attempted", "The print is not paused.")
		return
	}

	// The decision: is the active spool at its end, and is there another?
	cv, err := s.cfg.Canvas.CanvasStatus(ctx)
	if err != nil {
		run.fail(ctx, "not attempted", "Reading the Canvas failed: "+domain.PublicMessage(err)+".")
		return
	}
	s.traceStatus("canvas before the load", st, cv)
	var levelErr error
	plan := domain.PlanJamFallback(cv, func(canvasID, trayID int) domain.SpoolLevel {
		l, err := s.cfg.Spools.Level(ctx, canvasID, trayID)
		if err != nil {
			levelErr = err
		}
		return l
	}, s.cfg.MarginPct)
	if levelErr != nil {
		run.fail(ctx, "not attempted", "Reading the spool tallies failed.")
		s.log.Error("jam fallback: reading the tallies failed", "error", levelErr)
		return
	}
	rec.CanvasID, rec.FromTray, rec.ToTray = plan.CanvasID, plan.From.TrayID, plan.To.TrayID
	rec.UsedG, rec.CapacityG = plan.Level.UsedG, plan.Level.CapacityG
	if err := s.cfg.Store.UpdateJamFallback(ctx, s.cfg.PrinterID, rec); err != nil {
		run.fail(ctx, "not attempted", "The fallback could not be recorded in the daemon's database.")
		return
	}
	if !plan.OK() {
		run.fail(ctx, "not attempted", fmt.Sprintf("The print paused on %s, but %s.", what, plan.Refusal))
		return
	}
	from, to := plan.From.SpoolNumber(), plan.To.SpoolNumber()

	// paused -> loading. The guard checks the plan and the status again.
	if err := run.fire(ctx, domain.TriggerLoad, plan, st); err != nil {
		run.fail(ctx, "not attempted", "The print is not paused.")
		return
	}
	s.log.Info("jam fallback: loading", "id", rec.ID, "from_spool", from, "to_spool", to, "used_g", plan.Level.UsedG, "capacity_g", plan.Level.CapacityG)
	s.announce(fmt.Sprintf("Jam fallback: loading Spool %d", to), fmt.Sprintf(
		"The print paused on %s: the end of Spool %d jammed instead of running out (%.0f of %.0f g used by its tally), so the printer did not switch spools itself. Loading Spool %d (%s %s).",
		what, from, plan.Level.UsedG, plan.Level.CapacityG, to, plan.To.FilamentType, plan.To.FilamentColor), 4, "arrows_counterclockwise")
	if err := s.cfg.Filament.LoadFilament(ctx, plan.CanvasID, plan.To.TrayID); err != nil {
		s.log.Warn("jam fallback: the load failed", "id", rec.ID, "error", err)
		run.fail(ctx, "failed", fmt.Sprintf("Loading Spool %d failed: %s.", to, domain.PublicMessage(err)))
		return
	}
	s.log.Debug("jam fallback: the printer answered the load", "id", rec.ID)

	// loading -> resuming: the printer must show the new spool loaded and
	// the print still paused.
	loaded, ok := s.settle(ctx, "after the load", func(st *domain.Status, cv *domain.CanvasInfo) bool {
		return st.Paused() && st.Job() == job && trayLoaded(cv, plan.CanvasID, plan.To.TrayID)
	})
	if !ok {
		run.fail(ctx, "failed", fmt.Sprintf(
			"The printer answered the load of Spool %d, but did not then show the print paused with that spool loaded (printer %s).",
			to, describeState(loaded)))
		return
	}
	// The old spool is out of the toolhead whatever happens next.
	if err := s.cfg.Spools.MarkFinished(ctx, plan.CanvasID, plan.From.TrayID); err != nil {
		s.log.Warn("jam fallback: marking the old spool as finished failed", "error", err)
	}
	if err := run.fire(ctx, domain.TriggerLoaded, loaded); err != nil {
		run.fail(ctx, "failed", "The print is not paused any more; it was not resumed.")
		return
	}
	if err := s.cfg.Prints.ResumePrint(ctx); err != nil {
		s.log.Warn("jam fallback: the resume failed", "id", rec.ID, "error", err)
		run.fail(ctx, "failed", fmt.Sprintf("Spool %d is loaded, but resuming the print failed: %s.", to, domain.PublicMessage(err)))
		return
	}

	// resuming -> done: the print must show as running.
	running, ok := s.settle(ctx, "after the resume", func(st *domain.Status, _ *domain.CanvasInfo) bool {
		sub := st.MachineStatus.SubStatus
		return st.MachineStatus.Status == domain.StatePrinting && !st.Paused() && sub != domain.SubPausing
	})
	if !ok {
		run.fail(ctx, "failed", fmt.Sprintf("Spool %d is loaded and the resume was sent, but the print did not show as running (printer %s).", to, describeState(running)))
		return
	}
	if err := run.fire(ctx, domain.TriggerResumed); err != nil {
		s.log.Warn("jam fallback: recording the end failed", "error", err)
	}
	s.log.Info("jam fallback: done", "id", rec.ID, "from_spool", from, "to_spool", to)
	s.announce("Jam fallback done", fmt.Sprintf(
		"Spool %d → Spool %d: the print is running again after the jam. Spool %d is marked as finished at %.0f of %.0f g used by its tally.",
		from, to, from, plan.Level.UsedG, plan.Level.CapacityG), 3, "white_check_mark")
}

func subName(st *domain.Status) string {
	if n := domain.SubStateName(st.MachineStatus.Status, st.MachineStatus.SubStatus); n != "" {
		return n
	}
	return fmt.Sprintf("sub-status %d", st.MachineStatus.SubStatus)
}

func describeState(st *domain.Status) string {
	if st == nil {
		return "status unknown"
	}
	return st.MachineStatus.Status.String() + ", " + subName(st)
}

// trayLoaded reports whether the Canvas shows the slot's filament in the
// toolhead.
func trayLoaded(cv *domain.CanvasInfo, canvasID, trayID int) bool {
	if cv == nil {
		return false
	}
	for _, c := range cv.CanvasList {
		if c.CanvasID != canvasID {
			continue
		}
		for _, t := range c.TrayList {
			if t.TrayID == trayID {
				return t.Status == domain.TrayLoaded
			}
		}
	}
	return false
}

// settle waits until the printer shows what a step should lead to. It asks
// the printer once, then follows the status stream, for SettleTimeout at
// most. It returns the status that showed it, or the last one seen and
// false.
func (s *JamFallbackService) settle(ctx context.Context, step string, shown func(*domain.Status, *domain.CanvasInfo) bool) (*domain.Status, bool) {
	var last *domain.Status
	var cv *domain.CanvasInfo
	if st, err := s.cfg.Status.Status(ctx); err == nil {
		last = st
		if c, err := s.cfg.Canvas.CanvasStatus(ctx); err == nil {
			cv = c
		} else {
			cv = st.CanvasInfo
		}
		s.traceStatus(step, st, cv)
		if shown(st, cv) {
			return st, true
		}
	} else {
		s.log.Debug("jam fallback: reading the status failed", "step", step, "error", err)
	}
	timeout := s.cfg.After(s.cfg.SettleTimeout)
	stop, done := make(chan struct{}), make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-timeout:
			close(stop)
		case <-done:
		}
	}()
	for {
		st, ok := s.q.next(ctx, stop)
		if !ok {
			return last, false
		}
		// The stream goes on being followed, so that what is listed and
		// what is paused is known when the fallback is over.
		s.track(st)
		if st == nil {
			continue
		}
		last = st
		if st.CanvasInfo != nil {
			cv = st.CanvasInfo
		}
		s.traceStatus(step, st, cv)
		if shown(st, cv) {
			return st, true
		}
	}
}

func (s *JamFallbackService) setCurrent(c *domain.JamFallback) {
	s.mu.Lock()
	s.current = c
	s.mu.Unlock()
}

// FallbackOutlook says what the automation would do, and what it did last.
type FallbackOutlook struct {
	Enabled    bool
	MarginPct  float64
	Exceptions []int
	// Armed: if the print paused on a watched exception now, the active
	// spool would be changed for ToSpool by the fallback. Otherwise Reason says why not.
	Armed bool
	// FromSpool is the active spool, ToSpool the one it would change to;
	// 1-based, 0 if none.
	FromSpool int
	ToSpool   int
	// Backups are the spools (1-based, lowest first) the fallback could load
	// for the active spool, by the same rule that picks ToSpool, whether or
	// not it is armed. Empty if none or no spool is active.
	Backups []int
	Reason  string
	// InProgress is the state of a fallback that is running now, "" if none.
	InProgress string
	// Last is the last fallback that was looked at, nil if none.
	Last *domain.JamFallback
}

// Outlook reports whether the automation is armed for the active spool, the
// spool it would change to, and the last fallback.
func (s *JamFallbackService) Outlook(ctx context.Context) (*FallbackOutlook, error) {
	out := &FallbackOutlook{Enabled: s.cfg.Enabled, MarginPct: s.cfg.MarginPct, Exceptions: slices.Clone(s.cfg.Exceptions)}
	last, err := s.cfg.Store.LatestJamFallback(ctx, s.cfg.PrinterID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	out.Last = last
	s.mu.Lock()
	if s.current != nil {
		out.InProgress = s.current.State.String()
	}
	s.mu.Unlock()

	cv := s.cfg.Spools.Canvas()
	if cv == nil {
		out.Reason = "the Canvas's state is not known yet (no status from the printer, or the Canvas could not be read)"
		if !s.cfg.Enabled {
			out.Reason = "the jam fallback is off"
		}
		return out, nil
	}
	var levelErr error
	plan := domain.PlanJamFallback(cv, func(canvasID, trayID int) domain.SpoolLevel {
		l, err := s.cfg.Spools.Level(ctx, canvasID, trayID)
		if err != nil {
			levelErr = err
		}
		return l
	}, s.cfg.MarginPct)
	if levelErr != nil {
		return nil, levelErr
	}
	if plan.From.TrayID >= 0 {
		out.FromSpool = plan.From.SpoolNumber()
	}
	if plan.To.TrayID >= 0 {
		out.ToSpool = plan.To.SpoolNumber()
	}
	for _, t := range plan.Backups {
		out.Backups = append(out.Backups, t.SpoolNumber())
	}
	switch {
	case !s.cfg.Enabled:
		out.Reason = "the jam fallback is off"
	case !plan.OK():
		out.Reason = plan.Refusal
	default:
		out.Armed = true
	}
	return out, nil
}
