package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestDecideIdle(t *testing.T) {
	const P, I = domain.StatePrinting, domain.StateIdle
	tg := WaitTarget{Idle: true}
	cases := []struct {
		name string
		st   *domain.Status
		want WaitOutcome
	}{
		{"no status", nil, WaitPending},
		{"idle", waitStatus(I, 0, 0, 0), WaitReached},
		{"idle after finished print", waitStatus(I, 2077, 100, 50), WaitReached},
		{"printing", waitStatus(P, 2075, 10, 3), WaitPending},
		{"paused", waitStatus(P, 2502, 10, 3), WaitPending},
		{"homing", waitStatus(domain.StateHoming, 0, 0, 0), WaitPending},
		{"leveling", waitStatus(domain.StateAutoLeveling, 0, 0, 0), WaitPending},
		{"emergency", waitStatus(domain.StateEmergencyStop, 0, 0, 0), WaitEnded},
	}
	for _, c := range cases {
		if got, _ := DecideWait(c.st, tg, false, nil); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWaitIdleTarget(t *testing.T) {
	// already idle: returns at once
	_, c := dialWait(t, waitStatusJSON(1, 0, 0, 0))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := c.Wait(ctx, WaitTarget{Idle: true}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitReached || WaitLine(r, WaitTarget{Idle: true}, 0) != "printer idle (fit.gcode)" {
		t.Fatalf("%+v %q", r, WaitLine(r, WaitTarget{Idle: true}, 0))
	}

	// busy printer: waits, then times out (exit 1)
	_, c2 := dialWait(t, waitStatusJSON(2, 2075, 1, 2))
	tctx, tcancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer tcancel()
	r = c2.Wait(tctx, WaitTarget{Idle: true}, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitEnded || !strings.Contains(r.Reason, "timeout") {
		t.Fatalf("%+v", r)
	}

	// goes idle from homing
	fp, c3 := dialWait(t, waitStatusJSON(10, 0, 0, 0))
	go func() {
		time.Sleep(60 * time.Millisecond)
		fp.Push(1, `{"machine_status":{"status":1}}`)
	}()
	ictx, icancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer icancel()
	if r = c3.Wait(ictx, WaitTarget{Idle: true}, WaitOptions{Poll: 20 * time.Millisecond}); r.Outcome != WaitReached {
		t.Fatalf("%+v", r)
	}
}

func bedSt(temp float64) *domain.Status {
	s := waitStatus(domain.StateIdle, 0, 0, 0)
	s.HeaterBed.Temperature = temp
	return s
}

func TestDecideBed(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		st   *domain.Status
		tg   WaitTarget
		want WaitOutcome
		line string
	}{
		{"no status", nil, WaitTarget{BedBelow: f(35)}, WaitPending, ""},
		{"below: warm", bedSt(40), WaitTarget{BedBelow: f(35)}, WaitPending, ""},
		{"below: reached", bedSt(34.8), WaitTarget{BedBelow: f(35)}, WaitReached, "bed 34.8 °C (≤ 35)"},
		{"below: equal", bedSt(35), WaitTarget{BedBelow: f(35)}, WaitReached, "bed 35.0 °C (≤ 35)"},
		{"above: cold", bedSt(20), WaitTarget{BedAbove: f(55)}, WaitPending, ""},
		{"above: reached", bedSt(55.2), WaitTarget{BedAbove: f(55)}, WaitReached, "bed 55.2 °C (≥ 55)"},
		{"above: equal", bedSt(55), WaitTarget{BedAbove: f(55)}, WaitReached, "bed 55.0 °C (≥ 55)"},
	}
	for _, c := range cases {
		got, why := DecideWait(c.st, c.tg, false, nil)
		if got != c.want || why != c.line {
			t.Errorf("%s: got %v %q, want %v %q", c.name, got, why, c.want, c.line)
		}
	}
}

func TestWaitBedTimeout(t *testing.T) {
	v := 35.0
	_, c := dialWait(t, `{"machine_status":{"status":1},"heater_bed":{"temperature":42.1,"target":0}}`)
	tctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	tg := WaitTarget{BedBelow: &v}
	r := c.Wait(tctx, tg, WaitOptions{Poll: 20 * time.Millisecond})
	if r.Outcome != WaitEnded || !strings.Contains(WaitLine(r, tg, 0), "timeout: bed 42.1 °C, waiting for ≤ 35") {
		t.Fatalf("%+v %q", r, WaitLine(r, tg, 0))
	}
}
