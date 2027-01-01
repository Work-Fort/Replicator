package domain

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The printer's screen shows a lifetime print-time counter that its LAN
// protocol does not expose. The daemon keeps its own: a baseline read off
// the screen, with the time the reading covers, plus the durations of the
// prints that ended after that time. The history (method 1036) holds only
// the last 50 jobs, so each finished job is recorded as the daemon sees it.

// LifetimeBaseline is one reading of the printer's lifetime counter, a
// calibration. The newest is the one in use; the older ones are kept as the
// record of the checks against the screen.
type LifetimeBaseline struct {
	ID int64
	// Seconds is the counter as read off the screen.
	Seconds int64
	// VerifiedAt is the time the reading covers: every print that ended
	// before it is in Seconds, none that ended after.
	VerifiedAt time.Time
	// CreatedAt is when the reading was recorded.
	CreatedAt time.Time
}

// LifetimeJob is one finished job of the history, as the daemon recorded it.
type LifetimeJob struct {
	// TaskID is the history's task_id (the key).
	TaskID string
	Name   string
	// BeginTime and EndTime are unix seconds.
	BeginTime int64
	EndTime   int64
	// DurationS is EndTime - BeginTime.
	DurationS int64
	// Status is the history's task_status (1: ran to the end; failed and
	// cancelled jobs have others and are counted too).
	Status     int
	RecordedAt time.Time
}

// LifetimeJobOf is the record of a history entry, and whether it is one: a
// job that has ended (an end time at or after its start).
func LifetimeJobOf(t HistoryTask) (LifetimeJob, bool) {
	if t.EndTime <= 0 || t.BeginTime <= 0 || t.EndTime < t.BeginTime {
		return LifetimeJob{}, false
	}
	id := t.TaskID
	if id == "" {
		// A printer that gave the job no ID: its file and start stand in.
		id = t.TaskName + "@" + strconv.FormatInt(t.BeginTime, 10)
	}
	return LifetimeJob{
		TaskID: id, Name: t.TaskName, BeginTime: t.BeginTime, EndTime: t.EndTime,
		DurationS: t.EndTime - t.BeginTime, Status: t.TaskStatus,
	}, true
}

// LifetimeMilestone is a multiple of the milestone step (in hours) that the
// live figure (the total plus the print in progress) has reached. Each is
// recorded once, by its hours, so it is posted once.
type LifetimeMilestone struct {
	Hours int
	// TotalS is the live figure when it was reached.
	TotalS int64
	// Notified says it was announced; a milestone the figure was already past
	// when the baseline was set is recorded without a notification.
	Notified  bool
	ReachedAt time.Time
}

// LifetimeStore keeps the lifetime counter's baselines, the finished jobs
// and the milestones reached.
type LifetimeStore interface {
	// AddLifetimeBaseline records a new reading and sets its ID and
	// CreatedAt. The newest is the one in use.
	AddLifetimeBaseline(ctx context.Context, printerID string, b *LifetimeBaseline) error
	// LatestLifetimeBaseline fails with ErrNotFound before the first.
	LatestLifetimeBaseline(ctx context.Context, printerID string) (*LifetimeBaseline, error)
	// ListLifetimeBaselines returns every reading, newest first.
	ListLifetimeBaselines(ctx context.Context, printerID string) ([]*LifetimeBaseline, error)
	// SaveLifetimeJob records a finished job, or updates the one recorded
	// under its task ID. It reports whether the job is new.
	SaveLifetimeJob(ctx context.Context, printerID string, j *LifetimeJob) (bool, error)
	// LifetimeJobsEndedAfter returns the jobs that ended after the unix time
	// t, oldest end first.
	LifetimeJobsEndedAfter(ctx context.Context, printerID string, t int64) ([]*LifetimeJob, error)
	// AddLifetimeMilestone records a milestone and sets ReachedAt. It
	// reports false, and changes nothing, if it was recorded before.
	AddLifetimeMilestone(ctx context.Context, printerID string, m *LifetimeMilestone) (bool, error)
	// LatestLifetimeMilestone is the highest recorded; ErrNotFound if none.
	LatestLifetimeMilestone(ctx context.Context, printerID string) (*LifetimeMilestone, error)
}

// FormatLifetime is a duration as the printer's screen shows its counter,
// in whole hours and minutes (seconds are dropped): "261 h 03 min".
func FormatLifetime(seconds int64) string {
	if seconds < 0 {
		seconds = 0
	}
	m := seconds / 60
	return fmt.Sprintf("%d h %02d min", m/60, m%60)
}

// ParseLifetime reads a counter as given on the command line: a Go
// duration ("120h40m", "90m") or hours and minutes ("120:40").
func ParseLifetime(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if h, m, ok := strings.Cut(s, ":"); ok {
		hours, herr := strconv.ParseInt(strings.TrimSpace(h), 10, 64)
		mins, merr := strconv.ParseInt(strings.TrimSpace(m), 10, 64)
		if herr != nil || merr != nil || hours < 0 || mins < 0 || mins > 59 {
			return 0, Invalidf("%q is not hours:minutes", s)
		}
		return hours*3600 + mins*60, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, Invalidf("%q is not a duration such as 120h40m or 120:40", s)
	}
	return int64(d / time.Second), nil
}
