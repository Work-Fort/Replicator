package service

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// StatusObserver receives the printer's status stream.
type StatusObserver interface {
	// Observe is fed every merged status.
	Observe(st *domain.Status)
	// Reset makes the next status a baseline again, as after a reconnect.
	Reset()
}

// WatchConfig configures a Watcher.
type WatchConfig struct {
	// Stream opens the printer connections (required). The Watcher owns
	// reconnection: each Stream call is one connection.
	Stream domain.StatusStream
	// Observer receives every status. The Watcher resets it after each lost
	// connection, so the first status on a new connection is a baseline.
	Observer StatusObserver
	// OnStatus, if set, receives every status in place of Observer.Observe,
	// with the number of the connection it came over (LinkState.Gen).
	OnStatus func(gen uint64, st *domain.Status)
	// OnLink, if set, is told every change of the connection: up, with its
	// host and client ID, or down, with the reason.
	OnLink func(domain.LinkState)
	// Reload, if set, has the connection made anew at once for every value: the
	// present one, or the attempt at one, ends, and no wait comes before the next.
	Reload <-chan struct{}
	// Logger defaults to discard.
	Logger *slog.Logger
	// After a failed dial or a lost connection the Watcher waits BackoffMin
	// (default 5s), doubling up to BackoffMax (default 2m). A connection
	// that stayed up for StableAfter (default 1m) resets the wait.
	BackoffMin, BackoffMax, StableAfter time.Duration
}

// Watcher keeps a printer status stream open and feeds it to an observer.
type Watcher struct {
	cfg WatchConfig
}

// NewWatcher returns a Watcher for cfg.
func NewWatcher(cfg WatchConfig) *Watcher {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.BackoffMin <= 0 {
		cfg.BackoffMin = 5 * time.Second
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = 2 * time.Minute
	}
	cfg.BackoffMax = max(cfg.BackoffMax, cfg.BackoffMin)
	if cfg.StableAfter <= 0 {
		cfg.StableAfter = time.Minute
	}
	return &Watcher{cfg: cfg}
}

// Run keeps a printer connection open and feeds its status to the observer
// until ctx is done. It never gives up: a failed dial or a lost connection
// is logged, then retried with backoff.
func (w *Watcher) Run(ctx context.Context) {
	cfg := w.cfg
	log := cfg.Logger

	wait := cfg.BackoffMin
	pause := func() bool {
		log.Info("reconnecting", "in", wait)
		select {
		case <-ctx.Done():
			return false
		case <-cfg.Reload:
			wait = cfg.BackoffMin
			return true
		case <-time.After(wait):
		}
		wait = min(2*wait, cfg.BackoffMax)
		return true
	}

	link := func(s domain.LinkState) {
		if cfg.OnLink != nil {
			cfg.OnLink(s)
		}
	}

	for gen := uint64(1); ctx.Err() == nil; gen++ {
		onStatus := cfg.Observer.Observe
		if cfg.OnStatus != nil {
			onStatus = func(st *domain.Status) { cfg.OnStatus(gen, st) }
		}
		connected := false
		var up time.Time
		sctx, end := context.WithCancel(ctx)
		reloaded := make(chan bool, 1)
		go func() {
			select {
			case <-cfg.Reload:
				end()
				reloaded <- true
			case <-sctx.Done():
				reloaded <- false
			}
		}()
		err := cfg.Stream.Stream(sctx, domain.StreamHandler{
			OnConnected: func(c domain.Connection) {
				connected, up = true, time.Now()
				log.Info("connected to the printer", "host", c.Host, "client_id", c.ClientID)
				link(domain.LinkState{Phase: domain.LinkUp, Gen: gen, Host: c.Host, ClientID: c.ClientID})
			},
			OnStatus: onStatus,
		})
		end()
		again := <-reloaded
		if ctx.Err() != nil {
			return
		}
		if again {
			log.Info("connecting to the printer anew")
			link(domain.LinkState{Phase: domain.LinkDown, Gen: gen, Reason: domain.ReasonDisconnected})
			if connected {
				cfg.Observer.Reset()
			}
			wait = cfg.BackoffMin
			continue
		}
		link(domain.LinkState{Phase: domain.LinkDown, Gen: gen, Err: err})
		if !connected {
			log.Warn("connecting to the printer failed", "err", err)
			if !pause() {
				return
			}
			continue
		}
		log.Warn("printer connection lost", "err", err)
		// The stream is closed: no more status from that connection.
		cfg.Observer.Reset()
		if time.Since(up) >= cfg.StableAfter {
			wait = cfg.BackoffMin
		}
		if !pause() {
			return
		}
	}
}
