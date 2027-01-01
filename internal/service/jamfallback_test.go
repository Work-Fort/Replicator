package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const extrusionFailed = 1263

// fallbackPrinter is a scripted printer for the jam fallback: what
// it answers to a status read, and what a load and a resume do to it.
type fallbackPrinter struct {
	mu    sync.Mutex
	now   spoolStatus
	calls []string

	statusErr, canvasErr, loadErr, resumeErr error
	// onLoad and onResume run when the command arrives; they change what
	// the printer shows (set) and may push statuses to the service.
	onLoad, onResume func()
}

func (p *fallbackPrinter) set(s spoolStatus) {
	p.mu.Lock()
	p.now = s
	p.mu.Unlock()
}

func (p *fallbackPrinter) Status(context.Context) (*domain.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, "status")
	if p.statusErr != nil {
		return nil, p.statusErr
	}
	return p.now.status(), nil
}

func (p *fallbackPrinter) LatestStatus(context.Context) *domain.Status { return nil }

func (p *fallbackPrinter) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.canvasErr != nil {
		return nil, p.canvasErr
	}
	return p.now.canvas, nil
}

func (p *fallbackPrinter) LoadFilament(_ context.Context, canvasID, trayID int) error {
	p.mu.Lock()
	p.calls = append(p.calls, fmt.Sprintf("load %d/%d", canvasID, trayID))
	err, hook := p.loadErr, p.onLoad
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if hook != nil {
		hook()
	}
	return nil
}

func (p *fallbackPrinter) ResumePrint(context.Context) error {
	p.mu.Lock()
	p.calls = append(p.calls, "resume")
	err, hook := p.resumeErr, p.onResume
	p.mu.Unlock()
	if err != nil {
		return err
	}
	if hook != nil {
		hook()
	}
	return nil
}

// commands returns what was sent to the printer: the loads and resumes.
func (p *fallbackPrinter) commands() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.calls {
		if c != "status" {
			out = append(out, c)
		}
	}
	return out
}

// The statuses of the scenario: bracket.gcode (job-1) at 40 %, on Spool 2
// (tray 1) of two black PETG spools, the other in slot 3 (tray 2).
func job(sub int, codes []int, cv *domain.CanvasInfo) spoolStatus {
	return spoolStatus{state: printing, sub: sub, progress: 40, file: "bracket.gcode", uuid: "job-1", codes: codes, canvas: cv}
}

// After the load: Spool 3 is in the toolhead, Spool 2 back in the Canvas.
func loadedCanvas() *domain.CanvasInfo {
	return canvasOf(2, pla(0, domain.TrayReady), petg(1, domain.TrayReady), petg(2, domain.TrayLoaded), emptyTray(3))
}

var (
	code = []int{extrusionFailed}

	runningClean  = job(domain.SubPrinting, nil, twoPETG(1))
	runningRaised = job(domain.SubPrinting, code, twoPETG(1))
	pausing       = job(domain.SubPausing, code, twoPETG(1))
	pausedOn      = job(domain.SubInterruption, code, twoPETG(1))
	operatorPause = job(domain.SubPaused, nil, twoPETG(1))
	pausedLoaded  = job(domain.SubInterruption, code, loadedCanvas())
	runningLoaded = job(domain.SubPrinting, code, loadedCanvas()) // the exception is still listed
)

// fallbackRig is a JamFallbackService over stubs, with Spool 2 at 950 of 1000 g.
type fallbackRig struct {
	*JamFallbackService
	t     *testing.T
	store *memStore
	tr    *tracking
	p     *fallbackPrinter
	notes *announcements
	clock time.Time
	// timeout is what After returns: never firing, unless a test closes it.
	timeout chan time.Time
}

func newFallback(t *testing.T, mod func(*JamFallbackConfig)) *fallbackRig {
	t.Helper()
	return newFallbackFrom(t, runningClean, mod)
}

// newFallbackFrom is newFallback with the status the tracking saw first. The
// tracking reads the Canvas from the printer where a status has none.
func newFallbackFrom(t *testing.T, first spoolStatus, mod func(*JamFallbackConfig)) *fallbackRig {
	t.Helper()
	c := &fallbackRig{t: t, store: newMemStore(), p: &fallbackPrinter{now: pausedOn}, clock: time.Unix(1000, 0), timeout: make(chan time.Time)}
	c.tr = newTracking(c.store)
	c.tr.cfg.Canvas = c.p
	c.notes = c.tr.notes
	accountAll(t, c.tr.SpoolService, first)
	c.use(2, 950)
	// The printer plays along: a load puts Spool 3 in the toolhead with the
	// print still paused, a resume gets it running.
	c.p.onLoad = func() { c.p.set(pausedLoaded) }
	c.p.onResume = func() { c.p.set(runningLoaded) }
	cfg := JamFallbackConfig{
		Enabled: true, MarginPct: 10, Exceptions: []int{extrusionFailed},
		Store: c.store, PrinterID: testPrinter, Spools: c.tr.SpoolService, Status: c.p, Canvas: c.p, Filament: c.p, Prints: c.p,
		Announce: c.notes.add,
		Now:      func() time.Time { return c.clock },
		After:    func(time.Duration) <-chan time.Time { return c.timeout },
	}
	if mod != nil {
		mod(&cfg)
	}
	c.JamFallbackService = NewJamFallbackService(cfg)
	return c
}

// use sets the tally of a spool (1-based).
func (c *fallbackRig) use(spool int, g float64) {
	c.t.Helper()
	if _, err := c.tr.Set(c.t.Context(), spool, SpoolUpdate{UsedG: &g}); err != nil {
		c.t.Fatal(err)
	}
}

// feed hands the service statuses as the stream would, one by one.
func (c *fallbackRig) feed(statuses ...spoolStatus) {
	c.t.Helper()
	for _, s := range statuses {
		c.Handle(c.t.Context(), s.status())
	}
}

// expire makes every wait for the printer's reaction time out at once.
func (c *fallbackRig) expire() { close(c.timeout) }

func (c *fallbackRig) wantCommands(want ...string) {
	c.t.Helper()
	if got := c.p.commands(); !slices.Equal(got, want) {
		c.t.Errorf("sent to the printer: %v, want %v", got, want)
	}
}

func (c *fallbackRig) wantNotes(want ...string) {
	c.t.Helper()
	if got := c.notes.titles(); !slices.Equal(got, want) {
		c.t.Errorf("notifications %v, want %v", got, want)
	}
}

// wantFallback checks the one recorded change: its state and its reason.
func (c *fallbackRig) wantFallback(state domain.FallbackState, reason string) domain.JamFallback {
	c.t.Helper()
	list := c.store.changeList()
	if len(list) != 1 {
		c.t.Fatalf("%d changes recorded, want 1: %+v", len(list), list)
	}
	if list[0].State != state || !strings.Contains(list[0].Reason, reason) {
		c.t.Errorf("change is %s (%q), want %s with reason containing %q", list[0].State, list[0].Reason, state, reason)
	}
	return list[0]
}

// wantUntouched checks that nothing happened at all: no command, no record,
// no notification.
func (c *fallbackRig) wantUntouched() {
	c.t.Helper()
	c.wantCommands()
	c.wantNotes()
	if list := c.store.changeList(); len(list) != 0 {
		c.t.Errorf("changes recorded: %+v", list)
	}
}

// The scenario: the spool is at its end, the print pauses on the extrusion
// failure, the matching spool is loaded and the print resumed.
func TestJamFallback(t *testing.T) {
	c := newFallback(t, nil)
	c.feed(runningClean, pausedOn)

	c.wantCommands("load 0/2", "resume")
	c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback done")
	rec := c.wantFallback(domain.FallbackDone, "")
	if rec.Job != "job-1" || rec.Exception != extrusionFailed || rec.FromTray != 1 || rec.ToTray != 2 || rec.UsedG != 950 || rec.CapacityG != 1000 {
		t.Errorf("record %+v", rec)
	}
	want := []string{"idle>paused(paused)", "paused>loading(load)", "loading>resuming(loaded)", "resuming>done(resumed)"}
	if !slices.Equal(c.store.transitions, want) {
		t.Errorf("transitions %v, want %v", c.store.transitions, want)
	}
	if !c.store.spool(1).Finished {
		t.Error("the old spool is not marked as finished")
	}
	if c.store.spool(2).Finished {
		t.Error("the new spool is marked as finished")
	}
	started, done := c.notes.sent[0].Message, c.notes.sent[1].Message
	for _, part := range []string{"Toolhead extrusion failed (code 1263)", "Spool 2", "950 of 1000 g", "Loading Spool 3", "PETG #000000"} {
		if !strings.Contains(started, part) {
			t.Errorf("started message %q lacks %q", started, part)
		}
	}
	for _, part := range []string{"Spool 2 → Spool 3", "running again", "950 of 1000 g"} {
		if !strings.Contains(done, part) {
			t.Errorf("done message %q lacks %q", done, part)
		}
	}

	// The print runs on, the exception still listed; the operator pauses
	// later: none of that is acted on.
	c.feed(runningLoaded, runningLoaded, job(domain.SubPaused, code, loadedCanvas()), runningLoaded)
	c.wantCommands("load 0/2", "resume")
	c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback done")
}

// The orders in which the printer may report the exception and the pause.
func TestJamFallbackTriggerOrder(t *testing.T) {
	pausedNoCode := job(domain.SubInterruption, nil, twoPETG(1))
	for _, tc := range []struct {
		name     string
		statuses []spoolStatus
		// step advances the clock before each status after the first.
		step time.Duration
	}{
		{"exception and pause in one status", []spoolStatus{runningClean, pausedOn}, time.Second},
		{"exception first, while printing", []spoolStatus{runningClean, runningRaised, runningRaised, pausing, pausedOn}, 5 * time.Second},
		{"pause first, the exception right behind", []spoolStatus{runningClean, pausedNoCode, pausedOn}, 2 * time.Second},
		{"paused sub-status 2502", []spoolStatus{runningClean, job(domain.SubPaused, code, twoPETG(1))}, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFallback(t, nil)
			for i, s := range tc.statuses {
				if i > 0 {
					c.clock = c.clock.Add(tc.step)
				}
				c.feed(s)
			}
			c.wantCommands("load 0/2", "resume")
			c.wantFallback(domain.FallbackDone, "")
		})
	}
}

// Pauses the automation must leave alone, without a word.
func TestJamFallbackNeverActsOn(t *testing.T) {
	staleRunning := job(domain.SubPrinting, code, twoPETG(1))
	stalePause := job(domain.SubPaused, code, twoPETG(1))
	idleNow := spoolStatus{state: idle, canvas: twoPETG(1)}
	runout := job(domain.SubInterruption, []int{109}, twoPETG(1))

	for _, tc := range []struct {
		name string
		run  func(c *fallbackRig)
	}{
		{"a pause the operator made", func(c *fallbackRig) { c.feed(runningClean, operatorPause, operatorPause, runningClean) }},
		{"an operator's pause with the exception still listed from before", func(c *fallbackRig) {
			c.feed(staleRunning, staleRunning, stalePause, stalePause, staleRunning, stalePause)
		}},
		{"a pause that was there when the daemon connected", func(c *fallbackRig) { c.feed(pausedOn, pausedOn, pausedOn) }},
		{"a pause found after a reconnect", func(c *fallbackRig) {
			c.feed(runningClean)
			c.Handle(t.Context(), nil) // reset: the connection was lost
			c.feed(pausedOn, pausedOn)
		}},
		{"a pause on another exception", func(c *fallbackRig) { c.feed(runningClean, runout, runout) }},
		{"a print that is running, whatever it lists", func(c *fallbackRig) { c.feed(runningClean, runningRaised, runningRaised, runningRaised) }},
		{"an idle printer", func(c *fallbackRig) {
			c.feed(idleNow, spoolStatus{state: idle, codes: code, canvas: twoPETG(1)}, idleNow)
		}},
		{"an exception the print ran through, then the operator's pause", func(c *fallbackRig) {
			c.feed(runningClean, runningRaised)
			c.clock = c.clock.Add(3 * time.Minute) // longer than a pause takes to show
			c.feed(runningRaised, stalePause)
		}},
		{"an exception before the print ended, then a pause in the next print", func(c *fallbackRig) {
			c.feed(runningClean, runningRaised, idleNow)
			next := job(domain.SubPaused, code, twoPETG(1))
			next.uuid = "job-2"
			c.feed(next)
		}},
		{"a status with no Canvas", func(c *fallbackRig) { c.feed(job(domain.SubPrinting, nil, nil), job(domain.SubPaused, nil, nil)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFallback(t, nil)
			tc.run(c)
			c.wantUntouched()
		})
	}

	// Raised well into a pause: the pause began for another reason. Said,
	// but not acted on, and not later in that pause either.
	t.Run("an exception raised during a pause that had begun before", func(t *testing.T) {
		c := newFallback(t, nil)
		c.feed(runningClean, operatorPause)
		c.clock = c.clock.Add(10 * time.Second)
		c.feed(job(domain.SubPaused, code, twoPETG(1)), job(domain.SubPaused, code, twoPETG(1)))
		c.wantCommands()
		c.wantNotes("Jam fallback not attempted")
		if msg := c.notes.last().Message; !strings.Contains(msg, "already paused") {
			t.Errorf("message %q", msg)
		}
		if list := c.store.changeList(); len(list) != 0 {
			t.Errorf("changes recorded: %+v", list)
		}
	})

	// Off: it watches and does nothing.
	t.Run("off", func(t *testing.T) {
		c := newFallback(t, func(cfg *JamFallbackConfig) { cfg.Enabled = false })
		c.feed(runningClean, pausedOn, pausedOn)
		c.wantUntouched()
		c.feed(runningClean, operatorPause)
		c.clock = c.clock.Add(10 * time.Second)
		c.feed(job(domain.SubPaused, code, twoPETG(1)))
		c.wantUntouched()
	})
}

// Conditions that are not met: the change is recorded and said, with the
// reason, and nothing is sent to the printer.
func TestJamFallbackNotAttempted(t *testing.T) {
	plaCanvas := canvasOf(1, pla(0, domain.TrayReady), petg(1, domain.TrayLoaded), pla(2, domain.TrayReady), emptyTray(3))
	emptyCanvas := canvasOf(1, pla(0, domain.TrayReady), petg(1, domain.TrayLoaded), emptyTray(2), emptyTray(3))
	white := petg(2, domain.TrayReady)
	white.FilamentColor = "#FFFFFF"
	otherJob := pausedOn
	otherJob.uuid = "job-2"

	for _, tc := range []struct {
		name   string
		setup  func(c *fallbackRig)
		reason string
	}{
		{"usage not near the end", func(c *fallbackRig) { c.use(2, 500) }, "Spool 2 is not near its end by its tally: 500 g of 1000 g used"},
		{"usage just short of the margin", func(c *fallbackRig) { c.use(2, 899) }, "not near its end"},
		{"no other spool of the material", func(c *fallbackRig) { c.p.set(job(domain.SubInterruption, code, plaCanvas)) }, "no other spool is ready with the same material and colour as Spool 2 (PETG #000000)"},
		{"no other spool of the colour", func(c *fallbackRig) {
			c.p.set(job(domain.SubInterruption, code, canvasOf(1, petg(1, domain.TrayLoaded), white)))
		}, "no other spool is ready"},
		{"the other slot is empty", func(c *fallbackRig) { c.p.set(job(domain.SubInterruption, code, emptyCanvas)) }, "no other spool is ready"},
		{"the other spool is finished", func(c *fallbackRig) {
			if err := c.tr.MarkFinished(c.t.Context(), 0, 2); err != nil {
				c.t.Fatal(err)
			}
		}, "no other spool is ready"},
		{"the other spool is used up by its tally", func(c *fallbackRig) { c.use(3, 1000) }, "no other spool is ready"},
		{"no active spool", func(c *fallbackRig) {
			c.p.set(job(domain.SubInterruption, code, canvasOf(-1, petg(1, domain.TrayLoaded), petg(2, domain.TrayReady))))
		}, "no active spool"},
		{"no tally for the active spool", func(c *fallbackRig) {
			// The Canvas shows a slot the tracking never saw.
			c.p.set(job(domain.SubInterruption, code, canvasOf(5, petg(5, domain.TrayLoaded), petg(2, domain.TrayReady))))
		}, "Spool 6 has no usage tally"},
		{"the status cannot be read", func(c *fallbackRig) { c.p.statusErr = domain.ErrNotConnected }, "Reading the printer's status failed: not connected to the printer"},
		{"the Canvas cannot be read", func(c *fallbackRig) { c.p.canvasErr = context.DeadlineExceeded }, "Reading the Canvas failed: timed out"},
		{"the print is not paused any more", func(c *fallbackRig) { c.p.set(runningRaised) }, "The print is no longer paused (printer printing, printing)"},
		{"the printer is idle by now", func(c *fallbackRig) { c.p.set(spoolStatus{state: idle, canvas: twoPETG(1)}) }, "The print is no longer paused (printer idle"},
		{"the printer shows another print", func(c *fallbackRig) { c.p.set(otherJob) }, "another print"},
		{"the printer does not list the exception any more", func(c *fallbackRig) { c.p.set(job(domain.SubPaused, nil, twoPETG(1))) }, "no longer lists Toolhead extrusion failed (code 1263)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFallback(t, nil)
			tc.setup(c)
			c.feed(runningClean, pausedOn, pausedOn, pausedOn)
			c.wantCommands()
			c.wantNotes("Jam fallback not attempted")
			c.wantFallback(domain.FallbackFailed, tc.reason)
			if msg := c.notes.last().Message; !strings.Contains(msg, tc.reason) || !strings.Contains(msg, "Nothing more was sent to the printer") {
				t.Errorf("message %q", msg)
			}
			if c.store.spool(1).Finished {
				t.Error("the spool is marked as finished though nothing was changed")
			}
		})
	}

	t.Run("the change cannot be recorded", func(t *testing.T) {
		c := newFallback(t, nil)
		c.store.failCreate = errors.New("disk full")
		c.feed(runningClean, pausedOn, pausedOn)
		c.wantCommands()
		c.wantNotes("Jam fallback not attempted")
		if msg := c.notes.last().Message; strings.Contains(msg, "disk full") {
			t.Errorf("the message carries the internal error: %q", msg)
		}
	})

	// A wider margin lets the same tally through.
	t.Run("margin", func(t *testing.T) {
		c := newFallback(t, func(cfg *JamFallbackConfig) { cfg.MarginPct = 20 })
		c.use(2, 800)
		c.feed(runningClean, pausedOn)
		c.wantCommands("load 0/2", "resume")
	})
	// Another exception code, by configuration.
	t.Run("exceptions", func(t *testing.T) {
		c := newFallback(t, func(cfg *JamFallbackConfig) { cfg.Exceptions = []int{1264} })
		c.feed(runningClean, pausedOn)
		c.wantUntouched()
		on1264 := job(domain.SubInterruption, []int{1264}, twoPETG(1))
		c.p.set(on1264)
		c.feed(runningClean, on1264)
		c.wantCommands("load 0/2", "resume")
	})
}

// Steps that fail: the change stops there.
func TestJamFallbackFailed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		setup    func(c *fallbackRig)
		commands []string
		reason   string
		// finished: the old spool is out of the toolhead.
		finished bool
		log      []string
	}{
		{"the load fails", func(c *fallbackRig) { c.p.loadErr = domain.Busyf("the printer refused") },
			[]string{"load 0/2"}, "Loading Spool 3 failed: the printer refused", false,
			[]string{"idle>paused(paused)", "paused>loading(load)", "loading>failed(fail)"}},
		{"the load fails without a word for the client", func(c *fallbackRig) { c.p.loadErr = errors.New("mqtt: broken pipe at 192.0.2.7") },
			[]string{"load 0/2"}, "Loading Spool 3 failed: internal error", false, nil},
		{"the load is answered, but the spool never shows as loaded", func(c *fallbackRig) {
			c.p.onLoad = func() {}
			c.expire()
		}, []string{"load 0/2"}, "did not then show the print paused with that spool loaded (printer printing, paused)", false, nil},
		{"after the load the print is not paused", func(c *fallbackRig) {
			c.p.onLoad = func() { c.p.set(spoolStatus{state: idle, canvas: loadedCanvas()}) }
			c.expire()
		}, []string{"load 0/2"}, "did not then show the print paused with that spool loaded (printer idle", false, nil},
		{"after the load the printer shows another print", func(c *fallbackRig) {
			c.p.onLoad = func() {
				s := pausedLoaded
				s.uuid = "job-2"
				c.p.set(s)
			}
			c.expire()
		}, []string{"load 0/2"}, "did not then show the print paused", false, nil},
		{"the resume fails", func(c *fallbackRig) { c.p.resumeErr = context.DeadlineExceeded },
			[]string{"load 0/2", "resume"}, "Spool 3 is loaded, but resuming the print failed: timed out", true,
			[]string{"idle>paused(paused)", "paused>loading(load)", "loading>resuming(loaded)", "resuming>failed(fail)"}},
		{"the resume is answered, but the print never runs", func(c *fallbackRig) {
			c.p.onResume = func() {}
			c.expire()
		}, []string{"load 0/2", "resume"}, "the print did not show as running (printer printing, paused)", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFallback(t, nil)
			tc.setup(c)
			c.feed(runningClean, pausedOn)
			c.wantCommands(tc.commands...)
			c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback failed")
			c.wantFallback(domain.FallbackFailed, tc.reason)
			if got := c.store.spool(1).Finished; got != tc.finished {
				t.Errorf("old spool finished: %v, want %v", got, tc.finished)
			}
			if tc.log != nil && !slices.Equal(c.store.transitions, tc.log) {
				t.Errorf("transitions %v, want %v", c.store.transitions, tc.log)
			}
			if msg := c.notes.last().Message; strings.Contains(msg, "192.0.2.7") {
				t.Errorf("the message carries the internal error: %q", msg)
			}

			// Whatever the printer shows next in that pause, nothing more is
			// sent: the same pause again, the exception raised again, the
			// printer passing through its filament states.
			again := pausedOn
			again.codes = []int{extrusionFailed, 1241}
			c.p.set(pausedOn)
			c.feed(pausedOn, again,
				spoolStatus{state: domain.StateFilamentOperating, sub: 1133, progress: 40, canvas: twoPETG(-1)},
				spoolStatus{state: printing, sub: 1136, progress: 40, file: "bracket.gcode", uuid: "job-1", canvas: twoPETG(1)},
				job(domain.SubInterruption, nil, twoPETG(1)), pausedOn, pausedOn)
			c.wantCommands(tc.commands...)
			if n := len(c.store.changeList()); n != 1 {
				t.Errorf("%d changes recorded after the failure, want 1", n)
			}
		})
	}
}

// What the printer shows only a while after it answered a command is waited
// for on the status stream.
func TestJamFallbackFollowsTheStream(t *testing.T) {
	c := newFallback(t, nil)
	// The load is answered while the printer still shows the old spool; it
	// passes through its filament states, loses the active tray for a
	// moment, and then shows the new spool with the print paused.
	c.p.onLoad = func() {
		for _, s := range []spoolStatus{
			{state: domain.StateFilamentOperating, sub: 1144, progress: 40, codes: code, canvas: twoPETG(-1)},
			{state: domain.StateFilamentOperating, sub: 1133, progress: 40, codes: code, canvas: twoPETG(-1)},
			pausedLoaded,
		} {
			c.Observe(s.status())
		}
	}
	// The resume is answered while the print still shows as paused.
	c.p.onResume = func() {
		c.Observe(job(domain.SubResuming, code, loadedCanvas()).status())
		c.Reset() // a reconnect in between changes nothing
		c.Observe(runningLoaded.status())
	}
	c.feed(runningClean, pausedOn)
	c.wantCommands("load 0/2", "resume")
	c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback done")
	c.wantFallback(domain.FallbackDone, "")
}

// Exactly once per pause, and never in a loop: the next change needs a new
// pause on a newly raised exception, and passes every check again.
func TestJamFallbackOnceOnly(t *testing.T) {
	c := newFallback(t, nil)
	// The same pause, however often it is reported.
	c.feed(runningClean, pausedOn, pausedOn, pausedOn)
	c.wantCommands("load 0/2", "resume")

	// The print runs on Spool 3, with 1263 still listed. A second pause
	// without a newly raised exception: nothing.
	stillPaused := job(domain.SubInterruption, code, loadedCanvas())
	c.feed(runningLoaded, stillPaused, runningLoaded)
	c.wantCommands("load 0/2", "resume")

	// The exception is raised again (it left the list and came back), and
	// the print pauses: a new change is looked at. Spool 3 is new, so it is
	// refused; nothing is sent.
	cleared := job(domain.SubPrinting, nil, loadedCanvas())
	c.p.set(stillPaused)
	c.feed(cleared, stillPaused, stillPaused)
	c.wantCommands("load 0/2", "resume")
	c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback done", "Jam fallback not attempted")
	list := c.store.changeList()
	if len(list) != 2 || list[1].State != domain.FallbackFailed || !strings.Contains(list[1].Reason, "Spool 3 is not near its end") {
		t.Fatalf("changes %+v", list)
	}

	// Spool 3 at its end too, and the only other black PETG is the spool
	// that was finished: no change back to it.
	c.use(3, 990)
	c.feed(cleared, stillPaused)
	c.wantCommands("load 0/2", "resume")
	if list := c.store.changeList(); len(list) != 3 || !strings.Contains(list[2].Reason, "no other spool is ready") {
		t.Fatalf("changes %+v", list)
	}
}

// A change the daemon was stopped in the middle of is closed as failed when
// it starts again, and not taken up.
func TestJamFallbackRecover(t *testing.T) {
	for _, state := range []domain.FallbackState{domain.FallbackIdle, domain.FallbackPaused, domain.FallbackLoading, domain.FallbackResuming} {
		t.Run(state.String(), func(t *testing.T) {
			c := newFallback(t, nil)
			ctx := t.Context()
			rec := &domain.JamFallback{Job: "job-1", Exception: extrusionFailed, FromTray: 1, ToTray: 2}
			if err := c.store.CreateJamFallback(ctx, testPrinter, rec); err != nil {
				t.Fatal(err)
			}
			if err := c.store.JamFallbackStateMutator(testPrinter, rec.ID)(ctx, state); err != nil {
				t.Fatal(err)
			}
			if err := c.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			c.wantFallback(domain.FallbackFailed, "the daemon stopped while the fallback was "+state.String())
			c.wantNotes("Jam fallback failed")
			// The pause it was in is still there on the first status: left alone.
			c.feed(pausedOn, pausedOn)
			c.wantCommands()
		})
	}
	for _, state := range []domain.FallbackState{domain.FallbackDone, domain.FallbackFailed} {
		c := newFallback(t, nil)
		ctx := t.Context()
		rec := &domain.JamFallback{Job: "job-1", Reason: "as it was"}
		_ = c.store.CreateJamFallback(ctx, testPrinter, rec)
		_ = c.store.JamFallbackStateMutator(testPrinter, rec.ID)(ctx, state)
		if err := c.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		c.wantFallback(state, "as it was")
		c.wantNotes()
	}
	// Nothing to recover.
	if err := newFallback(t, nil).Recover(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestJamFallbackOutlook(t *testing.T) {
	ctx := t.Context()
	c := newFallback(t, nil)
	o, err := c.Outlook(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Enabled || !o.Armed || o.FromSpool != 2 || o.ToSpool != 3 || o.Reason != "" || o.MarginPct != 10 || !slices.Equal(o.Exceptions, code) || o.Last != nil || !slices.Equal(o.Backups, []int{3}) {
		t.Errorf("armed outlook: %+v", o)
	}

	c.use(2, 100)
	if o, _ := c.Outlook(ctx); o.Armed || o.FromSpool != 2 || o.ToSpool != 0 || !strings.Contains(o.Reason, "not near its end") || !slices.Equal(o.Backups, []int{3}) {
		t.Errorf("outlook with a full spool: %+v", o)
	}

	off := newFallback(t, func(cfg *JamFallbackConfig) { cfg.Enabled = false })
	if o, _ := off.Outlook(ctx); o.Enabled || o.Armed || !strings.Contains(o.Reason, "off") || o.ToSpool != 3 {
		t.Errorf("outlook when off: %+v", o)
	}

	// Before any status.
	store := newMemStore()
	bare := NewJamFallbackService(JamFallbackConfig{Enabled: true, Store: store, PrinterID: testPrinter, Spools: newTracking(store).SpoolService})
	if o, err := bare.Outlook(ctx); err != nil || o.Armed || !strings.Contains(o.Reason, "no status") {
		t.Errorf("outlook before a status: %+v, %v", o, err)
	}

	// After a change: the last one, and Spool 3 is the active one now.
	c = newFallback(t, nil)
	c.feed(runningClean, pausedOn)
	accountAll(t, c.tr.SpoolService, runningLoaded)
	o, _ = c.Outlook(ctx)
	if o.Last == nil || o.Last.State != domain.FallbackDone || o.Armed || o.FromSpool != 3 || o.InProgress != "" {
		t.Errorf("outlook after a change: %+v (last %+v)", o, o.Last)
	}
}

// Run drives the service from the stream on its own goroutine: Observe
// returns at once while a change runs.
func TestJamFallbackRun(t *testing.T) {
	c := newFallback(t, nil)
	loading, release := make(chan struct{}), make(chan struct{})
	c.p.onLoad = func() {
		close(loading)
		<-release
		c.p.set(pausedLoaded)
	}
	done := make(chan struct{})
	c.p.onResume = func() { c.p.set(runningLoaded); close(done) }

	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { c.Run(ctx); close(stopped) }()
	c.Observe(runningClean.status())
	c.Observe(pausedOn.status())
	<-loading
	// The load is under way: the stream goes on, and the outlook says so.
	c.Observe(pausedOn.status())
	if o, err := c.Outlook(t.Context()); err != nil || o.InProgress != "loading" {
		t.Errorf("outlook during the load: %+v, %v", o, err)
	}
	close(release)
	<-done
	cancel()
	<-stopped
	c.wantCommands("load 0/2", "resume")
}

// A shutdown in the middle of a load: the change is recorded as failed even
// though its context is gone.
func TestJamFallbackCancelledDuringLoad(t *testing.T) {
	c := newFallback(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	c.p.onLoad = nil
	c.p.loadErr = nil
	loadCtxErr := func() error { cancel(); return context.Canceled }
	c.p.onLoad = func() {}
	c.cfg.Filament = loaderFunc(func(context.Context, int, int) error { return loadCtxErr() })
	c.Handle(ctx, runningClean.status())
	c.Handle(ctx, pausedOn.status())
	c.wantFallback(domain.FallbackFailed, "Loading Spool 3 failed: cancelled")
	c.wantNotes("Jam fallback: loading Spool 3", "Jam fallback failed")
}

type loaderFunc func(ctx context.Context, canvasID, trayID int) error

func (f loaderFunc) LoadFilament(ctx context.Context, canvasID, trayID int) error {
	return f(ctx, canvasID, trayID)
}
