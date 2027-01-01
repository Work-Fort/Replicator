package service

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// newBridgeLine is a bridged printer with a bridge whose connection to the printer
// is link 3, number 7 of the bridge and generation 9 of the store.
func newBridgeLine() (*bridgedPrinter, *BridgeSession) {
	n := 0
	p := &bridgedPrinter{id: "prt_a", feed: NewStatusFeed(), svc: NewBridgeService(BridgeConfig{NewCommandID: func() string {
		n++
		return "cmd_" + strconv.Itoa(n)
	}})}
	s := &BridgeSession{ID: "ws_1", p: p, done: make(chan struct{}), wake: make(chan struct{}, 1), calls: map[string]*bridgeCall{}}
	p.now = bridgeLine{session: s, link: 3, local: 7, conn: 9, allow: true}
	return p, s
}

func (p *bridgedPrinter) drop(s *BridgeSession) {
	p.cm.Lock()
	defer p.cm.Unlock()
	p.now = bridgeLine{}
	s.drop(func(*bridgeCall) bool { return true })
}

// A command for another connection than the current one is certainly not sent. One
// that was written is lost with its connection, and one that was not is not sent.
func TestPrinterBridgeGenerationAndDispatchUnknownFence(t *testing.T) {
	start := domain.StartCommand{AttemptID: "attempt_1", Filename: "attempt_1.gcode"}
	p, s := newBridgeLine()
	for what, err := range map[string]error{
		"pause": p.SendPause(2), "resume": p.SendResume(4), "cancel": p.SendCancel(0), "setting": p.SetAutoRefill(t.Context(), 2, true),
		"file": p.Upload(t.Context(), 3, domain.PrintFile{}),
	} {
		if !errors.Is(err, domain.ErrNotSent) {
			t.Errorf("%s: %v, want ErrNotSent", what, err)
		}
	}
	if _, err := p.SendStart(2, start); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("a start for an earlier connection: %v", err)
	}
	if c := s.Take(); c != nil {
		t.Errorf("%v was sent", c)
	}

	// Each is for the session, the link and the generation, as they are now.
	p.ConnectionStored(2, 100) // news of an earlier link
	p.ConnectionStored(3, 10)
	replies, err := p.SendStart(3, start)
	if err != nil {
		t.Fatal(err)
	}
	s.Reply(domain.BridgeReply{CommandID: "cmd_1", Outcome: domain.BridgeAccepted}) // it was not written yet
	c := s.Take()
	if c == nil || c.SessionID != "ws_1" || c.LocalLinkGen != 7 || c.ConnectionGeneration != 10 || c.Verb != domain.BridgeStart || s.Take() != nil {
		t.Fatalf("the command is %+v", c)
	}
	p.drop(s)
	if r := <-replies; !r.Lost || r.NotSent || r.Accepted {
		t.Errorf("a written start, after the connection: %+v", r)
	}
	s.Reply(domain.BridgeReply{CommandID: c.ID, Outcome: domain.BridgeAccepted}) // too late for anything
	if _, err := p.SendStart(3, start); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("without a connection: %v", err)
	}

	p, s = newBridgeLine()
	if replies, err = p.SendStart(3, start); err != nil {
		t.Fatal(err)
	}
	p.drop(s)
	if r := <-replies; !r.NotSent || r.Lost {
		t.Errorf("a start that was not written, after the connection: %+v", r)
	}

	p, _ = newBridgeLine()
	p.now.allow = false
	if _, err := p.SendStart(3, start); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("a read-only printer: %v", err)
	}
	if err := p.SendEmergencyStop(t.Context()); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("an emergency stop of a read-only printer: %v", err)
	}
}

// An emergency stop is the next command, whatever waits, and what waited is never
// sent. What nobody waits for any more is taken back.
func TestBridgeCommandOrder(t *testing.T) {
	p, s := newBridgeLine()
	replies, err := p.SendStart(3, domain.StartCommand{})
	if err != nil || p.SendPause(3) != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- p.SendEmergencyStop(context.Background()) }()
	if r := <-replies; !r.NotSent {
		t.Errorf("the start: %+v", r)
	}
	c := s.Take()
	for c == nil { // the stop comes right after
		<-s.Wake()
		c = s.Take()
	}
	if c.Verb != domain.BridgeEmergencyStop || s.Take() != nil {
		t.Errorf("the next command is %s", c.Verb)
	}
	s.Reply(domain.BridgeReply{CommandID: c.ID, Outcome: domain.BridgeRefused, Code: "printer_refused"})
	if err := <-stopped; !errors.Is(err, domain.ErrStopNotSent) {
		t.Errorf("a stop that the printer refused: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.SetAutoRefill(ctx, 3, true); !errors.Is(err, domain.ErrNotSent) {
		t.Errorf("a command that was taken back: %v", err)
	}
	if c := s.Take(); c != nil {
		t.Errorf("%s was sent", c.Verb)
	}
}
