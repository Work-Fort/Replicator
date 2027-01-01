package domain

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/qmuntal/stateless"
)

func statusWith(codes []int, times map[string]int64) *Status {
	st := &Status{}
	st.MachineStatus.ExceptionStatus = codes
	if times != nil {
		st.Exception = &Exception{ExceptionCode: map[string]ExceptionInfo{}}
		for k, v := range times {
			st.Exception.ExceptionCode[k] = ExceptionInfo{Time: v}
		}
	}
	return st
}

func TestExceptionWatch(t *testing.T) {
	var w ExceptionWatch
	steps := []struct {
		name string
		st   *Status
		want []int
	}{
		{"the first status raises nothing", statusWith([]int{205}, nil), nil},
		{"still listed", statusWith([]int{205}, nil), nil},
		{"one appears", statusWith([]int{205, 1263}, nil), []int{1263}},
		{"both still listed, as after a resume", statusWith([]int{205, 1263}, nil), nil},
		{"nil status", nil, nil},
		{"one goes", statusWith([]int{205}, nil), nil},
		{"it comes back", statusWith([]int{1263, 205}, nil), []int{1263}},
		{"now with a time", statusWith([]int{205, 1263}, map[string]int64{"1263": 100}), []int{1263}},
		{"the same time", statusWith([]int{205, 1263}, map[string]int64{"1263": 100}), nil},
		{"a later time: raised again", statusWith([]int{205, 1263}, map[string]int64{"1263": 160}), []int{1263}},
		{"only in the map, two at once", statusWith(nil, map[string]int64{"1263": 160, "109": 170, "x": 1}), []int{109}},
		{"all gone", statusWith(nil, nil), nil},
	}
	for _, s := range steps {
		if got := w.Observe(s.st); !slices.Equal(got, s.want) {
			t.Errorf("%s: raised %v, want %v", s.name, got, s.want)
		}
	}
	w.Reset()
	if got := w.Observe(statusWith([]int{1263}, nil)); got != nil {
		t.Errorf("after Reset the first status raised %v", got)
	}
}

func tray(id, status int, material, color string) Tray {
	return Tray{TrayID: id, Status: status, FilamentType: material, FilamentColor: color}
}

func canvas(active int, trays ...Tray) *CanvasInfo {
	return &CanvasInfo{ActiveTrayID: active, CanvasList: []Canvas{{CanvasID: 0, Connected: 1, TrayList: trays}}}
}

func TestSameFilament(t *testing.T) {
	a := tray(0, TrayLoaded, "PETG", "#000000")
	for _, tc := range []struct {
		name string
		b    Tray
		want bool
	}{
		{"same", tray(1, TrayReady, "PETG", "#000000"), true},
		{"case and spaces", tray(1, TrayReady, " petg ", "#000000 "), true},
		{"other colour", tray(1, TrayReady, "PETG", "#FFFFFF"), false},
		{"other material", tray(1, TrayReady, "PLA", "#000000"), false},
		{"unknown", tray(1, TrayReady, "", ""), false},
	} {
		if got := SameFilament(a, tc.b); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if SameFilament(tray(0, 2, "", ""), tray(1, 1, "", "")) {
		t.Error("two spools of unknown filament count as the same")
	}
	if SameFilament(tray(0, 2, "PETG", ""), tray(1, 1, "PETG", "")) {
		t.Error("two spools of unknown colour count as the same")
	}
}

func TestPlanJamFallback(t *testing.T) {
	levels := func(m map[int]SpoolLevel) func(int, int) SpoolLevel {
		return func(_, trayID int) SpoolLevel { return m[trayID] }
	}
	atEnd := SpoolLevel{Tracked: true, UsedG: 950, CapacityG: 1000}
	fresh := SpoolLevel{Tracked: true, UsedG: 0, CapacityG: 1000}
	black := func(id, status int) Tray { return tray(id, status, "PETG", "#000000") }

	for _, tc := range []struct {
		name    string
		cv      *CanvasInfo
		levels  map[int]SpoolLevel
		margin  float64
		wantTo  int    // tray, -1 for a refusal
		refusal string // part of it
	}{
		{"go", canvas(1, tray(0, TrayReady, "PLA", "#FF0000"), black(1, TrayLoaded), black(2, TrayReady), tray(3, TrayEmpty, "", "")),
			map[int]SpoolLevel{1: atEnd, 2: fresh}, 10, 2, ""},
		{"exactly at the margin", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: {Tracked: true, UsedG: 900, CapacityG: 1000}}, 10, 2, ""},
		{"over its capacity", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: {Tracked: true, UsedG: 1040, CapacityG: 1000}}, 10, 2, ""},
		{"the lowest matching slot", canvas(3, black(0, TrayReady), black(1, TrayReady), black(3, TrayLoaded)),
			map[int]SpoolLevel{3: atEnd}, 10, 0, ""},
		{"not near the end", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: {Tracked: true, UsedG: 899, CapacityG: 1000}}, 10, -1, "not near its end"},
		{"margin 0 needs the whole spool", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: {Tracked: true, UsedG: 999, CapacityG: 1000}}, 0, -1, "not near its end"},
		{"no tally", canvas(1, black(1, TrayLoaded), black(2, TrayReady)), nil, 10, -1, "no usage tally"},
		{"no active spool", canvas(-1, black(1, TrayLoaded), black(2, TrayReady)), map[int]SpoolLevel{1: atEnd}, 10, -1, "no active spool"},
		{"no Canvas", nil, map[int]SpoolLevel{1: atEnd}, 10, -1, "no active spool"},
		{"other colour", canvas(1, black(1, TrayLoaded), tray(2, TrayReady, "PETG", "#FFFFFF")),
			map[int]SpoolLevel{1: atEnd}, 10, -1, "no other spool is ready"},
		{"other material", canvas(1, black(1, TrayLoaded), tray(2, TrayReady, "PLA", "#000000")),
			map[int]SpoolLevel{1: atEnd}, 10, -1, "no other spool is ready"},
		{"the match is empty", canvas(1, black(1, TrayLoaded), black(2, TrayEmpty)),
			map[int]SpoolLevel{1: atEnd}, 10, -1, "no other spool is ready"},
		{"the match is finished", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: atEnd, 2: {Tracked: true, UsedG: 990, CapacityG: 1000, Finished: true}}, 10, -1, "no other spool is ready"},
		{"the match has nothing left", canvas(1, black(1, TrayLoaded), black(2, TrayReady)),
			map[int]SpoolLevel{1: atEnd, 2: {Tracked: true, UsedG: 1000, CapacityG: 1000}}, 10, -1, "no other spool is ready"},
		{"the active spool's filament is unknown", canvas(1, tray(1, TrayLoaded, "", ""), tray(2, TrayReady, "", "")),
			map[int]SpoolLevel{1: atEnd}, 10, -1, "no other spool is ready"},
		{"only itself", canvas(1, black(1, TrayLoaded)), map[int]SpoolLevel{1: atEnd}, 10, -1, "no other spool is ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := PlanJamFallback(tc.cv, levels(tc.levels), tc.margin)
			if p.OK() != (tc.wantTo >= 0) {
				t.Fatalf("OK is %v (refusal %q), want target tray %d", p.OK(), p.Refusal, tc.wantTo)
			}
			if p.To.TrayID != tc.wantTo {
				t.Errorf("target tray %d, want %d", p.To.TrayID, tc.wantTo)
			}
			if !strings.Contains(p.Refusal, tc.refusal) {
				t.Errorf("refusal %q, want it to say %q", p.Refusal, tc.refusal)
			}
		})
	}
	var none *JamFallbackPlan
	if none.OK() {
		t.Error("a nil plan says go")
	}
}

// The backups are the slots the change could load, by the rule that picks
// its target, whether or not the active spool is near its end.
func TestJamFallbackBackups(t *testing.T) {
	levels := func(m map[int]SpoolLevel) func(int, int) SpoolLevel {
		return func(_, trayID int) SpoolLevel { return m[trayID] }
	}
	far := SpoolLevel{Tracked: true, UsedG: 268, CapacityG: 1000}
	atEnd := SpoolLevel{Tracked: true, UsedG: 950, CapacityG: 1000}
	grey := func(id, status int) Tray { return tray(id, status, "PETG", "#898989") }
	for _, tc := range []struct {
		name   string
		cv     *CanvasInfo
		levels map[int]SpoolLevel
		want   []int // trays
	}{
		{"one, not near the end", canvas(1, tray(0, TrayReady, "PLA", "#FF0000"), grey(1, TrayLoaded), grey(2, TrayReady)),
			map[int]SpoolLevel{1: far}, []int{2}},
		{"several, lowest first", canvas(1, grey(3, TrayReady), grey(1, TrayLoaded), grey(0, TrayReady), grey(2, TrayReady)),
			map[int]SpoolLevel{1: far}, []int{0, 2, 3}},
		{"at the end too", canvas(1, grey(1, TrayLoaded), grey(2, TrayReady)), map[int]SpoolLevel{1: atEnd}, []int{2}},
		{"the active spool has no tally", canvas(1, grey(1, TrayLoaded), grey(2, TrayReady)), nil, []int{2}},
		{"none: only itself", canvas(1, grey(1, TrayLoaded)), map[int]SpoolLevel{1: far}, nil},
		{"colour mismatch", canvas(1, grey(1, TrayLoaded), tray(2, TrayReady, "PETG", "#FFFFFF")), map[int]SpoolLevel{1: far}, nil},
		{"material mismatch", canvas(1, grey(1, TrayLoaded), tray(2, TrayReady, "PLA", "#898989")), map[int]SpoolLevel{1: far}, nil},
		{"not ready: empty", canvas(1, grey(1, TrayLoaded), grey(2, TrayEmpty)), map[int]SpoolLevel{1: far}, nil},
		{"finished", canvas(1, grey(1, TrayLoaded), grey(2, TrayReady)),
			map[int]SpoolLevel{1: far, 2: {Tracked: true, UsedG: 990, CapacityG: 1000, Finished: true}}, nil},
		{"used up", canvas(1, grey(1, TrayLoaded), grey(2, TrayReady)),
			map[int]SpoolLevel{1: far, 2: {Tracked: true, UsedG: 1000, CapacityG: 1000}}, nil},
		{"no active spool", canvas(-1, grey(1, TrayLoaded), grey(2, TrayReady)), nil, nil},
		{"no Canvas", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := PlanJamFallback(tc.cv, levels(tc.levels), 10)
			var got []int
			for _, b := range p.Backups {
				got = append(got, b.TrayID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("backups %v, want %v", got, tc.want)
			}
			if p.OK() && (len(p.Backups) == 0 || p.To.TrayID != p.Backups[0].TrayID) {
				t.Errorf("target tray %d is not the first backup of %v", p.To.TrayID, got)
			}
		})
	}
}

// memState keeps a machine's state in memory.
type memState struct{ state FallbackState }

func (m *memState) machine(log *[]string) *stateless.StateMachine {
	return ConfigureJamFallbackMachine(
		func(context.Context) (stateless.State, error) { return m.state, nil },
		func(_ context.Context, s stateless.State) error { m.state = s.(FallbackState); return nil },
		func(_ context.Context, from, to FallbackState, trigger FallbackTrigger) {
			if log != nil {
				*log = append(*log, from.String()+">"+to.String()+"("+trigger.String()+")")
			}
		})
}

func machineStatus(state MachineState, sub int) *Status {
	st := &Status{}
	st.MachineStatus.Status, st.MachineStatus.SubStatus = state, sub
	return st
}

func TestJamFallbackMachine(t *testing.T) {
	paused := machineStatus(StatePrinting, SubPaused)
	interrupted := machineStatus(StatePrinting, SubInterruption)
	running := machineStatus(StatePrinting, SubPrinting)
	pausing := machineStatus(StatePrinting, SubPausing)
	idle := machineStatus(StateIdle, 0)
	goPlan, noPlan := &JamFallbackPlan{}, &JamFallbackPlan{Refusal: "no"}

	type fire struct {
		trigger FallbackTrigger
		args    []any
	}
	for _, tc := range []struct {
		name  string
		from  FallbackState
		fire  fire
		want  FallbackState
		fails bool
	}{
		{"paused", FallbackIdle, fire{TriggerPaused, []any{paused}}, FallbackPaused, false},
		{"paused by the printer over the filament", FallbackIdle, fire{TriggerPaused, []any{interrupted}}, FallbackPaused, false},
		{"not paused: running", FallbackIdle, fire{TriggerPaused, []any{running}}, FallbackIdle, true},
		{"not paused: pausing", FallbackIdle, fire{TriggerPaused, []any{pausing}}, FallbackIdle, true},
		{"not paused: idle", FallbackIdle, fire{TriggerPaused, []any{idle}}, FallbackIdle, true},
		{"paused without a status", FallbackIdle, fire{TriggerPaused, nil}, FallbackIdle, true},
		{"no load from idle", FallbackIdle, fire{TriggerLoad, []any{goPlan, paused}}, FallbackIdle, true},
		{"fail from idle", FallbackIdle, fire{TriggerFail, nil}, FallbackFailed, false},

		{"load", FallbackPaused, fire{TriggerLoad, []any{goPlan, paused}}, FallbackLoading, false},
		{"load refused by the plan", FallbackPaused, fire{TriggerLoad, []any{noPlan, paused}}, FallbackPaused, true},
		{"load on a print that is not paused", FallbackPaused, fire{TriggerLoad, []any{goPlan, running}}, FallbackPaused, true},
		{"load on an idle printer", FallbackPaused, fire{TriggerLoad, []any{goPlan, idle}}, FallbackPaused, true},
		{"load without a plan", FallbackPaused, fire{TriggerLoad, []any{(*JamFallbackPlan)(nil), paused}}, FallbackPaused, true},
		{"load without a status", FallbackPaused, fire{TriggerLoad, []any{goPlan}}, FallbackPaused, true},
		{"load with nothing", FallbackPaused, fire{TriggerLoad, nil}, FallbackPaused, true},
		{"no resume before the load", FallbackPaused, fire{TriggerResumed, nil}, FallbackPaused, true},
		{"decline", FallbackPaused, fire{TriggerFail, nil}, FallbackFailed, false},

		{"loaded", FallbackLoading, fire{TriggerLoaded, []any{paused}}, FallbackResuming, false},
		{"loaded but not paused", FallbackLoading, fire{TriggerLoaded, []any{running}}, FallbackLoading, true},
		{"no second load", FallbackLoading, fire{TriggerLoad, []any{goPlan, paused}}, FallbackLoading, true},
		{"load failed", FallbackLoading, fire{TriggerFail, nil}, FallbackFailed, false},

		{"resumed", FallbackResuming, fire{TriggerResumed, nil}, FallbackDone, false},
		{"no load while resuming", FallbackResuming, fire{TriggerLoad, []any{goPlan, paused}}, FallbackResuming, true},
		{"resume failed", FallbackResuming, fire{TriggerFail, nil}, FallbackFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &memState{state: tc.from}
			err := m.machine(nil).FireCtx(t.Context(), tc.fire.trigger, tc.fire.args...)
			if (err != nil) != tc.fails {
				t.Errorf("firing %s from %s: error %v, want an error: %v", tc.fire.trigger, tc.from, err, tc.fails)
			}
			if m.state != tc.want {
				t.Errorf("state %s, want %s", m.state, tc.want)
			}
		})
	}

	// Done and failed are the end: no trigger leaves them.
	for _, end := range []FallbackState{FallbackDone, FallbackFailed} {
		for _, f := range []fire{
			{TriggerPaused, []any{paused}}, {TriggerLoad, []any{goPlan, paused}}, {TriggerLoaded, []any{paused}},
			{TriggerResumed, nil}, {TriggerFail, nil},
		} {
			m := &memState{state: end}
			if err := m.machine(nil).FireCtx(t.Context(), f.trigger, f.args...); err == nil || m.state != end {
				t.Errorf("%s left %s for %s (error %v)", f.trigger, end, m.state, err)
			}
		}
		if !end.Terminal() {
			t.Errorf("%s is not terminal", end)
		}
	}

	var log []string
	m := &memState{}
	sm := m.machine(&log)
	ctx := t.Context()
	for _, f := range []fire{{TriggerPaused, []any{paused}}, {TriggerLoad, []any{goPlan, paused}}, {TriggerLoaded, []any{paused}}, {TriggerResumed, nil}} {
		if err := sm.FireCtx(ctx, f.trigger, f.args...); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"idle>paused(paused)", "paused>loading(load)", "loading>resuming(loaded)", "resuming>done(resumed)"}
	if !slices.Equal(log, want) {
		t.Errorf("transitions %v, want %v", log, want)
	}
}

func TestStatusPausedAndActiveTray(t *testing.T) {
	for _, tc := range []struct {
		st   *Status
		want bool
	}{
		{machineStatus(StatePrinting, SubPaused), true},
		{machineStatus(StatePrinting, SubInterruption), true},
		{machineStatus(StatePrinting, SubPausing), false},
		{machineStatus(StatePrinting, SubPrinting), false},
		{machineStatus(StateIdle, SubPaused), false},
		{machineStatus(StateFilamentOperating, SubPaused), false},
	} {
		if got := tc.st.Paused(); got != tc.want {
			t.Errorf("Paused() of %s/%d: %v, want %v", tc.st.MachineStatus.Status, tc.st.MachineStatus.SubStatus, got, tc.want)
		}
	}
	st := &Status{}
	if _, _, ok := st.ActiveTray(); ok {
		t.Error("a status without a Canvas has an active tray")
	}
	st.CanvasInfo = canvas(1, tray(0, 1, "PLA", "#F00"), tray(1, 2, "PETG", "#000"))
	if id, tr, ok := st.ActiveTray(); !ok || id != 0 || tr.TrayID != 1 || tr.FilamentType != "PETG" {
		t.Errorf("ActiveTray: %d %+v %v", id, tr, ok)
	}
	st.CanvasInfo.ActiveTrayID = 3
	if _, _, ok := st.ActiveTray(); ok {
		t.Error("an active tray the Canvas does not list was found")
	}

	u := &SpoolUsage{CapacityG: 500, UsedG: 400, EstimatedG: 100, Finished: true, LowNotified: true}
	u.NewSpool(tray(1, 1, "PETG", "#000"))
	if u.UsedG != 0 || u.EstimatedG != 0 || u.CapacityG != 0 || u.Finished || u.LowNotified || !u.Identifies(tray(1, 2, "PETG", "#000")) {
		t.Errorf("NewSpool left %+v", u)
	}
	p := &PrintTally{TotalG: 200, Progress: 25}
	if got := p.RemainingG(); got != 150 {
		t.Errorf("RemainingG %v, want 150", got)
	}
	p.Ended = true
	if got := p.RemainingG(); got != 0 {
		t.Errorf("RemainingG of an ended print %v", got)
	}
}
