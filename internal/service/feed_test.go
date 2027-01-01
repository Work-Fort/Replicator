package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// held is long enough that a Next that returns within it was released, not
// timed out.
const held = time.Minute

// nextAsync calls Next on its own goroutine and returns where its answer
// arrives.
func nextAsync(ctx context.Context, f *StatusFeed, after uint64, wait time.Duration) <-chan StatusUpdate {
	out := make(chan StatusUpdate, 1)
	go func() { out <- f.Next(ctx, after, wait) }()
	return out
}

// receive waits for a reading that must come well before the reader's own
// wait is over.
func receive(t *testing.T, what string, ch <-chan StatusUpdate) StatusUpdate {
	t.Helper()
	select {
	case u := <-ch:
		return u
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: Next did not return", what)
		return StatusUpdate{}
	}
}

func feedStatus(layer int) *domain.Status {
	return &domain.Status{
		MachineStatus: domain.MachineStatus{Status: domain.StatePrinting},
		PrintStatus:   domain.PrintStatus{CurrentLayer: layer},
	}
}

// Next answers at once when the reader has nothing yet (after 0), is behind
// (another seq), or does not want to wait.
func TestStatusFeedNextReturnsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(seq uint64) uint64
		wait  time.Duration
	}{
		{"after 0", func(uint64) uint64 { return 0 }, held},
		{"an older seq", func(seq uint64) uint64 { return seq - 1 }, held},
		{"a seq that is not the feed's", func(seq uint64) uint64 { return seq + 7 }, held},
		{"the current seq, no wait", func(seq uint64) uint64 { return seq }, 0},
		{"the current seq, negative wait", func(seq uint64) uint64 { return seq }, -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewStatusFeed()
			st := feedStatus(3)
			f.Observe(st)
			seq := f.Latest().Seq
			got := receive(t, tc.name, nextAsync(context.Background(), f, tc.after(seq), tc.wait))
			if got.Seq != seq || got.Status != st {
				t.Errorf("got seq %d status %p, want seq %d status %p", got.Seq, got.Status, seq, st)
			}
		})
	}
}

// A reader that is up to date is held until the status or the link changes.
// Its answer carries a new seq, which it could not have had it returned
// before the change.
func TestStatusFeedNextBlocksUntilChange(t *testing.T) {
	up := domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1234567890"}
	st := feedStatus(4)
	for _, tc := range []struct {
		name   string
		change func(f *StatusFeed)
		check  func(t *testing.T, u StatusUpdate)
	}{
		{"Observe", func(f *StatusFeed) { f.Observe(st) }, func(t *testing.T, u StatusUpdate) {
			if u.Status != st {
				t.Errorf("status %p, want the observed one", u.Status)
			}
		}},
		{"SetLink", func(f *StatusFeed) { f.SetLink(up) }, func(t *testing.T, u StatusUpdate) {
			if u.Link != up {
				t.Errorf("link %+v, want %+v", u.Link, up)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewStatusFeed()
			seq := f.Latest().Seq
			a := nextAsync(context.Background(), f, seq, held)
			b := nextAsync(context.Background(), f, seq, held)
			tc.change(f)
			for _, ch := range []<-chan StatusUpdate{a, b} {
				u := receive(t, tc.name, ch)
				if u.Seq == seq {
					t.Errorf("seq %d unchanged: Next returned before the change", u.Seq)
				}
				tc.check(t, u)
			}
			if got := f.Latest().Seq; got != seq+1 {
				t.Errorf("seq %d after one change, want %d", got, seq+1)
			}
		})
	}
}

// Without a change Next gives the same reading back once wait is over.
func TestStatusFeedNextReturnsAfterWait(t *testing.T) {
	f := NewStatusFeed()
	st := feedStatus(1)
	f.Observe(st)
	seq := f.Latest().Seq
	const wait = 30 * time.Millisecond
	start := time.Now()
	u := f.Next(context.Background(), seq, wait)
	if d := time.Since(start); d < wait {
		t.Errorf("Next returned after %v, before its wait of %v", d, wait)
	}
	if u.Seq != seq || u.Status != st {
		t.Errorf("got seq %d status %p, want the unchanged reading (seq %d)", u.Seq, u.Status, seq)
	}
}

// A reader whose context ends gets the unchanged reading at once.
func TestStatusFeedNextReturnsOnCancel(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		// cancelNow: the test cancels after the reader has started.
		cancelNow bool
	}{
		{"cancelled while held", func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.Background())
		}, true},
		{"already cancelled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewStatusFeed()
			seq := f.Latest().Seq
			ctx, cancel := tc.ctx()
			defer cancel()
			ch := nextAsync(ctx, f, seq, held)
			if tc.cancelNow {
				cancel()
			}
			if u := receive(t, tc.name, ch); u.Seq != seq {
				t.Errorf("seq %d, want the unchanged %d", u.Seq, seq)
			}
		})
	}
}

// Close lets go of the readers held now and never holds one again.
func TestStatusFeedClose(t *testing.T) {
	f := NewStatusFeed()
	st := feedStatus(2)
	f.Observe(st)
	seq := f.Latest().Seq
	a := nextAsync(context.Background(), f, seq, held)
	b := nextAsync(context.Background(), f, seq, held)
	f.Close()
	for _, ch := range []<-chan StatusUpdate{a, b} {
		if u := receive(t, "held reader", ch); u.Seq == seq || u.Status != st {
			t.Errorf("held reader got seq %d status %p, want a new seq and the last status", u.Seq, u.Status)
		}
	}
	closedSeq := f.Latest().Seq
	for _, name := range []string{"first", "second"} {
		u := receive(t, name+" reader after Close", nextAsync(context.Background(), f, closedSeq, held))
		if u.Seq != closedSeq || u.Status != st {
			t.Errorf("%s reader after Close got seq %d status %p, want seq %d", name, u.Seq, u.Status, closedSeq)
		}
	}
}

// The readings start at seq 1 with a connecting link and no status, and
// every Observe and SetLink moves the seq on.
func TestStatusFeedLatest(t *testing.T) {
	f := NewStatusFeed()
	if u := f.Latest(); u.Seq != 1 || u.Status != nil || u.Link.Phase != domain.LinkConnecting || u.Link.Up() {
		t.Fatalf("fresh feed: %+v", u)
	}
	dialErr := errors.New("dial failed")
	st1, st2 := feedStatus(1), feedStatus(2)
	for _, tc := range []struct {
		name       string
		change     func()
		wantSeq    uint64
		wantStatus *domain.Status
		wantLink   domain.LinkState
	}{
		{"link down", func() { f.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: dialErr}) }, 2, nil,
			domain.LinkState{Phase: domain.LinkDown, Err: dialErr}},
		{"link up", func() { f.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}) }, 3, nil,
			domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}},
		{"first status", func() { f.Observe(st1) }, 4, st1, domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}},
		{"nil status is ignored", func() { f.Observe(nil) }, 4, st1, domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}},
		{"second status", func() { f.Observe(st2) }, 5, st2, domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}},
		{"reset changes nothing", func() { f.Reset() }, 5, st2, domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}},
		{"link down keeps the last status", func() { f.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: dialErr}) }, 6, st2,
			domain.LinkState{Phase: domain.LinkDown, Err: dialErr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			u := f.Latest()
			if u.Seq != tc.wantSeq || u.Status != tc.wantStatus || u.Link != tc.wantLink {
				t.Errorf("got %+v, want seq %d status %p link %+v", u, tc.wantSeq, tc.wantStatus, tc.wantLink)
			}
		})
	}
}

// feedObserver records what a feed passes on.
type feedObserver struct {
	statuses []*domain.Status
	resets   int
}

func (o *feedObserver) Observe(st *domain.Status) { o.statuses = append(o.statuses, st) }
func (o *feedObserver) Reset()                    { o.resets++ }

// newFeedObservers returns n recording observers, and the same ones as the
// port a feed takes.
func newFeedObservers(n int) ([]*feedObserver, []StatusObserver) {
	recs := make([]*feedObserver, n)
	obs := make([]StatusObserver, n)
	for i := range recs {
		recs[i] = &feedObserver{}
		obs[i] = recs[i]
	}
	return recs, obs
}

// The feed passes every status and every reset on to all its observers; a
// change of the link and Close are its own business.
func TestStatusFeedForwardsToObservers(t *testing.T) {
	st1, st2 := feedStatus(1), feedStatus(2)
	for _, tc := range []struct {
		name         string
		observers    int
		do           func(f *StatusFeed)
		wantStatuses []*domain.Status
		wantResets   int
	}{
		{"no observers", 0, func(f *StatusFeed) { f.Observe(st1); f.Reset() }, nil, 0},
		{"statuses in order", 2, func(f *StatusFeed) { f.Observe(st1); f.Observe(st2) }, []*domain.Status{st1, st2}, 0},
		{"nil status not passed on", 2, func(f *StatusFeed) { f.Observe(nil); f.Observe(st1) }, []*domain.Status{st1}, 0},
		{"reset", 3, func(f *StatusFeed) { f.Observe(st1); f.Reset(); f.Observe(st2); f.Reset() }, []*domain.Status{st1, st2}, 2},
		{"link and close not passed on", 1, func(f *StatusFeed) {
			f.SetLink(domain.LinkState{Phase: domain.LinkUp})
			f.Close()
		}, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recs, obs := newFeedObservers(tc.observers)
			var feed StatusObserver = NewStatusFeed(obs...)
			tc.do(feed.(*StatusFeed))
			for i, r := range recs {
				if len(r.statuses) != len(tc.wantStatuses) || r.resets != tc.wantResets {
					t.Errorf("observer %d: %d statuses, %d resets; want %d, %d",
						i, len(r.statuses), r.resets, len(tc.wantStatuses), tc.wantResets)
					continue
				}
				for j, st := range r.statuses {
					if st != tc.wantStatuses[j] {
						t.Errorf("observer %d status %d: %p, want %p", i, j, st, tc.wantStatuses[j])
					}
				}
			}
		})
	}
}

// Whether a printer can be controlled is known only while it is connected, except
// that it is only to be watched. It is no news of the status.
func TestStatusFeedControl(t *testing.T) {
	f := NewStatusFeed()
	seq := f.Latest().Seq
	control := func() domain.ControlAvailability { return f.Observation(time.Minute).Control }
	f.SetControl(domain.ControlAvailable)
	if f.Latest().Seq != seq || control() != domain.ControlUnknown {
		t.Errorf("not connected: %v", control())
	}
	f.SetLink(domain.LinkState{Phase: domain.LinkUp})
	for _, c := range []domain.ControlAvailability{domain.ControlAvailable, domain.ControlDeveloperModeOff, domain.ControlUnavailable, domain.ControlWatchOnly} {
		if f.SetControl(c); control() != c {
			t.Errorf("connected: %v, want %v", control(), c)
		}
	}
	f.SetLink(domain.LinkState{Phase: domain.LinkDown})
	if control() != domain.ControlWatchOnly {
		t.Errorf("disconnected: %v", control())
	}
}
