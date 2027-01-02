package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	printing = domain.StatePrinting
	idle     = domain.StateIdle
)

// tracking is a SpoolService over stubs: bracket.gcode weighs 200 g and
// uses one filament, two.gcode weighs 300 g and uses two.
type tracking struct {
	*SpoolService
	store *memStore
	files *stubFiles
	notes *announcements
}

func newTracking(store *memStore) *tracking {
	if store == nil {
		store = newMemStore()
	}
	files := &stubFiles{details: map[string]domain.FileDetail{
		"local:bracket.gcode": grams(200, 1),
		"local:two.gcode":     grams(300, 2),
		"u-disk:usb.gcode":    grams(100, 1),
	}}
	notes := &announcements{}
	return &tracking{
		SpoolService: NewSpoolService(SpoolConfig{Store: store, PrinterID: testPrinter, Files: files, Announce: notes.add}),
		store:        store, files: files, notes: notes,
	}
}

// Two black PETG spools in slots 2 and 3 (trays 1 and 2), tray active.
func twoPETG(active int) *domain.CanvasInfo {
	return canvasOf(active, pla(0, domain.TrayReady), petg(1, domain.TrayLoaded), petg(2, domain.TrayReady), emptyTray(3))
}

// run is bracket.gcode (job-1) printing at progress with tray active.
func run(progress, active int) spoolStatus {
	return spoolStatus{state: printing, sub: domain.SubPrinting, progress: progress, file: "bracket.gcode", uuid: "job-1", canvas: twoPETG(active)}
}

func TestSpoolTrackingArithmetic(t *testing.T) {
	stopped := spoolStatus{state: printing, sub: domain.SubStopped, progress: 40, file: "bracket.gcode", uuid: "job-1", canvas: twoPETG(1)}
	completed := func(progress int) spoolStatus {
		s := run(progress, 1)
		s.sub = domain.SubCompleted
		return s
	}
	nothing := spoolStatus{state: idle, canvas: twoPETG(1)}
	noName := spoolStatus{state: printing, sub: domain.SubPrinting, canvas: twoPETG(1)}
	two := func(progress, active int) spoolStatus {
		return spoolStatus{state: printing, sub: domain.SubPrinting, progress: progress, file: "two.gcode", uuid: "job-2", canvas: twoPETG(active)}
	}
	// A reprint under the same name, by a printer that gives no UUID.
	plain := func(progress int) spoolStatus {
		s := run(progress, 1)
		s.uuid = ""
		return s
	}
	loading := func(state domain.MachineState, active int) spoolStatus {
		return spoolStatus{state: state, sub: 1133, progress: 40, canvas: twoPETG(active)}
	}

	for _, tc := range []struct {
		name     string
		statuses []spoolStatus
		// want is the grams used per tray of the slots 2 and 3.
		want1, want2 float64
	}{
		{"a whole print on one spool", []spoolStatus{nothing, run(0, 1), run(10, 1), run(55, 1), run(100, 1), completed(100), nothing}, 200, 0},
		{"progress in whole percent", []spoolStatus{run(0, 1), run(1, 1)}, 2, 0},
		{"nothing before the name is known", []spoolStatus{noName, noName, run(3, 1)}, 6, 0},
		{"the same status twice", []spoolStatus{run(0, 1), run(30, 1), run(30, 1), run(30, 1)}, 60, 0},

		// The step up to the status that shows the new slot was the old
		// slot's; from there on the new slot's.
		{"slot change mid-print", []spoolStatus{run(0, 1), run(40, 1), run(40, 2), run(70, 2), run(100, 2)}, 80, 120},
		{"slot change with progress in the same status", []spoolStatus{run(0, 1), run(40, 1), run(45, 2), run(100, 2)}, 90, 110},
		{"slot change through no active slot", []spoolStatus{run(0, 1), run(40, 1), run(40, -1), run(40, 2), run(100, 2)}, 80, 120},
		{"slot change with the printer loading filament in between", []spoolStatus{
			run(0, 1), run(40, 1), loading(domain.StateFilamentOperating, -1), loading(domain.StateFilamentOperating2, 2), run(40, 2), run(100, 2)}, 80, 120},
		{"there and back", []spoolStatus{run(0, 1), run(20, 1), run(20, 2), run(50, 2), run(50, 1), run(100, 1)}, 140, 60},

		{"cancelled", []spoolStatus{run(0, 1), run(40, 1), stopped, nothing, nothing}, 80, 0},
		{"left the printing state without a word", []spoolStatus{run(0, 1), run(40, 1), nothing}, 80, 0},
		{"completed counts the whole file", []spoolStatus{run(0, 1), run(97, 1), completed(97), nothing}, 200, 0},
		{"completed, then idle at 100", []spoolStatus{run(0, 1), run(97, 1), completed(100), completed(100)}, 200, 0},

		{"first seen part-way, one filament", []spoolStatus{run(60, 1), run(80, 1)}, 160, 0},
		{"first seen part-way, two filaments: the past is left out", []spoolStatus{two(60, 1), two(80, 1), two(80, 2), two(100, 2)}, 60, 60},
		{"two filaments from the start", []spoolStatus{two(0, 1), two(50, 1), two(50, 2), two(100, 2)}, 150, 150},

		{"the next job", []spoolStatus{run(0, 1), run(100, 1), completed(100), two(0, 2), two(10, 2)}, 200, 30},
		{"the next job without an idle status between", []spoolStatus{run(0, 1), run(50, 1), two(0, 1), two(10, 1)}, 130, 0},
		{"the same name again after it ended", []spoolStatus{plain(0), plain(100), nothing, plain(0), plain(50)}, 300, 0},
		{"the same name again, seen with less progress", []spoolStatus{plain(0), plain(80), plain(10)}, 180, 0},
		{"a job's progress never counts twice", []spoolStatus{run(0, 1), run(50, 1), run(0, 1), run(50, 1), run(60, 1)}, 120, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTracking(nil)
			accountAll(t, tr.SpoolService, tc.statuses...)
			if got1, got2 := tr.store.used(1), tr.store.used(2); !near(got1, tc.want1) || !near(got2, tc.want2) {
				t.Errorf("Spool 2 used %g g and Spool 3 %g g, want %g and %g", got1, got2, tc.want1, tc.want2)
			}
			// The printer's total has every gram once, whichever slot it came from.
			if !near(tr.store.ledger, tc.want1+tc.want2) {
				t.Errorf("the total is %g g, want %g", tr.store.ledger, tc.want1+tc.want2)
			}
			// What the prints added is all estimate.
			if u := tr.store.spool(1); !near(u.EstimatedG, u.UsedG) {
				t.Errorf("Spool 2: %g g of %g g estimated, want all of it", u.EstimatedG, u.UsedG)
			}
			if got := tr.store.used(0); got != 0 {
				t.Errorf("Spool 1, never active, used %g g", got)
			}
		})
	}
}

// The printer's total goes on when a spool is changed or its tally is set by hand,
// and has what no slot of a Canvas gave.
func TestFilamentTotal(t *testing.T) {
	tr := newTracking(nil)
	noSlot := run(50, -1)
	accountAll(t, tr.SpoolService, run(0, -1), noSlot)
	if !near(tr.store.ledger, 100) || tr.store.used(1) != 0 {
		t.Errorf("without a slot: the total is %g g, and Spool 2 used %g", tr.store.ledger, tr.store.used(1))
	}
	accountAll(t, tr.SpoolService, run(50, 1), run(60, 1))
	if _, err := tr.Set(t.Context(), 2, SpoolUpdate{Reset: true}); err != nil {
		t.Fatal(err)
	}
	accountAll(t, tr.SpoolService, run(70, 1))
	if !near(tr.store.ledger, 140) || !near(tr.store.used(1), 20) {
		t.Errorf("after a new spool: the total is %g g, and Spool 2 used %g; want 140 and 20", tr.store.ledger, tr.store.used(1))
	}
}

// A restart of the daemon in the middle of a print: the new service takes
// up where the stored tally stands.
func TestSpoolTrackingAcrossRestarts(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after []spoolStatus
		want1, want2  float64
	}{
		{"restart mid-print", []spoolStatus{run(0, 1), run(30, 1)}, []spoolStatus{run(30, 1), run(31, 1), run(50, 1)}, 100, 0},
		// What the print did while nobody watched went through the slot
		// that was active before.
		{"the print went on while the daemon was down", []spoolStatus{run(0, 1), run(30, 1)}, []spoolStatus{run(70, 1), run(100, 1)}, 200, 0},
		{"paused before, resumed while the daemon was down",
			[]spoolStatus{run(0, 1), {state: printing, sub: domain.SubPaused, progress: 30, file: "bracket.gcode", uuid: "job-1", canvas: twoPETG(1)}},
			[]spoolStatus{run(45, 1)}, 90, 0},
		{"a spool change while the daemon was down", []spoolStatus{run(0, 1), run(30, 1)}, []spoolStatus{run(70, 2), run(100, 2)}, 140, 60},
		{"the print ended while the daemon was down", []spoolStatus{run(0, 1), run(30, 1)},
			[]spoolStatus{{state: idle, canvas: twoPETG(1)}, {state: idle, canvas: twoPETG(1)}}, 60, 0},
		{"another print runs after the restart", []spoolStatus{run(0, 1), run(30, 1)},
			[]spoolStatus{{state: printing, sub: domain.SubPrinting, progress: 10, file: "two.gcode", uuid: "job-2", canvas: twoPETG(2)}}, 60, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newMemStore()
			accountAll(t, newTracking(store).SpoolService, tc.before...)
			accountAll(t, newTracking(store).SpoolService, tc.after...)
			if got1, got2 := store.used(1), store.used(2); !near(got1, tc.want1) || !near(got2, tc.want2) {
				t.Errorf("Spool 2 used %g g and Spool 3 %g g, want %g and %g", got1, got2, tc.want1, tc.want2)
			}
		})
	}
}

func TestSpoolTrackingFileDetails(t *testing.T) {
	t.Run("not available at first", func(t *testing.T) {
		tr := newTracking(nil)
		tr.files.err = errors.New("printer busy")
		accountAll(t, tr.SpoolService, run(0, 1), run(10, 1), run(10, 1), run(20, 1))
		if got := tr.store.used(1); got != 0 {
			t.Fatalf("used %g g without a file weight", got)
		}
		r, err := tr.Report(t.Context())
		if err != nil || r.Print == nil || r.Print.Tracked || r.Print.File != "bracket.gcode" {
			t.Fatalf("report of an unaccounted print: %+v, %v", r.Print, err)
		}
		// Asked once per percent, not with every status.
		if tr.files.asked != 3 {
			t.Errorf("file details asked %d times, want 3 (at 0, 10 and 20 %%)", tr.files.asked)
		}
		tr.files.err = nil
		accountAll(t, tr.SpoolService, run(25, 1), run(30, 1))
		// Once the weight is known, everything so far is credited.
		if got := tr.store.used(1); !near(got, 60) {
			t.Errorf("used %g g, want 60", got)
		}
		if tr.files.asked != 4 {
			t.Errorf("file details asked %d times, want 4: not again once known", tr.files.asked)
		}
	})
	t.Run("never", func(t *testing.T) {
		tr := newTracking(nil)
		s := run(50, 1)
		s.file = "gone.gcode"
		accountAll(t, tr.SpoolService, s, s)
		if got := tr.store.used(1); got != 0 {
			t.Errorf("used %g g", got)
		}
	})
	t.Run("on the USB disk", func(t *testing.T) {
		tr := newTracking(nil)
		s := run(50, 1)
		s.file, s.uuid = "/usb.gcode", "job-usb"
		accountAll(t, tr.SpoolService, s)
		if got := tr.store.used(1); !near(got, 50) {
			t.Errorf("used %g g, want 50", got)
		}
	})
	t.Run("no Canvas", func(t *testing.T) {
		tr := newTracking(nil)
		s := run(50, 1)
		s.canvas = nil
		accountAll(t, tr.SpoolService, s, s)
		if list, _ := tr.store.ListSpools(t.Context(), testPrinter); len(list) != 0 {
			t.Errorf("tallies without a Canvas: %v", list)
		}
	})
}

func TestSpoolTrackingNewSpool(t *testing.T) {
	used := func(t *testing.T, tr *tracking, g float64) {
		t.Helper()
		if _, err := tr.Set(t.Context(), 2, SpoolUpdate{UsedG: &g}); err != nil {
			t.Fatal(err)
		}
	}
	at := func(c *domain.CanvasInfo) spoolStatus { return spoolStatus{state: idle, canvas: c} }
	white := petg(1, domain.TrayLoaded)
	white.FilamentColor = "#FFFFFF"
	unread := domain.Tray{TrayID: 1, Status: domain.TrayReady}

	for _, tc := range []struct {
		name string
		then []*domain.CanvasInfo
		want float64
	}{
		{"nothing changes", []*domain.CanvasInfo{twoPETG(1), twoPETG(2)}, 500},
		{"loaded and unloaded", []*domain.CanvasInfo{canvasOf(-1, petg(1, domain.TrayReady)), canvasOf(1, petg(1, domain.TrayLoaded))}, 500},
		{"taken out", []*domain.CanvasInfo{canvasOf(-1, emptyTray(1))}, 500},
		{"taken out and a spool put in", []*domain.CanvasInfo{canvasOf(-1, emptyTray(1)), canvasOf(-1, petg(1, domain.TrayReady))}, 0},
		{"another filament in the slot", []*domain.CanvasInfo{canvasOf(1, white)}, 0},
		{"put in, read by the Canvas a moment later", []*domain.CanvasInfo{canvasOf(-1, emptyTray(1)), canvasOf(-1, unread), canvasOf(-1, petg(1, domain.TrayReady))}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTracking(nil)
			accountAll(t, tr.SpoolService, at(twoPETG(1)))
			used(t, tr, 500)
			capacity := 750.0
			if _, err := tr.Set(t.Context(), 2, SpoolUpdate{CapacityG: &capacity}); err != nil {
				t.Fatal(err)
			}
			for _, c := range tc.then {
				accountAll(t, tr.SpoolService, at(c))
			}
			u := tr.store.spool(1)
			if !near(u.UsedG, tc.want) {
				t.Errorf("used %g g, want %g", u.UsedG, tc.want)
			}
			// A new spool takes the slot's configured capacity again.
			if wantCap := map[bool]float64{true: 750, false: 0}[tc.want == 500]; u.CapacityG != wantCap {
				t.Errorf("capacity set by hand %g, want %g", u.CapacityG, wantCap)
			}
		})
	}

	// A tally set before the first status is that of the spool the status
	// then shows; and a spool the Canvas reads late keeps what it used.
	t.Run("set before the first status", func(t *testing.T) {
		tr := newTracking(nil)
		used(t, tr, 640)
		accountAll(t, tr.SpoolService, at(twoPETG(1)), at(twoPETG(1)))
		if u := tr.store.spool(1); u.UsedG != 640 || u.Material != "PETG" || u.Color != "#000000" {
			t.Errorf("after the first status: %+v", u)
		}
	})
	t.Run("read late by the Canvas", func(t *testing.T) {
		tr := newTracking(nil)
		accountAll(t, tr.SpoolService, at(canvasOf(-1, unread)))
		used(t, tr, 100)
		accountAll(t, tr.SpoolService, at(canvasOf(-1, petg(1, domain.TrayReady))))
		if u := tr.store.spool(1); u.UsedG != 100 || u.Material != "PETG" {
			t.Errorf("after the Canvas read the spool: %+v", u)
		}
	})
}

func TestSpoolSet(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tr := newTracking(nil)
	ctx := t.Context()
	accountAll(t, tr.SpoolService, run(0, 1), run(50, 1)) // 100 g estimated

	for _, tc := range []struct {
		name  string
		spool int
		upd   SpoolUpdate
	}{
		{"no such spool", 0, SpoolUpdate{Reset: true}},
		{"no such spool", 5, SpoolUpdate{Reset: true}},
		{"nothing to set", 2, SpoolUpdate{}},
		{"negative use", 2, SpoolUpdate{UsedG: f(-1)}},
		{"negative capacity", 2, SpoolUpdate{CapacityG: f(-5)}},
	} {
		if _, err := tr.Set(ctx, tc.spool, tc.upd); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("%s: %v, want an invalid-input error", tc.name, err)
		}
	}
	if got := tr.store.used(1); !near(got, 100) {
		t.Fatalf("a refused update changed the tally: %g", got)
	}

	// Setting the use: exact from here on, and the spool is in use again.
	u := tr.store.spool(1)
	u.Finished, u.LowNotified = true, true
	_ = tr.store.SaveSpool(ctx, testPrinter, &u)
	got, err := tr.Set(ctx, 2, SpoolUpdate{UsedG: f(640)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spool != 2 || got.UsedG != 640 || got.EstimatedG != 0 || got.CapacityG != 1000 || got.RemainingG != 360 || got.CapacitySet || got.Finished {
		t.Errorf("after setting the use: %+v", got)
	}
	if u := tr.store.spool(1); u.LowNotified {
		t.Error("the nearly-empty notification is not armed again")
	}
	// What the print uses next is estimate on top.
	accountAll(t, tr.SpoolService, run(60, 1))
	if u := tr.store.spool(1); !near(u.UsedG, 660) || !near(u.EstimatedG, 20) {
		t.Errorf("after 10 %% more: %+v", u)
	}

	got, err = tr.Set(ctx, 2, SpoolUpdate{CapacityG: f(750)})
	if err != nil || got.CapacityG != 750 || !got.CapacitySet || !near(got.RemainingG, 90) || !near(got.UsedG, 660) {
		t.Errorf("after setting the capacity: %+v, %v", got, err)
	}
	got, err = tr.Set(ctx, 2, SpoolUpdate{CapacityG: f(0)})
	if err != nil || got.CapacityG != 1000 || got.CapacitySet {
		t.Errorf("after capacity 0: %+v, %v", got, err)
	}
	// More used than the capacity: nothing left, not less than nothing.
	got, err = tr.Set(ctx, 2, SpoolUpdate{UsedG: f(1200)})
	if err != nil || got.RemainingG != 0 {
		t.Errorf("over the capacity: %+v, %v", got, err)
	}
	// Reset, and reset with a use in one go.
	got, err = tr.Set(ctx, 2, SpoolUpdate{Reset: true})
	if err != nil || got.UsedG != 0 || got.EstimatedG != 0 || got.Material != "PETG" {
		t.Errorf("after a reset: %+v, %v", got, err)
	}
	got, err = tr.Set(ctx, 2, SpoolUpdate{Reset: true, UsedG: f(50)})
	if err != nil || got.UsedG != 50 {
		t.Errorf("after a reset with a use: %+v, %v", got, err)
	}
}

func TestSpoolCapacity(t *testing.T) {
	store := newMemStore()
	s := NewSpoolService(SpoolConfig{Store: store, PrinterID: testPrinter, Files: &stubFiles{}, DefaultCapacityG: 800, SlotCapacityG: map[int]float64{1: 250}})
	for _, tc := range []struct {
		u    domain.SpoolUsage
		want float64
	}{
		{domain.SpoolUsage{TrayID: 0}, 800},
		{domain.SpoolUsage{TrayID: 1}, 250},
		{domain.SpoolUsage{TrayID: 1, CapacityG: 500}, 500},
	} {
		if got := s.Capacity(&tc.u); got != tc.want {
			t.Errorf("capacity of tray %d (set %g): %g, want %g", tc.u.TrayID, tc.u.CapacityG, got, tc.want)
		}
	}
	if got := NewSpoolService(SpoolConfig{Store: store, PrinterID: testPrinter, Files: &stubFiles{}}).Capacity(&domain.SpoolUsage{}); got != domain.DefaultSpoolCapacityG {
		t.Errorf("default capacity %g", got)
	}
}

func TestSpoolNearlyEmpty(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tr := newTracking(nil)
	ctx := t.Context()
	accountAll(t, tr.SpoolService, run(0, 1))
	// 150 g left; the print needs 200 g, then less and less.
	if _, err := tr.Set(ctx, 2, SpoolUpdate{UsedG: f(850)}); err != nil {
		t.Fatal(err)
	}
	accountAll(t, tr.SpoolService, run(0, 1))
	if got := tr.notes.titles(); !slices.Equal(got, []string{"Spool nearly empty"}) {
		t.Fatalf("notifications %v, want one Spool nearly empty", got)
	}
	if k := tr.notes.last().Kind; k != domain.NotifySpoolNearlyEmpty {
		t.Errorf("kind %q", k)
	}
	msg := tr.notes.last().Message
	for _, part := range []string{"Spool 2", "PETG #000000", "150 g left", "850 of 1000 g", "bracket.gcode", "200 g"} {
		if !strings.Contains(msg, part) {
			t.Errorf("message %q lacks %q", msg, part)
		}
	}
	// Once per spool.
	accountAll(t, tr.SpoolService, run(10, 1), run(20, 1))
	if got := tr.notes.titles(); len(got) != 1 {
		t.Fatalf("notifications %v, want still one", got)
	}
	// Spool 3 is full: nothing for it.
	accountAll(t, tr.SpoolService, run(20, 2), run(30, 2))
	if got := tr.notes.titles(); len(got) != 1 {
		t.Fatalf("notifications %v after the switch to a full spool", got)
	}
	// A new spool in slot 2 that is short again is told again.
	if _, err := tr.Set(ctx, 2, SpoolUpdate{Reset: true, UsedG: f(990)}); err != nil {
		t.Fatal(err)
	}
	accountAll(t, tr.SpoolService, run(30, 1))
	if got := tr.notes.titles(); len(got) != 2 {
		t.Errorf("notifications %v, want two", got)
	}

	// Enough left: nothing. And nothing when the print is over.
	quiet := newTracking(nil)
	accountAll(t, quiet.SpoolService, run(0, 1), run(50, 1), run(100, 1), spoolStatus{state: idle, canvas: twoPETG(1)})
	if got := quiet.notes.titles(); len(got) != 0 {
		t.Errorf("notifications %v for a full spool", got)
	}
}

func TestSpoolReport(t *testing.T) {
	tr := newTracking(nil)
	ctx := t.Context()
	if r, err := tr.Report(ctx); err != nil || len(r.Spools) != 0 || r.Print != nil || r.ActiveSpool != 0 {
		t.Fatalf("report before any status: %+v, %v", r, err)
	}
	accountAll(t, tr.SpoolService, run(0, 1), run(25, 1))
	r, err := tr.Report(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Spools) != 4 || r.ActiveSpool != 2 {
		t.Fatalf("report: %d spools, active %d; want 4 and 2", len(r.Spools), r.ActiveSpool)
	}
	want := SpoolTally{Spool: 2, TrayID: 1, State: "loaded", Present: true, Active: true, Material: "PETG", Color: "#000000", Name: "PETG Basic", Brand: "ACME",
		CapacityG: 1000, UsedG: 50, RemainingG: 950, EstimatedG: 50}
	if r.Spools[1] != want {
		t.Errorf("Spool 2:\n got %+v\nwant %+v", r.Spools[1], want)
	}
	if s := r.Spools[3]; s.State != "empty" || s.Active || s.UsedG != 0 {
		t.Errorf("Spool 4: %+v", s)
	}
	if p := r.Print; p == nil || !p.Tracked || p.File != "bracket.gcode" || p.TotalG != 200 || p.Progress != 25 || p.RemainingG != 150 {
		t.Errorf("print: %+v", p)
	}
	accountAll(t, tr.SpoolService, spoolStatus{state: idle, canvas: twoPETG(-1)})
	if r, _ := tr.Report(ctx); r.Print != nil || r.ActiveSpool != 0 {
		t.Errorf("after the print: print %+v, active %d", r.Print, r.ActiveSpool)
	}

	l, err := tr.Level(ctx, 0, 1)
	if err != nil || !l.Tracked || l.UsedG != 50 || l.CapacityG != 1000 || l.Finished {
		t.Errorf("Level: %+v, %v", l, err)
	}
	if l, err := tr.Level(ctx, 0, 9); err != nil || l.Tracked {
		t.Errorf("Level of a slot without a tally: %+v, %v", l, err)
	}
	if l, _ := tr.Level(ctx, 0, 3); l.Tracked {
		t.Errorf("an empty slot counts as tracked: %+v", l)
	}
	if err := tr.MarkFinished(ctx, 0, 1); err != nil {
		t.Fatal(err)
	}
	if l, _ := tr.Level(ctx, 0, 1); !l.Finished {
		t.Error("MarkFinished did not stick")
	}
	if err := tr.MarkFinished(ctx, 0, 9); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("MarkFinished of a slot without a tally: %v", err)
	}
}

// Run accounts what Observe hands it, in order, and stops with its context.
func TestSpoolServiceRun(t *testing.T) {
	tr := newTracking(nil)
	// The worker is done with the queue when the last status's effect is
	// saved: Spool 3 at 120 g.
	last := make(chan struct{})
	tr.store.onSave = func(u domain.SpoolUsage) {
		if u.TrayID == 2 && near(u.UsedG, 120) {
			close(last)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { tr.Run(ctx); close(done) }()
	for _, s := range []spoolStatus{run(0, 1), run(40, 1), run(40, 2), run(100, 2)} {
		tr.Observe(s.status())
	}
	tr.Observe(nil)
	tr.Reset()
	<-last
	if got := tr.store.used(1); !near(got, 80) {
		t.Errorf("Spool 2 used %g g, want 80", got)
	}
	cancel()
	<-done
}
