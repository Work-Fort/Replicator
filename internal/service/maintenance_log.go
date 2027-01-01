package service

import (
	"context"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// MaxMaintenanceTask is the longest task a routine entry takes, in bytes.
const MaxMaintenanceTask = 100

// taskKey is what two spellings of one task share: trimmed, case-folded.
func taskKey(task string) string { return strings.ToLower(strings.TrimSpace(task)) }

// latestPerTask picks the most recent entry of each task out of entries
// (newest first), keeping their order.
func latestPerTask(entries []*domain.MaintenanceLogEntry, lt *LifetimeReport) []RoutineLast {
	seen := map[string]bool{}
	var out []RoutineLast
	for _, e := range entries {
		k := taskKey(e.Task)
		if seen[k] {
			continue
		}
		seen[k] = true
		r := RoutineLast{Entry: *e}
		if lt.Set {
			r.SinceS = max(lt.LiveS-e.LifetimeS, 0)
		}
		out = append(out, r)
	}
	return out
}

// LogEntry records a routine maintenance (greasing the rods, tensioning the
// belts, ...) done at at (zero: now). The lifetime figure is figureS where
// given, else found as for a service (see Done). The log is separate from
// the services: an entry never changes what the reminder counts from.
func (s *MaintenanceService) LogEntry(ctx context.Context, at time.Time, figureS *int64, task, note string) (*domain.MaintenanceLogEntry, error) {
	now := s.cfg.Now()
	task, note = strings.TrimSpace(task), strings.TrimSpace(note)
	switch {
	case task == "":
		return nil, domain.Invalidf("the task is empty: say what was done, e.g. \"grease rods\"")
	case len(task) > MaxMaintenanceTask:
		return nil, domain.Invalidf("the task is %d bytes; at most %d", len(task), MaxMaintenanceTask)
	case len(note) > MaxMaintenanceNote:
		return nil, domain.Invalidf("the note is %d bytes; at most %d", len(note), MaxMaintenanceNote)
	case at.After(now.Add(futureSlack)):
		return nil, domain.Invalidf("done at %s is in the future", at.Format(time.RFC3339))
	case figureS != nil && *figureS < 0:
		return nil, domain.Invalidf("lifetime figure %d s: want 0 or more", *figureS)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lt, err := s.cfg.Lifetime.Report(ctx)
	if err != nil {
		return nil, err
	}
	doneAt, figure, basis, err := s.figureFor(ctx, lt, now, at, figureS, "the entry's")
	if err != nil {
		return nil, err
	}
	e := domain.MaintenanceLogEntry{At: doneAt, LifetimeS: figure, Basis: basis, Task: task, Note: note}
	if err := s.cfg.Store.AddMaintenanceLogEntry(ctx, s.cfg.PrinterID, &e); err != nil {
		return nil, err
	}
	s.log.Info("maintenance: routine entry recorded", "task", task, "done_at", e.At, "lifetime_s", e.LifetimeS, "basis", e.Basis)
	return &e, nil
}

// Log returns the routine entries, newest done first: only those of task
// (compared ignoring case and surrounding space) if it is not empty, and at
// most limit if it is above 0.
func (s *MaintenanceService) Log(ctx context.Context, task string, limit int) ([]domain.MaintenanceLogEntry, error) {
	if limit < 0 {
		return nil, domain.Invalidf("limit %d: want 0 (all) or more", limit)
	}
	list, err := s.cfg.Store.ListMaintenanceLog(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	key := taskKey(task)
	out := []domain.MaintenanceLogEntry{}
	for _, e := range list {
		if key != "" && taskKey(e.Task) != key {
			continue
		}
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, *e)
	}
	return out, nil
}

// DeleteLogEntry deletes a routine entry (a wrong one; to correct one, delete
// it and record it again). It returns the entry deleted; an ID with no entry
// is an invalid request.
func (s *MaintenanceService) DeleteLogEntry(ctx context.Context, id int64) (*domain.MaintenanceLogEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list, err := s.cfg.Store.ListMaintenanceLog(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	for _, e := range list {
		if e.ID != id {
			continue
		}
		if err := s.cfg.Store.DeleteMaintenanceLogEntry(ctx, s.cfg.PrinterID, id); err != nil {
			return nil, err
		}
		s.log.Info("maintenance: routine entry deleted", "id", id, "task", e.Task)
		return e, nil
	}
	return nil, domain.Invalidf("there is no routine maintenance entry %d (replicator maintenance log lists them)", id)
}
