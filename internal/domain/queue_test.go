package domain

import (
	"errors"
	"testing"
)

// Every difference of the options changes their hash, and the order in which
// the slots are given does not.
func TestPrintOptionsHash(t *testing.T) {
	yes, no := true, false
	base := PrintOptions{BedType: "Textured PEI Plate", SlotMap: []SlotMapping{{0, 0, 2}, {1, 1, 0}}}
	seen := map[string]int{}
	for i, change := range []func(o *PrintOptions){
		func(*PrintOptions) {},
		func(o *PrintOptions) { o.BedType = "Smooth Plate" },
		func(o *PrintOptions) { o.BedLeveling = true },
		func(o *PrintOptions) { o.BedLevelForce = true },
		func(o *PrintOptions) { o.Timelapse = true },
		func(o *PrintOptions) { o.AutoRefill = &yes },
		func(o *PrintOptions) { o.AutoRefill = &no },
		func(o *PrintOptions) { o.SlotMap = nil },
		func(o *PrintOptions) { o.SlotMap = []SlotMapping{{0, 0, 2}} },
		func(o *PrintOptions) { o.SlotMap = []SlotMapping{{0, 0, 2}, {1, 0, 1}} },
	} {
		o := base
		change(&o)
		h := o.Hash()
		if j, ok := seen[h]; ok || !CheckSHA256(h) {
			t.Errorf("options %d: hash %q, the same as %d", i, h, j)
		}
		seen[h] = i
	}
	turned := base
	turned.SlotMap = []SlotMapping{{1, 1, 0}, {0, 0, 2}}
	if turned.Hash() != base.Hash() || turned.SlotMap[0].Tool != 1 {
		t.Error("the order of the slots counts, or was changed")
	}
	empty := base
	empty.SlotMap = []SlotMapping{}
	if seen[empty.Hash()] != 7 {
		t.Error("no slots and an empty list differ")
	}
}

func TestPrintOptionsCheck(t *testing.T) {
	for _, o := range []PrintOptions{
		{}, {BedType: "Wood"}, {BedType: "Smooth Plate", SlotMap: []SlotMapping{{Tool: -1}}},
		{BedType: "Smooth Plate", SlotMap: []SlotMapping{{SlotID: 1}, {SlotID: 2}}},
	} {
		if err := o.Check(DriverFake); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	for _, d := range []PrinterDriver{DriverElegooCC2, DriverBambuLAN} {
		if err := (PrintOptions{BedType: "Smooth Plate"}).Check(d); err != nil {
			t.Errorf("%v: %v", d, err)
		}
	}
	for _, o := range []PrintOptions{{BedType: "Smooth Plate", BedLevelForce: true}, {BedType: "Smooth Plate", AutoRefill: new(bool)}} {
		if err := o.Check(DriverElegooCC2); err != nil {
			t.Error(err)
		}
		if err := o.Check(DriverBambuLAN); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%+v: %v", o, err)
		}
	}
}

// A start needs the exact state and sub-status, as this connection reported
// them.
func TestConditionOf(t *testing.T) {
	reported := func(state MachineState, sub int, r map[string]any) *Status {
		return &Status{MachineStatus: MachineStatus{Status: state, SubStatus: sub}, Reported: map[string]any{"machine_status": r}}
	}
	for _, tc := range []struct {
		name    string
		st      *Status
		stopped bool
		want    Condition
	}{
		{"idle", reported(StateIdle, 0, map[string]any{"status": 1.0, "sub_status": 0.0}), false, ConditionIdle},
		{"no sub-status: it only reads as 0", reported(StateIdle, 0, map[string]any{"status": 1.0}), true, ConditionUnknown},
		{"no state", reported(StateIdle, 0, map[string]any{"sub_status": 0.0}), true, ConditionUnknown},
		{"sub-status from before", reported(StateIdle, SubCompleted, map[string]any{"status": 1.0, "sub_status": 0.0}), true, ConditionUnknown},
		{"nothing reported", &Status{MachineStatus: MachineStatus{Status: StateIdle}}, true, ConditionUnknown},
		{"2504, not known of this printer", reported(StateIdle, SubStopped, map[string]any{"status": 1.0, "sub_status": 2504.0}), false, ConditionUnknown},
		{"2504 of the fixture", reported(StateIdle, SubStopped, map[string]any{"status": 1.0, "sub_status": 2504.0}), true, ConditionStopped},
		{"stopping", reported(StatePrinting, SubStopping, map[string]any{"status": 2.0, "sub_status": float64(SubStopping)}), true, ConditionStopping},
		{"unknown", reported(StateIdle, 9999, map[string]any{"status": 1.0, "sub_status": 9999.0}), true, ConditionUnknown},
	} {
		if got := ConditionOf(tc.st, tc.stopped); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if ready := (DriverObservation{Condition: tc.want}).StartReady(); ready != (tc.want == ConditionIdle || tc.want == ConditionStopped) {
			t.Errorf("%s: ready %v", tc.name, ready)
		}
	}
	paused := DriverObservation{Condition: ConditionPaused}
	if paused.Resumable() {
		t.Error("2502 without a known cause can be resumed")
	}
	paused.PauseCause = PauseCauseRequested
	if !paused.Resumable() {
		t.Error("a requested pause cannot be resumed")
	}
}
