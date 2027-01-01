package printertest

import (
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/packets"
)

// heldCleanup stops the broker in the middle of its cleanup after the first
// session that ends, until release is closed.
type heldCleanup struct {
	mochi.HookBase
	ended       atomic.Bool   // a session has ended
	held        chan struct{} // closed when the cleanup is under way
	release     chan struct{}
	releaseOnce sync.Once
	established func()
}

func (h *heldCleanup) ID() string { return "held-cleanup" }
func (h *heldCleanup) Provides(b byte) bool {
	return b == mochi.OnUnsubscribed || b == mochi.OnSessionEstablished
}
func (h *heldCleanup) OnUnsubscribed(*mochi.Client, packets.Packet) {
	if h.ended.CompareAndSwap(false, true) {
		close(h.held)
		<-h.release
	}
}
func (h *heldCleanup) OnSessionEstablished(*mochi.Client, packets.Packet) { h.established() }
func (h *heldCleanup) letGo()                                             { h.releaseOnce.Do(func() { close(h.release) }) }

func connect(t *testing.T, p *Printer, id string) mqtt.Client {
	t.Helper()
	c := mqtt.NewClient(mqtt.NewClientOptions().
		AddBroker("tcp://" + net.JoinHostPort(p.Host, strconv.Itoa(p.Port))).
		SetClientID(id).SetUsername("elegoo").SetPassword(AccessCode).
		SetProtocolVersion(4).SetCleanSession(true).SetAutoReconnect(false))
	tok := c.Connect()
	if !tok.WaitTimeout(10 * time.Second) {
		t.Fatal("no answer to CONNECT")
	}
	if err := tok.Error(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	return c
}

// A client that reconnects with its ID while the broker is still cleaning up
// after its last connection keeps its new session: the cleanup, which goes by
// client ID, must not remove it.
func TestReconnectDuringCleanupKeepsTheNewSession(t *testing.T) {
	const id = "1_PC_1234567890"
	p := New(t)
	h := &heldCleanup{held: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.letGo)
	h.established = func() {
		select {
		case <-h.held: // the second session is in: too late for the cleanup
			h.letGo()
		default:
		}
	}
	if err := p.srv.AddHook(h, nil); err != nil {
		t.Fatal(err)
	}
	// The cleanup goes on once the second CONNECT waits for it.
	p.mu.Lock()
	p.onReuse = h.letGo
	p.mu.Unlock()

	connect(t, p, id).Disconnect(0)
	select {
	case <-h.held:
	case <-time.After(10 * time.Second):
		t.Fatal("the broker did not clean up after the first connection")
	}
	second := connect(t, p, id)
	defer second.Disconnect(0)

	// The broker counts a connection until its cleanup is done.
	deadline := time.Now().Add(10 * time.Second)
	for p.srv.Info.Clone().ClientsConnected != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the first connection's cleanup did not end")
		}
		time.Sleep(time.Millisecond)
	}
	if p.Gone(id) {
		t.Error("the cleanup after the first connection removed the second one's session")
	}
}
