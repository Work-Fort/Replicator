// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const cadColumns = `id, title, channel_id, live_design_id, message_id, endpoint_id, preview_ref, host, port, owner_issuer, owner_subject,
	live, generation, writer_type, writer_issuer, writer_subject, writer_since, step, step_digest, step_result, document_name, document, resume,
	created_at, updated_at`

func scanCADDesign(row interface{ Scan(...any) error }) (*domain.CADDesign, error) {
	d := &domain.CADDesign{}
	var result, resume string
	var since, created, updated time.Time
	err := row.Scan(&d.ID, &d.Title, &d.ChannelID, &d.LiveDesignID, &d.MessageID, &d.Preview.EndpointID, &d.Preview.Ref, &d.Address.Host, &d.Address.Port,
		&d.OwnerIssuer, &d.OwnerSubject, &d.Live, &d.Writer.Generation, &d.Writer.Type, &d.Writer.Issuer, &d.Writer.Subject, &since,
		&d.Step, &d.StepDigest, &result, &d.State.Document.Name, &d.State.Document.Text, &resume, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrCADNotFound
	}
	if err != nil {
		return nil, err
	}
	if result != "" {
		d.StepResult = json.RawMessage(result)
	}
	if err := json.Unmarshal([]byte(resume), &d.State.Resume); err != nil {
		return nil, err
	}
	d.Writer.Since, d.CreatedAt, d.UpdatedAt = parseStamp(since), parseStamp(created), parseStamp(updated)
	return d, nil
}

// CreateCADDesign stores a new live design, and sets its times.
func (s *Store) CreateCADDesign(ctx context.Context, d *domain.CADDesign) error {
	resume, err := json.Marshal(d.State.Resume)
	if err != nil {
		return fmt.Errorf("create live design %s: %w", d.ID, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err = s.db.ExecContext(ctx, `INSERT INTO cad_designs (`+cadColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25)`,
		d.ID, d.Title, d.ChannelID, d.LiveDesignID, d.MessageID, d.Preview.EndpointID, d.Preview.Ref, d.Address.Host, d.Address.Port,
		d.OwnerIssuer, d.OwnerSubject, d.Live, d.Writer.Generation, d.Writer.Type, d.Writer.Issuer, d.Writer.Subject, stamp(d.Writer.Since),
		d.Step, d.StepDigest, string(d.StepResult), d.State.Document.Name, d.State.Document.Text, string(resume), stamp(now), stamp(now))
	if err != nil {
		return fmt.Errorf("create live design %s: %w", d.ID, err)
	}
	d.CreatedAt, d.UpdatedAt = now, now
	return nil
}

// GetCADDesign returns a live design, or domain.ErrCADNotFound.
func (s *Store) GetCADDesign(ctx context.Context, id string) (*domain.CADDesign, error) {
	d, err := scanCADDesign(s.db.QueryRowContext(ctx, `SELECT `+cadColumns+` FROM cad_designs WHERE id = $1`, id))
	if err != nil {
		return nil, fmt.Errorf("get live design: %w", err)
	}
	return d, nil
}

// ListOpenCADDesigns returns the designs that are live or have an address.
func (s *Store) ListOpenCADDesigns(ctx context.Context) ([]*domain.CADDesign, error) {
	fail := func(err error) ([]*domain.CADDesign, error) { return nil, fmt.Errorf("list the live designs: %w", err) }
	rows, err := s.db.QueryContext(ctx, `SELECT `+cadColumns+` FROM cad_designs WHERE live OR port <> 0 ORDER BY id`)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.CADDesign
	for rows.Next() {
		d, err := scanCADDesign(rows)
		if err != nil {
			return fail(err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return out, nil
}

// ChangeCADDesign implements domain.CADStore.
func (s *Store) ChangeCADDesign(ctx context.Context, id string, change func(*domain.CADDesign) (*domain.CADCheckpoint, error)) (*domain.CADDesign, error) {
	fail := func(err error) (*domain.CADDesign, error) { return nil, fmt.Errorf("change live design: %w", err) }
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }() // nothing after a commit
	d, err := scanCADDesign(tx.QueryRowContext(ctx, `SELECT `+cadColumns+` FROM cad_designs WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return fail(err)
	}
	saved, err := change(d)
	if err != nil {
		return fail(err)
	}
	resume, err := json.Marshal(d.State.Resume)
	if err != nil {
		return fail(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := tx.ExecContext(ctx, `UPDATE cad_designs SET channel_id = $1, live_design_id = $2, message_id = $3, endpoint_id = $4, preview_ref = $5,
		host = $6, port = $7, live = $8, generation = $9, writer_type = $10, writer_issuer = $11, writer_subject = $12, writer_since = $13,
		step = $14, step_digest = $15, step_result = $16, document_name = $17, document = $18, resume = $19, updated_at = $20 WHERE id = $21`,
		d.ChannelID, d.LiveDesignID, d.MessageID, d.Preview.EndpointID, d.Preview.Ref, d.Address.Host, d.Address.Port, d.Live,
		d.Writer.Generation, d.Writer.Type, d.Writer.Issuer, d.Writer.Subject, stamp(d.Writer.Since),
		d.Step, d.StepDigest, string(d.StepResult), d.State.Document.Name, d.State.Document.Text, string(resume), stamp(now), id); err != nil {
		return fail(err)
	}
	if saved != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cad_checkpoints
			(id, design_id, step, document_name, document, saved_by_issuer, saved_by_subject, saved_by_type, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			saved.ID, id, saved.Step, saved.Document.Name, saved.Document.Text, saved.SavedBy.Issuer, saved.SavedBy.Subject, saved.SavedBy.Type, stamp(now)); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	d.UpdatedAt = now
	return d, nil
}
