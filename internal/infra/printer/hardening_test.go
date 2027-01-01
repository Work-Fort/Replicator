package printer

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Requests to the printer carry the access code: by default they use no proxy
// and follow no redirect.
func TestDefaultHTTPClientKeepsTheAccessCode(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := httpOnlyClient(t, srv)
	if tr, ok := c.opts.HTTPClient.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Error("the transport may use a proxy")
	}
	var he *HTTPError
	if _, err := c.SystemInfo(t.Context()); !errors.As(err, &he) || he.StatusCode != http.StatusFound {
		t.Errorf("a redirect: %v", err)
	}
	if elsewhere.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

// The MQTT password does not go to a proxy of the environment either.
func TestDialUsesNoProxy(t *testing.T) {
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1")
	t.Setenv("all_proxy", "socks5://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	dialFake(t, newFakePrinter(t), nil)
}

// A command that still waits to leave is ErrNotSent when its gate closes, when it
// is withdrawn, when a stop overtakes it and when the connection ends.
func TestWaitingCommandIsNotSent(t *testing.T) {
	closed := errors.New("closed")
	for name, tc := range map[string]struct {
		act  func(d *QueueDriver, c *Client, s *Sent)
		gate error
		want error
	}{
		"gate":     {func(*QueueDriver, *Client, *Sent) {}, closed, closed},
		"withdraw": {func(_ *QueueDriver, _ *Client, s *Sent) { s.Withdraw() }, nil, domain.ErrNotSent},
		"overtaken": {func(d *QueueDriver, _ *Client, _ *Sent) {
			if _, err := d.BeginEmergencyStop(1, nil); err != nil {
				t.Error(err)
			}
		}, nil, ErrOvertaken},
		"connection lost": {func(_ *QueueDriver, c *Client, _ *Sent) {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.failPendingLocked(domain.ErrConnectionLost)
		}, nil, domain.ErrConnectionLost},
	} {
		t.Run(name, func(t *testing.T) {
			mq := &stuckMQTT{first: make(chan struct{}), release: make(chan struct{}), bodies: make(chan string, 9)}
			cn := &conn{mq: mq, stop: make(chan struct{}), out: newOutbox()}
			defer cn.end()
			c := &Client{conn: cn, sn: "s", clientID: "c", log: slog.New(slog.DiscardHandler), pending: map[int64]pendingCall{}}
			go c.sendOut(cn)
			d := NewQueueDriver(&Link{client: c}, nil, c.log)
			d.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 1})
			if _, err := d.BeginCancel(1, nil); err != nil { // it is stuck on its way
				t.Fatal(err)
			}
			<-mq.first
			s, err := d.BeginResume(1, func() error { return tc.gate })
			if err != nil {
				t.Fatal(err)
			}
			tc.act(d, c, s)
			if tc.gate != nil {
				close(mq.release)
			} else {
				defer close(mq.release)
			}
			select {
			case <-s.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the command did not end")
			}
			if !errors.Is(s.Err(), domain.ErrNotSent) || !errors.Is(s.Err(), tc.want) {
				t.Errorf("%v", s.Err())
			}
			if n := len(mq.bodies); n != 1 {
				t.Errorf("%d commands left, want the first", n)
			}
		})
	}
}
