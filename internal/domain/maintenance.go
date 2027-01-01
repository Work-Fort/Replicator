package domain

import (
	"context"
	"time"
)

// The maintenance reminder: the printer is serviced (greased, its belts
// tensioned, and so on) at fixed marks of its lifetime print time: every
// multiple of an interval (with 100 h: 100 h, 200 h, 300 h, ...). Each
// service is recorded with the lifetime figure at that moment and covers
// every mark up to it; the next mark above it is the one due. The interval
// and the services are kept in the database and set by the user.

// How a service's lifetime figure was found.
const (
	// MaintenanceBasisLive: the service was recorded as done now, at the
	// live lifetime figure.
	MaintenanceBasisLive = "live"
	// MaintenanceBasisPrints: the service was done earlier; its figure is
	// worked out from the baseline and the recorded prints.
	MaintenanceBasisPrints = "prints"
	// MaintenanceBasisGiven: the figure was given with the service.
	MaintenanceBasisGiven = "given"
)

// MaintenanceRecord is one service of the printer. Every one is kept; the
// newest recorded is the one in use, so a correction is a new record.
type MaintenanceRecord struct {
	ID int64
	// DoneAt is when the service was done.
	DoneAt time.Time
	// LifetimeS is the live lifetime print time at DoneAt, in seconds.
	LifetimeS int64
	// Basis is how LifetimeS was found: MaintenanceBasisLive,
	// MaintenanceBasisPrints or MaintenanceBasisGiven.
	Basis string
	// Note is free text, optional.
	Note string
	// CreatedAt is when the service was recorded.
	CreatedAt time.Time
}

// MaintenanceReminder is one mark (a multiple of the interval, in hours of
// lifetime print time) whose crossing has been handled while a service was
// the one in use (or none was). Each is recorded once, by the service and
// its hours, so it is posted once, across restarts. Before the first service
// the reminder starts from the mark the live figure was past when it first
// saw it: that one is recorded without a post.
type MaintenanceReminder struct {
	// MarkH is the mark, in hours.
	MarkH int
	// RecordID is the service in use when it was reached; 0: none.
	RecordID int64
	// LifetimeS is the live figure when it was reached.
	LifetimeS int64
	// Notified says it was posted (false for the starting mark, and without
	// a notifier).
	Notified bool
	PostedAt time.Time
}

// MaintenanceInterval is a setting of the interval between services. Every
// one is kept; the newest is the one in use.
type MaintenanceInterval struct {
	// Hours of lifetime print time between the marks; 0: the reminder is
	// off.
	Hours int
	SetAt time.Time
}

// MaintenanceLogEntry is one routine maintenance of the printer (greasing the
// rods, tensioning the belts, ...). The log is separate from the services:
// an entry never affects the reminder. Each entry is kept until it is deleted.
type MaintenanceLogEntry struct {
	ID int64
	// At is when the task was done.
	At time.Time
	// LifetimeS is the live lifetime print time at At, in seconds.
	LifetimeS int64
	// Basis is how LifetimeS was found: the MaintenanceBasis constants.
	Basis string
	// Task is free text: what was done.
	Task string
	// Note is free text, optional.
	Note string
	// CreatedAt is when the entry was recorded.
	CreatedAt time.Time
}

// MaintenanceStore keeps the interval, the services and the marks reached.
type MaintenanceStore interface {
	// SetMaintenanceInterval records a new interval and sets its SetAt.
	SetMaintenanceInterval(ctx context.Context, printerID string, i *MaintenanceInterval) error
	// LatestMaintenanceInterval is the one in use; ErrNotFound if none was
	// ever set.
	LatestMaintenanceInterval(ctx context.Context, printerID string) (*MaintenanceInterval, error)
	// AddMaintenanceRecord records a service and sets its ID and CreatedAt. The
	// events are stored with it: all or nothing.
	AddMaintenanceRecord(ctx context.Context, printerID string, r *MaintenanceRecord, events ...AuditEvent) error
	// LatestMaintenanceRecord is the service recorded last; ErrNotFound
	// before the first.
	LatestMaintenanceRecord(ctx context.Context, printerID string) (*MaintenanceRecord, error)
	// ListMaintenanceRecords returns every service, newest recorded first.
	ListMaintenanceRecords(ctx context.Context, printerID string) ([]*MaintenanceRecord, error)
	// AddMaintenanceLogEntry records a routine entry and sets its ID and
	// CreatedAt. The events are stored with it: all or nothing.
	AddMaintenanceLogEntry(ctx context.Context, printerID string, e *MaintenanceLogEntry, events ...AuditEvent) error
	// ListMaintenanceLog returns every routine entry, newest done first
	// (then newest recorded first).
	ListMaintenanceLog(ctx context.Context, printerID string) ([]*MaintenanceLogEntry, error)
	// DeleteMaintenanceLogEntry deletes an entry; ErrNotFound if there is
	// none with that ID.
	DeleteMaintenanceLogEntry(ctx context.Context, printerID string, id int64) error
	// AddMaintenanceReminder records a mark and sets PostedAt. It reports
	// false, and changes nothing, if the mark was recorded for its service
	// before.
	AddMaintenanceReminder(ctx context.Context, printerID string, m *MaintenanceReminder) (bool, error)
	// MaintenanceReminders are the lowest and the highest mark recorded for
	// a service (0: none); ErrNotFound if none.
	MaintenanceReminders(ctx context.Context, printerID string, recordID int64) (lowest, highest *MaintenanceReminder, err error)
}
