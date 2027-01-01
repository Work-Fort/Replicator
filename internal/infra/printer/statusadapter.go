package printer

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// statusLink is all that a StatusAdapter has of a Link: the status stream
// and the full status read (method 1002).
type statusLink interface {
	domain.StatusStream
	Status(ctx context.Context) (*domain.Status, error)
}

// StatusAdapter is the elegoo_cc2 driver's domain.PrinterStatusPort: the
// daemon's one Link, narrowed to following the status. It reads, and has no
// way to send a command or a write.
type StatusAdapter struct {
	link    statusLink
	refresh time.Duration
}

var _ domain.PrinterStatusPort = (*StatusAdapter)(nil)

// NewStatusAdapter returns the status adapter over link. The printer pushes
// changes only, so one that stands still is silent: when nothing came for
// refresh, the adapter reads the full status. 0: never.
func NewStatusAdapter(link *Link, refresh time.Duration) *StatusAdapter {
	return &StatusAdapter{link: link, refresh: refresh}
}

// Driver implements domain.PrinterStatusPort.
func (a *StatusAdapter) Driver() domain.PrinterDriver { return domain.DriverElegooCC2 }

// Stream implements domain.StatusStream.
func (a *StatusAdapter) Stream(ctx context.Context, h domain.StreamHandler) error {
	if a.refresh <= 0 {
		return a.link.Stream(ctx, h)
	}
	rctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()

	var last atomic.Int64 // when the last status came, in unix nanoseconds
	inner := h
	h.OnConnected = func(c domain.Connection) {
		if inner.OnConnected != nil {
			inner.OnConnected(c)
		}
		wg.Go(func() { a.keepFresh(rctx, &last) })
	}
	h.OnStatus = func(st *domain.Status) {
		last.Store(time.Now().UnixNano())
		if inner.OnStatus != nil {
			inner.OnStatus(st)
		}
	}
	return a.link.Stream(ctx, h)
}

// keepFresh reads the full status whenever none came for a.refresh. The
// answer reaches the handler like a pushed one. A failed read is tried again
// at the next tick: whether the link is up is the stream's to say.
func (a *StatusAdapter) keepFresh(ctx context.Context, last *atomic.Int64) {
	t := time.NewTicker(a.refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if time.Since(time.Unix(0, last.Load())) >= a.refresh {
			rctx, cancel := context.WithTimeout(ctx, a.refresh)
			_, _ = a.link.Status(rctx)
			cancel()
		}
	}
}
