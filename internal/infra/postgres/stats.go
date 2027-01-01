package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// StatsCoverage says since when the printer's numbers are counted.
func (s *Store) StatsCoverage(ctx context.Context, printerID string) (domain.StatsCoverage, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return domain.StatsCoverage{}, err
	}
	var prints, queue, filament sql.NullInt64
	var grams sql.NullFloat64
	err := s.db.QueryRowContext(ctx,
		`SELECT prints_since_us, queue_since_us, filament_total_g, filament_since_us FROM printer_stats WHERE printer_id = $1`, printerID,
	).Scan(&prints, &queue, &grams, &filament)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain.StatsCoverage{}, fmt.Errorf("statistics of %s: %w", printerID, err)
	}
	return domain.StatsCoverage{
		PrintsSince: timeOf(prints), QueueSince: timeOf(queue), FilamentTotalG: grams.Float64, FilamentSince: timeOf(filament),
	}, nil
}

// SetPrintsSince sets since when every print of the printer is known.
func (s *Store) SetPrintsSince(ctx context.Context, printerID string, since time.Time) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO printer_stats (printer_id, prints_since_us) VALUES ($1, $2)
		 ON CONFLICT (printer_id) DO UPDATE SET prints_since_us = excluded.prints_since_us`, printerID, microsOf(since)); err != nil {
		return fmt.Errorf("statistics of %s: %w", printerID, err)
	}
	return nil
}

// PrintRuns returns the prints of the printer's queue that began, oldest first.
func (s *Store) PrintRuns(ctx context.Context, printerID string) ([]domain.PrintRun, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT j.job_id, j.attempt_id, j.printer_job_uuid, j.status, j.person_issuer, j.person_subject, j.person_name, j.started_us, j.ended_us, j.updated_us,
		   j.last_layer, j.printable_artifact_id, f.job_id IS NOT NULL
		 FROM print_jobs j LEFT JOIN print_filament f ON f.job_id = j.job_id
		 WHERE j.printer_id = $1 AND j.started_us IS NOT NULL ORDER BY j.started_us, j.job_id`, printerID)
	if err != nil {
		return nil, fmt.Errorf("prints of %s: %w", printerID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.PrintRun
	for rows.Next() {
		r := domain.PrintRun{}
		var started, ended, updated sql.NullInt64
		if err := rows.Scan(&r.JobID, &r.AttemptID, &r.PrinterJobUUID, &r.Status, &r.Person.Issuer, &r.Person.Subject, &r.Person.Name, &started, &ended, &updated,
			&r.LastLayer, &r.PrintableArtifactID, &r.Profiled); err != nil {
			return nil, fmt.Errorf("prints of %s: %w", printerID, err)
		}
		r.StartedAt, r.EndedAt, r.UpdatedAt = timeOf(started), timeOf(ended), timeOf(updated)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SavePrintFilament stores where the filament of a job's print went, once.
func (s *Store) SavePrintFilament(ctx context.Context, printerID, jobID string, f *domain.PrintFilament) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	readable := f != nil
	if f == nil {
		f = &domain.PrintFilament{}
	}
	// Only a job of this very printer.
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO print_filament (job_id, printer_id, readable, part_g, supports_g, failed_g, purge_g)
		 SELECT job_id, printer_id, CAST($1 AS BOOLEAN), CAST($2 AS DOUBLE PRECISION), CAST($3 AS DOUBLE PRECISION), CAST($4 AS DOUBLE PRECISION), CAST($5 AS DOUBLE PRECISION)
		 FROM print_jobs WHERE printer_id = $6 AND job_id = $7
		 ON CONFLICT (job_id) DO NOTHING`,
		readable, f.PartG, f.SupportsG, f.FailedG, f.PurgeG, printerID, jobID)
	if err != nil {
		return fmt.Errorf("filament of print job %s: %w", jobID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM print_filament WHERE printer_id = $1 AND job_id = $2`, printerID, jobID).Scan(&n); err != nil {
		return fmt.Errorf("filament of print job %s: %w", jobID, err)
	}
	if n == 0 {
		return fmt.Errorf("filament of print job %s: %w", jobID, domain.ErrNotFound)
	}
	return nil
}

// FilamentTotals sums up where the filament of the printer's prints went.
func (s *Store) FilamentTotals(ctx context.Context, printerID string) (domain.FilamentTotals, error) {
	out := domain.FilamentTotals{}
	if err := domain.CheckPrinterID(printerID); err != nil {
		return out, err
	}
	var since sql.NullInt64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(f.part_g), 0), COALESCE(SUM(f.supports_g), 0), COALESCE(SUM(f.failed_g), 0), COALESCE(SUM(f.purge_g), 0), MIN(j.started_us)
		 FROM print_filament f JOIN print_jobs j ON j.job_id = f.job_id WHERE f.printer_id = $1 AND f.readable`, printerID,
	).Scan(&out.Prints, &out.PartG, &out.SupportsG, &out.FailedG, &out.PurgeG, &since); err != nil {
		return domain.FilamentTotals{}, fmt.Errorf("filament of %s: %w", printerID, err)
	}
	out.Since = timeOf(since)
	return out, nil
}
