package service

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// jobFixture is a JobService over stubs that share one journal.
type jobFixture struct {
	printer *stubPrinter
	slicer  *stubSlicer
	presets *stubPresets
	local   *stubLocal
	jobs    *JobService
}

// gcodePath is where the stub slicer says it wrote the G-code.
const gcodePath = "/work/out/plate_1.gcode"

// newJobFixture returns a JobService for an idle printer without a Canvas,
// a slicer that writes gcodePath and the catalog's filament presets.
func newJobFixture() *jobFixture {
	p := newStubPrinter()
	p.uploadSteps = [][2]int64{{50, 100}, {100, 100}}
	f := &jobFixture{
		printer: p,
		slicer:  &stubSlicer{log: p.log, result: &domain.SliceResult{OutputDir: "/work/out", GCodePath: gcodePath, Layers: 50}},
		presets: &stubPresets{log: p.log, presets: filamentPresets},
		local:   &stubLocal{sizes: map[string]int64{gcodePath: 100}, err: domain.Invalidf("file does not exist or is unreadable")},
	}
	f.jobs = NewJobService(JobConfig{Prints: newPrints(p), Canvas: p, Uploads: p, Slicer: f.slicer, Presets: f.presets, Local: f.local})
	return f
}

func TestFilamentsForSpools(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fixture     func(*jobFixture)
		printer     string
		spools      []int
		want        []string
		wantErr     error
		wantPublic  string
		wantPresets string // the preset request, if one is expected
	}{
		{
			name:        "one preset per spool, in the order given",
			fixture:     func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spools:      []int{2, 1},
			want:        []string{"Elegoo PLA+ @ECC2", "Elegoo PETG @ECC2"},
			wantPresets: "presets filament for " + domain.DefaultPrinterPreset,
		},
		{
			name:    "for the printer preset given",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			printer: "Elegoo Centauri Carbon 2 0.6 nozzle", spools: []int{1},
			want:        []string{"Elegoo PETG @ECC2"},
			wantPresets: "presets filament for Elegoo Centauri Carbon 2 0.6 nozzle",
		},
		{
			name:    "no Canvas",
			spools:  []int{1},
			wantErr: domain.ErrInvalidInput, wantPublic: "spools were given but no Canvas is connected",
		},
		{
			name:    "the listed Canvas is not connected",
			fixture: func(f *jobFixture) { f.printer.canvas = noCanvas() },
			spools:  []int{1},
			wantErr: domain.ErrInvalidInput, wantPublic: "spools were given but no Canvas is connected",
		},
		{
			name:    "the Canvas cannot be read",
			fixture: func(f *jobFixture) { f.printer.canvasErr = domain.ErrConnectionLost },
			spools:  []int{1},
			wantErr: domain.ErrConnectionLost, wantPublic: "reading Canvas status: the printer connection was lost during the request",
		},
		{
			name: "the presets cannot be listed",
			fixture: func(f *jobFixture) {
				f.printer.canvas, f.presets.err = fourSpools(), domain.Unavailablef("ElegooSlicer is not installed on this machine")
			},
			spools:  []int{1},
			wantErr: domain.ErrUnavailable, wantPublic: "ElegooSlicer is not installed on this machine",
			wantPresets: "presets filament for " + domain.DefaultPrinterPreset,
		},
		{
			name:    "an empty spool",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spools:  []int{1, 3},
			wantErr: domain.ErrInvalidInput, wantPublic: "Spool 3 is empty or missing",
			wantPresets: "presets filament for " + domain.DefaultPrinterPreset,
		},
		{
			name:    "a spool that does not exist",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spools:  []int{5},
			wantErr: domain.ErrInvalidInput, wantPublic: "Spool 5 is empty or missing",
			wantPresets: "presets filament for " + domain.DefaultPrinterPreset,
		},
		{
			name:    "a filament no preset matches",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spools:  []int{4},
			wantErr: domain.ErrInvalidInput, wantPublic: "no filament preset matches Spool 4 (TPU Flex); pass filaments explicitly",
			wantPresets: "presets filament for " + domain.DefaultPrinterPreset,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJobFixture()
			if tc.fixture != nil {
				tc.fixture(f)
			}
			got, err := f.jobs.FilamentsForSpools(context.Background(), tc.printer, tc.spools)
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
			if !slices.Equal(got, tc.want) {
				t.Errorf("filaments %q, want %q", got, tc.want)
			}
			var wantAsked []string
			if tc.wantPresets != "" {
				wantAsked = []string{tc.wantPresets}
			}
			checkCalls(t, "preset requests", f.printer.log.only("presets"), wantAsked)
		})
	}
}

// eventLog records the stages PrintFile reports, in order.
type eventLog struct{ events []string }

func (l *eventLog) hooks(j *journal) PrintFileEvents {
	add := func(e string) {
		l.events = append(l.events, e)
		j.add("event %s", e)
	}
	return PrintFileEvents{
		Slicing: func() { add("slicing") },
		Uploading: func(name string, sent, size int64) {
			if sent == size {
				add("uploaded " + name)
			} else {
				add("uploading " + name)
			}
		},
		Starting: func() { add("starting") },
		Printing: func() { add("printing") },
	}
}

func TestPrintFile(t *testing.T) {
	const model = "/work/models/bracket.stl"
	yes := true
	sliceFailed := &domain.Error{Kind: domain.ErrRejected, Msg: "slicing failed: an object is outside the plate"}
	uploadRefused := errors.New("replicator: upload: HTTP 500")
	startRefused := errors.New("replicator: StartPrint: error_code 9")

	// The whole flow of a print without a Canvas, call by call.
	happyCalls := []string{
		"status",        // idle, before slicing
		"canvas",        // no spools given: is there a Canvas?
		"event slicing", // then the slice
		"slice",
		"status", // idle, before the upload
		"upload " + gcodePath + " as bracket.gcode",
		"event uploading bracket.gcode",
		"event uploaded bracket.gcode",
		"event starting",
		"canvas",
		`detail local bracket.gcode ""`,
		"status", // idle, before the start
		"start bracket.gcode",
		"event printing",
	}

	for _, tc := range []struct {
		name    string
		fixture func(*jobFixture)
		spec    SliceSpec
		opts    StartOptions

		wantErr    error
		wantPublic string
		wantCalls  []string // the whole journal, if set
		wantEvents []string
		// wantSlice checks the slicer's request; nil: the slicer must not
		// have run.
		wantSlice    func(*testing.T, domain.SliceRequest)
		wantUploads  []upload
		wantStarted  bool
		wantUploaded string
		wantResult   func(*testing.T, PrintFileResult)
	}{
		{
			name: "slice, upload, start", spec: SliceSpec{Models: []string{model}},
			wantCalls:  happyCalls,
			wantEvents: []string{"slicing", "uploading bracket.gcode", "uploaded bracket.gcode", "starting", "printing"},
			wantSlice: func(t *testing.T, req domain.SliceRequest) {
				if !slices.Equal(req.Models, []string{model}) || req.BedType != domain.BedTexturedPEIPlate || len(req.Filaments) != 0 {
					t.Errorf("slice request %+v", req)
				}
			},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
			wantResult: func(t *testing.T, r PrintFileResult) {
				if r.Slice == nil || r.Slice.GCodePath != gcodePath || r.Start.Filename != "bracket.gcode" ||
					r.Start.Storage != domain.StorageLocal || r.Start.Layout != domain.PlateTextured {
					t.Errorf("result %+v", r)
				}
			},
		},
		{
			name: "the plate sets the slicer's bed type; the spec's is ignored",
			spec: SliceSpec{Models: []string{model}, BedType: "Textured PEI Plate"},
			opts: StartOptions{Plate: "smooth", AutoLevel: true, Timelapse: true},
			wantSlice: func(t *testing.T, req domain.SliceRequest) {
				if req.BedType != domain.BedCoolPlate {
					t.Errorf("bed type %q, want %q", req.BedType, domain.BedCoolPlate)
				}
			},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
			wantResult: func(t *testing.T, r PrintFileResult) {
				if r.Start.Layout != domain.PlateSmooth || !r.Start.AutoLevel || !r.Start.Timelapse {
					t.Errorf("start %+v, want the smooth plate with leveling and a time-lapse", r.Start)
				}
			},
		},
		{
			name: "a name without the extension gets it", spec: SliceSpec{Models: []string{model}, Name: "plate 1"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "plate 1.gcode"}}, wantStarted: true, wantUploaded: "plate 1.gcode",
		},
		{
			name: "a name with the extension keeps it", spec: SliceSpec{Models: []string{model}, Name: "plate 1.gcode"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "plate 1.gcode"}}, wantStarted: true, wantUploaded: "plate 1.gcode",
		},
		{
			name:    "filament presets are matched to the spools",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spec:    SliceSpec{Models: []string{model}},
			opts:    StartOptions{Spools: []int{2, 1}, AutoRefill: &yes},
			wantSlice: func(t *testing.T, req domain.SliceRequest) {
				if want := []string{"Elegoo PLA+ @ECC2", "Elegoo PETG @ECC2"}; !slices.Equal(req.Filaments, want) {
					t.Errorf("filaments %q, want %q", req.Filaments, want)
				}
			},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
			wantResult: func(t *testing.T, r PrintFileResult) {
				want := []SlotAssignment{{T: 0, Spool: 2, TrayID: 1, CanvasID: 7}, {T: 1, Spool: 1, TrayID: 0, CanvasID: 7}}
				if !reflect.DeepEqual(r.Start.Slots, want) {
					t.Errorf("slots %+v, want %+v", r.Start.Slots, want)
				}
			},
		},
		{
			name:    "filaments given are kept",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spec:    SliceSpec{Models: []string{model}, Filaments: []string{"My PETG"}},
			opts:    StartOptions{Spools: []int{1}},
			wantSlice: func(t *testing.T, req domain.SliceRequest) {
				if !slices.Equal(req.Filaments, []string{"My PETG"}) {
					t.Errorf("filaments %q, want the one given", req.Filaments)
				}
			},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
		},
		{
			name:    "more filaments than spools",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spec:    SliceSpec{Models: []string{model}, Filaments: []string{"My PETG", "Elegoo PLA @ECC2"}},
			opts:    StartOptions{Spools: []int{1}},
			wantErr: domain.ErrInvalidInput, wantPublic: "2 filaments but 1 spools: give one spool per filament",
		},
		{
			name:    "a Canvas is connected and no spools are given: not sliced",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spec:    SliceSpec{Models: []string{model}},
			wantErr: domain.ErrInvalidInput, wantPublic: "a Canvas is connected: give spools, one per filament (see get_spools)",
			wantCalls: []string{"status", "canvas"},
		},
		{
			name:        "the listed Canvas is not connected and no spools are given: printed single-material",
			fixture:     func(f *jobFixture) { f.printer.canvas = noCanvas() },
			spec:        SliceSpec{Models: []string{model}},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
		},
		{
			name:    "no preset matches a spool: not sliced",
			fixture: func(f *jobFixture) { f.printer.canvas = fourSpools() },
			spec:    SliceSpec{Models: []string{model}},
			opts:    StartOptions{Spools: []int{4}},
			wantErr: domain.ErrInvalidInput, wantPublic: "no filament preset matches Spool 4 (TPU Flex); pass filaments explicitly",
		},
		{
			name: "the printer is busy: not sliced",
			fixture: func(f *jobFixture) {
				f.printer.states = []domain.MachineState{domain.StatePrinting}
				f.printer.sub = 2075
			},
			spec:    SliceSpec{Models: []string{model}},
			wantErr: domain.ErrBusy, wantPublic: "printer is busy (printing printing)",
			wantCalls: []string{"status"},
		},
		{
			name: "a bad plate: nothing is asked", spec: SliceSpec{Models: []string{model}}, opts: StartOptions{Plate: "x"},
			wantErr: domain.ErrInvalidInput, wantPublic: `plate "x": want textured or smooth`,
			wantCalls: []string{},
		},
		{
			name: "no models: nothing is asked", spec: SliceSpec{},
			wantErr: domain.ErrInvalidInput, wantPublic: "models: at least one model file is required",
			wantCalls: []string{},
		},
		{
			name: "a relative model path: nothing is asked", spec: SliceSpec{Models: []string{"bracket.stl"}},
			wantErr: domain.ErrInvalidInput, wantPublic: `model path "bracket.stl" must be absolute`,
			wantCalls: []string{},
		},
		{
			name:    "slicing fails: nothing is uploaded",
			fixture: func(f *jobFixture) { f.slicer.err = sliceFailed },
			spec:    SliceSpec{Models: []string{model}},
			wantErr: sliceFailed, wantPublic: "slicing failed: an object is outside the plate",
			wantCalls:  []string{"status", "canvas", "event slicing", "slice"},
			wantEvents: []string{"slicing"},
			wantSlice:  func(*testing.T, domain.SliceRequest) {},
		},
		{
			name:    "the upload fails, with nothing to tell the client",
			fixture: func(f *jobFixture) { f.printer.uploadSteps, f.printer.uploadErr = nil, uploadRefused },
			spec:    SliceSpec{Models: []string{model}},
			wantErr: uploadRefused, wantPublic: "sliced to " + gcodePath + ", but the upload failed",
			wantEvents:  []string{"slicing"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}},
			wantResult: func(t *testing.T, r PrintFileResult) {
				if r.Slice == nil || r.Slice.GCodePath != gcodePath {
					t.Errorf("result %+v, want the slice the upload failed for", r)
				}
			},
		},
		{
			name: "the upload fails, with a reason",
			fixture: func(f *jobFixture) {
				f.printer.uploadSteps, f.printer.uploadErr = [][2]int64{{50, 100}}, domain.ErrConnectionLost
			},
			spec:        SliceSpec{Models: []string{model}},
			wantErr:     domain.ErrConnectionLost,
			wantPublic:  "sliced to " + gcodePath + ", but the upload failed: the printer connection was lost during the request",
			wantEvents:  []string{"slicing", "uploading bracket.gcode"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}},
		},
		{
			name: "the printer became busy while slicing: not uploaded",
			fixture: func(f *jobFixture) {
				f.printer.states, f.printer.sub = []domain.MachineState{domain.StateIdle, domain.StatePrinting}, 2075
			},
			spec:    SliceSpec{Models: []string{model}},
			wantErr: domain.ErrBusy, wantPublic: "sliced to " + gcodePath + ", but the upload failed: printer is busy (printing printing)",
			wantEvents: []string{"slicing"},
			wantSlice:  func(*testing.T, domain.SliceRequest) {},
		},
		{
			name:    "the sliced file is gone: not uploaded",
			fixture: func(f *jobFixture) { f.local.sizes = nil },
			spec:    SliceSpec{Models: []string{model}},
			wantErr: domain.ErrInvalidInput, wantPublic: "sliced to " + gcodePath + ", but the upload failed: file does not exist or is unreadable",
			wantEvents: []string{"slicing"},
			wantSlice:  func(*testing.T, domain.SliceRequest) {},
		},
		{
			name:    "the start fails, with nothing to tell the client",
			fixture: func(f *jobFixture) { f.printer.startErrs = []error{startRefused} },
			spec:    SliceSpec{Models: []string{model}},
			wantErr: startRefused, wantPublic: "uploaded bracket.gcode, but starting it failed",
			wantEvents:  []string{"slicing", "uploading bracket.gcode", "uploaded bracket.gcode", "starting"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
		},
		{
			name:        "the start fails, with a reason",
			fixture:     func(f *jobFixture) { f.printer.startErrs = []error{domain.ErrBedMeshMissing} },
			spec:        SliceSpec{Models: []string{model}},
			wantErr:     domain.ErrBedMeshMissing,
			wantPublic:  "uploaded bracket.gcode, but starting it failed: the printer has no bed mesh; start the print with auto-leveling",
			wantEvents:  []string{"slicing", "uploading bracket.gcode", "uploaded bracket.gcode", "starting"},
			wantSlice:   func(*testing.T, domain.SliceRequest) {},
			wantUploads: []upload{{gcodePath, "bracket.gcode"}}, wantStarted: true, wantUploaded: "bracket.gcode",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newJobFixture()
			if tc.fixture != nil {
				tc.fixture(f)
			}
			var events eventLog
			got, err := f.jobs.PrintFile(context.Background(), tc.spec, tc.opts, events.hooks(f.printer.log))
			if tc.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v, want %v", err, tc.wantErr)
				}
				if msg := domain.PublicMessage(err); tc.wantPublic != "" && msg != tc.wantPublic {
					t.Errorf("public message\n got %q\nwant %q", msg, tc.wantPublic)
				}
			}
			if tc.wantCalls != nil {
				checkCalls(t, "calls", f.printer.log.all(), tc.wantCalls)
			}
			if tc.wantEvents != nil || tc.wantErr != nil {
				checkCalls(t, "events", events.events, tc.wantEvents)
			}

			requests := f.slicer.asked()
			switch {
			case tc.wantSlice == nil:
				if len(requests) != 0 {
					t.Errorf("the slicer ran: %+v", requests)
				}
			case len(requests) != 1:
				t.Errorf("%d slicer runs, want 1", len(requests))
			default:
				tc.wantSlice(t, requests[0])
			}
			if ups := f.printer.uploads(); !slices.Equal(ups, tc.wantUploads) {
				t.Errorf("uploads %+v, want %+v", ups, tc.wantUploads)
			}
			if started := len(f.printer.started()) > 0; started != tc.wantStarted {
				t.Errorf("start command sent: %v, want %v", started, tc.wantStarted)
			}
			if got.Uploaded != tc.wantUploaded {
				t.Errorf("uploaded %q, want %q", got.Uploaded, tc.wantUploaded)
			}
			if tc.wantResult != nil {
				tc.wantResult(t, got)
			}

			// The order never changes: slice, then upload, then start.
			order := f.printer.log.only("slice", "upload ", "start ")
			for i, prefix := range []string{"slice", "upload ", "start "} {
				if i < len(order) && order[i][:len(prefix)] != prefix {
					t.Errorf("order %q, want slice, upload, start", order)
				}
			}
		})
	}
}

// PrintFile works without any event hook.
func TestPrintFileWithoutEvents(t *testing.T) {
	f := newJobFixture()
	got, err := f.jobs.PrintFile(context.Background(), SliceSpec{Models: []string{"/work/models/bracket.stl"}}, StartOptions{}, PrintFileEvents{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Uploaded != "bracket.gcode" || len(f.printer.started()) != 1 {
		t.Errorf("result %+v after %d starts", got, len(f.printer.started()))
	}
}

// A brim the slicer does not know is refused before anything is asked of
// the printer or the slicer.
func TestPrintFileBadBrim(t *testing.T) {
	f := newJobFixture()
	_, err := f.jobs.PrintFile(context.Background(), SliceSpec{Models: []string{"/work/models/bracket.stl"}, Brim: "huge"}, StartOptions{}, PrintFileEvents{})
	if err == nil {
		t.Fatal("a brim type nobody knows was accepted")
	}
	checkCalls(t, "calls", f.printer.log.all(), nil)
}
