package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// canvasStub is a stub domain.CanvasReader: the Canvas the printer answers
// a read with, and how often it was asked.
type canvasStub struct {
	mu     sync.Mutex
	canvas *domain.CanvasInfo
	err    error
	reads  int
}

func (c *canvasStub) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.canvas, c.err
}

func (c *canvasStub) set(cv *domain.CanvasInfo, err error) {
	c.mu.Lock()
	c.canvas, c.err = cv, err
	c.mu.Unlock()
}

func (c *canvasStub) asked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// bare is a status as the printer's stream gives it while nothing about the
// Canvas changes: without the Canvas.
func bare(s spoolStatus) spoolStatus {
	s.canvas = nil
	return s
}

// A Canvas as in a print on one spool with nothing to change to: Spools 1
// and 4 hold red PLA, Spool 2 is empty, Spool 3 (tray 2) is in the toolhead.
func aloneOn3() *domain.CanvasInfo {
	return canvasOf(2, pla(0, domain.TrayReady), emptyTray(1), petg(2, domain.TrayLoaded), pla(3, domain.TrayReady))
}

// midPrint is bracket.gcode (job-1) running at progress, as a status
// without the Canvas.
func midPrint(progress int) spoolStatus {
	return spoolStatus{state: printing, sub: domain.SubPrinting, progress: progress, file: "bracket.gcode", uuid: "job-1"}
}

// newTrackingWithCanvas is a tracking that reads the Canvas from cv.
func newTrackingWithCanvas(cv *canvasStub) *tracking {
	tr := newTracking(nil)
	tr.cfg.Canvas = cv
	return tr
}

// The daemon starts in the middle of a print and the stream carries no
// Canvas: the first status alone must give the view all it shows.
func TestSpoolTrackingStartedMidPrint(t *testing.T) {
	ctx := t.Context()
	cv := &canvasStub{canvas: aloneOn3()}
	tr := newTrackingWithCanvas(cv)
	jamFallback := NewJamFallbackService(JamFallbackConfig{Enabled: true, MarginPct: 10, Exceptions: []int{extrusionFailed}, Store: tr.store, PrinterID: testPrinter, Spools: tr.SpoolService})

	accountAll(t, tr.SpoolService, midPrint(59))

	r, err := tr.Report(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Spools) != 4 || r.ActiveSpool != 3 {
		t.Fatalf("report: %d spools, active %d; want 4 and 3: %+v", len(r.Spools), r.ActiveSpool, r.Spools)
	}
	for i, want := range []SpoolTally{
		{Spool: 1, TrayID: 0, State: "ready", Present: true, Material: "PLA", Color: "#FF0000", Name: "PLA Basic", Brand: "ACME", CapacityG: 1000, RemainingG: 1000},
		{Spool: 2, TrayID: 1, State: "empty", CapacityG: 1000, RemainingG: 1000},
		// A print of one filament first seen part-way is counted from 0:
		// 59 % of 200 g, on the spool the Canvas says is active.
		{Spool: 3, TrayID: 2, State: "loaded", Present: true, Active: true, Material: "PETG", Color: "#000000", Name: "PETG Basic", Brand: "ACME",
			CapacityG: 1000, UsedG: 118, RemainingG: 882, EstimatedG: 118},
		{Spool: 4, TrayID: 3, State: "ready", Present: true, Material: "PLA", Color: "#FF0000", Name: "PLA Basic", Brand: "ACME", CapacityG: 1000, RemainingG: 1000},
	} {
		if r.Spools[i] != want {
			t.Errorf("Spool %d:\n got %+v\nwant %+v", i+1, r.Spools[i], want)
		}
	}
	if p := r.Print; p == nil || !p.Tracked || p.Progress != 59 {
		t.Errorf("print: %+v", p)
	}
	o, err := jamFallback.Outlook(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if o.Armed || o.FromSpool != 3 || o.ToSpool != 0 || !strings.Contains(o.Reason, "Spool 3 is not near its end") {
		t.Errorf("outlook: %+v, want not armed, Spool 3 not near its end", o)
	}

	// The same status again, however often: the Canvas is not read again.
	accountAll(t, tr.SpoolService, midPrint(59), midPrint(59), midPrint(59))
	if n := cv.asked(); n != 1 {
		t.Errorf("%d Canvas reads for one state of the print, want 1", n)
	}
	if got := tr.store.used(2); !near(got, 118) {
		t.Errorf("Spool 3 used %g g, want 118", got)
	}
}

// With no Canvas in the stream, a change of spool shows when the Canvas is
// read again: with the next percent of progress, or a change of state.
func TestSpoolTrackingReadsTheCanvasAgain(t *testing.T) {
	cv := &canvasStub{canvas: twoPETG(1)}
	tr := newTrackingWithCanvas(cv)
	accountAll(t, tr.SpoolService, midPrint(0), midPrint(40))
	cv.set(twoPETG(2), nil)
	// The step up to the status that shows the new slot was the old slot's.
	accountAll(t, tr.SpoolService, midPrint(40), midPrint(45), midPrint(100))
	if a, b := tr.store.used(1), tr.store.used(2); !near(a, 90) || !near(b, 110) {
		t.Errorf("used %g g and %g g, want 90 and 110", a, b)
	}
	if n := cv.asked(); n != 4 {
		t.Errorf("%d Canvas reads, want 4: one per state of the print", n)
	}

	// A pause and what follows it are changes of state too.
	paused := midPrint(100)
	paused.sub = domain.SubPaused
	accountAll(t, tr.SpoolService, paused, paused, midPrint(100))
	if n := cv.asked(); n != 6 {
		t.Errorf("%d Canvas reads, want 6", n)
	}

	// A status that carries the Canvas is taken at its word.
	accountAll(t, tr.SpoolService, run(100, 1))
	if n := cv.asked(); n != 6 {
		t.Errorf("the Canvas was read for a status that carries it (%d reads)", n)
	}
	if r, _ := tr.Report(t.Context()); r.ActiveSpool != 2 {
		t.Errorf("active Spool %d, want 2", r.ActiveSpool)
	}
}

// A Canvas read that fails is tried again with the next status, and a
// reconnect makes the Canvas known so far one to read again: a spool may
// have been changed meanwhile.
func TestSpoolTrackingCanvasReadFailsAndReconnect(t *testing.T) {
	ctx := t.Context()
	cv := &canvasStub{err: domain.ErrNotConnected}
	tr := newTrackingWithCanvas(cv)
	jamFallback := NewJamFallbackService(JamFallbackConfig{Enabled: true, Store: tr.store, PrinterID: testPrinter, Spools: tr.SpoolService})
	accountAll(t, tr.SpoolService, midPrint(59))
	if r, err := tr.Report(ctx); err != nil || len(r.Spools) != 0 {
		t.Errorf("report without a Canvas: %+v, %v", r, err)
	}
	if o, err := jamFallback.Outlook(ctx); err != nil || o.Armed || !strings.Contains(o.Reason, "Canvas") {
		t.Errorf("outlook without a Canvas: %+v, %v", o, err)
	}
	cv.set(twoPETG(1), nil)
	accountAll(t, tr.SpoolService, midPrint(59))
	if r, _ := tr.Report(ctx); len(r.Spools) != 4 || r.ActiveSpool != 2 || !near(r.Spools[1].UsedG, 118) {
		t.Errorf("report once the Canvas was read: %+v", r)
	}

	// The connection is lost; meanwhile Spool 3 is swapped for red PLA. The
	// first status of the new connection shows the print where it was.
	if err := tr.Account(ctx, nil); err != nil {
		t.Fatal(err)
	}
	g := 500.0
	if _, err := tr.Set(ctx, 3, SpoolUpdate{UsedG: &g}); err != nil {
		t.Fatal(err)
	}
	cv.set(canvasOf(1, pla(0, domain.TrayReady), petg(1, domain.TrayLoaded), pla(2, domain.TrayReady), emptyTray(3)), nil)
	accountAll(t, tr.SpoolService, midPrint(59))
	if u := tr.store.spool(2); u.Material != "PLA" || u.UsedG != 0 {
		t.Errorf("the new spool in slot 3 after a reconnect: %+v, want PLA with nothing used", u)
	}
}

// The worker takes a reset in its place in the stream.
func TestSpoolServiceRunReset(t *testing.T) {
	cv := &canvasStub{canvas: twoPETG(1)}
	tr := newTrackingWithCanvas(cv)
	// The worker is through when the second read's Canvas is in the store:
	// Spool 3 empty.
	last := make(chan struct{})
	tr.store.onSave = func(u domain.SpoolUsage) {
		if u.TrayID == 2 && !u.Present {
			close(last)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { tr.Run(ctx); close(done) }()
	tr.Observe(midPrint(59).status())
	tr.Reset()
	cv.set(canvasOf(1, pla(0, domain.TrayReady), petg(1, domain.TrayLoaded), emptyTray(2), emptyTray(3)), nil)
	tr.Observe(midPrint(59).status())
	<-last
	cancel()
	<-done
}

// Every slot of the Canvas is listed, with a tally or without one.
func TestSpoolReportListsUntalliedSlots(t *testing.T) {
	set := &domain.SpoolUsage{TrayID: 2, Present: true, UsedG: 16}
	list := withUntallied([]*domain.SpoolUsage{set}, aloneOn3())
	if len(list) != 4 || list[2] != set {
		t.Fatalf("%d tallies, want 4 with the one there was in its place: %+v", len(list), list)
	}
	if u := list[0]; u.TrayID != 0 || !u.Present || u.Material != "PLA" || u.UsedG != 0 {
		t.Errorf("Spool 1: %+v", u)
	}
	if u := list[1]; u.TrayID != 1 || u.Present || u.Material != "" {
		t.Errorf("Spool 2: %+v", u)
	}
	if got := withUntallied([]*domain.SpoolUsage{set}, nil); len(got) != 1 {
		t.Errorf("without a Canvas: %+v", got)
	}
}

// The automation in a daemon that started in the middle of a print, with no
// Canvas in the stream: it is armed from the first status, and a pause on
// the exception hours later is handled, since the print was seen running
// before it. A pause that is there at the start is still not.
func TestJamFallbackStartedMidPrint(t *testing.T) {
	running, paused := bare(runningClean), bare(pausedOn)
	c := newFallbackFrom(t, running, nil)
	c.p.set(runningClean)
	o, err := c.Outlook(t.Context())
	if err != nil || !o.Armed || o.FromSpool != 2 || o.ToSpool != 3 {
		t.Fatalf("outlook after the first status: %+v, %v; want armed, Spool 2 to Spool 3", o, err)
	}

	c.feed(running)
	for range 3 {
		c.clock = c.clock.Add(2 * time.Hour)
		c.feed(running)
	}
	c.wantUntouched()
	c.p.set(pausedOn)
	c.clock = c.clock.Add(time.Second)
	c.feed(paused)
	c.wantCommands("load 0/2", "resume")
	c.wantFallback(domain.FallbackDone, "")

	late := newFallbackFrom(t, paused, nil)
	late.feed(paused, paused)
	late.wantUntouched()
}

// A failed Canvas read is no accounting failure, and the print is not
// accounted to no slot meanwhile: it is counted, whole, once the Canvas is
// known.
func TestSpoolTrackingWaitsForTheCanvas(t *testing.T) {
	cv := &canvasStub{err: errors.New("boom")}
	tr := newTrackingWithCanvas(cv)
	if err := tr.Account(t.Context(), midPrint(10).status()); err != nil {
		t.Errorf("Account: %v", err)
	}
	if r, _ := tr.Report(t.Context()); r.Print != nil {
		t.Errorf("the print was accounted without a Canvas: %+v", r.Print)
	}
	cv.set(twoPETG(1), nil)
	accountAll(t, tr.SpoolService, midPrint(10), midPrint(11))
	if got := tr.store.used(1); !near(got, 22) {
		t.Errorf("Spool 2 used %g g, want 22", got)
	}
}
