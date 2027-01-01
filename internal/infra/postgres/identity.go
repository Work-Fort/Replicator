package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// printerTables are the tables whose records belong to a printer.
var printerTables = []string{
	"spools", "print_tally", "spool_changes", "state_transitions",
	"lifetime_baselines", "lifetime_jobs", "lifetime_milestones",
	"maintenance_intervals", "maintenance_records", "maintenance_reminders", "maintenance_log",
}

// ResolvePrimaryPrinter finds or registers the daemon's own printer.
func (s *Store) ResolvePrimaryPrinter(ctx context.Context, req domain.PrinterIdentityRequest) (domain.PrimaryPrinter, error) {
	p, err := s.resolvePrimaryPrinter(ctx, req)
	if err != nil {
		return domain.PrimaryPrinter{}, fmt.Errorf("resolve the printer's identity: %w", err)
	}
	return p, nil
}

func (s *Store) resolvePrimaryPrinter(ctx context.Context, req domain.PrinterIdentityRequest) (domain.PrimaryPrinter, error) {
	none := domain.PrimaryPrinter{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return none, err
	}
	defer func() { _ = tx.Rollback() }()
	// One daemon at a time: another one waits here, and then sees what this
	// one decided. Readers are not held up.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE daemon_identity IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return none, err
	}
	st, err := identityState(ctx, tx)
	if err != nil {
		return none, err
	}
	p, err := req.Decide(st)
	if err != nil {
		return none, err
	}
	now := stamp(time.Now())
	if !p.New {
		if _, err := tx.ExecContext(ctx,
			`UPDATE printers SET display_name = $1, driver = $2, updated_at = $3
			 WHERE printer_id = $4 AND (display_name <> $5 OR driver <> $6)`,
			req.DisplayName, req.Driver.String(), now, p.ID, req.DisplayName, req.Driver.String()); err != nil {
			return none, err
		}
		return p, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO printers (printer_id, display_name, driver, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)`,
		p.ID, req.DisplayName, req.Driver.String(), now, now); err != nil {
		return none, err
	}
	if p.Adopted {
		for _, table := range printerTables {
			if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET printer_id = $1 WHERE printer_id = $2`, p.ID, domain.LegacyPrinterID); err != nil {
				return none, fmt.Errorf("%s: %w", table, err)
			}
		}
		// The foreign keys refuse this if a record were left behind.
		if _, err := tx.ExecContext(ctx, `DELETE FROM printers WHERE printer_id = $1`, domain.LegacyPrinterID); err != nil {
			return none, err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO daemon_identity (id, primary_printer_id) VALUES (1, $1)`, p.ID); err != nil {
		return none, err
	}
	return p, tx.Commit()
}

func identityState(ctx context.Context, tx *sql.Tx) (domain.PrinterIdentityState, error) {
	var st domain.PrinterIdentityState
	err := tx.QueryRowContext(ctx, `SELECT primary_printer_id FROM daemon_identity WHERE id = 1`).Scan(&st.Primary)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT printer_id FROM printers ORDER BY printer_id`)
	if err != nil {
		return st, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return st, err
		}
		st.Printers = append(st.Printers, id)
	}
	return st, rows.Err()
}
