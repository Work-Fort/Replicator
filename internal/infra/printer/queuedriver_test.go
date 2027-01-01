package printer

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

const testAttempt = "attempt_01234567-89ab-4def-8123-456789abcdef"

// newDriver is a driver whose connection 1 is up.
func newDriver(t *testing.T) (*QueueDriver, *Client, *printertest.Printer) {
	t.Helper()
	fp := newFakePrinter(t)
	c := dialFake(t, fp, nil)
	d := NewQueueDriver(&Link{client: c}, nil, slog.New(slog.DiscardHandler))
	d.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 1})
	return d, c, fp
}

func machineStatus(state domain.MachineState, sub int, codes ...int) *domain.Status {
	st := &domain.Status{MachineStatus: domain.MachineStatus{Status: state, SubStatus: sub, ExceptionStatus: codes}}
	st.Reported = map[string]any{"machine_status": map[string]any{"status": float64(state), "sub_status": float64(sub)}}
	return st
}

// A state or sub-status that the printer did not send makes nothing ready, and
// only the name of an attempt's own file identifies it.
func TestQueueDriverObserves(t *testing.T) {
	d, _, _ := newDriver(t)
	st := machineStatus(domain.StateIdle, 0)
	if o := d.Observe(st); !o.StartReady() || o.AttemptID != "" {
		t.Errorf("idle: %+v", o)
	}
	st.Reported = map[string]any{"machine_status": map[string]any{"status": 1.0}}
	if d.Observe(st).StartReady() {
		t.Error("ready without a reported sub_status")
	}
	if d.Observe(machineStatus(domain.StateIdle, domain.SubStopped)).StartReady() {
		t.Error("ready at 2504")
	}
	for name, want := range map[string]string{
		testAttempt + ".gcode": testAttempt, "/local/" + testAttempt + ".gcode": testAttempt,
		testAttempt: "", "attempt_1.gcode": "", "bracket.gcode": "",
	} {
		st := machineStatus(domain.StatePrinting, 2075)
		st.PrintStatus.Filename = name
		if got := d.Observe(st).AttemptID; got != want {
			t.Errorf("%q is attempt %q, want %q", name, got, want)
		}
	}
	up := machineStatus(domain.StateFileTransferring, 3000)
	if d.Observe(up).OwnUpload {
		t.Error("another client's upload is taken for the driver's")
	}
	d.setUpload(1, uploadRunning)
	d.setUpload(1, uploadOver)
	if !d.Observe(up).OwnUpload {
		t.Error("the end of the driver's upload is not known as its own")
	}
	d.Observe(st)
	if d.Observe(up).OwnUpload {
		t.Error("a later upload is taken for the driver's")
	}
}

// A print can go on from a pause only if the driver asked for it, the printer
// accepted that, and nothing else was wrong.
func TestQueueDriverPauseCause(t *testing.T) {
	paused, printing := machineStatus(domain.StatePrinting, domain.SubPaused), machineStatus(domain.StatePrinting, 2075)
	d, _, fp := newDriver(t)
	if d.Observe(paused).Resumable() {
		t.Error("a pause nobody is known to have asked for can be resumed")
	}
	ask := func() {
		t.Helper()
		n := len(fp.RequestsFor(int(MethodPausePrint)))
		if err := d.SendPause(1); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the pause", func() bool { return len(fp.RequestsFor(int(MethodPausePrint))) == n+1 })
	}
	ask()
	d.Observe(printing) // the printer has not got to it yet
	eventually(t, "a requested pause", func() bool { return d.Observe(paused).Resumable() })
	d.Observe(printing)
	if d.Observe(paused).Resumable() {
		t.Error("a later pause is taken for the one that was asked for")
	}
	ask()
	d.Observe(machineStatus(domain.StatePrinting, domain.SubPaused, 1263))
	time.Sleep(50 * time.Millisecond)
	if d.Observe(paused).Resumable() {
		t.Error("a pause with an exception is taken for the one that was asked for")
	}
	fp.SetResponder(func(int, json.RawMessage) map[string]any { return map[string]any{"error_code": 1010} })
	ask()
	time.Sleep(50 * time.Millisecond)
	if d.Observe(paused).Resumable() {
		t.Error("a pause that the printer refused was taken for asked for")
	}
}

// A command for a connection that is over is not sent.
func TestQueueDriverSendsOnlyOverItsConnection(t *testing.T) {
	d, _, fp := newDriver(t)
	check := func(conn uint64) {
		t.Helper()
		_, start := d.SendStart(conn, domain.StartCommand{Filename: "a.gcode", Options: domain.PrintOptions{BedType: "Smooth Plate"}})
		for name, err := range map[string]error{
			"start": start, "pause": d.SendPause(conn), "resume": d.SendResume(conn), "cancel": d.SendCancel(conn),
			"auto refill": d.SetAutoRefill(t.Context(), conn, true),
		} {
			if !errors.Is(err, domain.ErrNotSent) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	check(2)
	d.SetLink(domain.LinkState{Phase: domain.LinkDown, Gen: 1})
	check(1)
	for _, m := range []Method{MethodStartPrint, MethodPausePrint, MethodResumePrint, MethodCancelPrint, MethodSetAutoRefill} {
		if len(fp.RequestsFor(int(m))) != 0 {
			t.Errorf("%v was sent", m)
		}
	}
}

// Only an error that the printer names is a refusal: after any other, the print
// may be running.
func TestQueueDriverStartReplies(t *testing.T) {
	for _, tc := range []struct {
		code int
		want domain.StartReply
	}{
		{0, domain.StartReply{Accepted: true}},
		{int(CodeBedMeshDataMissing), domain.StartReply{}},
		{int(CodeUnknownError), domain.StartReply{Lost: true}},
	} {
		d, _, fp := newDriver(t)
		fp.SetResponder(func(method int, _ json.RawMessage) map[string]any {
			if method == int(MethodStartPrint) {
				return map[string]any{"error_code": tc.code}
			}
			return nil
		})
		replies, err := d.SendStart(1, domain.StartCommand{Filename: "a.gcode", Options: domain.PrintOptions{BedType: "Textured PEI Plate"}})
		if err != nil {
			t.Fatal(err)
		}
		if got := <-replies; got != tc.want {
			t.Errorf("error_code %d: %+v, want %+v", tc.code, got, tc.want)
		}
		if n := len(fp.RequestsFor(int(MethodStartPrint))); n != 1 {
			t.Errorf("error_code %d: %d starts", tc.code, n)
		}
	}
	d, c, fp := newDriver(t)
	fp.SetResponder(func(int, json.RawMessage) map[string]any { return map[string]any{"_noreply": true} })
	replies, err := d.SendStart(1, domain.StartCommand{Filename: "a.gcode", Options: domain.PrintOptions{BedType: "Smooth Plate"}})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the start", func() bool { return len(fp.RequestsFor(int(MethodStartPrint))) == 1 })
	fp.Kick(c.ClientID())
	if got := <-replies; got != (domain.StartReply{Lost: true}) {
		t.Errorf("after the connection was lost: %+v", got)
	}
}

// stuckMQTT is a session whose first publish does not return until release is
// closed, as when the network does not take it.
type stuckMQTT struct {
	mqtt.Client
	first, release chan struct{}
	bodies         chan string
}

func (s *stuckMQTT) Publish(_ string, _ byte, _ bool, payload any) mqtt.Token {
	s.bodies <- string(payload.([]byte))
	select {
	case <-s.first:
	default:
		close(s.first)
		<-s.release
	}
	return &mqtt.DummyToken{}
}

// An emergency stop overtakes every command that has not left, and those are
// never sent. It does not wait longer than it is told to, and is not kept.
func TestQueueDriverEmergencyStopOvertakes(t *testing.T) {
	mq := &stuckMQTT{first: make(chan struct{}), release: make(chan struct{}), bodies: make(chan string, 9)}
	cn := &conn{mq: mq, stop: make(chan struct{}), out: newOutbox()}
	defer cn.end()
	c := &Client{conn: cn, sn: "s", clientID: "c", log: slog.New(slog.DiscardHandler), pending: map[int64]pendingCall{}}
	go c.sendOut(cn)
	d := NewQueueDriver(&Link{client: c}, nil, c.log)
	d.SetLink(domain.LinkState{Phase: domain.LinkUp, Gen: 1})

	if err := d.SendCancel(1); err != nil { // it is stuck on its way
		t.Fatal(err)
	}
	<-mq.first
	replies, err := d.SendStart(1, domain.StartCommand{Filename: "a.gcode", Options: domain.PrintOptions{BedType: "Smooth Plate"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := d.SendEmergencyStop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a stop that did not leave: %v", err)
	}
	if got := <-replies; got.Accepted || !got.Lost {
		t.Errorf("the start that was dropped: %+v", got)
	}
	sent := make(chan error, 1)
	go func() { sent <- d.SendEmergencyStop(t.Context()) }()
	eventually(t, "the second stop", func() bool {
		cn.out.mu.Lock()
		defer cn.out.mu.Unlock()
		return len(cn.out.queue) == 1
	})
	close(mq.release)
	if err := <-sent; err != nil {
		t.Errorf("the stop: %v", err)
	}
	if n := len(mq.bodies); n != 2 {
		t.Errorf("%d commands were sent, want the cancel and one stop", n)
	}
}

// A pause that is over before the printer accepted the one that was asked for
// was another one. One that is over after that is the one asked for.
func TestQueueDriverPauseSeenBeforeAccepted(t *testing.T) {
	paused, printing := machineStatus(domain.StatePrinting, domain.SubPaused), machineStatus(domain.StatePrinting, domain.SubPrinting)
	d, _, _ := newDriver(t)
	p := &pauseRequest{asked: time.Now()}
	d.pause = p
	if d.Observe(paused).Resumable() {
		t.Error("resumable before the printer accepted the pause")
	}
	d.Observe(printing)
	p.accepted = true
	if !d.Observe(paused).Resumable() {
		t.Error("the accepted pause is not known as asked for")
	}

	p = &pauseRequest{asked: time.Now()}
	d.pause = p
	d.Observe(paused)
	p.accepted = true
	d.Observe(printing)
	if d.Observe(paused).Resumable() {
		t.Error("a later pause is taken for the one that was asked for")
	}
}
