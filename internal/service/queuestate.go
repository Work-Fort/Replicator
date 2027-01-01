package service

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// queuePrinter is what the queue knows of one printer.
//
// Two locks keep it in order. ops makes the changes of the stored queue one at
// a time, and is held across the database. mu guards what is in memory, and is
// never held while anything waits: so an emergency stop, a lost link and an
// observation always get through at once. What they end is over in memory from
// then on, and becomes an event, which the next holder of ops stores before it
// does anything else (settle).
type queuePrinter struct {
	info   domain.PrinterInfo
	driver domain.QueueDriver // nil: nothing can move the printer
	// bridged: the printer is reached through a bridge.
	bridged bool

	ops    chan struct{}  // holds one token while free
	writer chan struct{}  // the same, for the writes that prepare a start
	kick   chan struct{}  // there is something to store
	work   chan *dispatch // starts to make

	// Guarded by ops.

	// pauseSeen: the last observation of the running job was the pause that is
	// stored with it.
	pauseSeen bool
	// unseen is the attempt whose start the printer accepted and that it has not
	// reported yet. Until unseenUntil, a printer that still says it is idle only
	// has not caught up.
	unseen      string
	unseenUntil time.Time

	mu sync.Mutex
	// link numbers the connection within this process, and conn is its stored
	// number, 0 until that is known.
	link, conn uint64
	up         bool
	// control: the printer may be moved (SetControl).
	control  bool
	obs      domain.DriverObservation
	observed bool // obs is of this connection
	obsAt    time.Time
	obsSeq   uint64
	// run is what the printer last reported of the print it runs or ran.
	run printSeen
	// base is the last observation that was not of the driver's own upload.
	base domain.DriverObservation
	// changes counts everything that can end a pause, and breaks everything that
	// ends a start: a link that came or went, an emergency stop, and an
	// observation that differs, or of a printer that is not ready.
	changes, breaks uint64
	// again: the queue changed since the last observation was applied to it.
	again bool
	// live is the challenge that can be confirmed. One that is stored but not
	// here cannot.
	live *liveChallenge
	// endedByPrinter is the digest of the last challenge that an observation
	// ended.
	endedByPrinter string
	dispatch       *dispatch
	pending        []queueEvent
	changed        chan struct{} // closed, and replaced, on every change
}

// printSeen is what a printer reported of one print.
type printSeen struct {
	attemptID, uuid string
	// layer is the highest one, 0 where none was reported.
	layer int
	// elapsed is the printer's own time of the print, 0 where it gave none.
	elapsed time.Duration
	// running is when it was last seen to run, over the first observation after that,
	// and now the last one. Over is zero while it runs. What a printer shows in
	// between, a stopped print say, does not always tell the queue that it ended.
	running, over, now time.Time
}

// see takes one more observation into what is known of the print.
func (s *printSeen) see(o domain.DriverObservation, progress *domain.PrintProgress, now time.Time) {
	s.now = now
	defer func() {
		switch {
		case o.Running() || o.Condition == domain.ConditionStopping:
			s.running, s.over = now, time.Time{}
		case s.over.IsZero() && !s.running.IsZero():
			s.over = now
		}
	}()
	if o.AttemptID != s.attemptID || o.PrinterJobUUID != s.uuid {
		if !o.Running() && o.AttemptID == "" && o.PrinterJobUUID == "" {
			return // at rest, without a word on the last print
		}
		*s = printSeen{attemptID: o.AttemptID, uuid: o.PrinterJobUUID, now: now}
	}
	if progress == nil {
		return
	}
	if progress.CurrentLayer != nil {
		s.layer = max(s.layer, int(*progress.CurrentLayer))
	}
	if progress.ElapsedS != nil {
		s.elapsed = max(s.elapsed, time.Duration(*progress.ElapsedS)*time.Second)
	}
}

// of is what was seen where it was of j, else only when.
func (s printSeen) of(j *domain.PrintJob) printSeen {
	if s.attemptID != "" && s.attemptID == j.AttemptID || s.uuid != "" && s.uuid == j.PrinterJobUUID || s.attemptID == "" && s.uuid == "" {
		return s
	}
	return printSeen{now: s.now}
}

// track records when j's print began and ended, as far as that is known. before
// is j's state before the change, and seen is what the printer reported, the zero
// value where it was not a report that changed it. gap is how long the printer may
// be silent without it being unknown when a print ended.
func track(before domain.JobState, j *domain.PrintJob, seen printSeen, now time.Time, gap time.Duration) {
	on := func(s domain.JobStatus) bool { return s == domain.JobPrinting || s == domain.JobPaused }
	reported := !seen.now.IsZero()
	seen = seen.of(j)
	// begin is for a print whose start was not seen to be accepted.
	begin := func(until time.Time) {
		switch {
		case !j.StartedAt.IsZero() || before.Status != domain.JobDispatching && before.Status != domain.JobDispatchUnknown:
			// It is known, or is a print of before this was recorded.
		case before.Status == domain.JobDispatching:
			j.StartedAt = now
		case seen.elapsed > 0:
			j.StartedAt = until.Add(-seen.elapsed)
		default:
			j.StartedAt = before.UpdatedAt // when it became unknown whether it began
		}
		j.StartedAt = j.StartedAt.UTC().Truncate(time.Microsecond)
	}
	standing := j.Status == domain.JobDispatchUnknown && (j.FenceReason == fenceIdle || j.FenceReason == fenceIdleNoID)
	switch {
	case on(j.Status):
		begin(now)
		j.EndedAt = time.Time{}
	case reported && (j.Status.Ended() || standing) && before.Status != j.Status && j.EndedAt.IsZero():
		if !standing {
			begin(seen.now)
		}
		if j.StartedAt.IsZero() {
			return
		}
		j.LastLayer = seen.layer
		switch {
		case !seen.over.IsZero() && seen.over.Sub(seen.running) <= gap:
			j.EndedAt = seen.over
		case seen.elapsed > 0:
			// Nobody watched the end. The printer says how long it took.
			if j.EndedAt = j.StartedAt.Add(seen.elapsed); j.EndedAt.After(seen.now) {
				j.EndedAt = seen.now
			}
		}
		if !j.EndedAt.IsZero() {
			if j.EndedAt.Before(j.StartedAt) {
				j.EndedAt = j.StartedAt
			}
			j.EndedAt = j.EndedAt.UTC().Truncate(time.Microsecond)
		}
	}
}

type liveChallenge struct {
	digest  string
	obs     domain.DriverObservation
	expires time.Time
	over    bool
}

type eventKind int

const (
	eventUp eventKind = iota
	eventDown
	eventObserved
	eventStop
	eventEndChallenge
	eventResult
	eventOrphan
	eventAudit
)

// queueEvent is something that happened and is still to be stored.
type queueEvent struct {
	kind  eventKind
	link  uint64                   // eventUp
	sent  bool                     // eventDown: a start had been sent
	obs   domain.DriverObservation // eventObserved
	seen  printSeen                // eventObserved
	actor domain.Actor             // eventStop
	// eventEndChallenge
	digest string
	state  domain.ChallengeState
	// eventResult
	dispatch *dispatch
	outcome  outcome
	uuid     string
	audit    domain.AuditEvent // eventAudit
}

func newQueuePrinter(info domain.PrinterInfo, driver domain.QueueDriver) *queuePrinter {
	p := &queuePrinter{
		info: info, driver: driver, control: true, ops: make(chan struct{}, 1), writer: make(chan struct{}, 1),
		kick: make(chan struct{}, 1), work: make(chan *dispatch, 8), changed: make(chan struct{}),
	}
	p.ops <- struct{}{}
	p.writer <- struct{}{}
	return p
}

// add queues an event. The caller holds mu.
func (p *queuePrinter) add(e queueEvent) {
	p.pending = append(p.pending, e)
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

func (p *queuePrinter) push(e queueEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.add(e)
}

// notify wakes who waits for a change. The caller holds mu.
func (p *queuePrinter) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// endLive ends the challenge at once. The caller holds mu.
func (p *queuePrinter) endLive(state domain.ChallengeState) {
	if p.live != nil && !p.live.over {
		p.live.over = true
		p.add(queueEvent{kind: eventEndChallenge, digest: p.live.digest, state: state})
	}
}

// SetLink records a change of a printer's connection (WatchConfig.OnLink). A
// printer without a driver is not followed.
func (q *QueueService) SetLink(printerID string, s domain.LinkState) {
	p := q.printer(printerID)
	if p == nil || p.driver == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.Gen < p.link || s.Up() == p.up && s.Gen == p.link {
		return
	}
	if p.up {
		p.up = false
		p.add(queueEvent{kind: eventDown, sent: p.dispatch != nil && p.dispatch.sent})
		if p.bridged {
			p.endLive(domain.ChallengeInvalidated)
		}
	} else if !s.Up() {
		return
	}
	p.conn, p.observed = 0, false
	p.changes++
	p.breaks++
	if s.Up() {
		p.link, p.up = s.Gen, true
		p.endLive(domain.ChallengeInvalidated)
		p.add(queueEvent{kind: eventUp, link: s.Gen})
	}
	p.notify()
}

// SetControl says whether a printer may be moved: it is allowed, and the printer is
// known to accept it. While it may not, it is never ready. Until this is called, a
// bridged printer may not and any other one may. Taking that back ends what a person was asked to confirm, and a
// start that was not sent yet.
func (q *QueueService) SetControl(printerID string, allowed bool) {
	p := q.printer(printerID)
	if p == nil || p.driver == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.control == allowed {
		return
	}
	p.control = allowed
	if !allowed {
		p.changes++
		p.breaks++
		p.endLive(domain.ChallengeInvalidated)
		if p.dispatch != nil && !p.dispatch.sent && p.dispatch.cancel != nil {
			p.dispatch.cancel()
		}
	}
	p.notify()
}

// NewConnection gives a new connection of a bridged printer's bridge its number,
// which ends everything that was for an earlier one. The printer's own link is not
// up yet: SetLink gives that a number, too.
func (q *QueueService) NewConnection(ctx context.Context, printerID string) (uint64, error) {
	p := q.printer(printerID)
	if p == nil {
		return 0, domain.ErrPrinterNotFound
	}
	p.mu.Lock()
	p.changes++
	p.breaks++
	p.endLive(domain.ChallengeInvalidated)
	p.mu.Unlock()
	conn := uint64(0)
	err := q.locked(ctx, p, func(sight) error {
		return q.update(ctx, p, change{action: "bridge_connected", actor: domain.DaemonActor}, func(tx *domain.QueueTx) error {
			tx.ConnGen++
			conn = tx.ConnGen
			if tx.Challenge != nil {
				tx.Challenge.State = domain.ChallengeInvalidated
			}
			return nil
		})
	})
	return conn, err
}

// ObserveFrom takes a status that came over connection link
// (WatchConfig.OnStatus). One of a connection that is over is dropped.
func (q *QueueService) ObserveFrom(printerID string, link uint64, st *domain.Status) {
	p := q.printer(printerID)
	if p == nil || p.driver == nil || st == nil {
		return
	}
	o, progress := p.driver.Observe(st), domain.TelemetryOf(st).Progress
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.up || link != p.link {
		return
	}
	first := !p.observed
	news := first || !o.Same(p.obs)
	p.obs, p.obsAt, p.observed = o, q.cfg.Now(), true
	p.obsSeq++
	p.run.see(o, progress, p.obsAt)
	if own := o.OwnUpload && p.dispatch != nil && !p.dispatch.sent; !own {
		if first || !o.Same(p.base) {
			p.changes++
		}
		if !o.StartReady() {
			p.breaks++
		}
		if p.live != nil && !p.live.over && !o.SameState(p.live.obs) {
			p.endedByPrinter = p.live.digest
			p.endLive(domain.ChallengeInvalidated)
		}
		p.base = o
	}
	if news || p.again {
		p.again = false
		p.add(queueEvent{kind: eventObserved, obs: o, seen: p.run})
	}
	p.notify()
}

// stop ends in memory everything that could still move the printer.
func (p *queuePrinter) stop(actor domain.Actor) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.changes++
	p.breaks++
	if p.live != nil {
		p.live.over = true // eventStop ends what is stored
	}
	if p.dispatch != nil && !p.dispatch.sent && p.dispatch.cancel != nil {
		p.dispatch.cancel()
	}
	p.add(queueEvent{kind: eventStop, actor: actor})
	p.notify()
}

// sight is what was known of a printer at one moment.
type sight struct {
	link, conn      uint64
	fresh, control  bool
	obs             domain.DriverObservation
	changes, breaks uint64
	endedByPrinter  string
}

func (s sight) startReady() bool { return s.fresh && s.control && s.obs.StartReady() }

// isFresh reports whether obs is current. The caller holds mu.
func (p *queuePrinter) isFresh(now time.Time, maxAge time.Duration) bool {
	return p.up && p.conn != 0 && p.observed && now.Sub(p.obsAt) <= maxAge
}

// look is the printer at this moment. A change of the queue starts from what
// locked gives it instead: from that, nothing that happened before is missing in
// the store.
func (p *queuePrinter) look(now time.Time, maxAge time.Duration) sight {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sight(now, maxAge)
}

// sight is look for a caller that holds mu.
func (p *queuePrinter) sight(now time.Time, maxAge time.Duration) sight {
	return sight{
		link: p.link, conn: p.conn, fresh: p.isFresh(now, maxAge), control: p.control, obs: p.obs,
		changes: p.changes, breaks: p.breaks, endedByPrinter: p.endedByPrinter,
	}
}

// still reports whether nothing happened since seen, and whether the printer's
// last observation is fresh at now.
func (p *queuePrinter) still(seen sight, now time.Time, maxAge time.Duration) (same, fresh bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.changes == seen.changes && p.link == seen.link && p.conn == seen.conn, p.isFresh(now, maxAge)
}

// watchChallenge makes a stored challenge one that can be confirmed, unless
// anything happened since seen. Then it is over already.
func (p *queuePrinter) watchChallenge(ch domain.ConfirmationChallenge, seen sight) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.live = &liveChallenge{digest: ch.TokenSHA256, obs: seen.obs, expires: ch.ExpiresAt}
	if p.changes != seen.changes {
		p.endLive(domain.ChallengeInvalidated)
		return false
	}
	return true
}

func (p *queuePrinter) challengeHolds(digest string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.live != nil && !p.live.over && p.live.digest == digest
}

// sendIf runs send if nothing happened since seen. The check and the sending
// are one step to an emergency stop, to the link and to an observation.
func (p *queuePrinter) sendIf(seen sight, now time.Time, maxAge time.Duration, send func(domain.QueueDriver) error) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.changes != seen.changes || p.link != seen.link || !p.isFresh(now, maxAge) {
		return false, nil
	}
	return true, send(p.driver)
}

func (p *queuePrinter) view(j *domain.PrintJob, version int64, now time.Time, maxAge time.Duration) *JobView {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := &JobView{PrintJob: *j, QueueVersion: version}
	match, _ := p.obs.Correlation(j, false)
	if j.Status == domain.JobPaused && j.PauseGen != 0 && !j.PauseConsumed && j.PauseConn == p.conn &&
		p.control && p.isFresh(now, maxAge) && p.obs.Resumable() && match {
		v.Pause = &JobPause{PauseGeneration: j.PauseGen, ConnectionGeneration: j.PauseConn}
	}
	return v
}

// locked runs f as the only change of the printer's queue, after everything
// that happened before is stored. f gets the printer as it was when nothing was
// left to store.
func (q *QueueService) locked(ctx context.Context, p *queuePrinter, f func(seen sight) error) error {
	select {
	case <-p.ops:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { p.ops <- struct{}{} }()
	seen, err := q.settle(ctx, p)
	if err != nil {
		return err
	}
	return f(seen)
}

// settle stores what happened, in order, and returns the printer as it was when
// nothing was left. That is one step to an emergency stop, to the link and to an
// observation: one that the store does not have yet is later than the sight, and
// changes its counts. The caller holds ops.
func (q *QueueService) settle(ctx context.Context, p *queuePrinter) (sight, error) {
	for {
		now := q.cfg.Now()
		p.mu.Lock()
		if p.live != nil && !p.live.over && !now.Before(p.live.expires) {
			p.endLive(domain.ChallengeExpired)
		}
		if len(p.pending) == 0 {
			seen := p.sight(now, q.cfg.MaxAge)
			p.mu.Unlock()
			return seen, nil
		}
		e := p.pending[0]
		p.mu.Unlock()
		if err := q.apply(ctx, p, e); err != nil {
			return sight{}, err
		}
		p.mu.Lock()
		p.pending = p.pending[1:]
		p.mu.Unlock()
	}
}

// change describes an update for the audit log.
type change struct {
	action string
	actor  domain.Actor
	meta   map[string]string
	// job, or the printer, is audited also when its status does not change.
	job     string
	printer bool
	// seen is what the printer reported, where that is the change.
	seen printSeen
}

// update changes the stored queue. It keeps the invariants that every change
// has in common: the positions, the version, the end of a challenge when the
// version changes, and the audit of every new status. The caller holds ops.
func (q *QueueService) update(ctx context.Context, p *queuePrinter, c change, f func(tx *domain.QueueTx) error) error {
	ctx, cancel := lasting(ctx)
	defer cancel()
	dirty := false
	err := q.cfg.Store.UpdateQueue(ctx, p.info.ID, func(tx *domain.QueueTx) error {
		was, pauses := map[string]domain.JobState{}, tx.PauseGen
		for _, j := range tx.Jobs {
			was[j.ID] = j.JobState
		}
		if err := f(tx); err != nil {
			return err
		}
		moved, n := false, 0
		for _, j := range tx.Jobs {
			j.Position = 0
			if !j.Status.Ended() {
				n++
				j.Position = n
			}
			before, known := was[j.ID]
			moved = moved || !known || before.Position != j.Position || before.Status != j.Status
		}
		if ch := tx.Challenge; ch != nil {
			if moved && ch.State == domain.ChallengeActive {
				ch.State = domain.ChallengeInvalidated
			}
			// Its job waits again, unless this very change moved it on.
			if j := tx.Job(ch.JobID); ch.State != domain.ChallengeActive && tx.NewChallenge == nil && j != nil && j.Status == domain.JobAwaitingConfirmation {
				j.SetStatus(domain.JobQueued)
				moved = true
			}
		}
		if moved {
			tx.Version++
		}
		if tx.NewChallenge != nil {
			tx.NewChallenge.QueueVersion = tx.Version
		}
		now := q.cfg.Now().UTC().Truncate(time.Microsecond)
		for _, j := range tx.Jobs {
			before, known := was[j.ID]
			if known {
				track(before, j, c.seen, now, 2*q.cfg.MaxAge)
			}
			if known && before == j.JobState && j.ID != c.job {
				continue
			}
			if !known || before != j.JobState {
				j.UpdatedAt, dirty = now, true
			}
			if before.Status != j.Status || j.ID == c.job {
				tx.Audit = append(tx.Audit, domain.AuditEvent{
					EntityType: domain.AuditJob, EntityID: j.ID, From: string(before.Status), To: string(j.Status),
					Action: c.action, Actor: c.actor, Metadata: c.meta,
				})
			}
		}
		if c.printer {
			tx.Audit = append(tx.Audit, domain.AuditEvent{
				EntityType: domain.AuditPrinter, EntityID: tx.PrinterID, Action: c.action, Actor: c.actor, Metadata: c.meta,
			})
		}
		dirty = dirty || tx.PauseGen != pauses
		return nil
	})
	if err != nil {
		return err
	}
	if dirty {
		p.mu.Lock()
		p.again = true
		p.mu.Unlock()
	}
	return nil
}

func correlate(tx *domain.QueueTx, o domain.DriverObservation, j *domain.PrintJob) (match, conflict bool, err error) {
	other := false
	if o.PrinterJobUUID != "" {
		if other, err = tx.UUIDOfOther(j.ID, o.PrinterJobUUID); err != nil {
			return false, false, err
		}
	}
	match, conflict = o.Correlation(j, other)
	return match, conflict, nil
}

// notePause gives the pause of j a number, unless it is the one that was seen
// last. The caller holds ops.
func (p *queuePrinter) notePause(tx *domain.QueueTx, j *domain.PrintJob) {
	if p.pauseSeen && j.PauseGen != 0 && !j.PauseConsumed && j.PauseConn == tx.ConnGen {
		return
	}
	tx.PauseGen++
	j.PauseGen, j.PauseConn, j.PauseConsumed = tx.PauseGen, tx.ConnGen, false
}

// apply stores one event. The caller holds ops.
func (q *QueueService) apply(ctx context.Context, p *queuePrinter, e queueEvent) error {
	c := change{actor: domain.DaemonActor}
	switch e.kind {
	case eventAudit:
		ctx, cancel := lasting(ctx)
		defer cancel()
		return q.cfg.Store.AppendAudit(ctx, p.info.ID, e.audit)

	case eventUp:
		c.action = "connected"
		conn := uint64(0)
		if err := q.update(ctx, p, c, func(tx *domain.QueueTx) error {
			tx.ConnGen++
			conn = tx.ConnGen
			if tx.Challenge != nil {
				tx.Challenge.State = domain.ChallengeInvalidated
			}
			return nil
		}); err != nil {
			return err
		}
		p.pauseSeen = false
		p.mu.Lock()
		if p.up && p.link == e.link {
			p.conn = conn
			if d, ok := p.driver.(domain.ConnectionObserver); ok {
				d.ConnectionStored(e.link, conn)
			}
			p.notify()
		}
		p.mu.Unlock()
		return nil

	case eventDown:
		c.action = "link_lost"
		if err := q.update(ctx, p, c, func(tx *domain.QueueTx) error {
			if p.bridged {
				tx.ConnGen++
			}
			h := tx.Head()
			switch {
			case h == nil:
			case h.ReconciledNoID && (h.Status == domain.JobPrinting || h.Status == domain.JobPaused),
				h.Status == domain.JobDispatching && e.sent:
				h.Fence("link_lost")
				h.ReconciledNoID = false
			}
			return nil
		}); err != nil {
			return err
		}
		p.pauseSeen, p.unseen = false, ""
		return nil

	case eventStop:
		c.action, c.actor, c.printer = callStop.action, e.actor, true
		if err := q.update(ctx, p, c, func(tx *domain.QueueTx) error {
			if tx.Challenge != nil {
				tx.Challenge.State = domain.ChallengeInvalidated
			}
			if h := tx.Head(); h != nil {
				if h.Status == domain.JobDispatching {
					h.Fence("emergency_stop")
				}
				if h.PauseGen != 0 {
					h.PauseConsumed = true
				}
			}
			return nil
		}); err != nil {
			return err
		}
		p.pauseSeen = false
		return nil

	case eventEndChallenge:
		c.action = "challenge_" + string(e.state)
		return q.update(ctx, p, c, func(tx *domain.QueueTx) error {
			if tx.Challenge != nil && tx.Challenge.TokenSHA256 == e.digest {
				tx.Challenge.State = e.state
			}
			return nil
		})

	case eventObserved:
		return q.applyObserved(ctx, p, e.obs, e.seen)

	case eventOrphan:
		c.action = "start_interrupted"
		p.mu.Lock()
		orphan := p.dispatch == nil
		p.mu.Unlock()
		return q.update(ctx, p, c, func(tx *domain.QueueTx) error {
			if h := tx.Head(); orphan && h != nil && h.Status == domain.JobDispatching {
				h.Fence("interrupted")
			}
			return nil
		})
	}
	return q.applyResult(ctx, p, e)
}

// The reasons of the fence for a job that was running when the printer turned out
// to stand still, without a word on how the print ended: it names no print, or
// still this one.
const (
	fenceIdleNoID = "printer_idle_without_job_id"
	fenceIdle     = "printer_idle"
)

// stoodStill reports whether o shows a printer at rest that does not say what
// became of its last print: it was stopped at the printer, say, or the printer
// was switched off and on.
func stoodStill(o domain.DriverObservation, match bool) bool {
	if o.Condition == domain.ConditionIdle {
		return match || o.AttemptID == "" && o.PrinterJobUUID == ""
	}
	return (o.Condition == domain.ConditionCompleted || o.Condition == domain.ConditionStopped) &&
		o.AttemptID == "" && o.PrinterJobUUID == ""
}

// applyObserved gives the running job, or the fenced one, the status that the
// printer reports for it: only where the printer reports this very attempt. A
// job whose printer stands still without saying how the print ended is fenced:
// it is neither completed nor is the next one's turn until a person has looked.
func (q *QueueService) applyObserved(ctx context.Context, p *queuePrinter, o domain.DriverObservation, seen printSeen) error {
	paused, early := false, false
	err := q.update(ctx, p, change{action: "observed", actor: domain.DaemonActor, seen: seen}, func(tx *domain.QueueTx) error {
		h := tx.Head()
		if h == nil || h.Status.Waiting() || h.Status == domain.JobDispatching {
			return nil
		}
		match, conflict, err := correlate(tx, o, h)
		if err != nil {
			return err
		}
		fenced := h.Status == domain.JobDispatchUnknown
		// A person tied the print to the job, and the printer names none.
		byWord := !fenced && h.ReconciledNoID && !conflict && o.AttemptID == "" && o.PrinterJobUUID == ""
		if ended := byWord && o.Condition != domain.ConditionIdle; !fenced && !ended && stoodStill(o, match) {
			if p.unseen == h.AttemptID && q.cfg.Now().Before(p.unseenUntil) {
				early = true
				return nil
			}
			if match {
				h.Fence(fenceIdle)
			} else {
				h.Fence(fenceIdleNoID)
			}
			h.ReconciledNoID = false
			if h.PauseGen != 0 {
				h.PauseConsumed = true
			}
			return nil
		}
		if !match && !byWord {
			return nil
		}
		p.unseen = ""
		if match {
			h.ReconciledNoID = false
		}
		switch o.Condition {
		case domain.ConditionPreparing, domain.ConditionPrinting:
			h.SetStatus(domain.JobPrinting)
		case domain.ConditionPausing, domain.ConditionStopping:
			if fenced {
				h.SetStatus(domain.JobPrinting)
			}
		case domain.ConditionPaused, domain.ConditionInterrupted:
			h.SetStatus(domain.JobPaused)
			p.notePause(tx, h)
			paused = true
		case domain.ConditionCompleted:
			h.SetStatus(domain.JobCompleted)
		case domain.ConditionStopped:
			h.SetStatus(domain.JobCancelled)
		case domain.ConditionError:
			h.SetStatus(domain.JobFailed)
		}
		return nil
	})
	if err == nil {
		p.pauseSeen = paused
	}
	if early { // look again at the next observation, also if it is the same
		p.mu.Lock()
		p.again = true
		p.mu.Unlock()
	}
	return err
}

// Recover makes the stored queues safe after a restart. It runs before any
// request is served and before Run: a start that was under way may have
// happened, and what a person was shown before is over.
func (q *QueueService) Recover(ctx context.Context) error {
	var errs []error
	for _, p := range q.all() {
		errs = append(errs, q.update(ctx, p, change{action: "restarted", actor: domain.DaemonActor}, func(tx *domain.QueueTx) error {
			if tx.Challenge != nil {
				tx.Challenge.State = domain.ChallengeInvalidated
			}
			h := tx.Head()
			if h == nil {
				return nil
			}
			if h.Status == domain.JobDispatching || h.ReconciledNoID && (h.Status == domain.JobPrinting || h.Status == domain.JobPaused) {
				h.Fence("restarted")
				h.ReconciledNoID = false
			}
			if h.Status == domain.JobAwaitingConfirmation {
				h.SetStatus(domain.JobQueued) // also without a challenge
			}
			if h.PauseGen != 0 {
				h.PauseConsumed = true
			}
			return nil
		}))
	}
	return errors.Join(errs...)
}

// Run stores what happens to the printers and makes the starts, until ctx is
// done. A start that is under way then is DISPATCHING in the store, which
// Recover makes unknown.
func (q *QueueService) Run(ctx context.Context) {
	var wg sync.WaitGroup
	follow := func(p *queuePrinter) {
		wg.Go(func() {
			tick := time.NewTicker(time.Second) // an expired challenge, and what could not be stored
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-p.kick:
				case <-tick.C:
				}
				if err := q.locked(ctx, p, func(sight) error { return nil }); err != nil && ctx.Err() == nil {
					q.log.Error("storing the state of the print queue failed, to be tried again", "printer_id", p.info.ID, "error", err)
				}
			}
		})
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case d := <-p.work:
					wg.Go(func() { q.dispatch(ctx, p, d) })
				}
			}
		})
	}
	q.mu.Lock()
	for _, p := range q.printers {
		follow(p)
	}
	q.follow = follow
	q.mu.Unlock()
	<-ctx.Done()
	q.mu.Lock()
	q.follow = nil // no more of them while the others are waited for
	q.mu.Unlock()
	wg.Wait()
}
