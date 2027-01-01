package service

import (
	"context"
	"sync"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// queueLimit bounds a statusQueue. A worker that is a few minutes behind
// (loading filament) has a few hundred statuses waiting; beyond the limit
// the oldest go, as they do on the printer connection itself.
const queueLimit = 4096

// statusQueue hands the status stream to a worker that takes its time: the
// stream's callback must return at once, while the worker reads the printer
// and the database. Statuses stay in order; a nil status is a reset.
type statusQueue struct {
	mu    sync.Mutex
	items []*domain.Status
	wake  chan struct{}
}

func newStatusQueue() *statusQueue { return &statusQueue{wake: make(chan struct{}, 1)} }

// push appends st (nil: a reset) without blocking.
func (q *statusQueue) push(st *domain.Status) {
	q.mu.Lock()
	if len(q.items) >= queueLimit {
		q.items = q.items[1:]
	}
	q.items = append(q.items, st)
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// pop takes the oldest item, if there is one.
func (q *statusQueue) pop() (st *domain.Status, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil, false
	}
	st, q.items = q.items[0], q.items[1:]
	return st, true
}

// next waits for the oldest item. ok is false once ctx is done or stop
// fires.
func (q *statusQueue) next(ctx context.Context, stop <-chan struct{}) (st *domain.Status, ok bool) {
	for {
		if st, ok := q.pop(); ok {
			return st, true
		}
		select {
		case <-q.wake:
		case <-stop:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}
