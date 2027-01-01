package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const artifactColumns = `artifact_id, printer_id, kind, filename, content_type, size_bytes, sha256, version, created_by, created_us`

func scanArtifact(row interface{ Scan(...any) error }) (*domain.Artifact, error) {
	a := &domain.Artifact{}
	var printer sql.NullString
	var created int64
	if err := row.Scan(&a.ID, &printer, &a.Kind, &a.Filename, &a.ContentType, &a.SizeBytes, &a.SHA256, &a.Version, &a.CreatedBy, &created); err != nil {
		return nil, err
	}
	a.PrinterID, a.CreatedAt = printer.String, time.UnixMicro(created).UTC()
	return a, nil
}

func (s *Store) queryArtifacts(ctx context.Context, query string, args ...any) ([]*domain.Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+artifactColumns+` FROM artifacts `+query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.Artifact
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// changeArtifact runs a statement about one artifact, and fails with
// domain.ErrNotFound if there was none to change.
func (s *Store) changeArtifact(ctx context.Context, what, query, id string) error {
	res, err := s.db.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("%s artifact %s: %w", what, id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return fmt.Errorf("%s artifact %s: %w", what, id, errors.Join(err, domain.ErrNotFound))
	}
	return nil
}

// AddArtifact records a, not published yet.
func (s *Store) AddArtifact(ctx context.Context, a *domain.Artifact) error {
	if a.PrinterID != "" {
		if err := domain.CheckPrinterID(a.PrinterID); err != nil {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO artifacts (`+artifactColumns+`, state) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'adding')`,
		a.ID, sql.NullString{String: a.PrinterID, Valid: a.PrinterID != ""}, string(a.Kind), a.Filename, a.ContentType,
		a.SizeBytes, a.SHA256, a.Version, a.CreatedBy, a.CreatedAt.UnixMicro())
	if err != nil {
		return fmt.Errorf("add artifact %s: %w", a.ID, err)
	}
	return nil
}

// PublishArtifact makes an added artifact readable, or fails with
// domain.ErrNotFound.
func (s *Store) PublishArtifact(ctx context.Context, id string) error {
	return s.changeArtifact(ctx, "publish", `UPDATE artifacts SET state = 'live' WHERE artifact_id = $1 AND state = 'adding'`, id)
}

// GetArtifact returns a published artifact, or domain.ErrNotFound.
func (s *Store) GetArtifact(ctx context.Context, id string) (*domain.Artifact, error) {
	return s.oneArtifact(ctx, `artifact_id = $1`, id)
}

// GetArtifactVersion returns the published artifact with a version, or
// domain.ErrNotFound.
func (s *Store) GetArtifactVersion(ctx context.Context, version string) (*domain.Artifact, error) {
	return s.oneArtifact(ctx, `version = $1`, version)
}

func (s *Store) oneArtifact(ctx context.Context, where, value string) (*domain.Artifact, error) {
	a, err := scanArtifact(s.db.QueryRowContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE state = 'live' AND `+where, value))
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get artifact: %w", err)
	}
	return a, nil
}

// ListArtifacts returns the artifacts of a scope, newest first, then by ID.
func (s *Store) ListArtifacts(ctx context.Context, scope domain.ArtifactScope, after *domain.ArtifactCursor, limit int) ([]*domain.Artifact, error) {
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	where := `WHERE state = 'live'`
	if !scope.All {
		var parts []string
		if scope.Unassigned {
			parts = append(parts, `printer_id IS NULL`)
		}
		if scope.AllPrinters {
			parts = append(parts, `printer_id IS NOT NULL`)
		} else if len(scope.Printers) > 0 {
			ids := make([]string, len(scope.Printers))
			for i, id := range scope.Printers {
				ids[i] = arg(id)
			}
			parts = append(parts, `printer_id IN (`+strings.Join(ids, ", ")+`)`)
		}
		if len(parts) == 0 {
			return nil, nil
		}
		where += ` AND (` + strings.Join(parts, ` OR `) + `)`
	}
	if after != nil {
		at := after.CreatedAt.UnixMicro()
		where += ` AND (created_us < ` + arg(at) + ` OR created_us = ` + arg(at) + ` AND artifact_id > ` + arg(after.ID) + `)`
	}
	out, err := s.queryArtifacts(ctx, where+` ORDER BY created_us DESC, artifact_id LIMIT `+arg(limit), args...)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	return out, nil
}

// RetireArtifact unpublishes an artifact, or fails with domain.ErrNotFound.
func (s *Store) RetireArtifact(ctx context.Context, id string) error {
	return s.changeArtifact(ctx, "retire", `UPDATE artifacts SET state = 'retired' WHERE artifact_id = $1 AND state = 'live'`, id)
}

// RetireExcessArtifacts retires the oldest artifacts of a kind, down to what
// l lets stay.
func (s *Store) RetireExcessArtifacts(ctx context.Context, kind domain.ArtifactKind, l domain.ArtifactLimit, now time.Time) error {
	oldest, most := int64(math.MinInt64), int64(math.MaxInt64)
	if l.MaxAge > 0 {
		oldest = now.Add(-l.MaxAge).UnixMicro()
	}
	if l.MaxBytes > 0 {
		most = l.MaxBytes
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE artifacts SET state = 'retired' WHERE artifact_id IN (
		   SELECT artifact_id FROM (
		     SELECT artifact_id, created_us, SUM(size_bytes) OVER (ORDER BY created_us DESC, artifact_id) AS so_far
		     FROM artifacts WHERE state = 'live' AND kind = $1) AS newest
		   WHERE created_us < $2 OR so_far > $3)`,
		string(kind), oldest, most)
	if err != nil {
		return fmt.Errorf("retire old artifacts of kind %s: %w", kind, err)
	}
	return nil
}

// RetireUnpublishedArtifacts retires those an earlier run never published.
func (s *Store) RetireUnpublishedArtifacts(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE artifacts SET state = 'retired' WHERE state = 'adding'`); err != nil {
		return fmt.Errorf("retire unpublished artifacts: %w", err)
	}
	return nil
}

// RetiredArtifacts are the artifacts whose object is to be removed.
func (s *Store) RetiredArtifacts(ctx context.Context, limit int) ([]*domain.Artifact, error) {
	out, err := s.queryArtifacts(ctx, `WHERE state = 'retired' ORDER BY created_us, artifact_id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list retired artifacts: %w", err)
	}
	return out, nil
}

// ForgetArtifact removes the record of a retired artifact, or fails with
// domain.ErrNotFound.
func (s *Store) ForgetArtifact(ctx context.Context, id string) error {
	return s.changeArtifact(ctx, "forget", `DELETE FROM artifacts WHERE artifact_id = $1 AND state = 'retired'`, id)
}

// ArtifactUsage counts the bytes of all artifacts in one statement.
func (s *Store) ArtifactUsage(ctx context.Context) (*domain.ArtifactUsage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.state, COALESCE(a.printer_id, ''), COALESCE(p.display_name, ''), CAST(SUM(a.size_bytes) AS BIGINT)
		 FROM artifacts a LEFT JOIN printers p ON p.printer_id = a.printer_id
		 WHERE a.state <> 'adding'
		 GROUP BY a.state, a.printer_id, p.display_name ORDER BY a.printer_id`)
	if err != nil {
		return nil, fmt.Errorf("artifact usage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := &domain.ArtifactUsage{}
	for rows.Next() {
		var state string
		var u domain.PrinterArtifactUsage
		if err := rows.Scan(&state, &u.PrinterID, &u.DisplayName, &u.Bytes); err != nil {
			return nil, fmt.Errorf("artifact usage: %w", err)
		}
		if state == "retired" {
			out.RetiredBytes += u.Bytes
		} else {
			out.Printers = append(out.Printers, u)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("artifact usage: %w", err)
	}
	return out, nil
}

// HasPrinter reports whether the printer is registered.
func (s *Store) HasPrinter(ctx context.Context, printerID string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM printers WHERE printer_id = $1`, printerID).Scan(&n); err != nil {
		return false, fmt.Errorf("look up printer %s: %w", printerID, err)
	}
	return n > 0, nil
}
