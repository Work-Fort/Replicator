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

const jobColumns = `job_id, printer_id, position, status, source_artifact_id, printable_artifact_id, printable_sha256, options_json, options_hash,
	created_by, created_us, updated_us, dispatch_fence_reason, attempt_id, printer_job_uuid, reconciled_no_id, pause_generation, pause_conn_gen, pause_consumed,
	person_issuer, person_subject, person_name, started_us, ended_us, last_layer`

const challengeColumns = `token_sha256, printer_id, job_id, queue_version, connection_generation, printable_sha256, options_hash,
	bound_human_issuer, bound_human_subject, expires_us, state`

func scanJob(row interface{ Scan(...any) error }) (*domain.PrintJob, error) {
	j := &domain.PrintJob{}
	var options string
	var created, updated int64
	var started, ended sql.NullInt64
	if err := row.Scan(&j.ID, &j.PrinterID, &j.Position, &j.Status, &j.SourceArtifactID, &j.PrintableArtifactID, &j.PrintableSHA256, &options, &j.OptionsHash,
		&j.CreatedBy, &created, &updated, &j.FenceReason, &j.AttemptID, &j.PrinterJobUUID, &j.ReconciledNoID, &j.PauseGen, &j.PauseConn, &j.PauseConsumed,
		&j.Person.Issuer, &j.Person.Subject, &j.Person.Name, &started, &ended, &j.LastLayer); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(options), &j.Options); err != nil {
		return nil, fmt.Errorf("options of print job %s: %w", j.ID, err)
	}
	j.CreatedAt, j.UpdatedAt = time.UnixMicro(created).UTC(), time.UnixMicro(updated).UTC()
	j.StartedAt, j.EndedAt = timeOf(started), timeOf(ended)
	return j, nil
}

// microsOf is a time as it is stored in microseconds, NULL for the zero one, and
// timeOf is the way back.
func microsOf(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.UnixMicro(), Valid: !t.IsZero()}
}

func timeOf(us sql.NullInt64) time.Time {
	if !us.Valid {
		return time.Time{}
	}
	return time.UnixMicro(us.Int64).UTC()
}

func secondsOf(j *domain.PrintJob) sql.NullInt64 {
	d, ok := j.Duration()
	return sql.NullInt64{Int64: int64(d / time.Second), Valid: ok}
}

func scanJobs(rows *sql.Rows, err error) ([]*domain.PrintJob, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*domain.PrintJob
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func scanChallenge(row interface{ Scan(...any) error }) (*domain.ConfirmationChallenge, error) {
	c := &domain.ConfirmationChallenge{}
	var expires int64
	err := row.Scan(&c.TokenSHA256, &c.PrinterID, &c.JobID, &c.QueueVersion, &c.ConnectionGeneration, &c.PrintableSHA256, &c.OptionsHash,
		&c.HumanIssuer, &c.HumanSubject, &expires, &c.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.ExpiresAt = time.UnixMicro(expires).UTC()
	return c, nil
}

// RegisterPrinter makes the printer known, if it is not yet, and begins to count
// the prints of its queue.
func (s *Store) RegisterPrinter(ctx context.Context, p domain.PrinterInfo) error {
	if err := domain.CheckPrinterID(p.ID); err != nil {
		return err
	}
	now := stamp(time.Now())
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO printers (printer_id, display_name, driver, created_at, updated_at) VALUES ($1, $2, $3, $4, $5) ON CONFLICT (printer_id) DO NOTHING`,
		p.ID, p.DisplayName, p.Driver.String(), now, now); err != nil {
		return fmt.Errorf("register printer %s: %w", p.ID, err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO printer_stats (printer_id, queue_since_us) VALUES ($1, $2)
		 ON CONFLICT (printer_id) DO UPDATE SET queue_since_us = COALESCE(printer_stats.queue_since_us, excluded.queue_since_us)`,
		p.ID, time.Now().UnixMicro()); err != nil {
		return fmt.Errorf("register printer %s: %w", p.ID, err)
	}
	return nil
}

// UpdateQueue runs change on the printer's queue in one transaction.
func (s *Store) UpdateQueue(ctx context.Context, printerID string, change func(tx *domain.QueueTx) error) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	db, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("print queue of %s: %w", printerID, err)
	}
	defer func() { _ = db.Rollback() }() // nothing after a commit
	if err := updateQueue(ctx, db, printerID, change); err != nil {
		return err
	}
	if err := db.Commit(); err != nil {
		return fmt.Errorf("print queue of %s: commit: %w", printerID, err)
	}
	return nil
}

func updateQueue(ctx context.Context, db *sql.Tx, printerID string, change func(tx *domain.QueueTx) error) error {
	fail := func(what string, err error) error {
		return fmt.Errorf("print queue of %s: %s: %w", printerID, what, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO printer_queue_state (printer_id) VALUES ($1) ON CONFLICT (printer_id) DO NOTHING`, printerID); err != nil {
		return fail("register", err)
	}
	tx := &domain.QueueTx{PrinterID: printerID}
	if err := db.QueryRowContext(ctx,
		`SELECT queue_version, connection_generation, pause_generation FROM printer_queue_state WHERE printer_id = $1 FOR UPDATE`, printerID,
	).Scan(&tx.Version, &tx.ConnGen, &tx.PauseGen); err != nil {
		return fail("read the state", err)
	}
	version, conn, pause := tx.Version, tx.ConnGen, tx.PauseGen
	var err error
	if tx.Jobs, err = scanJobs(db.QueryContext(ctx, `SELECT `+jobColumns+` FROM print_jobs WHERE printer_id = $1 AND position > 0 ORDER BY position, job_id`, printerID)); err != nil {
		return fail("read the jobs", err)
	}
	tx.Challenge, err = scanChallenge(db.QueryRowContext(ctx, `SELECT `+challengeColumns+` FROM confirmation_challenges WHERE printer_id = $1 AND state = 'active'`, printerID))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fail("read the challenge", err)
	}
	was := map[string]domain.JobState{}
	for _, j := range tx.Jobs {
		was[j.ID] = j.JobState
	}
	var ended []*domain.PrintJob
	tx.LoadJob = func(id string) (*domain.PrintJob, error) {
		j, err := scanJob(db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM print_jobs WHERE printer_id = $1 AND job_id = $2 AND position = 0`, printerID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrNotFound
		}
		if err != nil {
			return nil, fail("read a job", err)
		}
		was[j.ID] = j.JobState
		ended = append(ended, j)
		return j, nil
	}
	tx.UUIDOfOther = func(jobID, uuid string) (bool, error) {
		var n int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM print_jobs WHERE printer_id = $1 AND printer_job_uuid = $2 AND job_id <> $3`, printerID, uuid, jobID).Scan(&n)
		if err != nil {
			return false, fail("look up a print", err)
		}
		return n > 0, nil
	}

	if err := change(tx); err != nil {
		return err
	}

	if tx.Version < version || tx.ConnGen < conn || tx.PauseGen < pause {
		return fail("store the state", errors.New("a number that only grows went back"))
	}
	if _, err := db.ExecContext(ctx, `UPDATE printer_queue_state SET queue_version = $1, connection_generation = $2, pause_generation = $3 WHERE printer_id = $4`,
		tx.Version, int64(tx.ConnGen), int64(tx.PauseGen), printerID); err != nil {
		return fail("store the state", err)
	}
	for _, j := range append(ended, tx.Jobs...) {
		before, known := was[j.ID]
		switch {
		case !known:
			options, err := json.Marshal(j.Options)
			if err != nil {
				return fail("store a job", err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO print_jobs (`+jobColumns+`, duration_s) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26)`,
				j.ID, printerID, j.Position, string(j.Status), j.SourceArtifactID, j.PrintableArtifactID, j.PrintableSHA256, string(options), j.OptionsHash,
				j.CreatedBy, j.CreatedAt.UnixMicro(), j.UpdatedAt.UnixMicro(), j.FenceReason, j.AttemptID, j.PrinterJobUUID, j.ReconciledNoID,
				int64(j.PauseGen), int64(j.PauseConn), j.PauseConsumed,
				j.Person.Issuer, j.Person.Subject, j.Person.Name, microsOf(j.StartedAt), microsOf(j.EndedAt), j.LastLayer, secondsOf(j)); err != nil {
				return fail("add a job", err)
			}
		case before != j.JobState:
			if _, err := db.ExecContext(ctx,
				`UPDATE print_jobs SET position = $1, status = $2, updated_us = $3, dispatch_fence_reason = $4, attempt_id = $5, printer_job_uuid = $6,
				   reconciled_no_id = $7, pause_generation = $8, pause_conn_gen = $9, pause_consumed = $10,
				   person_issuer = $11, person_subject = $12, person_name = $13, started_us = $14, ended_us = $15, last_layer = $16, duration_s = $17
				 WHERE printer_id = $18 AND job_id = $19`,
				j.Position, string(j.Status), j.UpdatedAt.UnixMicro(), j.FenceReason, j.AttemptID, j.PrinterJobUUID,
				j.ReconciledNoID, int64(j.PauseGen), int64(j.PauseConn), j.PauseConsumed,
				j.Person.Issuer, j.Person.Subject, j.Person.Name, microsOf(j.StartedAt), microsOf(j.EndedAt), j.LastLayer, secondsOf(j),
				printerID, j.ID); err != nil {
				return fail("store a job", err)
			}
		}
	}
	if c := tx.Challenge; c != nil && c.State != domain.ChallengeActive {
		if _, err := db.ExecContext(ctx, `UPDATE confirmation_challenges SET state = $1 WHERE token_sha256 = $2`, string(c.State), c.TokenSHA256); err != nil {
			return fail("end the challenge", err)
		}
	}
	if c := tx.NewChallenge; c != nil {
		if _, err := db.ExecContext(ctx, `INSERT INTO confirmation_challenges (`+challengeColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			c.TokenSHA256, printerID, c.JobID, c.QueueVersion, int64(c.ConnectionGeneration), c.PrintableSHA256, c.OptionsHash,
			c.HumanIssuer, c.HumanSubject, c.ExpiresAt.UnixMicro(), string(c.State)); err != nil {
			return fail("add a challenge", err)
		}
	}
	return appendAudit(ctx, db, printerID, tx.Audit)
}

func appendAudit(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, printerID string, events []domain.AuditEvent) error {
	for _, e := range events {
		if err := e.Actor.Check(); err != nil {
			return err
		}
		meta := ""
		if len(e.Metadata) > 0 {
			b, err := json.Marshal(e.Metadata)
			if err != nil {
				return fmt.Errorf("audit %s of %s: %w", e.Action, e.EntityID, err)
			}
			meta = string(b)
		}
		if _, err := db.ExecContext(ctx,
			`INSERT INTO state_transitions (printer_id, entity_type, entity_id, from_state, to_state, trigger, actor_issuer, actor_subject, actor_type, metadata_json, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			printerID, e.EntityType, e.EntityID, e.From, e.To, e.Action, e.Actor.Issuer, e.Actor.Subject, string(e.Actor.Type), meta, stamp(time.Now())); err != nil {
			return fmt.Errorf("audit %s of %s: %w", e.Action, e.EntityID, err)
		}
	}
	return nil
}

// AppendAudit stores events that go with no change of the queue.
func (s *Store) AppendAudit(ctx context.Context, printerID string, events ...domain.AuditEvent) error {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return err
	}
	return appendAudit(ctx, s.db, printerID, events)
}

// GetPrintJob returns a job and the version of its queue, or
// domain.ErrNotFound.
func (s *Store) GetPrintJob(ctx context.Context, id string) (*domain.PrintJob, int64, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM print_jobs WHERE job_id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("get print job: %w", err)
	}
	version, err := s.queueVersion(ctx, j.PrinterID)
	return j, version, err
}

func (s *Store) queueVersion(ctx context.Context, printerID string) (int64, error) {
	version := int64(1)
	err := s.db.QueryRowContext(ctx, `SELECT queue_version FROM printer_queue_state WHERE printer_id = $1`, printerID).Scan(&version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("queue version of %s: %w", printerID, err)
	}
	return version, nil
}

// ListPrintJobs returns the jobs in the queue by position, then those that
// ended, newest first, then by ID.
func (s *Store) ListPrintJobs(ctx context.Context, printerID string, after *domain.JobCursor, limit int) ([]*domain.PrintJob, int64, error) {
	if err := domain.CheckPrinterID(printerID); err != nil {
		return nil, 0, err
	}
	version, err := s.queueVersion(ctx, printerID)
	if err != nil {
		return nil, 0, err
	}
	var out []*domain.PrintJob
	if after == nil || after.Position > 0 {
		from := 0
		if after != nil {
			from = after.Position
		}
		out, err = scanJobs(s.db.QueryContext(ctx,
			`SELECT `+jobColumns+` FROM print_jobs WHERE printer_id = $1 AND position > $2 ORDER BY position, job_id LIMIT $3`, printerID, from, limit))
		if err != nil {
			return nil, 0, fmt.Errorf("list print jobs: %w", err)
		}
		after = nil
	}
	if len(out) < limit {
		at, id := int64(1)<<62, ""
		if after != nil {
			at, id = after.UpdatedAt.UnixMicro(), after.ID
		}
		ended, err := scanJobs(s.db.QueryContext(ctx,
			`SELECT `+jobColumns+` FROM print_jobs WHERE printer_id = $1 AND position = 0 AND (updated_us < $2 OR updated_us = $3 AND job_id > $4)
			 ORDER BY updated_us DESC, job_id LIMIT $5`, printerID, at, at, id, limit-len(out)))
		if err != nil {
			return nil, 0, fmt.Errorf("list print jobs: %w", err)
		}
		out = append(out, ended...)
	}
	return out, version, nil
}

// FindChallenge returns the challenge with a token digest, or
// domain.ErrNotFound.
func (s *Store) FindChallenge(ctx context.Context, tokenSHA256 string) (*domain.ConfirmationChallenge, error) {
	c, err := scanChallenge(s.db.QueryRowContext(ctx, `SELECT `+challengeColumns+` FROM confirmation_challenges WHERE token_sha256 = $1`, tokenSHA256))
	if err != nil {
		return nil, fmt.Errorf("find a confirmation challenge: %w", err)
	}
	return c, nil
}
