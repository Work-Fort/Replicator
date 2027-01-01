package printer

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// wire stands in for the MQTT session of a Client: a request published on it
// is handed to onPublish, which plays the printer by feeding messages to the
// Client's onMessage, one after the other as paho's delivery goroutine does.
// Only Publish is implemented.
type wire struct {
	mqtt.Client
	onPublish func(id int64)
}

func (w *wire) Publish(_ string, _ byte, _ bool, payload any) mqtt.Token {
	var req struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(payload.([]byte), &req)
	w.onPublish(req.ID)
	return sentToken{}
}

// sentToken is the token of a publish that is already done.
type sentToken struct{}

func (sentToken) Wait() bool                     { return true }
func (sentToken) WaitTimeout(time.Duration) bool { return true }
func (sentToken) Error() error                   { return nil }
func (sentToken) Done() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// newWireClient returns a connected Client on w with a status subscriber,
// without a broker and without the dispatch goroutine: the test reads the
// statuses on their way to the subscriber from c.statusEvents itself.
func newWireClient(w *wire) (*Client, *conn) {
	opts := Options{Host: "127.0.0.1", OnStatus: func(*domain.Status) {}}
	opts.setDefaults()
	c := &Client{
		opts:         opts,
		sn:           fakeSN,
		clientID:     "1_PC_1000000000",
		log:          opts.Logger,
		pending:      make(map[int64]pendingCall),
		statusEvents: make(chan *domain.Status, 1),
		attrEvents:   make(chan *domain.Attributes, 1),
		done:         make(chan struct{}),
	}
	c.status.reset()
	cn := &conn{mq: w, stop: make(chan struct{})}
	c.conn = cn
	return c, cn
}

// emitted takes the status on its way to the subscriber, nil if there is none.
func emitted(c *Client) *domain.Status {
	select {
	case s := <-c.statusEvents:
		return s
	default:
		return nil
	}
}

const (
	wireIdle  = `{"error_code":0,"machine_status":{"status":1,"sub_status":0,"progress":0},"print_status":{"filename":""}}`
	wireStart = `{"machine_status":{"status":2,"sub_status":2075},"print_status":{"filename":"a.gcode"}}`
)

// TestStatusFetchThenPushKeepsWireOrder: the printer answers a status fetch
// (idle) and pushes a print start right behind it. Both have arrived before
// the caller of Status gets to run again. The subscriber must get the idle
// status and then the printing one, and the cache must end up printing; the
// fetched status must never be applied or emitted after the newer push.
func TestStatusFetchThenPushKeepsWireOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		// cached: the client already has a full status, as on a refresh.
		// Without one, as on connect, a push has nothing to merge into
		// until the fetched status is applied.
		cached bool
	}{
		{"on connect", false},
		{"on refresh", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			w := &wire{}
			c, cn := newWireClient(w)
			respond := func(id int64) {
				c.onMessage(ctx, cn, c.responseTopic(),
					[]byte(`{"id":`+strconv.FormatInt(id, 10)+`,"method":1002,"result":`+wireIdle+`}`))
			}
			if tc.cached {
				w.onPublish = respond
				if _, err := c.Status(ctx); err != nil {
					t.Fatal(err)
				}
				if s := emitted(c); s == nil {
					t.Fatal("the first status did not go to the subscriber")
				}
			}

			var first *domain.Status
			w.onPublish = func(id int64) {
				respond(id)
				first = emitted(c)
				c.onMessage(ctx, cn, c.statusTopic(), []byte(`{"id":1,"method":6000,"result":`+wireStart+`}`))
			}
			got, err := c.Status(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got.MachineStatus.Status != domain.StateIdle {
				t.Errorf("Status returned state %v, want the fetched one (idle)", got.MachineStatus.Status)
			}
			if first == nil || first.MachineStatus.Status != domain.StateIdle {
				t.Errorf("first status to the subscriber = %s, want the fetched one (idle), sent when it arrived", rawOf(first))
			}
			last := emitted(c)
			if last == nil || last.MachineStatus.Status != domain.StatePrinting || last.PrintStatus.Filename != "a.gcode" {
				t.Errorf("last status to the subscriber = %s, want the pushed print start", rawOf(last))
			}
			if s := emitted(c); s != nil {
				t.Errorf("a further status went to the subscriber: %s", rawOf(s))
			}
			st := c.LatestStatus(ctx)
			if st == nil || st.MachineStatus.Status != domain.StatePrinting || st.PrintStatus.Filename != "a.gcode" {
				t.Errorf("cached status = %s, want the pushed print start merged in", rawOf(st))
			}
		})
	}
}

func rawOf(s *domain.Status) string {
	if s == nil {
		return "none"
	}
	b, _ := json.Marshal(s.Reported)
	return string(b)
}

// TestStatusFetchFailedIsNotApplied: a status response with an error code is
// neither cached nor sent to the subscriber.
func TestStatusFetchFailedIsNotApplied(t *testing.T) {
	ctx := context.Background()
	w := &wire{}
	c, cn := newWireClient(w)
	w.onPublish = func(id int64) {
		c.onMessage(ctx, cn, c.responseTopic(),
			[]byte(`{"id":`+strconv.FormatInt(id, 10)+`,"method":1002,"result":{"error_code":1009}}`))
	}
	if _, err := c.Status(ctx); err == nil {
		t.Fatal("Status: no error")
	}
	if s := emitted(c); s != nil {
		t.Errorf("status sent to the subscriber: %+v", s)
	}
	if c.status.hasFull() {
		t.Error("the failed response was cached")
	}
}

// TestAttributesFetchThenPushKeepsWireOrder: fetched attributes and a
// report pushed right behind them reach the subscriber in that order.
func TestAttributesFetchThenPushKeepsWireOrder(t *testing.T) {
	ctx := context.Background()
	w := &wire{}
	c, cn := newWireClient(w)
	c.opts.OnAttributes = func(*domain.Attributes) {}
	taken := func() string {
		select {
		case a := <-c.attrEvents:
			return a.Hostname
		default:
			return ""
		}
	}
	var first string
	w.onPublish = func(id int64) {
		c.onMessage(ctx, cn, c.responseTopic(),
			[]byte(`{"id":`+strconv.FormatInt(id, 10)+`,"method":1001,"result":{"error_code":0,"hostname":"old"}}`))
		first = taken()
		c.onMessage(ctx, cn, c.statusTopic(), []byte(`{"id":1,"method":6008,"result":{"hostname":"new"}}`))
	}
	a, err := c.Attributes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Hostname != "old" {
		t.Errorf("Attributes returned host name %q, want the fetched one", a.Hostname)
	}
	if last := taken(); first != "old" || last != "new" {
		t.Errorf("attributes to the subscriber: %q then %q, want the fetched ones then the pushed ones", first, last)
	}
}

// TestStatusCacheEmitsUnderItsLock: the cache hands each new status to emit
// before it lets the next update in, so statuses are emitted in the order
// they were applied whichever goroutines apply them.
func TestStatusCacheEmitsUnderItsLock(t *testing.T) {
	var s statusCache
	s.reset()
	var got []string
	emit := func(raw json.RawMessage) {
		if s.mu.TryLock() {
			s.mu.Unlock()
			t.Error("emit called without the cache locked: another update could get in before it")
		}
		got = append(got, string(raw))
	}
	if err := s.setFull(s.begin(), json.RawMessage(`{"a":1}`), emit); err != nil {
		t.Fatal(err)
	}
	if _, refresh := s.applyDelta(1, json.RawMessage(`{"a":2}`), emit); refresh {
		t.Error("refresh requested")
	}
	if len(got) != 2 || got[0] != `{"a":1}` || got[1] != `{"a":2}` {
		t.Errorf("emitted %q, want the full status then the merged one", got)
	}
}

// TestSubscriberMayCallBack: a subscriber that fetches and reads the status
// from its callback does not deadlock the client.
func TestSubscriberMayCallBack(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(mi int, _ json.RawMessage) map[string]any {
		if Method(mi) == MethodGetBasicInfo {
			var r map[string]any
			_ = json.Unmarshal([]byte(fullStatus), &r)
			return r
		}
		return nil
	})
	var c *Client
	ready := make(chan struct{})
	calls, done := 0, make(chan error, 1)
	c = dialFake(t, fp, func(o *Options) {
		o.OnStatus = func(*domain.Status) {
			<-ready // c is set
			calls++
			if calls > 1 {
				return // the status fetched below
			}
			if c.LatestStatus(context.Background()) == nil {
				done <- context.Canceled
				return
			}
			_, err := c.Status(context.Background())
			done <- err
		}
	})
	close(ready)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("calling back from the subscriber: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the subscriber's call back into the client did not return")
	}
}

// TestStalePrintingDoesNotEndThePause: a full status that the printer composed
// before it paused arrives after the pause was pushed. The pause stays, and with
// it its cause.
func TestStalePrintingDoesNotEndThePause(t *testing.T) {
	const (
		printing = `{"error_code":0,"machine_status":{"status":2,"sub_status":2075,"progress":7}}`
		paused   = `{"machine_status":{"status":2,"sub_status":2502}}`
	)
	ctx := context.Background()
	w := &wire{}
	c, cn := newWireClient(w)
	d := NewQueueDriver(&Link{client: c}, nil, c.log)
	d.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 1})
	d.pause = &pauseRequest{asked: time.Now(), accepted: true}
	respond := func(id int64, result string) {
		c.onMessage(ctx, cn, c.responseTopic(), []byte(`{"id":`+strconv.FormatInt(id, 10)+`,"method":1002,"result":`+result+`}`))
	}
	push := func(result string) {
		c.onMessage(ctx, cn, c.statusTopic(), []byte(`{"id":0,"method":6000,"result":`+result+`}`))
	}
	observe := func(what string, resumable bool) {
		t.Helper()
		s := emitted(c)
		if s == nil {
			t.Fatalf("%s: no status", what)
		}
		if got := d.Observe(s).Resumable(); got != resumable {
			t.Errorf("%s: resumable = %v, want %v (%s)", what, got, resumable, rawOf(s))
		}
	}
	fetch := func() {
		t.Helper()
		if _, err := c.Status(ctx); err != nil {
			t.Fatal(err)
		}
	}

	w.onPublish = func(id int64) { respond(id, printing) }
	fetch()
	observe("before the pause", false)

	w.onPublish = func(id int64) {
		push(paused)
		observe("the pause", true)
		respond(id, printing)
	}
	fetch()
	observe("the older full status", true)
	if st := c.LatestStatus(ctx); st.MachineStatus.SubStatus != domain.SubPaused || st.MachineStatus.Progress != 7 {
		t.Errorf("cached status = %s, want the pause over the fetched status", rawOf(st))
	}

	// The answer to an earlier request comes after that to a later one.
	w.onPublish = func(first int64) {
		w.onPublish = func(id int64) { respond(id, `{"error_code":0,`+paused[1:]) }
		fetch()
		observe("the later full status", true)
		respond(first, printing)
	}
	fetch()
	if s := emitted(c); s != nil {
		t.Errorf("an overtaken full status went to the subscriber: %s", rawOf(s))
	}

	// One that was requested after the pause does end it.
	w.onPublish = func(id int64) { respond(id, printing) }
	fetch()
	observe("the print goes on", false)
	push(paused)
	observe("a later pause", false)
}
