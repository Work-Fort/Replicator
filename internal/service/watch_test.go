package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// seen reports whether the notifier's last observed status matches f.
func (n *NotifyService) seen(f func(snapshot) bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.prev != nil && f(*n.prev)
}

// After a lost connection the first status is a baseline again: a change
// that happened while the connection was down (here a pause) is not
// reported, and later transitions are.
func TestWatchReconnectBaseline(t *testing.T) {
	fp := printertest.New(t)
	var mu sync.Mutex
	full := statusJSON(1, 0, 0, "", "", "", 0)
	setFull := func(s string) { mu.Lock(); full = s; mu.Unlock() }
	fp.SetResponder(func(m int, _ json.RawMessage) map[string]any {
		if printer.Method(m) != printer.MethodGetBasicInfo {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		var out map[string]any
		_ = json.Unmarshal([]byte(full), &out)
		return out
	})

	n, ns := newTest(t, NotifyConfig{})

	const id = "1_PC_1234567890"
	links := &linkRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewWatcher(WatchConfig{
			Stream: newStream(t, printer.Options{
				Host: "127.0.0.1", MQTTPort: fp.Port, AccessCode: printertest.AccessCode,
				SerialNumber: printertest.SerialNumber, ClientID: id,
			}),
			Observer: n, OnLink: links.add,
			BackoffMin: 20 * time.Millisecond, BackoffMax: 40 * time.Millisecond,
		}).Run(ctx)
	}()

	waitFor(t, "baseline", func() bool { return n.seen(func(s snapshot) bool { return s.State == domain.StateIdle }) })
	fp.Push(1, `{"machine_status":{"status":2,"sub_status":2075,"progress":1},"print_status":{"filename":"part.gcode","uuid":"u1"}}`)
	waitFor(t, "start sent", func() bool { return ns.titles() == "Print started" })

	// The printer pauses while the connection is down.
	setFull(statusJSON(2, 2502, 50, "part.gcode", "u1", "", 0))
	fp.Kick(id)
	waitFor(t, "reconnect baseline", func() bool { return n.seen(func(s snapshot) bool { return s.Sub == 2502 }) })
	if c := fp.Connects(); len(c) < 2 || c[len(c)-1].ClientID != id {
		t.Fatalf("connects %+v", c)
	}

	fp.Push(1, `{"machine_status":{"sub_status":2075,"progress":60}}`)
	waitFor(t, "resumed", func() bool { return n.seen(func(s snapshot) bool { return s.Progress == 60 }) })
	fp.Push(2, `{"machine_status":{"sub_status":2077,"progress":100}}`)
	waitFor(t, "finish sent", func() bool { return strings.Count(ns.titles(), "|") == 1 })

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not return after cancel")
	}
	n.Close()
	if got := ns.titles(); got != "Print started|Print finished" {
		t.Errorf("sent %q", got)
	}

	// The link went up, down when the connection was kicked, and up again;
	// the cancel at the end is not reported as a change.
	got := links.all()
	if len(got) != 3 {
		t.Fatalf("link states %+v, want up, down, up", got)
	}
	for i, s := range got {
		if i == 1 {
			if s.Phase != domain.LinkDown || s.Err == nil || s.Host != "" || s.ClientID != "" {
				t.Errorf("link state %d: %+v, want down with the reason", i, s)
			}
			continue
		}
		if s.Phase != domain.LinkUp || s.Host != "127.0.0.1" || s.ClientID != id || s.Err != nil {
			t.Errorf("link state %d: %+v, want up at 127.0.0.1 as %s", i, s, id)
		}
	}
}

// Watch keeps retrying a printer that is not there, and stops on cancel.
func TestWatchRetriesDial(t *testing.T) {
	n, _ := newTest(t, NotifyConfig{})
	defer n.Close()
	links := &linkRecorder{}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	NewWatcher(WatchConfig{
		Stream:   newStream(t, printer.Options{Host: "127.0.0.1", MQTTPort: 1, AccessCode: "x", SerialNumber: "s", ClientID: "1_PC_1"}),
		Observer: n, OnLink: links.add,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	}).Run(ctx)
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Errorf("Watch returned after %v, before the context ended", d)
	}
	got := links.all()
	if len(got) < 2 {
		t.Fatalf("link states %+v, want one per failed dial", got)
	}
	for i, s := range got {
		if s.Phase != domain.LinkDown || s.Err == nil {
			t.Errorf("link state %d: %+v, want down with the dial error", i, s)
		}
	}
}

// linkRecorder collects what a Watcher reports through OnLink.
type linkRecorder struct {
	mu     sync.Mutex
	states []domain.LinkState
}

func (r *linkRecorder) add(s domain.LinkState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states = append(r.states, s)
}

func (r *linkRecorder) all() []domain.LinkState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.LinkState(nil), r.states...)
}

// scriptedStream is a status stream whose connections go the way a script
// says. Once the script is used up, a connection stays open until the
// context ends.
type scriptedStream struct {
	mu    sync.Mutex
	steps []streamStep
	calls int
}

// streamStep is one Stream call: a failed dial (conn nil), or a connection
// that delivers statuses and then drops with err.
type streamStep struct {
	conn     *domain.Connection
	statuses []*domain.Status
	err      error
}

func (s *scriptedStream) Stream(ctx context.Context, h domain.StreamHandler) error {
	s.mu.Lock()
	i := s.calls
	s.calls++
	s.mu.Unlock()
	if i >= len(s.steps) {
		h.OnConnected(domain.Connection{Host: "printer.example", ClientID: "1_PC_0000000001"})
		<-ctx.Done()
		return ctx.Err()
	}
	step := s.steps[i]
	if step.conn != nil {
		h.OnConnected(*step.conn)
		for _, st := range step.statuses {
			h.OnStatus(st)
		}
	}
	return step.err
}

// observed records what a Watcher feeds its observer, in order: "status"
// and "reset".
type observed struct {
	mu     sync.Mutex
	events []string
}

func (o *observed) Observe(*domain.Status) { o.record("status") }
func (o *observed) Reset()                 { o.record("reset") }

func (o *observed) record(e string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

func (o *observed) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.events, ",")
}

// The Watcher tells OnLink every change of the connection: up with the host
// and client ID, down with the dial error or what dropped the connection.
// The observer is reset after a lost connection, not after a failed dial.
func TestWatchOnLink(t *testing.T) {
	var (
		conn     = &domain.Connection{Host: "printer.example", ClientID: "1_PC_1234567890"}
		up       = domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1234567890"}
		final    = domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_0000000001"}
		refused  = errors.New("dial tcp 192.0.2.10:1883: connection refused")
		idle     = &domain.Status{MachineStatus: domain.MachineStatus{Status: domain.StateIdle}}
		tooMany  = fmt.Errorf("registering: %w", domain.ErrTooManyClients)
		downWith = func(err error) domain.LinkState { return domain.LinkState{Phase: domain.LinkDown, Err: err} }
	)
	for _, tc := range []struct {
		name       string
		steps      []streamStep
		want       []domain.LinkState
		wantEvents string
	}{
		{"connects at once", nil, []domain.LinkState{final}, ""},
		{"dial fails, then connects",
			[]streamStep{{err: refused}},
			[]domain.LinkState{downWith(refused), final}, ""},
		{"dial fails twice with different reasons",
			[]streamStep{{err: domain.ErrUnauthorized}, {err: tooMany}},
			[]domain.LinkState{downWith(domain.ErrUnauthorized), downWith(tooMany), final}, ""},
		{"connection lost, then reconnects",
			[]streamStep{{conn: conn, statuses: []*domain.Status{idle, idle}, err: domain.ErrConnectionLost}},
			[]domain.LinkState{up, downWith(domain.ErrConnectionLost), final}, "status,status,reset"},
		{"lost, failed dial, reconnects",
			[]streamStep{{conn: conn, err: domain.ErrConnectionLost}, {err: refused}},
			[]domain.LinkState{up, downWith(domain.ErrConnectionLost), downWith(refused), final}, "reset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			states := make(chan domain.LinkState, len(tc.want)+1)
			obs := &observed{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				NewWatcher(WatchConfig{
					Stream: &scriptedStream{steps: tc.steps}, Observer: obs,
					OnLink:     func(s domain.LinkState) { states <- s },
					BackoffMin: time.Millisecond, BackoffMax: time.Millisecond,
				}).Run(ctx)
			}()
			var gen uint64
			var prev domain.LinkState
			for i, want := range tc.want {
				select {
				case got := <-states:
					// Each Stream call is a connection of its own; only the loss
					// of one that was up has its number again.
					if i == 0 || prev.Phase != domain.LinkUp {
						gen++
					}
					prev, want.Gen = got, gen
					if got != want {
						t.Errorf("link state %d: %+v, want %+v", i, got, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("no link state %d (want %+v)", i, want)
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("Run did not return after cancel")
			}
			// Stopping is not a change of the link.
			select {
			case extra := <-states:
				t.Errorf("link state after cancel: %+v", extra)
			default:
			}
			if got := obs.String(); got != tc.wantEvents {
				t.Errorf("observer saw %q, want %q", got, tc.wantEvents)
			}
		})
	}
}

// A Watcher without OnLink runs all the same.
func TestWatchWithoutOnLink(t *testing.T) {
	obs := &observed{}
	stream := &scriptedStream{steps: []streamStep{{err: domain.ErrUnauthorized}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewWatcher(WatchConfig{Stream: stream, Observer: obs, BackoffMin: time.Millisecond}).Run(ctx)
	}()
	waitFor(t, "the second connection", func() bool {
		stream.mu.Lock()
		defer stream.mu.Unlock()
		return stream.calls == 2
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

// A reconnect on the same job keeps its dedupe: a finish already sent is not
// sent again after the baseline.
func TestNotifierResetKeepsJobDedupe(t *testing.T) {
	n, ns := newTest(t, NotifyConfig{})
	for _, s := range []string{
		statusJSON(1, 0, 0, "", "", "", 0),
		statusJSON(2, 2075, 90, "part.gcode", "u1", "", 0),
		statusJSON(2, 2077, 100, "part.gcode", "u1", "", 0),
	} {
		n.Observe(st(t, s))
	}
	n.Reset()
	n.Observe(st(t, statusJSON(2, 2075, 100, "part.gcode", "u1", "", 0))) // baseline
	n.Observe(st(t, statusJSON(2, 2077, 100, "part.gcode", "u1", "", 0))) // finished again: deduped
	n.Close()
	if got := ns.titles(); got != "Print started|Print finished" {
		t.Errorf("sent %q", got)
	}
}

// A held "Print started" is sent on Reset, not lost.
func TestNotifierResetFlushesPendingStart(t *testing.T) {
	n, ns := newTest(t, NotifyConfig{})
	n.Observe(st(t, statusJSON(1, 0, 0, "", "", "", 0)))
	n.Observe(st(t, statusJSON(2, 2075, 0, "", "", "", 0)))
	n.Reset()
	n.Close()
	if got := ns.titles(); got != "Print started" {
		t.Errorf("sent %q", got)
	}
}

// A failed delivery is retried with backoff, or dropped when the notifier
// says the message was refused for good.
func TestNotifierRetries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fail      func(call int) error
		wantCalls int
		wantSent  int
	}{
		{"transient then ok", func(call int) error {
			if call <= 2 {
				return errors.New("notifier: 503 Service Unavailable")
			}
			return nil
		}, 3, 1},
		{"rejected: dropped", func(int) error {
			return fmt.Errorf("notifier: 403 Forbidden: %w", domain.ErrNotificationRejected)
		}, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, ns := newTest(t, NotifyConfig{RetryMin: 10 * time.Millisecond, RetryMax: 20 * time.Millisecond})
			ns.fail = tc.fail
			n.Observe(st(t, statusJSON(1, 0, 0, "", "", "", 0)))
			n.Observe(st(t, statusJSON(2, 2075, 1, "part.gcode", "u1", "", 0)))
			n.Close()
			ns.mu.Lock()
			defer ns.mu.Unlock()
			if ns.calls != tc.wantCalls || len(ns.sent) != tc.wantSent {
				t.Errorf("calls %d sent %d, want %d %d", ns.calls, len(ns.sent), tc.wantCalls, tc.wantSent)
			}
		})
	}
}

// newStream returns a status stream to the printer at opts as the port it
// implements.
func newStream(t *testing.T, opts printer.Options) domain.StatusStream {
	t.Helper()
	return printer.NewLink(func(context.Context) (printer.Options, error) { return opts, nil }, 0)
}
