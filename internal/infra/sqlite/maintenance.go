package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// SetMaintenanceInterval records a new interval.
func (s *Store) SetMaintenanceInterval(ctx context.Context, printerID string, i *domain.MaintenanceInterval) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO maintenance_intervals (printer_id, hours, set_at) VALUES (?, ?, ?)`, printerID, i.Hours, stamp(now)); err != nil {
		return fmt.Errorf("set maintenance interval: %w", err)
	}
	i.SetAt = now
	return nil
}

// LatestMaintenanceInterval is the interval in use, or domain.ErrNotFound.
func (s *Store) LatestMaintenanceInterval(ctx context.Context, printerID string) (*domain.MaintenanceInterval, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	i := &domain.MaintenanceInterval{}
	var set string
	err := s.db.QueryRowContext(ctx, `SELECT hours, set_at FROM maintenance_intervals WHERE printer_id = ? ORDER BY id DESC LIMIT 1`, printerID).Scan(&i.Hours, &set)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("maintenance interval: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("maintenance interval: %w", err)
	}
	i.SetAt = parseStamp(set)
	return i, nil
}

const maintenanceColumns = `id, done_at, lifetime_s, basis, note, created_at`

// AddMaintenanceRecord records a service of the printer.
func (s *Store) AddMaintenanceRecord(ctx context.Context, printerID string, r *domain.MaintenanceRecord, events ...domain.AuditEvent) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add maintenance record: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	res, err := tx.ExecContext(ctx,
		`INSERT INTO maintenance_records (printer_id, done_at, lifetime_s, basis, note, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		printerID, stamp(r.DoneAt), r.LifetimeS, r.Basis, r.Note, stamp(now))
	if err != nil {
		return fmt.Errorf("add maintenance record: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("add maintenance record: %w", err)
	}
	if err := appendAudit(ctx, tx, printerID, events); err != nil {
		return fmt.Errorf("add maintenance record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("add maintenance record: %w", err)
	}
	r.ID, r.CreatedAt, r.DoneAt = id, now, r.DoneAt.UTC()
	return nil
}

func scanMaintenance(row interface{ Scan(...any) error }) (*domain.MaintenanceRecord, error) {
	r := &domain.MaintenanceRecord{}
	var done, created string
	if err := row.Scan(&r.ID, &done, &r.LifetimeS, &r.Basis, &r.Note, &created); err != nil {
		return nil, err
	}
	r.DoneAt, r.CreatedAt = parseStamp(done), parseStamp(created)
	return r, nil
}

// LatestMaintenanceRecord is the service recorded last, or domain.ErrNotFound.
func (s *Store) LatestMaintenanceRecord(ctx context.Context, printerID string) (*domain.MaintenanceRecord, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	r, err := scanMaintenance(s.db.QueryRowContext(ctx,
		`SELECT `+maintenanceColumns+` FROM maintenance_records WHERE printer_id = ? ORDER BY id DESC LIMIT 1`, printerID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("maintenance record: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("maintenance record: %w", err)
	}
	return r, nil
}

// ListMaintenanceRecords returns every service, newest recorded first.
func (s *Store) ListMaintenanceRecords(ctx context.Context, printerID string) ([]*domain.MaintenanceRecord, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+maintenanceColumns+` FROM maintenance_records WHERE printer_id = ? ORDER BY id DESC`, printerID)
	if err != nil {
		return nil, fmt.Errorf("list maintenance records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.MaintenanceRecord
	for rows.Next() {
		r, err := scanMaintenance(rows)
		if err != nil {
			return nil, fmt.Errorf("list maintenance records: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddMaintenanceReminder records a mark of a service once.
func (s *Store) AddMaintenanceReminder(ctx context.Context, printerID string, m *domain.MaintenanceReminder) (bool, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO maintenance_reminders (printer_id, mark_h, record_id, lifetime_s, notified, posted_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (printer_id, record_id, mark_h) DO NOTHING`,
		printerID, m.MarkH, m.RecordID, m.LifetimeS, m.Notified, stamp(now))
	if err != nil {
		return false, fmt.Errorf("add maintenance reminder %d h: %w", m.MarkH, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("add maintenance reminder %d h: %w", m.MarkH, err)
	}
	if n == 0 {
		return false, nil
	}
	m.PostedAt = now
	return true, nil
}

func (s *Store) maintenanceReminder(ctx context.Context, printerID string, recordID int64, order string) (*domain.MaintenanceReminder, error) {
	m := &domain.MaintenanceReminder{}
	var posted string
	err := s.db.QueryRowContext(ctx,
		`SELECT mark_h, record_id, lifetime_s, notified, posted_at FROM maintenance_reminders WHERE printer_id = ? AND record_id = ? ORDER BY mark_h `+order+` LIMIT 1`,
		printerID, recordID).Scan(&m.MarkH, &m.RecordID, &m.LifetimeS, &m.Notified, &posted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("maintenance reminder: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("maintenance reminder: %w", err)
	}
	m.PostedAt = parseStamp(posted)
	return m, nil
}

// MaintenanceReminders are the lowest and the highest mark recorded for a
// service (0: none), or domain.ErrNotFound.
func (s *Store) MaintenanceReminders(ctx context.Context, printerID string, recordID int64) (lowest, highest *domain.MaintenanceReminder, err error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, nil, err
	}
	if lowest, err = s.maintenanceReminder(ctx, printerID, recordID, "ASC"); err != nil {
		return nil, nil, err
	}
	if highest, err = s.maintenanceReminder(ctx, printerID, recordID, "DESC"); err != nil {
		return nil, nil, err
	}
	return lowest, highest, nil
}

const maintenanceLogColumns = `id, done_at, lifetime_s, basis, task, note, created_at`

// AddMaintenanceLogEntry records a routine maintenance entry.
func (s *Store) AddMaintenanceLogEntry(ctx context.Context, printerID string, e *domain.MaintenanceLogEntry, events ...domain.AuditEvent) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add maintenance log entry: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	res, err := tx.ExecContext(ctx,
		`INSERT INTO maintenance_log (printer_id, done_at, lifetime_s, basis, task, note, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		printerID, stamp(e.At), e.LifetimeS, e.Basis, e.Task, e.Note, stamp(now))
	if err != nil {
		return fmt.Errorf("add maintenance log entry: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("add maintenance log entry: %w", err)
	}
	if err := appendAudit(ctx, tx, printerID, events); err != nil {
		return fmt.Errorf("add maintenance log entry: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("add maintenance log entry: %w", err)
	}
	e.ID, e.CreatedAt, e.At = id, now, e.At.UTC()
	return nil
}

// ListMaintenanceLog returns every routine entry, newest done first.
func (s *Store) ListMaintenanceLog(ctx context.Context, printerID string) ([]*domain.MaintenanceLogEntry, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+maintenanceLogColumns+` FROM maintenance_log WHERE printer_id = ? ORDER BY done_at DESC, id DESC`, printerID)
	if err != nil {
		return nil, fmt.Errorf("list maintenance log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.MaintenanceLogEntry
	for rows.Next() {
		e := &domain.MaintenanceLogEntry{}
		var done, created string
		if err := rows.Scan(&e.ID, &done, &e.LifetimeS, &e.Basis, &e.Task, &e.Note, &created); err != nil {
			return nil, fmt.Errorf("list maintenance log: %w", err)
		}
		e.At, e.CreatedAt = parseStamp(done), parseStamp(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteMaintenanceLogEntry deletes a routine entry, or returns
// domain.ErrNotFound.
func (s *Store) DeleteMaintenanceLogEntry(ctx context.Context, printerID string, id int64) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM maintenance_log WHERE printer_id = ? AND id = ?`, printerID, id)
	if err != nil {
		return fmt.Errorf("delete maintenance log entry %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete maintenance log entry %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("maintenance log entry %d: %w", id, domain.ErrNotFound)
	}
	return nil
}
