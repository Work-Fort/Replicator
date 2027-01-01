package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// dispatch is one confirmed start.
type dispatch struct {
	job       domain.PrintJob
	attemptID string
	// link and conn are the connection the start was confirmed for, and breaks
	// is what the printer's count was then.
	link, conn, breaks uint64

	// Guarded by the printer's mu.

	sent   bool
	cancel context.CancelFunc // ends the upload
}

// outcome is how a start ended.
type outcome string

const (
	startAccepted outcome = "accepted"
	startRefused  outcome = "refused"
	// startNotSent: it is certain that no part of the start was sent.
	startNotSent outcome = "not_sent"
	startLost    outcome = "reply_lost"
)

// unbroken reports whether nothing ended the start since it was confirmed.
func (p *queuePrinter) unbroken(d *dispatch) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.up && p.link == d.link && p.conn == d.conn && p.breaks == d.breaks
}

// reserve hands a start that is stored as DISPATCHING to Run.
func (p *queuePrinter) reserve(d *dispatch) {
	p.mu.Lock()
	p.dispatch, p.live = d, nil
	p.mu.Unlock()
	p.work <- d
}

// dispatch makes one start: the upload, the last check, the command once, and
// its answer.
func (q *QueueService) dispatch(ctx context.Context, p *queuePrinter, d *dispatch) {
	replies, err := q.start(ctx, p, d)
	if ctx.Err() != nil {
		return // Recover takes it from here
	}
	result := func(o outcome, uuid string) {
		p.push(queueEvent{kind: eventResult, dispatch: d, outcome: o, uuid: uuid})
	}
	if errors.Is(err, domain.ErrNotSent) {
		q.log.Warn("a confirmed print was not started", "printer_id", p.info.ID, "job_id", d.job.ID, "error", err)
		result(startNotSent, "")
		return
	}
	if err != nil {
		q.log.Error("it is not known whether a print started", "printer_id", p.info.ID, "job_id", d.job.ID, "error", err)
		result(startLost, "")
		return
	}
	timeout := time.NewTimer(q.cfg.ReplyTimeout)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timeout.C:
			result(startLost, "") // a late answer can still bring the printer's ID
		case r, ok := <-replies:
			switch {
			case !ok:
				result(startLost, "")
				return
			case r.NotSent:
				result(startNotSent, "")
				return
			case r.Lost:
				result(startLost, r.PrinterJobUUID)
			case r.Accepted:
				result(startAccepted, r.PrinterJobUUID)
				return
			default:
				result(startRefused, r.PrinterJobUUID)
				return
			}
		}
	}
}

func notSent(why string, cause error) error {
	return &domain.Error{Kind: domain.ErrNotSent, Msg: why, Cause: cause}
}

// start brings the file to the printer and sends the start. Its error is
// domain.ErrNotSent wherever nothing of the start was sent.
func (q *QueueService) start(ctx context.Context, p *queuePrinter, d *dispatch) (<-chan domain.StartReply, error) {
	select { // one start prepares the printer at a time
	case <-p.writer:
		defer func() { p.writer <- struct{}{} }()
	case <-ctx.Done():
		return nil, notSent("the daemon stops", ctx.Err())
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	d.cancel = cancel
	p.mu.Unlock()

	if err := q.prepare(wctx, p, d); err != nil {
		return nil, err
	}
	p.mu.Lock()
	written := p.obsSeq
	p.mu.Unlock()
	if err := q.awaitReady(wctx, p, d, written); err != nil {
		return nil, err
	}
	if q.cfg.BeforeMotion != nil {
		q.cfg.BeforeMotion("start")
	}

	var replies <-chan domain.StartReply
	sending := false
	err := q.locked(wctx, p, func(sight) error {
		j, _, err := q.cfg.Store.GetPrintJob(wctx, d.job.ID)
		if err != nil {
			return err
		}
		if j.Status != domain.JobDispatching || j.AttemptID != d.attemptID || j.Position != 1 {
			return errors.New("the job is no longer being started")
		}
		// From here to the command is one step to an emergency stop, to the link
		// and to an observation: they need the same lock.
		p.mu.Lock()
		defer p.mu.Unlock()
		if wctx.Err() != nil || p.dispatch != d || p.link != d.link || p.conn != d.conn || p.breaks != d.breaks ||
			p.obsSeq <= written || !p.isFresh(q.cfg.Now(), q.cfg.MaxAge) || !p.obs.StartReady() {
			return errors.New("the printer changed since the confirmation")
		}
		d.sent, sending = true, true
		replies, err = p.driver.SendStart(d.link, domain.StartCommand{AttemptID: d.attemptID, Filename: d.filename(), Options: d.job.Options})
		if errors.Is(err, domain.ErrNotSent) {
			d.sent, sending = false, false
		}
		return err
	})
	if err != nil && !sending {
		return nil, notSent("last check", err)
	}
	return replies, err
}

// filename is the file's name on the printer: that of this one start, so no
// other file takes its place, and a printer that reports the name of what it
// prints reports the attempt.
func (d *dispatch) filename() string { return domain.AttemptFilename(d.attemptID) }

// prepare makes the writes that come before a start. They are for the
// connection of the confirmation, and each only while nothing ended the start.
func (q *QueueService) prepare(ctx context.Context, p *queuePrinter, d *dispatch) error {
	a, err := q.cfg.Records.GetArtifact(ctx, d.job.PrintableArtifactID)
	if err != nil {
		return notSent("the file is not stored any more", err)
	}
	// Read once before the printer gets any of it, and again on the way there.
	if err := q.withFile(ctx, a, d, func(r io.Reader) error {
		_, err := io.Copy(io.Discard, r)
		return err
	}); err != nil {
		return err
	}
	if !p.unbroken(d) {
		return notSent("the printer changed before the upload", nil)
	}
	if up, ok := p.driver.(domain.ArtifactUploader); ok {
		if a.SHA256 != d.job.PrintableSHA256 {
			return notSent("the file is not the one that was confirmed", nil)
		}
		if err := up.UploadArtifact(ctx, d.link, d.attemptID, *a); err != nil {
			return notSent("the file did not get to the printer", err)
		}
	} else if err := q.withFile(ctx, a, d, func(r io.Reader) error {
		return p.driver.Upload(ctx, d.link, domain.PrintFile{Name: d.filename(), Size: a.SizeBytes, Body: r})
	}); err != nil {
		return err
	}
	if refill := d.job.Options.AutoRefill; refill != nil {
		if !p.unbroken(d) {
			return notSent("the printer changed during the upload", nil)
		}
		if err := p.driver.SetAutoRefill(ctx, d.link, *refill); err != nil {
			return notSent("the printer did not take a setting", err)
		}
	}
	return nil
}

// withFile gives use the bytes of a stored file, and fails unless it read
// exactly those that were confirmed.
func (q *QueueService) withFile(ctx context.Context, a *domain.Artifact, d *dispatch, use func(r io.Reader) error) error {
	f, err := q.cfg.Objects.OpenObject(ctx, a.Kind.Area(), a.Version)
	if err != nil {
		return notSent("the file cannot be read", err)
	}
	defer func() { _ = f.Close() }()
	r := &hashingReader{r: f, sum: sha256.New()}
	if err := use(r); err != nil {
		return notSent("the file did not get to the printer", err)
	}
	if hex.EncodeToString(r.sum.Sum(nil)) != d.job.PrintableSHA256 {
		return notSent("the file is not the one that was confirmed", nil)
	}
	return nil
}

type hashingReader struct {
	r   io.Reader
	sum hash.Hash
}

func (h *hashingReader) Read(b []byte) (int, error) {
	n, err := h.r.Read(b)
	h.sum.Write(b[:n])
	return n, err
}

// awaitReady returns once an observation made after the last write shows a
// printer that is ready.
func (q *QueueService) awaitReady(ctx context.Context, p *queuePrinter, d *dispatch, written uint64) error {
	timeout := time.NewTimer(q.cfg.MaxAge)
	defer timeout.Stop()
	for {
		p.mu.Lock()
		broken := p.breaks != d.breaks
		ready := p.obsSeq > written && p.isFresh(q.cfg.Now(), q.cfg.MaxAge) && p.obs.StartReady()
		changed := p.changed
		p.mu.Unlock()
		switch {
		case broken:
			return notSent("the printer changed since the confirmation", nil)
		case ready:
			return nil
		}
		select {
		case <-changed:
		case <-timeout.C:
			return notSent("the printer did not show that it is ready", nil)
		case <-ctx.Done():
			return notSent("the start was ended", ctx.Err())
		}
	}
}

// applyResult stores how a start ended. Only a job that is still DISPATCHING
// for this attempt gets a status from it: a fence is not ended by an answer that
// comes late. The printer's ID in one is stored, to know the print by. The
// caller holds ops.
func (q *QueueService) applyResult(ctx context.Context, p *queuePrinter, e queueEvent) error {
	d := e.dispatch
	err := q.update(ctx, p, change{
		action: "start_" + string(e.outcome), actor: domain.DaemonActor, meta: map[string]string{"attempt_id": d.attemptID},
	}, func(tx *domain.QueueTx) error {
		j := tx.Job(d.job.ID)
		if j == nil {
			var err error
			if j, err = tx.LoadJob(d.job.ID); err != nil {
				return err
			}
		}
		if j.AttemptID != d.attemptID {
			return nil
		}
		if e.uuid != "" && j.PrinterJobUUID == "" {
			other, err := tx.UUIDOfOther(j.ID, e.uuid)
			if err != nil {
				return err
			}
			if !other {
				j.PrinterJobUUID = e.uuid
			}
		}
		if j.Status != domain.JobDispatching {
			return nil
		}
		switch e.outcome {
		case startAccepted:
			j.SetStatus(domain.JobPrinting)
			p.unseen, p.unseenUntil = d.attemptID, q.cfg.Now().Add(q.cfg.MaxAge)
		case startRefused:
			j.SetStatus(domain.JobFailed)
		case startNotSent:
			j.SetStatus(domain.JobQueued)
		default:
			j.Fence(string(startLost))
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.mu.Lock()
	if p.dispatch == d {
		p.dispatch = nil
	}
	p.mu.Unlock()
	return nil
}
