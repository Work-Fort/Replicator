package printer

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// errOvertaken: an emergency stop took the place of a command that was not out
// yet, which is therefore never sent.
var errOvertaken = errors.New("replicator: dropped for an emergency stop")

// outgoing is a command on its way out.
type outgoing struct {
	id   int64
	body []byte
	// sent gets one value: nil once the broker has the command, or why it is
	// not known to.
	sent chan error
}

// outbox holds the commands of one session that wait to be sent. They leave in
// the order they were put in, except that an emergency stop overtakes and drops
// all that wait.
type outbox struct {
	mu    sync.Mutex
	queue []outgoing
	kick  chan struct{}
}

func newOutbox() *outbox { return &outbox{kick: make(chan struct{}, 1)} }

// put adds a command, and returns those an urgent one dropped.
func (b *outbox) put(o outgoing, urgent bool) (dropped []outgoing) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if urgent {
		dropped, b.queue = b.queue, nil
	}
	b.queue = append(b.queue, o)
	select {
	case b.kick <- struct{}{}:
	default:
	}
	return dropped
}

func (b *outbox) take() (outgoing, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queue) == 0 {
		return outgoing{}, false
	}
	o := b.queue[0]
	b.queue = b.queue[1:]
	return o, true
}

// withdraw takes a command back, and reports whether it was still there.
func (b *outbox) withdraw(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(b.queue)
	b.queue = slices.DeleteFunc(b.queue, func(o outgoing) bool { return o.id == id })
	return len(b.queue) != n
}

// sendOut publishes what is put in the session's outbox, one after the other,
// until the session ends. paho's Publish can block when the connection closes
// under it, so nothing waits for this goroutine.
func (c *Client) sendOut(cn *conn) {
	for {
		select {
		case <-cn.stop:
			return
		case <-cn.out.kick:
		}
		for {
			select {
			case <-cn.stop:
				return
			default:
			}
			o, ok := cn.out.take()
			if !ok {
				break
			}
			token := cn.mq.Publish(c.requestTopic(), 1, false, o.body)
			go func() {
				var err error
				select {
				case <-token.Done():
					err = token.Error()
				case <-cn.stop:
					err = errSessionEnded
				}
				if err != nil {
					c.fail(o.id, err)
				}
				o.sent <- err
			}()
		}
	}
}

// fail ends a request that waits for its response.
func (c *Client) fail(id int64, err error) {
	c.mu.Lock()
	p, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ok {
		p.ch <- rpcResponse{err: err}
	}
}

// sending is a command that was handed to the connection.
type sending struct {
	c        *Client
	cn       *conn
	id       int64
	response <-chan rpcResponse
	sent     <-chan error
}

// send hands a command to the connection and returns: it waits neither for the
// network nor for the printer. The command leaves once or never, in the order of
// the calls; an urgent one drops those before it that have not left. It fails
// with domain.ErrNotSent when there is no connection. apply is that of call.
func (c *Client) send(method Method, params any, urgent bool, apply func(json.RawMessage)) (*sending, error) {
	if params == nil {
		params = struct{}{}
	}
	id := c.seq.Add(1)
	body, err := json.Marshal(struct {
		ID     int64  `json:"id"`
		Method Method `json:"method"`
		Params any    `json:"params"`
	}{id, method, params})
	if err != nil {
		return nil, fmt.Errorf("%w: %s: encoding params: %w", domain.ErrNotSent, method, err)
	}
	ch, sent := make(chan rpcResponse, 1), make(chan error, 1)
	c.mu.Lock()
	cn := c.conn
	if c.closed || cn == nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: %s: %w", domain.ErrNotSent, method, domain.ErrNotConnected)
	}
	c.pending[id] = pendingCall{ch: ch, apply: apply}
	dropped := cn.out.put(outgoing{id: id, body: body, sent: sent}, urgent)
	c.mu.Unlock()
	for _, o := range dropped {
		c.fail(o.id, errOvertaken)
		o.sent <- errOvertaken
	}
	c.log.Debug("replicator: command", "id", id, "method", method, "message", traceJSON(body))
	return &sending{c: c, cn: cn, id: id, response: ch, sent: sent}, nil
}

// wait returns once the printer answered the command, with nil only if it took
// it. The answer comes after the movement it asks for, so this takes a while.
func (s *sending) wait(method Method) error {
	timeout := time.NewTimer(lifecycleTimeout)
	defer timeout.Stop()
	select {
	case r := <-s.response:
		if r.err != nil {
			return fmt.Errorf("replicator: %s: %w", method, r.err)
		}
		return checkResult(method, r.result)
	case <-timeout.C:
		err := fmt.Errorf("replicator: %s: the printer did not answer", method)
		s.c.fail(s.id, err)
		return err
	}
}
