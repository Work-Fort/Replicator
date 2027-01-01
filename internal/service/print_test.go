package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestPlateLayout(t *testing.T) {
	for _, tc := range []struct {
		plate      string
		wantLayout domain.PrintLayout
		wantBed    domain.BedType
		wantErr    string
	}{
		{"", domain.PlateTextured, domain.BedTexturedPEIPlate, ""},
		{"textured", domain.PlateTextured, domain.BedTexturedPEIPlate, ""},
		{"Textured", domain.PlateTextured, domain.BedTexturedPEIPlate, ""},
		{"a", domain.PlateTextured, domain.BedTexturedPEIPlate, ""},
		{"A", domain.PlateTextured, domain.BedTexturedPEIPlate, ""},
		{"smooth", domain.PlateSmooth, domain.BedCoolPlate, ""},
		{"SMOOTH", domain.PlateSmooth, domain.BedCoolPlate, ""},
		{"b", domain.PlateSmooth, domain.BedCoolPlate, ""},
		{"B", domain.PlateSmooth, domain.BedCoolPlate, ""},
		{"x", "", "", `plate "x": want textured or smooth`},
		{"glass", "", "", `plate "glass": want textured or smooth`},
	} {
		t.Run(tc.plate, func(t *testing.T) {
			layout, bed, err := PlateLayout(tc.plate)
			if layout != tc.wantLayout || bed != tc.wantBed {
				t.Errorf("PlateLayout(%q) = %q, %q, want %q, %q", tc.plate, layout, bed, tc.wantLayout, tc.wantBed)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("error %v", err)
				}
				return
			}
			if !errors.Is(err, domain.ErrInvalidInput) || domain.PublicMessage(err) != tc.wantErr {
				t.Errorf("error %v, want invalid input %q", err, tc.wantErr)
			}
		})
	}
}

func TestPlateAndStorageNames(t *testing.T) {
	if got := PlateName(domain.PlateTextured); got != "textured" {
		t.Errorf("PlateName(textured) = %q", got)
	}
	if got := PlateName(domain.PlateSmooth); got != "smooth" {
		t.Errorf("PlateName(smooth) = %q", got)
	}
	if got := StorageName(domain.StorageLocal); got != "local" {
		t.Errorf("StorageName(local) = %q", got)
	}
	if got := StorageName(domain.StorageUDisk); got != "usb" {
		t.Errorf("StorageName(u-disk) = %q", got)
	}
}

func TestWaitIdle(t *testing.T) {
	const P, I = domain.StatePrinting, domain.StateIdle
	lost := domain.ErrConnectionLost
	for _, tc := range []struct {
		name        string
		states      []domain.MachineState
		sub         int
		statusErr   error
		tries       int
		wantErr     error
		wantPublic  string
		wantFetches int
	}{
		{name: "idle at once", states: []domain.MachineState{I}, tries: 10, wantFetches: 1},
		{name: "a completed print counts as idle", states: []domain.MachineState{P}, sub: 2077, tries: 10, wantFetches: 1},
		{name: "idle on the third check", states: []domain.MachineState{P, P, I}, tries: 10, wantFetches: 3},
		{name: "busy on the only check", states: []domain.MachineState{P}, tries: 1,
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (printing " + domain.SubStateName(P, 0) + ")", wantFetches: 1},
		{name: "busy on every check", states: []domain.MachineState{P}, sub: 2075, tries: 4,
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (printing printing)", wantFetches: 4},
		{name: "idle one check too late", states: []domain.MachineState{P, P, I}, tries: 2,
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (printing )", wantFetches: 2},
		{name: "homing is busy", states: []domain.MachineState{domain.StateHoming}, tries: 1,
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (homing )", wantFetches: 1},
		{name: "no tries is one check", states: []domain.MachineState{I}, tries: 0, wantFetches: 1},
		{name: "the status fails", statusErr: lost, tries: 10,
			wantErr: lost, wantPublic: "the printer connection was lost during the request", wantFetches: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			p.states, p.sub, p.statusErr = tc.states, tc.sub, tc.statusErr
			err := newPrints(p).WaitIdle(context.Background(), tc.tries)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				if msg := domain.PublicMessage(err); msg != tc.wantPublic {
					t.Errorf("public message %q, want %q", msg, tc.wantPublic)
				}
			}
			if n := p.statusFetches(); n != tc.wantFetches {
				t.Errorf("%d status fetches, want %d", n, tc.wantFetches)
			}
		})
	}
}

// An upload is let through while the printer is idle or printing, but not
// over the file being printed.
func TestCheckUpload(t *testing.T) {
	const (
		P    = domain.StatePrinting
		name = "bracket.gcode"
		same = "refusing to replace bracket.gcode: it is being printed"
	)
	for _, tc := range []struct {
		name       string
		state      domain.MachineState
		sub        int
		file       string
		wantPublic string // "": let through
	}{
		{name: "idle", state: domain.StateIdle},
		{name: "idle, the file last printed", state: domain.StateIdle, file: name},
		{name: "a completed print, its own file", state: P, sub: domain.SubCompleted, file: name},
		{name: "printing another file", state: P, sub: domain.SubPrinting, file: "lid.gcode"},
		{name: "pausing", state: P, sub: domain.SubPausing, file: "lid.gcode"},
		{name: "paused", state: P, sub: domain.SubPaused, file: "lid.gcode"},
		{name: "interrupted", state: P, sub: domain.SubInterruption, file: "lid.gcode"},
		{name: "resuming", state: P, sub: domain.SubResuming, file: "lid.gcode"},
		{name: "heating before a print", state: P, sub: 1405, file: "lid.gcode"},
		{name: "printing this file", state: P, sub: domain.SubPrinting, file: name, wantPublic: same},
		{name: "paused on this file", state: P, sub: domain.SubPaused, file: name, wantPublic: same},
		{name: "stopping this file", state: P, sub: 2503, file: name, wantPublic: same},
		{name: "this file, named with a directory", state: P, file: "/local/" + name, wantPublic: same},
		{name: "printing an unnamed file", state: P, sub: domain.SubPrinting,
			wantPublic: "refusing to upload bracket.gcode: the printer is printing and does not say which file"},
		{name: "initializing", state: domain.StateInitializing, wantPublic: "printer is busy (initializing )"},
		{name: "homing", state: domain.StateHoming, wantPublic: "printer is busy (homing )"},
		{name: "auto leveling", state: domain.StateAutoLeveling, wantPublic: "printer is busy (auto leveling )"},
		{name: "taking a file", state: domain.StateFileTransferring, sub: 3000,
			wantPublic: "printer is busy (file transferring uploading file)"},
		{name: "updating", state: domain.StateUpdating, wantPublic: "printer is busy (updating )"},
		{name: "emergency stop", state: domain.StateEmergencyStop, wantPublic: "printer is busy (emergency stop )"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			p.states, p.sub, p.file = []domain.MachineState{tc.state}, tc.sub, tc.file
			err := newPrints(p).CheckUpload(context.Background(), name)
			if tc.wantPublic == "" {
				checkErr(t, err, nil, "")
			} else {
				checkErr(t, err, domain.ErrBusy, tc.wantPublic)
			}
			if n := p.statusFetches(); n != 1 {
				t.Errorf("%d status fetches, want 1", n)
			}
		})
	}
}

// The idle check gives up when its context ends between two checks.
func TestWaitIdleCancelled(t *testing.T) {
	p := newStubPrinter()
	p.states = []domain.MachineState{domain.StatePrinting}
	// An hour between checks: only the context can end the wait.
	prints := NewPrintService(PrintConfig{Status: p, BusyInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := prints.WaitIdle(ctx, 10)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if n := p.statusFetches(); n != 1 {
		t.Errorf("%d status fetches, want the first only", n)
	}
}

// The defaults are ElegooSlicer's: 10 checks before a start.
func TestStartBusyChecksDefault(t *testing.T) {
	p := newStubPrinter()
	p.states = []domain.MachineState{domain.StatePrinting}
	prints := NewPrintService(PrintConfig{Status: p, Canvas: p, Files: p, Prints: p, Refill: p, BusyInterval: time.Millisecond})
	_, err := prints.Start(context.Background(), "bracket.gcode", domain.StorageLocal, "", StartOptions{})
	if !errors.Is(err, domain.ErrBusy) {
		t.Fatalf("err %v, want domain.ErrBusy", err)
	}
	if n := p.statusFetches(); n != 10 {
		t.Errorf("%d status fetches, want 10", n)
	}
	if starts := p.started(); len(starts) != 0 {
		t.Errorf("a busy printer was sent %+v", starts)
	}
}

func TestStart(t *testing.T) {
	yes, no := true, false
	twoTools := &domain.FileDetail{Filename: "bracket.gcode", ColorMap: []domain.ColorMapEntry{{T: 2, Name: "PLA"}, {T: 0, Name: "PETG"}}}
	oneTool := &domain.FileDetail{Filename: "bracket.gcode", ColorMap: []domain.ColorMapEntry{{T: 0, Name: "PETG"}}}
	refused := errors.New("replicator: StartPrint: error_code 9")

	for _, tc := range []struct {
		name    string
		printer func(*stubPrinter)
		file    string
		storage domain.Storage
		dir     string
		opts    StartOptions

		wantErr    error  // matched with errors.Is; nil: no error
		wantPublic string // the client's text of the error
		// wantStarts are the StartPrint commands sent.
		wantStarts []domain.PrintConfig
		wantSlots  []SlotAssignment
		wantOut    func(*testing.T, StartedPrint)
		// wantCalls is the journal, if set; noCalls: it must be empty.
		wantCalls []string
		noCalls   bool
	}{
		{
			name:       "no Canvas, no spools: the defaults",
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
			// The Canvas is read because no pushed status says there is none.
			wantCalls: []string{"canvas", `detail local bracket.gcode ""`, "status", "start bracket.gcode"},
		},
		{
			name:       "the pushed status says no Canvas: it is not read",
			printer:    func(p *stubPrinter) { p.latest = pushed(domain.StateIdle, false) },
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
			wantCalls:  []string{`detail local bracket.gcode ""`, "status", "start bracket.gcode"},
		},
		{
			name: "every switch, the smooth plate, the USB disk",
			file: "plate 1.gcode", storage: domain.StorageUDisk, dir: "/jobs",
			printer: func(p *stubPrinter) { p.latest = pushed(domain.StateIdle, false) },
			opts:    StartOptions{Plate: "smooth", AutoLevel: true, Timelapse: true, BedLevelForce: true},
			wantStarts: []domain.PrintConfig{{
				DelayVideo: true, PrinterCheck: true, BedLevelForce: true, PrintLayout: domain.PlateSmooth,
			}},
			wantSlots: []SlotAssignment{},
			wantOut: func(t *testing.T, out StartedPrint) {
				if out.Filename != "plate 1.gcode" || out.Storage != domain.StorageUDisk || out.Layout != domain.PlateSmooth ||
					!out.AutoLevel || !out.Timelapse || !out.BedLevelForce {
					t.Errorf("started %+v", out)
				}
			},
			wantCalls: []string{`detail u-disk plate 1.gcode "/jobs"`, "status", "start plate 1.gcode"},
		},
		{
			name: "spools go to the file's tools in ascending order",
			printer: func(p *stubPrinter) {
				p.latest, p.canvas, p.detail = pushed(domain.StateIdle, true), fourSpools(), twoTools
			},
			opts: StartOptions{Spools: []int{4, 1}},
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured, SlotMap: []domain.SlotMapItem{
				{T: 0, CanvasID: 7, TrayID: 3}, {T: 2, CanvasID: 7, TrayID: 0},
			}}},
			wantSlots: []SlotAssignment{{T: 0, Spool: 4, TrayID: 3, CanvasID: 7}, {T: 2, Spool: 1, TrayID: 0, CanvasID: 7}},
		},
		{
			name: "the file's tools are unknown: spool i goes to tool i",
			printer: func(p *stubPrinter) {
				p.canvas, p.detailErr = fourSpools(), errors.New("replicator: GetFileDetail: error_code 9")
			},
			opts: StartOptions{Spools: []int{2, 1}},
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured, SlotMap: []domain.SlotMapItem{
				{T: 0, CanvasID: 7, TrayID: 1}, {T: 1, CanvasID: 7, TrayID: 0},
			}}},
			wantSlots: []SlotAssignment{{T: 0, Spool: 2, TrayID: 1, CanvasID: 7}, {T: 1, Spool: 1, TrayID: 0, CanvasID: 7}},
		},
		{
			name:    "a Canvas is connected and no spools are given",
			printer: func(p *stubPrinter) { p.latest, p.canvas = pushed(domain.StateIdle, true), fourSpools() },
			wantErr: domain.ErrInvalidInput, wantPublic: "a Canvas is connected: give spools, one per filament the file uses (see get_spools)",
		},
		{
			name:       "the printer lists a Canvas that is not connected: single-material, no slot map",
			printer:    func(p *stubPrinter) { p.canvas, p.detail = noCanvas(), oneTool },
			opts:       StartOptions{Timelapse: true, AutoRefill: &yes},
			wantStarts: []domain.PrintConfig{{DelayVideo: true, PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
			// Auto-refill is not sent without a connected Canvas.
			wantCalls: []string{"canvas", `detail local bracket.gcode ""`, "status", "start bracket.gcode"},
		},
		{
			name:    "spools, and the listed Canvas is not connected",
			printer: func(p *stubPrinter) { p.canvas, p.detail = noCanvas(), oneTool },
			opts:    StartOptions{Spools: []int{1}},
			wantErr: domain.ErrInvalidInput, wantPublic: "spools were given but no Canvas is connected",
		},
		{
			name: "the pushed status says a Canvas, and it cannot be read: not started",
			printer: func(p *stubPrinter) {
				p.latest, p.canvasErr = pushed(domain.StateIdle, true), domain.ErrConnectionLost
			},
			wantErr: domain.ErrConnectionLost, wantPublic: "reading Canvas status: the printer connection was lost during the request",
		},
		{
			name:    "spools without a Canvas",
			opts:    StartOptions{Spools: []int{1}},
			wantErr: domain.ErrInvalidInput, wantPublic: "spools were given but no Canvas is connected",
		},
		{
			name:    "spools, and the Canvas cannot be read",
			printer: func(p *stubPrinter) { p.canvasErr = domain.ErrConnectionLost },
			opts:    StartOptions{Spools: []int{1}},
			wantErr: domain.ErrConnectionLost, wantPublic: "reading Canvas status: the printer connection was lost during the request",
		},
		{
			name:       "no spools, and the Canvas cannot be read: started without",
			printer:    func(p *stubPrinter) { p.canvasErr = domain.ErrConnectionLost },
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
		},
		{
			name:    "fewer spools than the file's filaments",
			printer: func(p *stubPrinter) { p.canvas, p.detail = fourSpools(), twoTools },
			opts:    StartOptions{Spools: []int{1}},
			wantErr: domain.ErrInvalidInput, wantPublic: "the file uses 2 filament(s) (tools [0 2]) but 1 spool(s) were given",
		},
		{
			name:    "a spool that does not exist",
			printer: func(p *stubPrinter) { p.canvas, p.detail = fourSpools(), oneTool },
			opts:    StartOptions{Spools: []int{5}},
			wantErr: domain.ErrInvalidInput, wantPublic: "spool 5 does not exist (Spools 1-4)",
		},
		{
			name:    "spool 0",
			printer: func(p *stubPrinter) { p.canvas, p.detail = fourSpools(), oneTool },
			opts:    StartOptions{Spools: []int{0}},
			wantErr: domain.ErrInvalidInput, wantPublic: "spool 0 does not exist (Spools 1-4)",
		},
		{
			name:    "an empty spool",
			printer: func(p *stubPrinter) { p.canvas, p.detail = fourSpools(), oneTool },
			opts:    StartOptions{Spools: []int{3}},
			wantErr: domain.ErrInvalidInput, wantPublic: "Spool 3 is empty",
		},
		{
			name:    "the file is not on the printer",
			printer: func(p *stubPrinter) { p.detailErr = errors.Join(errors.New("error_code 1011"), domain.ErrFileNotFound) },
			file:    "none.gcode",
			wantErr: domain.ErrFileNotFound, wantPublic: "none.gcode is not on the printer (local storage)",
		},
		{
			name:    "the file is not on the USB disk",
			printer: func(p *stubPrinter) { p.detailErr = domain.ErrFileNotFound },
			file:    "none.gcode", storage: domain.StorageUDisk,
			wantErr: domain.ErrFileNotFound, wantPublic: "none.gcode is not on the printer (usb storage)",
		},
		{
			name:    "a bad plate: the printer is not asked anything",
			opts:    StartOptions{Plate: "x"},
			wantErr: domain.ErrInvalidInput, wantPublic: `plate "x": want textured or smooth`,
			noCalls: true,
		},
		{
			name: "busy: not started",
			printer: func(p *stubPrinter) {
				p.latest, p.states, p.sub = pushed(domain.StatePrinting, false), []domain.MachineState{domain.StatePrinting}, 2075
			},
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (printing printing)",
			wantSlots: []SlotAssignment{},
			wantCalls: []string{`detail local bracket.gcode ""`, "status", "status", "status"},
		},
		{
			name:    "the status fails: not started",
			printer: func(p *stubPrinter) { p.statusErr = domain.ErrConnectionLost },
			wantErr: domain.ErrConnectionLost, wantPublic: "the printer connection was lost during the request",
			wantSlots: []SlotAssignment{},
		},
		{
			name: "auto-refill is set before the start",
			printer: func(p *stubPrinter) {
				p.latest, p.canvas, p.detail = pushed(domain.StateIdle, true), fourSpools(), oneTool
			},
			opts:       StartOptions{Spools: []int{1}, AutoRefill: &yes},
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured, SlotMap: []domain.SlotMapItem{{T: 0, CanvasID: 7, TrayID: 0}}}},
			wantSlots:  []SlotAssignment{{T: 0, Spool: 1, TrayID: 0, CanvasID: 7}},
			wantOut: func(t *testing.T, out StartedPrint) {
				if out.AutoRefill == nil || !*out.AutoRefill {
					t.Errorf("AutoRefill %v, want true", out.AutoRefill)
				}
			},
			wantCalls: []string{"canvas", `detail local bracket.gcode ""`, "status", "refill true", "start bracket.gcode"},
		},
		{
			name: "auto-refill off",
			printer: func(p *stubPrinter) {
				p.latest, p.canvas, p.detail = pushed(domain.StateIdle, true), fourSpools(), oneTool
			},
			opts:       StartOptions{Spools: []int{1}, AutoRefill: &no},
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured, SlotMap: []domain.SlotMapItem{{T: 0, CanvasID: 7, TrayID: 0}}}},
			wantSlots:  []SlotAssignment{{T: 0, Spool: 1, TrayID: 0, CanvasID: 7}},
			wantCalls:  []string{"canvas", `detail local bracket.gcode ""`, "status", "refill false", "start bracket.gcode"},
		},
		{
			name:       "auto-refill without a Canvas is not sent",
			opts:       StartOptions{AutoRefill: &yes},
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
			wantCalls:  []string{"canvas", `detail local bracket.gcode ""`, "status", "start bracket.gcode"},
		},
		{
			name: "auto-refill fails: not started",
			printer: func(p *stubPrinter) {
				p.canvas, p.detail, p.refillErr = fourSpools(), oneTool, domain.ErrConnectionLost
			},
			opts:    StartOptions{Spools: []int{1}, AutoRefill: &yes},
			wantErr: domain.ErrConnectionLost, wantPublic: "setting auto-refill: the printer connection was lost during the request",
			wantSlots: []SlotAssignment{{T: 0, Spool: 1, TrayID: 0, CanvasID: 7}},
		},
		{
			// A regression guard: this used to be retried with bedlevel_force,
			// which the caller had not asked for.
			name:    "no bed mesh, leveling asked for: fails closed, one start and no forced leveling",
			printer: func(p *stubPrinter) { p.startErrs = []error{domain.ErrBedMeshMissing} },
			opts:    StartOptions{AutoLevel: true},
			wantErr: domain.ErrBedMeshMissing, wantPublic: "the printer has no bed mesh; start the print with auto-leveling",
			wantStarts: []domain.PrintConfig{{PrinterCheck: true, PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
			wantOut: func(t *testing.T, out StartedPrint) {
				if out.BedLevelForce {
					t.Errorf("started %+v: the options were changed", out)
				}
			},
		},
		{
			name:    "no bed mesh, no leveling asked for: no retry",
			printer: func(p *stubPrinter) { p.startErrs = []error{domain.ErrBedMeshMissing} },
			wantErr: domain.ErrBedMeshMissing, wantPublic: "the printer has no bed mesh; start the print with auto-leveling",
			wantStarts: []domain.PrintConfig{{PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
		},
		{
			name:    "no bed mesh although leveling was forced: no retry",
			printer: func(p *stubPrinter) { p.startErrs = []error{domain.ErrBedMeshMissing} },
			opts:    StartOptions{AutoLevel: true, BedLevelForce: true},
			wantErr: domain.ErrBedMeshMissing, wantPublic: "the printer has no bed mesh; start the print with auto-leveling",
			wantStarts: []domain.PrintConfig{{PrinterCheck: true, BedLevelForce: true, PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
		},
		{
			name:    "the printer refuses the start",
			printer: func(p *stubPrinter) { p.startErrs = []error{refused} },
			opts:    StartOptions{AutoLevel: true},
			wantErr: refused, wantPublic: domain.InternalMessage,
			wantStarts: []domain.PrintConfig{{PrinterCheck: true, PrintLayout: domain.PlateTextured}},
			wantSlots:  []SlotAssignment{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubPrinter()
			if tc.printer != nil {
				tc.printer(p)
			}
			file, storage := tc.file, tc.storage
			if file == "" {
				file = "bracket.gcode"
			}
			if storage == "" {
				storage = domain.StorageLocal
			}
			// Three idle checks before a start, to tell them from one.
			prints := NewPrintService(PrintConfig{Status: p, Canvas: p, Files: p, Prints: p, Refill: p, BusyChecks: 3, BusyInterval: time.Millisecond})

			out, err := prints.Start(context.Background(), file, storage, tc.dir, tc.opts)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				if msg := domain.PublicMessage(err); msg != tc.wantPublic {
					t.Errorf("public message %q, want %q", msg, tc.wantPublic)
				}
			}

			var wantStarts []domain.StartPrintParams
			for _, cfg := range tc.wantStarts {
				wantStarts = append(wantStarts, domain.StartPrintParams{Filename: file, Storage: storage, Config: cfg})
			}
			if got := p.started(); !reflect.DeepEqual(got, wantStarts) {
				t.Errorf("StartPrint commands\n got %+v\nwant %+v", got, wantStarts)
			}
			if !reflect.DeepEqual(out.Slots, tc.wantSlots) {
				t.Errorf("slots %+v, want %+v", out.Slots, tc.wantSlots)
			}
			if tc.wantOut != nil {
				tc.wantOut(t, out)
			}
			if tc.wantCalls != nil || tc.noCalls {
				checkCalls(t, "calls to the printer", p.log.all(), tc.wantCalls)
			}
		})
	}
}
