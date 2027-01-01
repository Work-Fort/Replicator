package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// ClaimBridgedPrinter makes the printer its owner's, or renames it.
func (s *Store) ClaimBridgedPrinter(ctx context.Context, p domain.BridgedPrinter) error {
	if err := domain.CheckPrinterID(p.ID); err != nil {
		return err
	}
	if p.Owner.Issuer == "" || p.Owner.Subject == "" {
		return domain.Invalidf("a bridged printer needs an owner")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("claim printer %s: %w", p.ID, err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	if err := claimBridgedPrinter(ctx, tx, p); err != nil {
		return fmt.Errorf("claim printer %s: %w", p.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("claim printer %s: commit: %w", p.ID, err)
	}
	return nil
}

func claimBridgedPrinter(ctx context.Context, tx *sql.Tx, p domain.BridgedPrinter) error {
	now := stamp(time.Now())
	// A claim of the same ID that is under way is waited for here.
	res, err := tx.ExecContext(ctx,
		`INSERT INTO printers (printer_id, display_name, driver, created_at, updated_at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (printer_id) DO NOTHING`,
		p.ID, p.DisplayName, p.Driver.String(), now, now)
	if err != nil {
		return err
	}
	added, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if added == 1 {
		_, err := tx.ExecContext(ctx, `INSERT INTO bridged_printers (printer_id, owner_issuer, owner_subject) VALUES ($1, $2, $3)`, p.ID, p.Owner.Issuer, p.Owner.Subject)
		return err
	}
	var owner domain.BridgeOwner
	var driver string
	err = tx.QueryRowContext(ctx,
		`SELECT b.owner_issuer, b.owner_subject, p.driver FROM bridged_printers b JOIN printers p ON p.printer_id = b.printer_id WHERE b.printer_id = $1`, p.ID,
	).Scan(&owner.Issuer, &owner.Subject, &driver)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return domain.ErrPrinterTaken
	case err != nil:
		return err
	case owner != p.Owner:
		return domain.ErrPrinterTaken
	case driver != p.Driver.String():
		return domain.Invalidf("the printer was bridged with another driver before")
	}
	_, err = tx.ExecContext(ctx, `UPDATE printers SET display_name = $1, updated_at = $2 WHERE printer_id = $3 AND display_name <> $4`, p.DisplayName, now, p.ID, p.DisplayName)
	return err
}

// ListBridgedPrinters returns the bridged printers, by ID.
func (s *Store) ListBridgedPrinters(ctx context.Context) ([]domain.BridgedPrinter, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.printer_id, p.display_name, p.driver, b.owner_issuer, b.owner_subject
		 FROM bridged_printers b JOIN printers p ON p.printer_id = b.printer_id ORDER BY p.printer_id`)
	if err != nil {
		return nil, fmt.Errorf("list bridged printers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.BridgedPrinter
	for rows.Next() {
		var p domain.BridgedPrinter
		var driver string
		if err := rows.Scan(&p.ID, &p.DisplayName, &driver, &p.Owner.Issuer, &p.Owner.Subject); err != nil {
			return nil, fmt.Errorf("list bridged printers: %w", err)
		}
		for _, d := range []domain.PrinterDriver{domain.DriverElegooCC2, domain.DriverFake} {
			if d.String() == driver {
				p.Driver = d
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list bridged printers: %w", err)
	}
	return out, nil
}
