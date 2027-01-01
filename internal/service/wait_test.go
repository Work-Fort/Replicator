package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

func waitStatus(state domain.MachineState, sub, progress, layer int) *domain.Status {
	s := &domain.Status{}
	s.MachineStatus = domain.MachineStatus{Status: state, SubStatus: sub, Progress: progress}
	s.PrintStatus = domain.PrintStatus{Filename: "fit-tubes-black.gcode", CurrentLayer: layer}
	return s
}

func TestDecide(t *testing.T) {
	const P, I = domain.StatePrinting, domain.StateIdle
	cases := []struct {
		name string
		st   *domain.Status
		tg   WaitTarget
		seen bool
		want WaitOutcome
		sub  string
		// raised are the exception codes the status raises.
		raised []int
	}{
		{"no status", nil, WaitTarget{Layer: 4}, false, WaitPending, "", nil},
		{name: "exception raised", st: waitStatus(P, 2075, 1, 2), tg: WaitTarget{Layer: 4}, seen: true, want: WaitEnded,
			sub: "printer exception Toolhead extrusion failed (code 1263) at layer 2", raised: []int{1263}},
		{name: "exception still listed after a resume", st: listing(waitStatus(P, 2075, 1, 2), 1263), tg: WaitTarget{Layer: 4}, seen: true, want: WaitPending},
		{name: "exception still listed, layer reached", st: listing(waitStatus(P, 2075, 2, 4), 1263), tg: WaitTarget{Layer: 4}, seen: true, want: WaitReached, sub: "layer 4"},
		{"below layer", waitStatus(P, 2075, 1, 3), WaitTarget{Layer: 4}, true, WaitPending, "", nil},
		{"layer reached", waitStatus(P, 2075, 2, 4), WaitTarget{Layer: 4}, true, WaitReached, "layer 4", nil},
		{"already past on first status", waitStatus(P, 2075, 9, 7), WaitTarget{Layer: 4}, false, WaitReached, "layer 7", nil},
		{"paused before", waitStatus(P, 2502, 1, 2), WaitTarget{Layer: 4}, true, WaitEnded, "paused at layer 2", nil},
		{"pausing before", waitStatus(P, 2501, 1, 2), WaitTarget{Layer: 4}, true, WaitEnded, "paused", nil},
		{"paused but past layer", waitStatus(P, 2502, 5, 6), WaitTarget{Layer: 4}, true, WaitReached, "layer 6", nil},
		{"stopped", waitStatus(P, 2504, 1, 2), WaitTarget{Layer: 4}, true, WaitEnded, "stopped", nil},
		{"finished early", waitStatus(I, 2077, 100, 3), WaitTarget{Layer: 4}, true, WaitEnded, "finished at layer 3 before layer 4", nil},
		{"finished at 100 left printing", waitStatus(I, 0, 100, 3), WaitTarget{Layer: 4}, true, WaitEnded, "finished", nil},
		{"left printing", waitStatus(I, 0, 30, 3), WaitTarget{Layer: 4}, true, WaitEnded, "print ended", nil},
		{"emergency", waitStatus(domain.StateEmergencyStop, 0, 30, 3), WaitTarget{Layer: 4}, true, WaitEnded, "emergency stop", nil},
		{"idle no print", waitStatus(I, 0, 0, 0), WaitTarget{Layer: 4}, false, WaitEnded, "idle", nil},
		{"homing before print", waitStatus(domain.StateHoming, 0, 0, 0), WaitTarget{Layer: 4}, false, WaitPending, "", nil},
		{"finish target pending", waitStatus(P, 2075, 50, 9), WaitTarget{Finished: true}, true, WaitPending, "", nil},
		{"finish target done", waitStatus(I, 2077, 100, 50), WaitTarget{Finished: true}, true, WaitReached, "finished", nil},
		{"finish target paused", waitStatus(P, 2502, 50, 9), WaitTarget{Finished: true}, true, WaitEnded, "paused at layer 9", nil},
		{"finish target stopped", waitStatus(P, 2504, 50, 9), WaitTarget{Finished: true}, true, WaitEnded, "stopped", nil},
	}
	for _, c := range cases {
		got, why := DecideWait(c.st, c.tg, c.seen, c.raised)
		if got != c.want || !strings.Contains(why, c.sub) {
			t.Errorf("%s: got %v %q, want %v containing %q", c.name, got, why, c.want, c.sub)
		}
	}
}

// listing returns st with the exception codes listed.
func listing(st *domain.Status, codes ...int) *domain.Status {
	st.MachineStatus.ExceptionStatus = codes
	return st
}

func TestLine(t *testing.T) {
	r := WaitResult{Outcome: WaitReached, File: "/x/fit-tubes-black.gcode", Layer: 4}
	if got := WaitLine(r, WaitTarget{Layer: 4}, 50); got != "layer 4 of 50 reached (fit-tubes-black.gcode)" {
		t.Error(got)
	}
	if got := WaitLine(r, WaitTarget{Layer: 4}, 0); got != "layer 4 reached (fit-tubes-black.gcode)" {
		t.Error(got)
	}
	if got := WaitLine(WaitResult{Outcome: WaitEnded, Reason: "print paused at layer 2"}, WaitTarget{Layer: 4}, 0); got != "print paused at layer 2" {
		t.Error(got)
	}
}

func waitStatusJSON(state, sub, progress, layer int) string {
	return `{"machine_status":{"status":` + jsonInt(state) + `,"sub_status":` + jsonInt(sub) + `,"progress":` + jsonInt(progress) + `,"exception_status":[]},` +
		`"print_status":{"filename":"fit.gcode","uuid":"j1","current_layer":` + jsonInt(layer) + `}}`
}

func jsonInt(i int) string { b, _ := json.Marshal(i); return string(b) }

// waitPrinter is the printer ports a WaitService takes.
type waitPrinter interface {
	domain.StatusFollower
	domain.FileLister
}

// dialWait starts a fake printer whose 1002 answer is initial and returns a
// WaitService that follows it.
func dialWait(t *testing.T, initial string) (*printertest.Printer, *WaitService) {
	t.Helper()
	fp := printertest.New(t)
	fp.SetResponder(func(m int, _ json.RawMessage) map[string]any {
		if printer.Method(m) == printer.MethodGetBasicInfo {
			var r map[string]any
			_ = json.Unmarshal([]byte(initial), &r)
			return r
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := printer.Dial(ctx, printer.Options{Host: "127.0.0.1", MQTTPort: fp.Port, AccessCode: printertest.AccessCode,
		SerialNumber: printertest.SerialNumber, ReconnectInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	var p waitPrinter = c
	deadline := time.Now().Add(5 * time.Second)
	for p.LatestStatus(ctx) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if p.LatestStatus(ctx) == nil {
		t.Fatal("no initial status")
	}
	return fp, NewWaitService(p, p)
}

func TestWaitReachesLayerFromPushes(t *testing.T) {
	fp, c := dialWait(t, waitStatusJSON(2, 2075, 1, 1))
	go func() {
		for l := 2; l <= 4; l++ {
			time.Sleep(60 * time.Millisecond)
			fp.Push(int64(l), `{"print_status":{"current_layer":`+jsonInt(l)+`}}`)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Layer: 4}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitReached || r.Layer != 4 || r.File != "fit.gcode" {
		t.Fatalf("%+v", r)
	}
}

func TestWaitPauseEndsEarly(t *testing.T) {
	fp, c := dialWait(t, waitStatusJSON(2, 2075, 1, 1))
	go func() {
		time.Sleep(60 * time.Millisecond)
		fp.Push(1, `{"machine_status":{"sub_status":2502}}`)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Layer: 4}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitEnded || !strings.Contains(r.Reason, "paused at layer 1") {
		t.Fatalf("%+v", r)
	}
}

func TestWaitIdleExitsAtOnce(t *testing.T) {
	_, c := dialWait(t, waitStatusJSON(1, 0, 0, 0))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Layer: 4}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitEnded || !strings.Contains(r.Reason, "idle") {
		t.Fatalf("%+v", r)
	}
}

func TestWaitTimeout(t *testing.T) {
	_, c := dialWait(t, waitStatusJSON(2, 2075, 1, 2))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Layer: 4}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitEnded || r.Reason != "timeout at layer 2" {
		t.Fatalf("%+v", r)
	}
}

func TestWaitFinished(t *testing.T) {
	fp, c := dialWait(t, waitStatusJSON(2, 2075, 90, 40))
	go func() {
		time.Sleep(60 * time.Millisecond)
		fp.Push(1, `{"machine_status":{"status":1,"sub_status":2077,"progress":100}}`)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Finished: true}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitReached {
		t.Fatalf("%+v", r)
	}
}

func TestWaitSendsNoCommand(t *testing.T) {
	fp, c := dialWait(t, waitStatusJSON(2, 2075, 1, 5))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if r := c.Wait(ctx, WaitTarget{Layer: 4}, WaitOptions{}); r.Outcome != WaitReached {
		t.Fatalf("%+v", r)
	}
	for _, rq := range fp.Requests() {
		if rq.Method != int(printer.MethodGetBasicInfo) {
			t.Errorf("unexpected request method %d", rq.Method)
		}
	}
}
