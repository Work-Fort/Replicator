// Package postgres is the PostgreSQL store: the same ports as the SQLite
// store, for a daemon whose state lives in a database server. Its schema is
// kept by embedded goose migrations.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/qmuntal/stateless"

	"github.com/Work-Fort/Replicator/internal/domain"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Store implements domain.Store backed by PostgreSQL.
type Store struct {
	db *sql.DB
}

// Open creates a PostgreSQL store. The DSN is a PostgreSQL connection
// string ("postgres://user:pass@host:5432/db?sslmode=disable"). Migrations
// run automatically.
func Open(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	ctx := context.Background()
	// Verify connectivity before running migrations.
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	m, err := migrator(db)
	if err == nil {
		_, err = m.Up(ctx)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	return &Store{db: db}, nil
}

// migrator runs the embedded migrations on db, one process at a time: another
// one waits up to a minute.
func migrator(db *sql.DB) (*goose.Provider, error) {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 60))
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, db, files, goose.WithSessionLocker(locker))
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping verifies the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Times are TIMESTAMPTZ columns; they are read back in UTC.
func stamp(t time.Time) time.Time { return t.UTC() }

func parseStamp(t time.Time) time.Time { return t.UTC() }

const spoolColumns = `canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at`

func scanSpool(row interface{ Scan(...any) error }) (*domain.SpoolUsage, error) {
	u := &domain.SpoolUsage{}
	var updated time.Time
	if err := row.Scan(&u.CanvasID, &u.TrayID, &u.Present, &u.Material, &u.Color, &u.Name, &u.Brand,
		&u.CapacityG, &u.UsedG, &u.EstimatedG, &u.Finished, &u.LowNotified, &updated); err != nil {
		return nil, err
	}
	u.UpdatedAt = parseStamp(updated)
	return u, nil
}

// ListSpools returns every tally, ordered by Canvas and slot.
func (s *Store) ListSpools(ctx context.Context, printerID string) ([]*domain.SpoolUsage, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+spoolColumns+` FROM spools WHERE printer_id = $1 ORDER BY canvas_id, tray_id`, printerID)
	if err != nil {
		return nil, fmt.Errorf("list spools: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.SpoolUsage
	for rows.Next() {
		u, err := scanSpool(rows)
		if err != nil {
			return nil, fmt.Errorf("list spools: %w", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list spools: %w", err)
	}
	return out, nil
}

// GetSpool returns one slot's tally, or domain.ErrNotFound.
func (s *Store) GetSpool(ctx context.Context, printerID string, canvasID, trayID int) (*domain.SpoolUsage, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	u, err := scanSpool(s.db.QueryRowContext(ctx,
		`SELECT `+spoolColumns+` FROM spools WHERE printer_id = $1 AND canvas_id = $2 AND tray_id = $3`, printerID, canvasID, trayID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("get spool %d/%d: %w", canvasID, trayID, domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get spool %d/%d: %w", canvasID, trayID, err)
	}
	return u, nil
}

// SaveSpool creates or replaces the tally of u's slot.
func (s *Store) SaveSpool(ctx context.Context, printerID string, u *domain.SpoolUsage) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO spools (printer_id, `+spoolColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		 ON CONFLICT (printer_id, canvas_id, tray_id) DO UPDATE SET
		   present = excluded.present, material = excluded.material, color = excluded.color,
		   name = excluded.name, brand = excluded.brand, capacity_g = excluded.capacity_g,
		   used_g = excluded.used_g, estimated_g = excluded.estimated_g, finished = excluded.finished,
		   low_notified = excluded.low_notified, updated_at = excluded.updated_at`,
		printerID, u.CanvasID, u.TrayID, u.Present, u.Material, u.Color, u.Name, u.Brand,
		u.CapacityG, u.UsedG, u.EstimatedG, u.Finished, u.LowNotified, stamp(now))
	if err != nil {
		return fmt.Errorf("save spool %d/%d: %w", u.CanvasID, u.TrayID, err)
	}
	u.UpdatedAt = now
	return nil
}

// GetPrintTally returns the print tally, or domain.ErrNotFound.
func (s *Store) GetPrintTally(ctx context.Context, printerID string) (*domain.PrintTally, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	p := &domain.PrintTally{}
	var updated time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at FROM print_tally WHERE printer_id = $1`, printerID,
	).Scan(&p.Job, &p.Filename, &p.TotalG, &p.Filaments, &p.Progress, &p.CanvasID, &p.TrayID, &p.Ended, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("get print tally: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get print tally: %w", err)
	}
	p.UpdatedAt = parseStamp(updated)
	return p, nil
}

// SavePrintTally replaces the print tally, and adds what it accounted to the
// printer's filament total.
func (s *Store) SavePrintTally(ctx context.Context, printerID string, p *domain.PrintTally) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save print tally: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	_, err = tx.ExecContext(ctx,
		`INSERT INTO print_tally (printer_id, job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (printer_id) DO UPDATE SET
		   job = excluded.job, filename = excluded.filename, total_g = excluded.total_g,
		   filaments = excluded.filaments, progress = excluded.progress, canvas_id = excluded.canvas_id,
		   tray_id = excluded.tray_id, ended = excluded.ended, updated_at = excluded.updated_at`,
		printerID, p.Job, p.Filename, p.TotalG, p.Filaments, p.Progress, p.CanvasID, p.TrayID, p.Ended, stamp(now))
	if err != nil {
		return fmt.Errorf("save print tally: %w", err)
	}
	if p.AddedG > 0 {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO printer_stats (printer_id, filament_total_g, filament_since_us) VALUES ($1, $2, $3)
			 ON CONFLICT (printer_id) DO UPDATE SET
			   filament_total_g = COALESCE(printer_stats.filament_total_g, 0) + excluded.filament_total_g,
			   filament_since_us = COALESCE(printer_stats.filament_since_us, excluded.filament_since_us)`,
			printerID, p.AddedG, now.UnixMicro()); err != nil {
			return fmt.Errorf("save print tally: the filament total: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save print tally: %w", err)
	}
	p.UpdatedAt, p.AddedG = now, 0
	return nil
}

// CreateJamFallback records c. Its ID is generated here.
func (s *Store) CreateJamFallback(ctx context.Context, printerID string, c *domain.JamFallback) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	id := "chg_" + uuid.New().String()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO spool_changes (printer_id, id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		printerID, id, c.Job, c.Exception, c.CanvasID, c.FromTray, c.ToTray, int(c.State), c.Reason, c.UsedG, c.CapacityG, stamp(now), stamp(now))
	if err != nil {
		return fmt.Errorf("create jam fallback: %w", err)
	}
	c.ID, c.CreatedAt, c.UpdatedAt = id, now, now
	return nil
}

// UpdateJamFallback stores everything of c but its state.
func (s *Store) UpdateJamFallback(ctx context.Context, printerID string, c *domain.JamFallback) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx,
		`UPDATE spool_changes SET job = $1, exception = $2, canvas_id = $3, from_tray = $4, to_tray = $5, reason = $6,
		   used_g = $7, capacity_g = $8, updated_at = $9 WHERE printer_id = $10 AND id = $11`,
		c.Job, c.Exception, c.CanvasID, c.FromTray, c.ToTray, c.Reason, c.UsedG, c.CapacityG, stamp(now), printerID, c.ID)
	if err != nil {
		return fmt.Errorf("update jam fallback %s: %w", c.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("update jam fallback %s: %w", c.ID, domain.ErrNotFound)
	}
	c.UpdatedAt = now
	return nil
}

// LatestJamFallback returns the newest fallback, or domain.ErrNotFound.
func (s *Store) LatestJamFallback(ctx context.Context, printerID string) (*domain.JamFallback, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	c := &domain.JamFallback{}
	var state int
	var created, updated time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at
		 FROM spool_changes WHERE printer_id = $1 ORDER BY seq DESC LIMIT 1`, printerID,
	).Scan(&c.ID, &c.Job, &c.Exception, &c.CanvasID, &c.FromTray, &c.ToTray, &state, &c.Reason, &c.UsedG, &c.CapacityG, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("latest jam fallback: %w", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("latest jam fallback: %w", err)
	}
	c.State, c.CreatedAt, c.UpdatedAt = domain.FallbackState(state), parseStamp(created), parseStamp(updated)
	return c, nil
}

// JamFallbackStateAccessor reads a fallback's state for its state machine.
func (s *Store) JamFallbackStateAccessor(printerID, id string) func(ctx context.Context) (stateless.State, error) {
	return func(ctx context.Context) (stateless.State, error) {
		if err := domain.CheckPrinterID(printerID); err != nil {
			return nil, err
		}
		var state int
		err := s.db.QueryRowContext(ctx, `SELECT state FROM spool_changes WHERE printer_id = $1 AND id = $2`, printerID, id).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("jam fallback %s: %w", id, domain.ErrNotFound)
		}
		if err != nil {
			return nil, fmt.Errorf("jam fallback %s: %w", id, err)
		}
		return domain.FallbackState(state), nil
	}
}

// JamFallbackStateMutator writes a fallback's state for its state machine.
func (s *Store) JamFallbackStateMutator(printerID, id string) func(ctx context.Context, state stateless.State) error {
	return func(ctx context.Context, state stateless.State) error {
		if err := domain.CheckPrinterID(printerID); err != nil {
			return err
		}
		cs, ok := state.(domain.FallbackState)
		if !ok {
			return fmt.Errorf("jam fallback %s: state %v is not a FallbackState", id, state)
		}
		res, err := s.db.ExecContext(ctx, `UPDATE spool_changes SET state = $1, updated_at = $2 WHERE printer_id = $3 AND id = $4`,
			int(cs), stamp(time.Now()), printerID, id)
		if err != nil {
			return fmt.Errorf("jam fallback %s: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("jam fallback %s: %w", id, domain.ErrNotFound)
		}
		return nil
	}
}

// LogTransition appends one state change to the audit log.
func (s *Store) LogTransition(ctx context.Context, printerID string, entityType, entityID string, from, to domain.FallbackState, trigger domain.FallbackTrigger, actor domain.Actor) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	if err := actor.Check(); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO state_transitions (printer_id, entity_type, entity_id, from_state, to_state, trigger, actor_subject, actor_type, actor_issuer, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		printerID, entityType, entityID, from.String(), to.String(), trigger.String(), actor.Subject, string(actor.Type), actor.Issuer, stamp(time.Now()))
	if err != nil {
		return fmt.Errorf("log transition of %s %s: %w", entityType, entityID, err)
	}
	return nil
}

// Transitions returns the audit log of one entity, oldest first, as
// "from>to(trigger)" entries. It is for tests and diagnostics.
func (s *Store) Transitions(ctx context.Context, printerID string, entityType, entityID string) ([]string, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT from_state, to_state, trigger FROM state_transitions WHERE printer_id = $1 AND entity_type = $2 AND entity_id = $3 ORDER BY id`,
		printerID, entityType, entityID)
	if err != nil {
		return nil, fmt.Errorf("transitions of %s %s: %w", entityType, entityID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var from, to, trigger string
		if err := rows.Scan(&from, &to, &trigger); err != nil {
			return nil, fmt.Errorf("transitions of %s %s: %w", entityType, entityID, err)
		}
		out = append(out, from+">"+to+"("+trigger+")")
	}
	return out, rows.Err()
}
