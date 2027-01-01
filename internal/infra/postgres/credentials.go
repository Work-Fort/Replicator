package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// GetPrinterCredential returns the printer's sealed credential, or
// domain.ErrNotFound.
func (s *Store) GetPrinterCredential(ctx context.Context, printerID string) (domain.SealedCredential, error) {
	c := domain.SealedCredential{PrinterID: printerID}
	var updated time.Time
	err := s.db.QueryRowContext(ctx,
		`SELECT kid, nonce, ciphertext, updated_at FROM printer_credentials WHERE printer_id = $1`, printerID,
	).Scan(&c.KeyID, &c.Nonce, &c.Ciphertext, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	if err != nil {
		return domain.SealedCredential{}, fmt.Errorf("get the credential of printer %s: %w", printerID, err)
	}
	c.UpdatedAt = parseStamp(updated)
	return c, nil
}

// SavePrinterCredential replaces the printer's sealed credential, with its event.
func (s *Store) SavePrinterCredential(ctx context.Context, c domain.SealedCredential, event domain.AuditEvent) error {
	if err := domain.CheckPrinterID(c.PrinterID); err != nil {
		return err
	}
	fail := func(err error) error { return fmt.Errorf("save the credential of printer %s: %w", c.PrinterID, err) }
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO printer_credentials (printer_id, kid, nonce, ciphertext, updated_at) VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (printer_id) DO UPDATE SET kid = excluded.kid, nonce = excluded.nonce, ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
		c.PrinterID, c.KeyID, c.Nonce, c.Ciphertext, stamp(time.Now())); err != nil {
		return fail(err)
	}
	if err := appendAudit(ctx, tx, c.PrinterID, []domain.AuditEvent{event}); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}
