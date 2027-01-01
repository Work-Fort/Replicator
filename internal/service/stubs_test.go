package service

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// journal is the calls of several stubs in the order they were made.
type journal struct {
	mu    sync.Mutex
	calls []string
}

func (j *journal) add(format string, args ...any) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls = append(j.calls, fmt.Sprintf(format, args...))
}

func (j *journal) all() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.calls...)
}

// only returns the journal's calls that start with one of the prefixes.
func (j *journal) only(prefixes ...string) []string {
	var out []string
	for _, c := range j.all() {
		for _, p := range prefixes {
			if strings.HasPrefix(c, p) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// checkCalls compares calls made with the calls wanted.
func checkCalls(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s\n got %q\nwant %q", what, got, want)
	}
}

// stubPrinter is the printer's ports as stubs: each answers with a fixed
// value or error and writes its call to the journal.
type stubPrinter struct {
	log *journal

	// states are the machine states of the successive full status fetches;
	// the last one repeats. None: idle.
	states []domain.MachineState
	// sub and file are the sub-state and the file being printed, in every
	// full status.
	sub       int
	file      string
	statusErr error
	// latest is the pushed status; nil for none.
	latest *domain.Status

	canvas    *domain.CanvasInfo
	canvasErr error
	detail    *domain.FileDetail
	detailErr error
	// startErrs are the answers of the StartPrint calls, in order; nil once
	// they are used up.
	startErrs []error
	refillErr error
	// uploadSteps is the progress an upload reports; uploadErr ends it.
	uploadSteps [][2]int64
	uploadErr   error
	commandErr  error // of the machine, filament and delete commands

	mu       sync.Mutex
	fetches  int
	starts   []domain.StartPrintParams
	uploaded []upload
}

// upload is one UploadFile call.
type upload struct{ path, name string }

func (p *stubPrinter) Status(context.Context) (*domain.Status, error) {
	p.log.add("status")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fetches++
	if p.statusErr != nil {
		return nil, p.statusErr
	}
	state := domain.StateIdle
	if n := len(p.states); n > 0 {
		state = p.states[min(p.fetches, n)-1]
	}
	st := &domain.Status{MachineStatus: domain.MachineStatus{Status: state, SubStatus: p.sub}}
	st.PrintStatus.Filename = p.file
	return st, nil
}

func (p *stubPrinter) LatestStatus(context.Context) *domain.Status { return p.latest }

func (p *stubPrinter) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	p.log.add("canvas")
	if p.canvasErr != nil {
		return nil, p.canvasErr
	}
	if p.canvas == nil {
		return &domain.CanvasInfo{ActiveTrayID: -1}, nil
	}
	return p.canvas, nil
}

func (p *stubPrinter) FileDetail(_ context.Context, storage domain.Storage, name, dir string) (*domain.FileDetail, error) {
	p.log.add("detail %s %s %q", storage, name, dir)
	if p.detailErr != nil {
		return nil, p.detailErr
	}
	if p.detail == nil {
		return &domain.FileDetail{Filename: name}, nil
	}
	return p.detail, nil
}

func (p *stubPrinter) StartPrint(_ context.Context, params domain.StartPrintParams) error {
	p.log.add("start %s", params.Filename)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.starts = append(p.starts, params)
	if n := len(p.starts); n <= len(p.startErrs) {
		return p.startErrs[n-1]
	}
	return nil
}

func (p *stubPrinter) SetAutoRefill(_ context.Context, enable bool) error {
	p.log.add("refill %v", enable)
	return p.refillErr
}

func (p *stubPrinter) UploadFile(_ context.Context, path, name string, opts *domain.UploadOptions) error {
	p.log.add("upload %s as %s", path, name)
	p.mu.Lock()
	p.uploaded = append(p.uploaded, upload{path, name})
	p.mu.Unlock()
	if opts != nil && opts.Progress != nil {
		for _, s := range p.uploadSteps {
			opts.Progress(s[0], s[1])
		}
	}
	return p.uploadErr
}

func (p *stubPrinter) DeleteFiles(_ context.Context, storage domain.Storage, paths []string) error {
	p.log.add("delete %s %q", storage, paths)
	return p.commandErr
}

func (p *stubPrinter) SetTemperature(context.Context, domain.TemperatureParams) error { return nil }
func (p *stubPrinter) SetFans(context.Context, domain.FanParams) error                { return nil }
func (p *stubPrinter) SetLight(context.Context, bool) error                           { return nil }
func (p *stubPrinter) SetSpeedMode(context.Context, domain.SpeedMode) error           { return nil }

func (p *stubPrinter) HomeAxes(_ context.Context, axes string) error {
	p.log.add("home %s", axes)
	return p.commandErr
}

func (p *stubPrinter) MoveAxis(_ context.Context, axis string, distance float64) error {
	p.log.add("move %s %g", axis, distance)
	return p.commandErr
}

func (p *stubPrinter) LoadFilament(_ context.Context, canvasID, trayID int) error {
	p.log.add("load canvas %d tray %d", canvasID, trayID)
	return p.commandErr
}

func (p *stubPrinter) UnloadFilament(_ context.Context, canvasID, trayID int) error {
	p.log.add("unload canvas %d tray %d", canvasID, trayID)
	return p.commandErr
}

func (p *stubPrinter) statusFetches() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetches
}

func (p *stubPrinter) started() []domain.StartPrintParams {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]domain.StartPrintParams(nil), p.starts...)
}

func (p *stubPrinter) uploads() []upload {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]upload(nil), p.uploaded...)
}

// newStubPrinter returns an idle printer without a Canvas that writes to a
// new journal.
func newStubPrinter() *stubPrinter { return &stubPrinter{log: &journal{}} }

// newPrints returns the PrintService over p's ports, with no pause between
// its idle checks.
func newPrints(p *stubPrinter) *PrintService {
	return NewPrintService(PrintConfig{Status: p, Canvas: p, Files: p, Prints: p, Refill: p, BusyInterval: time.Millisecond})
}

// pushed is a pushed status in state, with or without a Canvas.
func pushed(state domain.MachineState, canvas bool) *domain.Status {
	st := &domain.Status{MachineStatus: domain.MachineStatus{Status: state}}
	if canvas {
		st.ExternalDevice.CanvasType = "1"
	}
	return st
}

// noCanvas is the Canvas status of a printer with no Canvas attached, as
// the printer answers it: one Canvas, connected 0, four empty trays.
func noCanvas() *domain.CanvasInfo {
	return &domain.CanvasInfo{
		ActiveTrayID: -1, AutoRefill: true,
		CanvasList: []domain.Canvas{{CanvasID: 0, Connected: 0, TrayList: []domain.Tray{{}, {}, {}, {}}}},
	}
}

// fourSpools is a Canvas with Spools 1, 2 and 4 holding filament (Spool 2
// loaded into the toolhead) and Spool 3 empty.
func fourSpools() *domain.CanvasInfo {
	return &domain.CanvasInfo{
		ActiveCanvasID: 7, ActiveTrayID: 1, AutoRefill: false,
		CanvasList: []domain.Canvas{{CanvasID: 7, Connected: 1, TrayList: []domain.Tray{
			{TrayID: 0, Brand: "ELEGOO", FilamentType: "PETG", FilamentName: "PETG", Status: 1},
			{TrayID: 1, Brand: "ELEGOO", FilamentType: "PLA", FilamentName: "PLA+", Status: 2},
			{TrayID: 2, Status: 0},
			{TrayID: 3, Brand: "Other", FilamentType: "TPU", FilamentName: "Flex", Status: 1},
		}}},
	}
}

// stubSlicer is the slicer on this host: it records the requests and
// answers with a fixed result or error.
type stubSlicer struct {
	log    *journal
	result *domain.SliceResult
	err    error

	mu       sync.Mutex
	requests []domain.SliceRequest
}

func (s *stubSlicer) Slice(_ context.Context, req domain.SliceRequest) (*domain.SliceResult, error) {
	s.log.add("slice")
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	return s.result, nil
}

func (s *stubSlicer) asked() []domain.SliceRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.SliceRequest(nil), s.requests...)
}

// stubPresets is the slicer's preset list: the same filaments for every
// printer, or an error. It records what it was asked for.
type stubPresets struct {
	log     *journal
	presets []domain.PresetInfo
	err     error
}

func (s *stubPresets) ListPresets(_ context.Context, kind domain.PresetKind, printer string) ([]domain.PresetInfo, error) {
	s.log.add("presets %s for %s", kind, printer)
	if s.err != nil {
		return nil, s.err
	}
	return s.presets, nil
}

// stubSpooler is a domain.Spooler that keeps the stream in memory under a
// made-up path and counts the removals.
type stubSpooler struct {
	log *journal
	err error

	mu      sync.Mutex
	kept    []byte
	removed int
}

// spoolPath is where stubSpooler says it keeps the file.
const spoolPath = "/var/spool/replicator/upload-1"

func (s *stubSpooler) Spool(_ context.Context, r io.Reader) (string, int64, func(), error) {
	s.log.add("spool")
	if s.err != nil {
		return "", 0, nil, s.err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return "", 0, nil, err
	}
	s.mu.Lock()
	s.kept = b
	s.mu.Unlock()
	return spoolPath, int64(len(b)), func() {
		s.log.add("remove")
		s.mu.Lock()
		s.removed++
		s.mu.Unlock()
	}, nil
}

func (s *stubSpooler) removals() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removed
}
