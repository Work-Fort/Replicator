package service

import (
	"context"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// StatusUpdate is one reading of a StatusFeed.
type StatusUpdate struct {
	// Seq changes whenever the status or the link does. A reader passes the
	// Seq it has to Next to be told about the one after.
	Seq uint64
	// Link is the state of the printer connection.
	Link domain.LinkState
	// Status is the latest merged status, nil until one arrived. While the
	// link is down it is the last one of the connection before.
	Status *domain.Status
}

// StatusFeed holds the latest status of the daemon's one printer connection
// and hands it to any number of readers, each at its own pace: the REST
// API's long poll, and through it every `replicator wait`. It is a StatusObserver
// and passes what it observes on to the observers it was given (the
// notifier).
type StatusFeed struct {
	observers []StatusObserver

	mu      sync.Mutex
	seq     uint64
	link    domain.LinkState
	latest  *domain.Status
	changed chan struct{} // closed, and replaced, on every change
	closed  bool

	// The connections are numbered, so that a sample counts as current only
	// on the connection it came over. gen is the newest connection, ended the
	// newest one that is over.
	now        func() time.Time
	gen, ended uint64
	since      time.Time         // when link entered its phase
	reason     domain.LinkReason // why link is down
	latestGen  uint64            // the connection latest came over
	observedAt time.Time         // when latest arrived
	control    domain.ControlAvailability
}

// NewStatusFeed returns a feed that forwards every status and reset to
// observers.
func NewStatusFeed(observers ...StatusObserver) *StatusFeed {
	return NewStatusFeedAt(time.Now, observers...)
}

// NewStatusFeedAt is NewStatusFeed with a clock of its own (tests).
func NewStatusFeedAt(now func() time.Time, observers ...StatusObserver) *StatusFeed {
	return &StatusFeed{observers: observers, seq: 1, changed: make(chan struct{}), now: now, since: now()}
}

// AddObservers adds observers, before the feed is used.
func (f *StatusFeed) AddObservers(observers ...StatusObserver) {
	f.observers = append(f.observers, observers...)
}

// bump marks a change. The caller holds mu.
func (f *StatusFeed) bump() {
	f.seq++
	close(f.changed)
	f.changed = make(chan struct{})
}

// Observe takes one merged status of the newest connection. A source whose
// callbacks can be late uses ObserveFrom.
func (f *StatusFeed) Observe(st *domain.Status) { f.observe(0, st) }

// ObserveFrom takes one merged status that came over connection gen (the Gen
// of its LinkState). One of a connection that is over, or that another has
// followed, is dropped: it says nothing about now.
func (f *StatusFeed) ObserveFrom(gen uint64, st *domain.Status) {
	if gen != 0 {
		f.observe(gen, st)
	}
}

// observe takes a status of connection gen, or of the newest one with 0.
func (f *StatusFeed) observe(gen uint64, st *domain.Status) {
	if st == nil {
		return
	}
	f.mu.Lock()
	if gen != 0 && (gen < f.gen || gen <= f.ended) {
		f.mu.Unlock()
		return
	}
	f.gen = max(f.gen, gen)
	f.latest, f.latestGen, f.observedAt = st, f.gen, f.now()
	f.bump()
	f.mu.Unlock()
	for _, o := range f.observers {
		o.Observe(st)
	}
}

// Reset tells the observers that the next status is a baseline again.
func (f *StatusFeed) Reset() {
	for _, o := range f.observers {
		o.Reset()
	}
}

// SetLink records a change of the printer connection. A link that comes up
// without a Gen is a new connection. News of a connection that another has
// followed is dropped.
func (f *StatusFeed) SetLink(s domain.LinkState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gen := s.Gen
	if gen != 0 && gen < f.gen {
		return
	}
	if gen == 0 {
		gen = f.gen
		if s.Up() {
			gen++
		}
	}
	if s.Phase != f.link.Phase || (s.Up() && gen != f.gen) {
		f.since = f.now()
	}
	switch {
	case s.Phase != domain.LinkDown:
		f.reason = domain.ReasonUnknown
	case s.Reason != domain.ReasonUnknown:
		f.reason = s.Reason
	case f.link.Up() && domain.LinkReasonOf(s.Err) == domain.ReasonUnknown:
		f.reason = domain.ReasonDisconnected // it was up, whatever ended it
	default:
		f.reason = domain.LinkReasonOf(s.Err)
	}
	if s.Phase == domain.LinkDown {
		f.ended = gen
	}
	f.gen, f.link = gen, s
	f.bump()
}

// SetControl says whether the printer can be controlled, on the connection there is.
// Without one that is not known, except for a printer that is only to be watched. It
// is no news of the status.
func (f *StatusFeed) SetControl(c domain.ControlAvailability) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.control = c
}

// StatusObservation is the last status with what it is worth now.
type StatusObservation struct {
	Link      domain.PrinterLink
	Freshness domain.Freshness
	Control   domain.ControlAvailability
	// Status and ObservedAt are the last status and when it arrived; nil and
	// zero without one.
	Status     *domain.Status
	ObservedAt time.Time
}

// Observation returns the last status and whether it is current: it came
// over the connection that is up now, not before that came up, and no longer
// than maxAge ago.
func (f *StatusFeed) Observation(maxAge time.Duration) StatusObservation {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := StatusObservation{
		Link:   domain.PrinterLink{Phase: f.link.Phase, Reason: f.reason, Since: f.since},
		Status: f.latest, ObservedAt: f.observedAt, Control: f.control,
	}
	if o.Control != domain.ControlWatchOnly && !f.link.Up() {
		o.Control = domain.ControlUnknown
	}
	switch {
	case f.latest == nil:
		o.Freshness = domain.FreshnessUnavailable
	case f.link.Up() && f.latestGen == f.gen && !f.observedAt.Before(f.since) && f.now().Sub(f.observedAt) <= maxAge:
		o.Freshness = domain.FreshnessFresh
	default:
		o.Freshness = domain.FreshnessStale
	}
	return o
}

// Close releases every reader held in Next, now and from now on: the
// daemon is shutting down and its long polls must not hold it up.
func (f *StatusFeed) Close() {
	f.mu.Lock()
	f.closed = true
	f.bump()
	f.mu.Unlock()
}

// Latest returns the current reading.
func (f *StatusFeed) Latest() StatusUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return StatusUpdate{Seq: f.seq, Link: f.link, Status: f.latest}
}

// Next returns the current reading as soon as its Seq differs from after,
// or after wait (or when ctx is done) whatever it is then. With after 0 it
// returns at once.
func (f *StatusFeed) Next(ctx context.Context, after uint64, wait time.Duration) StatusUpdate {
	f.mu.Lock()
	if f.seq != after || wait <= 0 || f.closed {
		defer f.mu.Unlock()
		return StatusUpdate{Seq: f.seq, Link: f.link, Status: f.latest}
	}
	changed := f.changed
	f.mu.Unlock()

	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	case <-ctx.Done():
	}
	return f.Latest()
}
