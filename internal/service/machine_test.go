package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// newMachine returns the MachineService over p's ports.
func newMachine(p *stubPrinter) *MachineService {
	return NewMachineService(MachineConfig{Status: p, Canvas: p, Machine: p, Filament: p, Files: p})
}

// printingText is what a command refused during a print says.
const printingText = "the printer is printing; pause or stop the print first"

func TestEnsureNotPrinting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		printer     func(*stubPrinter)
		wantErr     error
		wantPublic  string
		wantFetches int
	}{
		{name: "the pushed status says idle: no round trip", printer: func(p *stubPrinter) { p.latest = pushed(domain.StateIdle, false) }},
		{name: "the pushed status says printing", printer: func(p *stubPrinter) { p.latest = pushed(domain.StatePrinting, false) },
			wantErr: domain.ErrBusy, wantPublic: printingText},
		{name: "the pushed status says homing: allowed", printer: func(p *stubPrinter) { p.latest = pushed(domain.StateHoming, false) }},
		{name: "no pushed status: the full status is fetched, idle", wantFetches: 1},
		{name: "no pushed status: the full status says printing", printer: func(p *stubPrinter) { p.states = []domain.MachineState{domain.StatePrinting} },
			wantErr: domain.ErrBusy, wantPublic: printingText, wantFetches: 1},
		{name: "no pushed status, and the fetch fails", printer: func(p *stubPrinter) { p.statusErr = domain.ErrConnectionLost },
			wantErr: domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request", wantFetches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			if tc.printer != nil {
				tc.printer(p)
			}
			err := newMachine(p).EnsureNotPrinting(context.Background())
			checkErr(t, err, tc.wantErr, tc.wantPublic)
			if n := p.statusFetches(); n != tc.wantFetches {
				t.Errorf("%d status fetches, want %d", n, tc.wantFetches)
			}
		})
	}
}

// checkErr checks err against the sentinel and the client's text wanted
// (nil: no error).
func checkErr(t *testing.T, err, want error, wantPublic string) {
	t.Helper()
	if want == nil {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if !errors.Is(err, want) {
		t.Fatalf("err %v, want %v", err, want)
	}
	if msg := domain.PublicMessage(err); msg != wantPublic {
		t.Errorf("public message %q, want %q", msg, wantPublic)
	}
}

// The commands that move the machine are refused during a print and passed
// on otherwise.
func TestMachineCommandsGuarded(t *testing.T) {
	refused := &domain.Error{Kind: domain.ErrRejected, Msg: "the printer refused the command: unknown (error_code 9)"}
	commands := []struct {
		name string
		run  func(*MachineService) error
		// wantCalls is what reaches the printer when it is allowed.
		wantCalls []string
	}{
		{"home", func(m *MachineService) error { return m.HomeAxes(context.Background(), "xy") }, []string{"home xy"}},
		{"move", func(m *MachineService) error { return m.MoveAxis(context.Background(), "z", -2.5) }, []string{"move z -2.5"}},
		{"load", func(m *MachineService) error { return m.LoadFilament(context.Background(), 4) }, []string{"canvas", "load canvas 7 tray 3"}},
		{"unload", func(m *MachineService) error { _, err := m.UnloadFilament(context.Background(), 1); return err }, []string{"canvas", "unload canvas 7 tray 0"}},
	}
	for _, c := range commands {
		t.Run(c.name+"/idle: passed on", func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas = pushed(domain.StateIdle, true), fourSpools()
			if err := c.run(newMachine(p)); err != nil {
				t.Fatal(err)
			}
			checkCalls(t, "calls to the printer", p.log.all(), c.wantCalls)
		})
		t.Run(c.name+"/printing: refused", func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas = pushed(domain.StatePrinting, true), fourSpools()
			checkErr(t, c.run(newMachine(p)), domain.ErrBusy, printingText)
			checkCalls(t, "calls to the printer", p.log.all(), nil)
		})
		t.Run(c.name+"/the printer's error is returned", func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas, p.commandErr = pushed(domain.StateIdle, true), fourSpools(), refused
			checkErr(t, c.run(newMachine(p)), refused, "the printer refused the command: unknown (error_code 9)")
		})
		t.Run(c.name+"/the status cannot be read: not sent", func(t *testing.T) {
			p := newStubPrinter()
			p.canvas, p.statusErr = fourSpools(), domain.ErrConnectionLost
			checkErr(t, c.run(newMachine(p)), domain.ErrConnectionLost, "the printer connection was lost during the request")
			checkCalls(t, "calls to the printer", p.log.all(), []string{"status"})
		})
	}
}

func TestLoadFilament(t *testing.T) {
	for _, tc := range []struct {
		name       string
		printer    func(*stubPrinter)
		spool      int
		wantErr    error
		wantPublic string
		wantCalls  []string
	}{
		{name: "Spool 1", spool: 1, wantCalls: []string{"canvas", "load canvas 7 tray 0"}},
		{name: "Spool 3, although it is empty", spool: 3, wantCalls: []string{"canvas", "load canvas 7 tray 2"}},
		{name: "a spool that does not exist", spool: 5, wantErr: domain.ErrInvalidInput, wantPublic: "Spool 5 does not exist", wantCalls: []string{"canvas"}},
		{name: "spool 0", spool: 0, wantErr: domain.ErrInvalidInput, wantPublic: "Spool 0 does not exist", wantCalls: []string{"canvas"}},
		{name: "no Canvas", printer: func(p *stubPrinter) { p.canvas = nil }, spool: 1,
			wantErr: domain.ErrInvalidInput, wantPublic: "no Canvas is connected", wantCalls: []string{"canvas"}},
		{name: "the listed Canvas is not connected", printer: func(p *stubPrinter) { p.canvas = noCanvas() }, spool: 1,
			wantErr: domain.ErrInvalidInput, wantPublic: "no Canvas is connected", wantCalls: []string{"canvas"}},
		{name: "the Canvas cannot be read", printer: func(p *stubPrinter) { p.canvasErr = domain.ErrConnectionLost }, spool: 1,
			wantErr: domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request", wantCalls: []string{"canvas"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas = pushed(domain.StateIdle, true), fourSpools()
			if tc.printer != nil {
				tc.printer(p)
			}
			checkErr(t, newMachine(p).LoadFilament(context.Background(), tc.spool), tc.wantErr, tc.wantPublic)
			checkCalls(t, "calls to the printer", p.log.all(), tc.wantCalls)
		})
	}
}

func TestUnloadFilament(t *testing.T) {
	// activeOnly is a Canvas with nothing in the toolhead and Spool 4 active.
	activeOnly := func() *domain.CanvasInfo {
		cv := fourSpools()
		cv.CanvasList[0].TrayList[1].Status = 1
		cv.ActiveTrayID = 3
		return cv
	}
	// nothingLoaded is a Canvas with nothing in the toolhead and no active
	// spool.
	nothingLoaded := func() *domain.CanvasInfo {
		cv := activeOnly()
		cv.ActiveTrayID = -1
		return cv
	}
	for _, tc := range []struct {
		name       string
		canvas     *domain.CanvasInfo
		canvasErr  error
		spool      int
		want       int
		wantErr    error
		wantPublic string
		wantCalls  []string
	}{
		{name: "the spool given", canvas: fourSpools(), spool: 4, want: 4, wantCalls: []string{"canvas", "unload canvas 7 tray 3"}},
		{name: "none given: the one in the toolhead", canvas: fourSpools(), want: 2, wantCalls: []string{"canvas", "canvas", "unload canvas 7 tray 1"}},
		{name: "none given, none in the toolhead: the active one", canvas: activeOnly(), want: 4, wantCalls: []string{"canvas", "canvas", "unload canvas 7 tray 3"}},
		{name: "none given, none loaded", canvas: nothingLoaded(),
			wantErr: domain.ErrInvalidInput, wantPublic: "no spool is loaded; give spool", wantCalls: []string{"canvas"}},
		{name: "a spool that does not exist", canvas: fourSpools(), spool: 9,
			wantErr: domain.ErrInvalidInput, wantPublic: "Spool 9 does not exist", wantCalls: []string{"canvas"}},
		{name: "no Canvas", canvas: &domain.CanvasInfo{ActiveTrayID: -1}, spool: 1,
			wantErr: domain.ErrInvalidInput, wantPublic: "no Canvas is connected", wantCalls: []string{"canvas"}},
		{name: "none given, and the Canvas cannot be read", canvasErr: domain.ErrConnectionLost,
			wantErr: domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request", wantCalls: []string{"canvas"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas, p.canvasErr = pushed(domain.StateIdle, true), tc.canvas, tc.canvasErr
			got, err := newMachine(p).UnloadFilament(context.Background(), tc.spool)
			checkErr(t, err, tc.wantErr, tc.wantPublic)
			if got != tc.want {
				t.Errorf("unloaded spool %d, want %d", got, tc.want)
			}
			checkCalls(t, "calls to the printer", p.log.all(), tc.wantCalls)
		})
	}
}

func TestDeleteFiles(t *testing.T) {
	for _, tc := range []struct {
		name       string
		printer    func(*stubPrinter)
		storage    domain.Storage
		files      []string
		wantErr    error
		wantPublic string
		wantCalls  []string
	}{
		{name: "idle", storage: domain.StorageLocal, files: []string{"a.gcode", "b.gcode"},
			wantCalls: []string{"status", `delete local ["a.gcode" "b.gcode"]`}},
		{name: "from the USB disk", storage: domain.StorageUDisk, files: []string{"/jobs/a.gcode"},
			wantCalls: []string{"status", `delete u-disk ["/jobs/a.gcode"]`}},
		{name: "printing another file", storage: domain.StorageLocal, files: []string{"a.gcode"},
			printer:   func(p *stubPrinter) { p.states, p.file = []domain.MachineState{domain.StatePrinting}, "bracket.gcode" },
			wantCalls: []string{"status", `delete local ["a.gcode"]`}},
		{name: "the file being printed", storage: domain.StorageLocal, files: []string{"a.gcode", "bracket.gcode"},
			printer: func(p *stubPrinter) { p.states, p.file = []domain.MachineState{domain.StatePrinting}, "bracket.gcode" },
			wantErr: domain.ErrBusy, wantPublic: "refusing to delete bracket.gcode: it is being printed", wantCalls: []string{"status"}},
		{name: "the file being printed, by its path", storage: domain.StorageLocal, files: []string{"/local/bracket.gcode"},
			printer: func(p *stubPrinter) { p.states, p.file = []domain.MachineState{domain.StatePrinting}, "bracket.gcode" },
			wantErr: domain.ErrBusy, wantPublic: "refusing to delete /local/bracket.gcode: it is being printed", wantCalls: []string{"status"}},
		{name: "the printer names the file by its path", storage: domain.StorageLocal, files: []string{"bracket.gcode"},
			printer: func(p *stubPrinter) {
				p.states, p.file = []domain.MachineState{domain.StatePrinting}, "/local/bracket.gcode"
			},
			wantErr: domain.ErrBusy, wantPublic: "refusing to delete bracket.gcode: it is being printed", wantCalls: []string{"status"}},
		{name: "the last print's file, now idle", storage: domain.StorageLocal, files: []string{"bracket.gcode"},
			printer:   func(p *stubPrinter) { p.file = "bracket.gcode" },
			wantCalls: []string{"status", `delete local ["bracket.gcode"]`}},
		{name: "the status cannot be read: nothing deleted", storage: domain.StorageLocal, files: []string{"a.gcode"},
			printer: func(p *stubPrinter) { p.statusErr = domain.ErrConnectionLost },
			wantErr: domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request", wantCalls: []string{"status"}},
		{name: "the printer's error is returned", storage: domain.StorageLocal, files: []string{"a.gcode"},
			printer: func(p *stubPrinter) { p.commandErr = domain.ErrFileNotFound },
			wantErr: domain.ErrFileNotFound, wantPublic: "the print file is not on the printer",
			wantCalls: []string{"status", `delete local ["a.gcode"]`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			// The pushed status is not what decides: the full one is.
			p.latest = pushed(domain.StateIdle, false)
			if tc.printer != nil {
				tc.printer(p)
			}
			checkErr(t, newMachine(p).DeleteFiles(context.Background(), tc.storage, tc.files), tc.wantErr, tc.wantPublic)
			checkCalls(t, "calls to the printer", p.log.all(), tc.wantCalls)
		})
	}
}

// Loading and unloading filament is refused while a print runs and allowed
// while it is paused, as the printer's own screen allows it.
func TestFilamentChangeWhilePaused(t *testing.T) {
	status := func(state domain.MachineState, sub int) *domain.Status {
		st := pushed(state, true)
		st.MachineStatus.SubStatus = sub
		return st
	}
	for _, tc := range []struct {
		name    string
		latest  *domain.Status
		refused bool
	}{
		{"idle", status(domain.StateIdle, 0), false},
		{"paused", status(domain.StatePrinting, domain.SubPaused), false},
		{"paused by the printer over the filament", status(domain.StatePrinting, domain.SubInterruption), false},
		{"printing", status(domain.StatePrinting, domain.SubPrinting), true},
		{"pausing", status(domain.StatePrinting, domain.SubPausing), true},
		{"resuming", status(domain.StatePrinting, domain.SubResuming), true},
		{"printing, sub-status unknown", status(domain.StatePrinting, 0), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			p.latest, p.canvas = tc.latest, fourSpools()
			m := newMachine(p)
			ctx := context.Background()
			loadErr := m.LoadFilament(ctx, 1)
			_, unloadErr := m.UnloadFilament(ctx, 2)
			if tc.refused {
				checkErr(t, loadErr, domain.ErrBusy, printingText)
				checkErr(t, unloadErr, domain.ErrBusy, printingText)
				checkCalls(t, "calls to the printer", p.log.all(), nil)
				return
			}
			checkErr(t, loadErr, nil, "")
			checkErr(t, unloadErr, nil, "")
			checkCalls(t, "commands", p.log.only("load", "unload"), []string{"load canvas 7 tray 0", "unload canvas 7 tray 1"})
			// Moving the axes stays refused during a print, paused or not.
			if tc.latest.MachineStatus.Status == domain.StatePrinting {
				checkErr(t, m.HomeAxes(ctx, "xyz"), domain.ErrBusy, printingText)
				checkErr(t, m.MoveAxis(ctx, "z", 1), domain.ErrBusy, printingText)
			}
		})
	}
	// Without a pushed status the full status decides.
	p := newStubPrinter()
	p.canvas, p.states = fourSpools(), []domain.MachineState{domain.StatePrinting}
	checkErr(t, newMachine(p).LoadFilament(context.Background(), 1), domain.ErrBusy, printingText)
	p = newStubPrinter()
	p.statusErr = domain.ErrConnectionLost
	checkErr(t, newMachine(p).EnsureFilamentChange(context.Background()), domain.ErrConnectionLost, "the printer connection was lost during the request")
}
