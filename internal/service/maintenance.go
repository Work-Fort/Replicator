package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// MaxMaintenanceNote is the longest note a service takes, in bytes.
const MaxMaintenanceNote = 1000

// LifetimeFigures is what the maintenance reminder reads of the lifetime
// counter: the counter now, and the live figure at a time in the past.
type LifetimeFigures interface {
	Report(ctx context.Context) (*LifetimeReport, error)
	FigureAt(ctx context.Context, at time.Time) (int64, error)
}

// MaintenanceConfig configures a MaintenanceService. Store and Lifetime are
// required. The interval is not configured here: it is in the store, set
// with SetInterval.
type MaintenanceConfig struct {
	Store domain.MaintenanceStore
	// PrinterID is the printer whose records these are. Required.
	PrinterID string
	Lifetime  LifetimeFigures
	// Announce, if set, takes the "maintenance due" notifications.
	Announce func(domain.Notification)
	// Now defaults to time.Now; Location (for the dates in the
	// notifications) to time.Local.
	Now      func() time.Time
	Location *time.Location
	// Logger defaults to discard.
	Logger *slog.Logger
}

// MaintenanceService is the maintenance reminder. The printer is serviced
// at fixed marks of its lifetime print time: every multiple of the interval.
// A service is recorded with the lifetime figure at that moment and covers
// every mark at or below it; the next mark above it is due. Before the first
// service, the next mark above the live figure is due. When the live figure
// reaches a due mark it posts "Maintenance due" once: each mark is recorded
// in the store, with the service in use, before it is posted, so a restart
// does not post it again.
// While no service covers it, each further mark is posted too. Recording a
// service clears the due state.
//
// There is no grace margin: a service a little before a mark does not cover
// it. The interval and the services are the user's, in the store.
//
// It follows the lifetime counter (LifetimeService.Follow): Check runs each
// time the live figure is checked.
type MaintenanceService struct {
	cfg MaintenanceConfig
	log *slog.Logger
	// mu makes a check, a change of the interval and the recording of a
	// service one step each.
	mu sync.Mutex
}

// NewMaintenanceService returns a MaintenanceService over cfg's ports.
func NewMaintenanceService(cfg MaintenanceConfig) *MaintenanceService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	return &MaintenanceService{cfg: cfg, log: cfg.Logger}
}

// MaintenanceReport is the reminder as it stands.
type MaintenanceReport struct {
	// IntervalH is the hours between the marks; 0: the reminder is off
	// (also before one is set: IntervalSetAt is zero then).
	IntervalH     int
	IntervalSetAt time.Time
	// LifetimeSet is false before the lifetime counter's first baseline:
	// nothing is due or posted then. LiveS is the live figure.
	LifetimeSet bool
	LiveS       int64
	// Last is the service in use (the newest recorded); nil before the
	// first.
	Last *domain.MaintenanceRecord
	// SinceS is the printing since Last (LiveS minus its figure, not below
	// 0).
	SinceS int64
	// DueAtH is the mark due next, in hours; LeftS how far the live figure
	// is from it (0 or less: due). Both 0 with the reminder off or the
	// lifetime counter not set.
	DueAtH int
	LeftS  int64
	// Due says the mark is reached and no service covers it.
	Due bool
	// FirstReminder and LastReminder are the lowest and the highest mark
	// recorded for Last (or, before the first service, for none); nil if
	// none.
	FirstReminder, LastReminder *domain.MaintenanceReminder
	// Records are every service, newest recorded first.
	Records []domain.MaintenanceRecord
	// Routine is the most recent routine entry of each task (the log is
	// separate from the services and never affects the reminder), newest
	// first, with the printing since each.
	Routine []RoutineLast
}

// RoutineLast is the most recent routine entry of a task and the printing
// since it.
type RoutineLast struct {
	Entry domain.MaintenanceLogEntry
	// SinceS is the live figure minus the entry's (not below 0); 0 while
	// the lifetime counter is not set.
	SinceS int64
}

// Report returns the reminder as it stands.
func (s *MaintenanceService) Report(ctx context.Context) (*MaintenanceReport, error) {
	lt, err := s.cfg.Lifetime.Report(ctx)
	if err != nil {
		return nil, err
	}
	return s.report(ctx, lt)
}

// nextMark is the lowest multiple of step (hours) above seconds.
func nextMark(seconds int64, step int) int {
	return (int(max(seconds, 0)/3600)/step + 1) * step
}

func (s *MaintenanceService) report(ctx context.Context, lt *LifetimeReport) (*MaintenanceReport, error) {
	out := &MaintenanceReport{LifetimeSet: lt.Set, LiveS: lt.LiveS}
	iv, err := s.cfg.Store.LatestMaintenanceInterval(ctx, s.cfg.PrinterID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		out.IntervalH, out.IntervalSetAt = max(iv.Hours, 0), iv.SetAt
	}
	list, err := s.cfg.Store.ListMaintenanceRecords(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	for _, r := range list {
		out.Records = append(out.Records, *r)
	}
	if len(list) > 0 {
		out.Last = list[0]
		if lt.Set {
			out.SinceS = max(lt.LiveS-out.Last.LifetimeS, 0)
		}
	}
	routine, err := s.cfg.Store.ListMaintenanceLog(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	out.Routine = latestPerTask(routine, lt)
	var recordID int64
	if out.Last != nil {
		recordID = out.Last.ID
	}
	lo, hi, err := s.cfg.Store.MaintenanceReminders(ctx, s.cfg.PrinterID, recordID)
	switch {
	case errors.Is(err, domain.ErrNotFound):
	case err != nil:
		return nil, err
	default:
		out.FirstReminder, out.LastReminder = lo, hi
	}
	step := out.IntervalH
	if step <= 0 || !lt.Set {
		return out, nil
	}
	switch {
	case out.Last != nil:
		out.DueAtH = nextMark(out.Last.LifetimeS, step)
	case out.FirstReminder != nil:
		// The mark the reminder started from (see check).
		out.DueAtH = nextMark(int64(out.FirstReminder.MarkH)*3600, step)
	default:
		out.DueAtH = nextMark(lt.LiveS, step)
	}
	out.LeftS = int64(out.DueAtH)*3600 - lt.LiveS
	out.Due = out.LeftS <= 0
	return out, nil
}

// Check posts "Maintenance due" when the live figure has reached a mark
// that is due and above the highest one recorded for the service in use. Nothing is posted with the
// reminder off or before the lifetime counter is set. Before the first
// service, the first check records the mark the live figure is already at
// (without a post) to start from. LifetimeService calls it with the counter
// each time it checks the live figure.
func (s *MaintenanceService) Check(ctx context.Context, lt *LifetimeReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.check(ctx, lt)
}

// check is Check with s.mu held.
func (s *MaintenanceService) check(ctx context.Context, lt *LifetimeReport) error {
	r, err := s.report(ctx, lt)
	if err != nil || r.IntervalH <= 0 || !lt.Set {
		return err
	}
	reached := int(max(lt.LiveS, 0)/3600) / r.IntervalH * r.IntervalH
	if r.Last == nil && r.FirstReminder == nil {
		m := domain.MaintenanceReminder{MarkH: reached, LifetimeS: lt.LiveS}
		if _, err := s.cfg.Store.AddMaintenanceReminder(ctx, s.cfg.PrinterID, &m); err != nil {
			return err
		}
		s.log.Info("maintenance: no service recorded; counting from the mark reached", "mark_h", reached, "live_s", lt.LiveS)
		return nil
	}
	if !r.Due || (r.LastReminder != nil && reached <= r.LastReminder.MarkH) {
		return nil
	}
	m := domain.MaintenanceReminder{MarkH: reached, LifetimeS: lt.LiveS, Notified: s.cfg.Announce != nil}
	if r.Last != nil {
		m.RecordID = r.Last.ID
	}
	ok, err := s.cfg.Store.AddMaintenanceReminder(ctx, s.cfg.PrinterID, &m)
	if err != nil || !ok {
		return err
	}
	s.log.Info("maintenance: due", "mark_h", reached, "live_s", lt.LiveS, "notified", m.Notified)
	if m.Notified {
		s.cfg.Announce(domain.Notification{
			Kind:     domain.NotifyMaintenanceDue,
			Title:    "Maintenance due",
			Message:  MaintenanceDueMessage(reached, r.Last, s.cfg.Location),
			Priority: 4, Tags: []string{"wrench"},
		})
	}
	return nil
}

// MaintenanceDueMessage is the text of the "Maintenance due" notification:
//
//	Maintenance due: the printer has reached 300 h of printing (last service at 230 h on 2025-06-01).
func MaintenanceDueMessage(markH int, last *domain.MaintenanceRecord, loc *time.Location) string {
	if last == nil {
		return fmt.Sprintf("Maintenance due: the printer has reached %d h of printing (no service recorded).", markH)
	}
	return fmt.Sprintf("Maintenance due: the printer has reached %d h of printing (last service at %d h on %s).",
		markH, last.LifetimeS/3600, last.DoneAt.In(loc).Format("2006-01-02"))
}

// SetInterval sets the hours between the marks; 0 turns the reminder off.
// The earlier settings are kept. A mark the live figure is past under the
// new interval and no service covers is posted at once.
func (s *MaintenanceService) SetInterval(ctx context.Context, hours int) (*MaintenanceReport, error) {
	if hours < 0 {
		return nil, domain.Invalidf("interval %d h: want 0 (off) or more", hours)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lt, err := s.cfg.Lifetime.Report(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Store.SetMaintenanceInterval(ctx, s.cfg.PrinterID, &domain.MaintenanceInterval{Hours: hours}); err != nil {
		return nil, err
	}
	s.log.Info("maintenance: interval set", "hours", hours)
	if err := s.check(ctx, lt); err != nil {
		return nil, err
	}
	return s.report(ctx, lt)
}

// MaintenanceDone is the result of recording a service.
type MaintenanceDone struct {
	Record domain.MaintenanceRecord
	Report *MaintenanceReport
}

// Done records a service done at at (zero: now) with an optional note, and
// makes it the one in use: a correction is a new record, and the earlier
// ones are kept. Its lifetime figure is figureS where given (nil: not
// given); else the live figure when at is now, or for a time in the past the
// figure worked out from the baselines and the recorded prints
// (LifetimeService.FigureAt), which needs the lifetime counter to be set.
// Recording a service clears the due state; one whose next mark the
// printing since already reached is posted at once.
func (s *MaintenanceService) Done(ctx context.Context, at time.Time, figureS *int64, note string) (*MaintenanceDone, error) {
	now := s.cfg.Now()
	note = strings.TrimSpace(note)
	if len(note) > MaxMaintenanceNote {
		return nil, domain.Invalidf("the note is %d bytes; at most %d", len(note), MaxMaintenanceNote)
	}
	if at.After(now.Add(futureSlack)) {
		return nil, domain.Invalidf("done at %s is in the future", at.Format(time.RFC3339))
	}
	if figureS != nil && *figureS < 0 {
		return nil, domain.Invalidf("lifetime figure %d s: want 0 or more", *figureS)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lt, err := s.cfg.Lifetime.Report(ctx)
	if err != nil {
		return nil, err
	}
	doneAt, figure, basis, err := s.figureFor(ctx, lt, now, at, figureS, "the service's")
	if err != nil {
		return nil, err
	}
	rec := domain.MaintenanceRecord{Note: note, DoneAt: doneAt, LifetimeS: figure, Basis: basis}
	if err := s.cfg.Store.AddMaintenanceRecord(ctx, s.cfg.PrinterID, &rec); err != nil {
		return nil, err
	}
	s.log.Info("maintenance: service recorded", "done_at", rec.DoneAt, "lifetime_s", rec.LifetimeS, "basis", rec.Basis)
	if err := s.check(ctx, lt); err != nil {
		return nil, err
	}
	r, err := s.report(ctx, lt)
	if err != nil {
		return nil, err
	}
	return &MaintenanceDone{Record: rec, Report: r}, nil
}

// figureFor works out when something was done and the lifetime figure then:
// at zero or within the clock slack of now is now. The figure is figureS
// where given; else the live figure for now, or for a time in the past the
// figure worked out from the baselines and the recorded prints, which needs
// the lifetime counter to be set. whose words the error ("the service's").
func (s *MaintenanceService) figureFor(ctx context.Context, lt *LifetimeReport, now, at time.Time, figureS *int64, whose string) (time.Time, int64, string, error) {
	isNow := at.IsZero() || !at.Before(now.Add(-futureSlack))
	doneAt := at.Truncate(time.Second)
	if isNow {
		doneAt = now.Truncate(time.Second)
	}
	switch {
	case figureS != nil:
		return doneAt, *figureS, domain.MaintenanceBasisGiven, nil
	case !lt.Set:
		return time.Time{}, 0, "", domain.Invalidf("the lifetime print time is not set: run `replicator lifetime set` first, or give %s lifetime figure", whose)
	case isNow:
		return doneAt, lt.LiveS, domain.MaintenanceBasisLive, nil
	}
	figure, err := s.cfg.Lifetime.FigureAt(ctx, at)
	if err != nil {
		return time.Time{}, 0, "", err
	}
	return doneAt, figure, domain.MaintenanceBasisPrints, nil
}
