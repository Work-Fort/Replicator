package service

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The maintenance as a list of tasks that each can be marked as done
// (workfort.replicator.v1, stats.proto): the service of the reminder, and every
// task that the routine log has.

const (
	// maxDoneNote is the longest note of a task that was done, in characters.
	maxDoneNote = 500
	// serviceTaskID is the task of the reminder, and serviceTaskLabel its name.
	serviceTaskID    = "service"
	serviceTaskLabel = "Service the printer"
)

// routineTaskID is the same for every spelling of a task.
func routineTaskID(task string) string {
	return "task_" + domain.SHA256Hex([]byte(taskKey(task)))[:16]
}

// MaintenanceTask is one task of a printer.
type MaintenanceTask struct {
	ID, Label string
	DueNow    bool
	// DueInH is how many whole hours of printing are left until it is due, nil
	// where that is not known.
	DueInH *int64
	// LastDoneAt is zero where it was never done.
	LastDoneAt time.Time
}

// tasksOf lists the tasks of a report.
func tasksOf(r *MaintenanceReport) []MaintenanceTask {
	var out []MaintenanceTask
	if r.IntervalH > 0 || r.Last != nil {
		t := MaintenanceTask{ID: serviceTaskID, Label: serviceTaskLabel, DueNow: r.Due}
		if r.DueAtH > 0 && !r.Due {
			left := r.LeftS / 3600
			t.DueInH = &left
		}
		if r.Last != nil {
			t.LastDoneAt = r.Last.DoneAt
		}
		out = append(out, t)
	}
	for _, l := range r.Routine {
		out = append(out, MaintenanceTask{ID: routineTaskID(l.Entry.Task), Label: l.Entry.Task, LastDoneAt: l.Entry.At})
	}
	return out
}

func findTask(tasks []MaintenanceTask, id string) (MaintenanceTask, error) {
	for _, t := range tasks {
		if t.ID == id {
			return t, nil
		}
	}
	return MaintenanceTask{}, domain.ErrPrinterNotFound // never told apart
}

// Tasks lists the printer's tasks.
func (s *MaintenanceService) Tasks(ctx context.Context) ([]MaintenanceTask, error) {
	r, err := s.Report(ctx)
	if err != nil {
		return nil, err
	}
	return tasksOf(r), nil
}

// checkDoneNote returns the note as it is stored.
func checkDoneNote(note string) (string, error) {
	if utf8.RuneCountInString(note) > maxDoneNote {
		return "", domain.BadRequestf("the note is longer than %d characters", maxDoneNote)
	}
	if !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return "", domain.BadRequestf("the note is not plain text")
	}
	return strings.TrimSpace(note), nil
}

// MarkDone records that actor did a task just now, with the event in the audit
// log: both or neither. It fails with domain.ErrPrinterNotFound for a task that
// there is not.
func (s *MaintenanceService) MarkDone(ctx context.Context, actor domain.Actor, taskID, note string) (MaintenanceTask, error) {
	none := MaintenanceTask{}
	note, err := checkDoneNote(note)
	if err != nil {
		return none, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	lt, err := s.cfg.Lifetime.Report(ctx)
	if err != nil {
		return none, err
	}
	before, err := s.report(ctx, lt)
	if err != nil {
		return none, err
	}
	task, err := findTask(tasksOf(before), taskID)
	if err != nil {
		return none, err
	}
	at, figure, basis, err := s.figureFor(ctx, lt, s.cfg.Now(), time.Time{}, nil, "the service's")
	if err != nil {
		return none, err
	}
	event := domain.AuditEvent{
		EntityType: domain.AuditPrinter, EntityID: s.cfg.PrinterID, Action: "maintenance_done", Actor: actor,
		Metadata: map[string]string{"task_id": taskID},
	}
	if taskID == serviceTaskID {
		err = s.cfg.Store.AddMaintenanceRecord(ctx, s.cfg.PrinterID, &domain.MaintenanceRecord{Note: note, DoneAt: at, LifetimeS: figure, Basis: basis}, event)
	} else {
		err = s.cfg.Store.AddMaintenanceLogEntry(ctx, s.cfg.PrinterID, &domain.MaintenanceLogEntry{At: at, LifetimeS: figure, Basis: basis, Task: task.Label, Note: note}, event)
	}
	if err != nil {
		return none, err
	}
	s.log.Info("maintenance: a task was marked as done", "task_id", taskID, "done_at", at, "lifetime_s", figure)
	after, err := s.report(ctx, lt)
	if err != nil {
		return none, err
	}
	if task, err = findTask(tasksOf(after), taskID); err != nil {
		return none, err
	}
	// It is stored: a reminder that could not be checked is checked again with the
	// next status.
	if err := s.check(ctx, lt); err != nil {
		s.log.Warn("maintenance: checking the reminder failed", "error", err)
	}
	return task, nil
}
