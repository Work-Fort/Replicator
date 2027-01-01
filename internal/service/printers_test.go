package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
)

// testClock is a clock that moves only when told to.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	return c.t
}

const testMaxAge = 30 * time.Second

// fakeRig is a fake printer behind the daemon's own chain: Watcher, feed and
// registry, on a clock of the test.
type fakeRig struct {
	t     *testing.T
	fake  *fakeprinter.Printer
	clock *testClock
	feed  *StatusFeed
	reg   *PrinterRegistry
}

func newFakeRig(t *testing.T) *fakeRig {
	t.Helper()
	r := &fakeRig{t: t, fake: fakeprinter.New(), clock: &testClock{t: time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)}}
	r.feed = NewStatusFeedAt(r.clock.now)
	access, err := NewAccessControl("", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.reg = NewPrinterRegistry(access, testMaxAge)
	if err := r.reg.Add(domain.PrinterInfo{ID: "prt_a", DisplayName: "Left", Driver: r.fake.Driver()}, r.feed); err != nil {
		t.Fatal(err)
	}
	return r
}

// watch runs the Watcher until the test ends.
func (r *fakeRig) watch() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewWatcher(WatchConfig{Stream: r.fake, Observer: r.feed, OnStatus: r.feed.ObserveFrom, OnLink: r.feed.SetLink,
			BackoffMin: time.Millisecond, BackoffMax: time.Millisecond}).Run(ctx)
	}()
	r.t.Cleanup(func() { cancel(); <-done })
}

// connected waits for the n-th connection.
func (r *fakeRig) connected(n int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.fake.AwaitConnection(ctx, n); err != nil {
		r.t.Fatal(err)
	}
}

// awaitPhase waits until the link is in phase.
func (r *fakeRig) awaitPhase(phase domain.LinkPhase) {
	r.t.Helper()
	waitFor(r.t, "link "+phase.String(), func() bool { return r.read().Link.Phase == phase })
}

func (r *fakeRig) read() domain.PrinterReading {
	r.t.Helper()
	p, err := r.reg.Status(context.Background(), operator, "prt_a")
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *fakeRig) want(what string, fresh domain.Freshness, state domain.PrinterState, observedAt time.Time) domain.PrinterReading {
	r.t.Helper()
	p := r.read()
	if p.Freshness != fresh || p.State != state || !p.ObservedAt.Equal(observedAt) {
		r.t.Errorf("%s: freshness %d state %d observed %v, want %d %d %v", what, p.Freshness, p.State, p.ObservedAt, fresh, state, observedAt)
	}
	return p
}

func TestFreshObservation(t *testing.T) {
	r := newFakeRig(t)
	p := r.want("before a connection", domain.FreshnessUnavailable, domain.PrinterOffline, time.Time{})
	if p.Link.Phase != domain.LinkConnecting {
		t.Errorf("link %+v, want connecting", p.Link)
	}
	up := r.clock.now()
	r.watch()
	r.connected(1)
	r.want("up, nothing observed", domain.FreshnessUnavailable, domain.PrinterStateUnknown, time.Time{})
	at := r.clock.advance(time.Second)
	r.fake.Report(1, fakeprinter.Printing("dir/bracket.gcode", 42))
	p = r.want("observed", domain.FreshnessFresh, domain.PrinterPrinting, at)
	if p.ID != "prt_a" || p.DisplayName != "Left" || p.Driver != domain.DriverFake || p.Link != (domain.PrinterLink{Phase: domain.LinkUp, Since: up}) {
		t.Errorf("printer %+v", p)
	}
	if p.Progress == nil || p.Progress.JobName != "bracket.gcode" || *p.Progress.Percent != 42 || *p.Bed.TargetC != 60 {
		t.Errorf("telemetry %+v", p.Telemetry)
	}
}

func TestDisconnect(t *testing.T) {
	t.Run("after an observation", func(t *testing.T) {
		r := newFakeRig(t)
		r.watch()
		r.connected(1)
		at := r.clock.now()
		r.fake.Report(1, fakeprinter.Printing("bracket.gcode", 42))
		downAt := r.clock.advance(5 * time.Second)
		r.fake.Refuse(domain.ErrUnauthorized)
		r.fake.Drop(fmt.Errorf("read tcp 192.0.2.10:1883: %w", domain.ErrConnectionLost))
		r.awaitPhase(domain.LinkDown)
		p := r.want("down", domain.FreshnessStale, domain.PrinterOffline, at)
		if p.Link.Since != downAt || p.Progress == nil || *p.Progress.Percent != 42 || *p.SubStatus != 2075 {
			t.Errorf("want down since %v with the last telemetry, got %+v %+v", downAt, p.Link, p.Telemetry)
		}
		// The failed retries change the reason, not since when it is down.
		r.clock.advance(time.Second)
		waitFor(t, "the reason of a retry", func() bool { return r.read().Link.Reason == domain.ReasonUnauthorized })
		if since := r.read().Link.Since; since != downAt {
			t.Errorf("down since %v after a retry, want %v", since, downAt)
		}
	})
	t.Run("never observed", func(t *testing.T) {
		r := newFakeRig(t)
		r.fake.Refuse(context.DeadlineExceeded)
		r.watch()
		r.awaitPhase(domain.LinkDown)
		if p := r.want("down", domain.FreshnessUnavailable, domain.PrinterOffline, time.Time{}); p.Link.Reason != domain.ReasonTimeout {
			t.Errorf("link %+v", p.Link)
		}
	})
}

// A reconnect in the very instant of the last observation: the times alone
// would make the old reading current.
func TestReconnectWithEqualTimestamp(t *testing.T) {
	r := newFakeRig(t)
	r.watch()
	r.connected(1)
	at := r.clock.now()
	r.fake.Report(1, fakeprinter.Printing("bracket.gcode", 42))
	r.fake.Drop(domain.ErrConnectionLost)
	r.connected(2)
	p := r.want("reconnected", domain.FreshnessStale, domain.PrinterPrinting, at)
	if !p.Link.Since.Equal(p.ObservedAt) {
		t.Fatalf("since %v and observed %v differ: this is not the case under test", p.Link.Since, p.ObservedAt)
	}
	r.fake.Report(2, fakeprinter.Idle())
	r.want("observed on the new connection", domain.FreshnessFresh, domain.PrinterIdle, at)
}

// A callback of a connection that is over changes nothing, whenever it comes.
func TestDelayedCallback(t *testing.T) {
	r := newFakeRig(t)
	r.watch()
	r.connected(1)
	first := r.clock.now()
	r.fake.Report(1, fakeprinter.Printing("bracket.gcode", 42))
	r.clock.advance(time.Second)
	r.fake.Refuse(domain.ErrTooManyClients)
	r.fake.Drop(domain.ErrConnectionLost)
	r.awaitPhase(domain.LinkDown)
	r.fake.Report(1, fakeprinter.Printing("late.gcode", 99))
	r.want("late, while down", domain.FreshnessStale, domain.PrinterOffline, first)

	r.fake.Refuse(nil)
	r.connected(2)
	r.clock.advance(time.Second)
	seq := r.feed.Latest().Seq
	r.fake.Report(1, fakeprinter.Printing("late.gcode", 99))
	if p := r.want("late, after the reconnect", domain.FreshnessStale, domain.PrinterPrinting, first); p.Progress.JobName != "bracket.gcode" {
		t.Errorf("the late callback replaced the telemetry: %+v", p.Progress)
	}
	if got := r.feed.Latest().Seq; got != seq {
		t.Errorf("the late callback moved the feed from %d to %d", seq, got)
	}

	at := r.clock.advance(time.Second)
	r.fake.Report(2, fakeprinter.Idle())
	r.fake.Report(1, fakeprinter.Printing("late.gcode", 99))
	r.want("late, after a new observation", domain.FreshnessFresh, domain.PrinterIdle, at)
}

func TestObservationExpires(t *testing.T) {
	r := newFakeRig(t)
	r.watch()
	r.connected(1)
	at := r.clock.now()
	r.fake.Report(1, fakeprinter.Idle())
	r.clock.advance(testMaxAge)
	r.want("at the limit", domain.FreshnessFresh, domain.PrinterIdle, at)
	r.clock.advance(time.Nanosecond)
	if p := r.want("past the limit", domain.FreshnessStale, domain.PrinterIdle, at); p.Link.Phase != domain.LinkUp {
		t.Errorf("link %+v, want it still up", p.Link)
	}
	r.fake.Report(1, fakeprinter.Idle())
	r.want("observed again", domain.FreshnessFresh, domain.PrinterIdle, r.clock.now())
}

// A status that comes before its connection is said to be up is of that
// connection, but from before link.since.
func TestObservationBeforeLinkUp(t *testing.T) {
	clock := &testClock{t: time.Unix(1000, 0)}
	f := NewStatusFeedAt(clock.now)
	f.ObserveFrom(1, fakeprinter.Idle())
	clock.advance(time.Millisecond)
	f.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 1})
	if o := f.Observation(testMaxAge); o.Freshness != domain.FreshnessStale {
		t.Errorf("freshness %d, want stale", o.Freshness)
	}
	f.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 2})
	f.SetLink(domain.LinkState{Phase: domain.LinkDown, Gen: 1, Err: domain.ErrConnectionLost})
	if !f.Latest().Link.Up() {
		t.Error("the loss of connection 1 took connection 2 down")
	}
}

func TestLinkReasons(t *testing.T) {
	const addr = "192.0.2.10"
	dial := func(err error) error {
		return fmt.Errorf("MQTT connect to %s: %w", addr, &net.OpError{Op: "dial", Net: "tcp", Err: err})
	}
	for _, tc := range []struct {
		err  error
		want domain.LinkReason
	}{
		{nil, ""},
		{domain.ErrRegistrationTimeout, "timeout"},
		{fmt.Errorf("%s: %w", addr, context.DeadlineExceeded), "timeout"},
		{fmt.Errorf("%s: %w", addr, domain.ErrUnauthorized), "unauthorized"},
		{domain.ErrTooManyClients, "too_many_clients"},
		{dial(errors.New("connection refused")), "unreachable"},
		{&net.DNSError{Name: "printer.example", IsNotFound: true}, "unreachable"},
		{fmt.Errorf("%w: read %s", domain.ErrConnectionLost, addr), "disconnected"},
		{&domain.Error{Kind: domain.ErrNoPrinter, Msg: "no host " + addr}, "config_error"},
		{errors.New("something at " + addr), ""},
	} {
		if got := domain.LinkReasonOf(tc.err); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
	// What was up and is lost is disconnected, whatever the error says.
	f := NewStatusFeed()
	f.SetLink(domain.LinkState{Phase: domain.LinkUp})
	f.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: errors.New("something at " + addr)})
	if got := f.Observation(time.Minute).Link.Reason; got != domain.ReasonDisconnected {
		t.Errorf("a lost connection: %q", got)
	}
}

const (
	tokenOne = "token-one-0123456789-0123456789-01"
	tokenAll = "token-all-0123456789-0123456789-01"
	tokenOp  = "token-operator-0123456789-01234567"
)

// newScopedRegistry has n printers, prt_000 and on, and the readers "one"
// (prt_001 only) and "all".
func newScopedRegistry(t *testing.T, n int) (*PrinterRegistry, *AccessControl) {
	t.Helper()
	var ids []string
	for i := range n {
		ids = append(ids, fmt.Sprintf("prt_%03d", i))
	}
	access, err := NewAccessControl(tokenOp, []StatusReader{
		{Name: "one", Token: tokenOne, Printers: []string{"prt_001"}}, {Name: "all", Token: tokenAll, Printers: ids}})
	if err != nil {
		t.Fatal(err)
	}
	reg := NewPrinterRegistry(access, 0)
	for _, id := range slices.Backward(ids) {
		if err := reg.Add(domain.PrinterInfo{ID: id, Driver: domain.DriverFake}, NewStatusFeed()); err != nil {
			t.Fatal(err)
		}
	}
	return reg, access
}

func caller(t *testing.T, a *AccessControl, token string) domain.Caller {
	t.Helper()
	c, err := a.Authenticate(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestListPagination(t *testing.T) {
	reg, access := newScopedRegistry(t, 203)
	ctx := context.Background()
	one, all := caller(t, access, tokenOne), caller(t, access, tokenAll)

	for _, tc := range []struct{ size, want int }{{0, 50}, {1, 1}, {200, 200}} {
		p, err := reg.List(ctx, all, tc.size, "")
		if err != nil || len(p.Printers) != tc.want || p.NextToken == "" {
			t.Errorf("page_size %d: %d printers, token %q, %v; want %d and a token", tc.size, len(p.Printers), p.NextToken, err, tc.want)
		}
	}
	for _, size := range []int{-1, 201} {
		if _, err := reg.List(ctx, all, size, ""); !errors.Is(err, domain.ErrBadPage) {
			t.Errorf("page_size %d: %v, want ErrBadPage", size, err)
		}
	}

	var got []string
	var token, firstToken string
	for {
		p, err := reg.List(ctx, all, 100, token)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range p.Printers {
			got = append(got, s.ID)
		}
		if token = p.NextToken; token == "" {
			break
		}
		if firstToken == "" {
			firstToken = token
		}
	}
	if len(got) != 203 || !slices.IsSorted(got) || len(slices.Compact(got)) != 203 {
		t.Errorf("the pages hold %d printers, want 203 in order", len(got))
	}

	// A reader of one printer: one page of one, with no sign of more.
	for _, size := range []int{0, 1} {
		p, err := reg.List(ctx, one, size, "")
		if err != nil || len(p.Printers) != 1 || p.Printers[0].ID != "prt_001" || p.NextToken != "" {
			t.Errorf("reader of one, page_size %d: %+v, %v", size, p, err)
		}
	}
	if p, err := reg.List(ctx, domain.Caller{}, 0, ""); err != nil || len(p.Printers) != 0 || p.NextToken != "" {
		t.Errorf("nobody: %+v, %v", p, err)
	}
	// Tokens are bound to the caller, and not to be made up.
	for _, bad := range []string{"x", "%%", "cHJ0XzAwMQ", firstToken[1:], strings.Repeat("A", 60)} {
		if _, err := reg.List(ctx, all, 0, bad); !errors.Is(err, domain.ErrBadPage) {
			t.Errorf("token %q: %v, want ErrBadPage", bad, err)
		}
	}
	if _, err := reg.List(ctx, one, 0, firstToken); !errors.Is(err, domain.ErrBadPage) {
		t.Errorf("another caller's token: %v, want ErrBadPage", err)
	}
}

func TestStatusAuthorization(t *testing.T) {
	reg, access := newScopedRegistry(t, 3)
	ctx := context.Background()
	one := caller(t, access, tokenOne)
	if _, err := reg.Status(ctx, one, "prt_001"); err != nil {
		t.Errorf("a granted printer: %v", err)
	}
	for _, id := range []string{"prt_000", "prt_nonexistent", ""} {
		if p, err := reg.Status(ctx, one, id); err != domain.ErrPrinterNotFound || p.ID != "" { //nolint:errorlint // the very same error, with nothing around it
			t.Errorf("%q: %+v, %v; want the bare ErrPrinterNotFound", id, p, err)
		}
	}
	if _, err := reg.Status(ctx, caller(t, access, tokenOp), "prt_000"); err != nil {
		t.Errorf("the operator: %v", err)
	}
	for _, token := range []string{"", "wrong", tokenOne + "x"} {
		if c, err := access.Authenticate(t.Context(), token); !errors.Is(err, domain.ErrUnauthenticated) || c != (domain.Caller{}) {
			t.Errorf("token %q: %+v, %v", token, c, err)
		}
	}
}

func TestAccessControlConfig(t *testing.T) {
	for name, readers := range map[string][]StatusReader{
		"short token":  {{Name: "a", Token: "short"}},
		"no name":      {{Token: tokenOne}},
		"bad printer":  {{Name: "a", Token: tokenOne, Printers: []string{"192.0.2.10"}}},
		"shared token": {{Name: "a", Token: tokenOne}, {Name: "b", Token: tokenOne}},
		"operator's":   {{Name: "a", Token: tokenOp}},
	} {
		_, err := NewAccessControl(tokenOp, readers)
		if !errors.Is(err, domain.ErrInvalidInput) || strings.Contains(err.Error(), "token-") {
			t.Errorf("%s: %v, want ErrInvalidInput without the token", name, err)
		}
	}
	reg, _ := newScopedRegistry(t, 1)
	for _, id := range []string{"prt_000", "prt_", "x", "prt_A", "prt_a/b"} {
		if err := reg.Add(domain.PrinterInfo{ID: id}, NewStatusFeed()); err == nil {
			t.Errorf("printer ID %q was accepted", id)
		}
	}
}
