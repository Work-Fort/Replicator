package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// AddLifetimeBaseline records a new reading of the lifetime counter.
func (s *Store) AddLifetimeBaseline(ctx context.Context, printerID string, b *domain.LifetimeBaseline) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO lifetime_baselines (printer_id, baseline_s, verified_at, created_at) VALUES (?, ?, ?, ?)`,
		printerID, b.Seconds, stamp(b.VerifiedAt), stamp(now))
	if err != nil {
		return fmt.Errorf("add lifetime baseline: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("add lifetime baseline: %w", err)
	}
	b.ID, b.CreatedAt, b.VerifiedAt = id, now, b.VerifiedAt.UTC()
	return nil
}

func scanBaseline(row interface{ Scan(...any) error }) (*domain.LifetimeBaseline, error) {
	b := &domain.LifetimeBaseline{}
	var verified, created string
	if err := row.Scan(&b.ID, &b.Seconds, &verified, &created); err != nil {
		return nil, err
	}
	b.VerifiedAt, b.CreatedAt = parseStamp(verified), parseStamp(created)
	return b, nil
}

// LatestLifetimeBaseline returns the newest reading, or domain.ErrNotFound.
func (s *Store) LatestLifetimeBaseline(ctx context.Context, printerID string) (*domain.LifetimeBaseline, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	b, err := scanBaseline(s.db.QueryRowContext(ctx,
		`SELECT id, baseline_s, verified_at, created_at FROM lifetime_baselines WHERE printer_id = ? ORDER BY id DESC LIMIT 1`, printerID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lifetime baseline: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lifetime baseline: %w", err)
	}
	return b, nil
}

// ListLifetimeBaselines returns every reading, newest first.
func (s *Store) ListLifetimeBaselines(ctx context.Context, printerID string) ([]*domain.LifetimeBaseline, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, baseline_s, verified_at, created_at FROM lifetime_baselines WHERE printer_id = ? ORDER BY id DESC`, printerID)
	if err != nil {
		return nil, fmt.Errorf("list lifetime baselines: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.LifetimeBaseline
	for rows.Next() {
		b, err := scanBaseline(rows)
		if err != nil {
			return nil, fmt.Errorf("list lifetime baselines: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// SaveLifetimeJob records a finished job, or updates the one of its task ID.
func (s *Store) SaveLifetimeJob(ctx context.Context, printerID string, j *domain.LifetimeJob) (bool, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return false, err
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lifetime_jobs WHERE printer_id = ? AND task_id = ?`, printerID, j.TaskID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("save lifetime job %s: %w", j.TaskID, err)
	}
	now := time.Now().UTC()
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO lifetime_jobs (printer_id, task_id, name, begin_time, end_time, duration_s, status, recorded_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (printer_id, task_id) DO UPDATE SET
		   name = excluded.name, begin_time = excluded.begin_time, end_time = excluded.end_time,
		   duration_s = excluded.duration_s, status = excluded.status`,
		printerID, j.TaskID, j.Name, j.BeginTime, j.EndTime, j.DurationS, j.Status, stamp(now))
	if err != nil {
		return false, fmt.Errorf("save lifetime job %s: %w", j.TaskID, err)
	}
	if exists == 0 {
		j.RecordedAt = now
	}
	return exists == 0, nil
}

// LifetimeJobsEndedAfter returns the jobs that ended after t, oldest first.
func (s *Store) LifetimeJobsEndedAfter(ctx context.Context, printerID string, t int64) ([]*domain.LifetimeJob, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, name, begin_time, end_time, duration_s, status, recorded_at
		 FROM lifetime_jobs WHERE printer_id = ? AND end_time > ? ORDER BY end_time, task_id`, printerID, t)
	if err != nil {
		return nil, fmt.Errorf("lifetime jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.LifetimeJob
	for rows.Next() {
		j := &domain.LifetimeJob{}
		var recorded string
		if err := rows.Scan(&j.TaskID, &j.Name, &j.BeginTime, &j.EndTime, &j.DurationS, &j.Status, &recorded); err != nil {
			return nil, fmt.Errorf("lifetime jobs: %w", err)
		}
		j.RecordedAt = parseStamp(recorded)
		out = append(out, j)
	}
	return out, rows.Err()
}

// AddLifetimeMilestone records a milestone once.
func (s *Store) AddLifetimeMilestone(ctx context.Context, printerID string, m *domain.LifetimeMilestone) (bool, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return false, err
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO lifetime_milestones (printer_id, hours, total_s, notified, reached_at) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (printer_id, hours) DO NOTHING`,
		printerID, m.Hours, m.TotalS, m.Notified, stamp(now))
	if err != nil {
		return false, fmt.Errorf("add lifetime milestone %d h: %w", m.Hours, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("add lifetime milestone %d h: %w", m.Hours, err)
	}
	if n == 0 {
		return false, nil
	}
	m.ReachedAt = now
	return true, nil
}

// LatestLifetimeMilestone is the highest milestone, or domain.ErrNotFound.
func (s *Store) LatestLifetimeMilestone(ctx context.Context, printerID string) (*domain.LifetimeMilestone, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	m := &domain.LifetimeMilestone{}
	var reached string
	err := s.db.QueryRowContext(ctx,
		`SELECT hours, total_s, notified, reached_at FROM lifetime_milestones WHERE printer_id = ? ORDER BY hours DESC LIMIT 1`, printerID,
	).Scan(&m.Hours, &m.TotalS, &m.Notified, &reached)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lifetime milestone: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lifetime milestone: %w", err)
	}
	m.ReachedAt = parseStamp(reached)
	return m, nil
}
