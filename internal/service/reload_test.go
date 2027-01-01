package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// scripted is a stream of which each connection does what the test says.
type scripted struct {
	dials chan func(ctx context.Context, h domain.StreamHandler) error
}

func (s scripted) Stream(ctx context.Context, h domain.StreamHandler) error {
	select {
	case f := <-s.dials:
		return f(ctx, h)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A reload ends a connection, an attempt at one and a wait, each at once.
func TestWatcherReload(t *testing.T) {
	reload := make(chan struct{}, 1)
	s := scripted{make(chan func(context.Context, domain.StreamHandler) error)}
	links := &linkRecorder{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// No wait ends by itself during the test.
		NewWatcher(WatchConfig{Stream: s, Observer: NewStatusFeed(), OnLink: links.add, Reload: reload, BackoffMin: time.Hour}).Run(ctx)
	}()
	next := func(what string, f func(context.Context, domain.StreamHandler) error) {
		t.Helper()
		select {
		case s.dials <- f:
		case <-time.After(10 * time.Second):
			t.Fatalf("no new connection: %s", what)
		}
	}
	hang := func(up bool) func(context.Context, domain.StreamHandler) error {
		return func(ctx context.Context, h domain.StreamHandler) error {
			if up {
				h.OnConnected(domain.Connection{})
			}
			reload <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}
	}
	next("the first", hang(true))
	next("after a connection", hang(false))
	next("after an attempt", func(context.Context, domain.StreamHandler) error { return errors.New("refused") })
	waitFor(t, "the failure", func() bool { return len(links.all()) == 4 })
	reload <- struct{}{}
	next("after a wait", func(ctx context.Context, h domain.StreamHandler) error {
		h.OnConnected(domain.Connection{})
		<-ctx.Done()
		return ctx.Err()
	})
	waitFor(t, "the last connection", func() bool { return len(links.all()) == 5 })
	cancel()
	<-done
	all := links.all()
	for i, want := range []domain.LinkPhase{domain.LinkUp, domain.LinkDown, domain.LinkDown, domain.LinkDown, domain.LinkUp} {
		if all[i].Phase != want {
			t.Errorf("link state %d is %v, want %v", i, all[i].Phase, want)
		}
	}
}
