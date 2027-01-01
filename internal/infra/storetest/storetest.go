// Package storetest holds the tests every store must pass: the contract of
// the domain's storage ports, run against each database implementation.
package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// PrinterID is the printer the contract's records are of.
const PrinterID = "prt_test"

// Register makes id the printer of a new store, as the daemon's start does.
func Register(t *testing.T, s domain.PrinterIdentityStore, id string) {
	t.Helper()
	if _, err := s.ResolvePrimaryPrinter(t.Context(), domain.PrinterIdentityRequest{PrinterID: id, Driver: domain.DriverElegooCC2}); err != nil {
		t.Fatal(err)
	}
}

// Transitions is implemented by the stores for the audit log check.
type Transitions interface {
	Transitions(ctx context.Context, printerID, entityType, entityID string) ([]string, error)
}

// Run runs the contract against stores opened by open. Each subtest gets a
// store of its own, which must be empty.
func Run(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, domain.Store){
		"Ping":              testPing,
		"Spools":            testSpools,
		"PrintTally":        testPrintTally,
		"JamFallbacks":      testJamFallbacks,
		"FallbackState":     testFallbackState,
		"FallbackStateGone": testFallbackStateGone,
		"Lifetime":          testLifetime,
		"Milestones":        testMilestones,
		"Maintenance":       testMaintenance,
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			Register(t, s, PrinterID)
			test(t, s)
		})
	}
}

func testPing(t *testing.T, s domain.Store) {
	if err := s.Ping(t.Context()); err != nil {
		t.Errorf("Ping: %v", err)
	}
}

func testSpools(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if list, err := s.ListSpools(ctx, PrinterID); err != nil || len(list) != 0 {
		t.Fatalf("ListSpools on an empty store: %v, %v", list, err)
	}
	if _, err := s.GetSpool(ctx, PrinterID, 0, 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetSpool of a slot without a tally: %v, want ErrNotFound", err)
	}

	want := domain.SpoolUsage{
		CanvasID: 0, TrayID: 1, Present: true, Material: "PETG", Color: "#000000", Name: "Rapid PETG", Brand: "ELEGOO",
		CapacityG: 750, UsedG: 123.456, EstimatedG: 23.456, Finished: true, LowNotified: true,
	}
	u := want
	if err := s.SaveSpool(ctx, PrinterID, &u); err != nil {
		t.Fatalf("SaveSpool: %v", err)
	}
	if u.UpdatedAt.IsZero() {
		t.Error("SaveSpool did not set UpdatedAt")
	}
	got, err := s.GetSpool(ctx, PrinterID, 0, 1)
	if err != nil {
		t.Fatalf("GetSpool: %v", err)
	}
	if got.UpdatedAt.IsZero() {
		t.Error("GetSpool: UpdatedAt is zero")
	}
	got.UpdatedAt = want.UpdatedAt
	if *got != want {
		t.Errorf("GetSpool:\n got %+v\nwant %+v", *got, want)
	}

	// Saving again replaces the tally of the slot.
	u.UsedG, u.Finished, u.Present, u.CapacityG = 200, false, false, 0
	if err := s.SaveSpool(ctx, PrinterID, &u); err != nil {
		t.Fatalf("SaveSpool again: %v", err)
	}
	if got, err = s.GetSpool(ctx, PrinterID, 0, 1); err != nil || got.UsedG != 200 || got.Finished || got.Present || got.CapacityG != 0 {
		t.Errorf("after the second save: %+v, %v", got, err)
	}

	// The list is ordered by Canvas and slot, whatever order they came in.
	for _, slot := range [][2]int{{1, 0}, {0, 3}, {0, 0}} {
		if err := s.SaveSpool(ctx, PrinterID, &domain.SpoolUsage{CanvasID: slot[0], TrayID: slot[1]}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.ListSpools(ctx, PrinterID)
	if err != nil {
		t.Fatalf("ListSpools: %v", err)
	}
	var order [][2]int
	for _, u := range list {
		order = append(order, [2]int{u.CanvasID, u.TrayID})
	}
	if wantOrder := [][2]int{{0, 0}, {0, 1}, {0, 3}, {1, 0}}; len(order) != len(wantOrder) {
		t.Fatalf("ListSpools: %v, want %v", order, wantOrder)
	} else {
		for i := range order {
			if order[i] != wantOrder[i] {
				t.Errorf("ListSpools: %v, want %v", order, wantOrder)
				break
			}
		}
	}
}

func testPrintTally(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if _, err := s.GetPrintTally(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetPrintTally before a print: %v, want ErrNotFound", err)
	}
	want := domain.PrintTally{Job: "job-1", Filename: "bracket.gcode", TotalG: 412.5, Filaments: 2, Progress: 37, CanvasID: 0, TrayID: 1}
	p := want
	if err := s.SavePrintTally(ctx, PrinterID, &p); err != nil {
		t.Fatalf("SavePrintTally: %v", err)
	}
	got, err := s.GetPrintTally(ctx, PrinterID)
	if err != nil {
		t.Fatalf("GetPrintTally: %v", err)
	}
	if got.UpdatedAt.IsZero() {
		t.Error("UpdatedAt is zero")
	}
	got.UpdatedAt = want.UpdatedAt
	if *got != want {
		t.Errorf("GetPrintTally:\n got %+v\nwant %+v", *got, want)
	}
	// There is one tally: the next print replaces it.
	next := domain.PrintTally{Job: "job-2", Filename: "second.gcode", TrayID: -1, Ended: true}
	if err := s.SavePrintTally(ctx, PrinterID, &next); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetPrintTally(ctx, PrinterID)
	if err != nil {
		t.Fatal(err)
	}
	got.UpdatedAt = next.UpdatedAt
	if *got != next {
		t.Errorf("after the second save:\n got %+v\nwant %+v", *got, next)
	}
}

func testJamFallbacks(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if _, err := s.LatestJamFallback(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LatestJamFallback on an empty store: %v, want ErrNotFound", err)
	}
	first := &domain.JamFallback{Job: "job-1", Exception: 1263, FromTray: -1, ToTray: -1}
	if err := s.CreateJamFallback(ctx, PrinterID, first); err != nil {
		t.Fatalf("CreateJamFallback: %v", err)
	}
	second := &domain.JamFallback{Job: "job-2", Exception: 1263, FromTray: -1, ToTray: -1}
	if err := s.CreateJamFallback(ctx, PrinterID, second); err != nil {
		t.Fatal(err)
	}
	// IDs are made by the store: prefixed and unique.
	if len(first.ID) < 10 || first.ID[:4] != "chg_" || first.ID == second.ID {
		t.Errorf("IDs %q and %q, want two different chg_<uuid>", first.ID, second.ID)
	}
	if first.CreatedAt.IsZero() || first.UpdatedAt.IsZero() {
		t.Error("CreateJamFallback did not set the times")
	}

	second.CanvasID, second.FromTray, second.ToTray = 0, 1, 2
	second.Reason, second.UsedG, second.CapacityG = "why", 987.5, 1000
	if err := s.UpdateJamFallback(ctx, PrinterID, second); err != nil {
		t.Fatalf("UpdateJamFallback: %v", err)
	}
	got, err := s.LatestJamFallback(ctx, PrinterID)
	if err != nil {
		t.Fatalf("LatestJamFallback: %v", err)
	}
	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Error("LatestJamFallback: times are zero")
	}
	want := *second
	got.CreatedAt, got.UpdatedAt = want.CreatedAt, want.UpdatedAt
	if *got != want {
		t.Errorf("LatestJamFallback:\n got %+v\nwant %+v", *got, want)
	}
	if err := s.UpdateJamFallback(ctx, PrinterID, &domain.JamFallback{ID: "chg_missing"}); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("UpdateJamFallback of a fallback that is not there: %v, want ErrNotFound", err)
	}
}

// testFallbackState drives a fallback's state machine over the store's accessor
// and mutator, as the service does, and reads the audit log back.
func testFallbackState(t *testing.T, s domain.Store) {
	ctx := t.Context()
	c := &domain.JamFallback{Job: "job-1", Exception: 1263, FromTray: 1, ToTray: 2}
	if err := s.CreateJamFallback(ctx, PrinterID, c); err != nil {
		t.Fatal(err)
	}
	sm := domain.ConfigureJamFallbackMachine(s.JamFallbackStateAccessor(PrinterID, c.ID), s.JamFallbackStateMutator(PrinterID, c.ID),
		func(ctx context.Context, from, to domain.FallbackState, trigger domain.FallbackTrigger) {
			if err := s.LogTransition(ctx, PrinterID, "spool_change", c.ID, from, to, trigger, domain.DaemonActor); err != nil {
				t.Errorf("LogTransition: %v", err)
			}
		})
	paused := &domain.Status{}
	paused.MachineStatus.Status, paused.MachineStatus.SubStatus = domain.StatePrinting, domain.SubPaused
	plan := &domain.JamFallbackPlan{}
	for _, step := range []struct {
		trigger domain.FallbackTrigger
		args    []any
		want    domain.FallbackState
	}{
		{domain.TriggerPaused, []any{paused}, domain.FallbackPaused},
		{domain.TriggerLoad, []any{plan, paused}, domain.FallbackLoading},
		{domain.TriggerLoaded, []any{paused}, domain.FallbackResuming},
		{domain.TriggerResumed, nil, domain.FallbackDone},
	} {
		if err := sm.FireCtx(ctx, step.trigger, step.args...); err != nil {
			t.Fatalf("firing %s: %v", step.trigger, err)
		}
		got, err := s.LatestJamFallback(ctx, PrinterID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != step.want {
			t.Fatalf("after %s the stored state is %s, want %s", step.trigger, got.State, step.want)
		}
	}
	// The state is the mutator's alone: an update of the record keeps it.
	c.Reason = "kept"
	if err := s.UpdateJamFallback(ctx, PrinterID, c); err != nil {
		t.Fatal(err)
	}
	if got, err := s.LatestJamFallback(ctx, PrinterID); err != nil || got.State != domain.FallbackDone || got.Reason != "kept" {
		t.Errorf("after an update: %+v, %v; want state done, reason kept", got, err)
	}

	log, ok := s.(Transitions)
	if !ok {
		t.Fatal("the store does not expose its audit log (Transitions)")
	}
	got, err := log.Transitions(ctx, PrinterID, "spool_change", c.ID)
	if err != nil {
		t.Fatalf("Transitions: %v", err)
	}
	want := []string{"idle>paused(paused)", "paused>loading(load)", "loading>resuming(loaded)", "resuming>done(resumed)"}
	if len(got) != len(want) {
		t.Fatalf("audit log %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("audit log %v, want %v", got, want)
			break
		}
	}
}

func testFallbackStateGone(t *testing.T, s domain.Store) {
	if _, err := s.JamFallbackStateAccessor(PrinterID, "chg_missing")(t.Context()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the state of a fallback that is not there: %v, want ErrNotFound", err)
	}
}
