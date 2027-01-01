package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// PrintConfig configures a PrintService. Every port is required. They are
// the printer's side only, so the service runs the same in the daemon (over
// the printer connection) and in a client (over the daemon's API).
type PrintConfig struct {
	Status domain.StatusReader
	Canvas domain.CanvasReader
	Files  domain.FileDetailReader
	Prints domain.PrintStarter
	Refill domain.AutoRefillSetter

	// BusyChecks and BusyInterval control the idle check before a print
	// starts. ElegooSlicer checks up to 10 times, 1 s apart
	// (ElegooLink::sendPrintTask); those are the defaults.
	BusyChecks   int
	BusyInterval time.Duration
}

// PrintService starts prints the way ElegooSlicer does and guards the
// commands that must not run during one. ElegooSlicer's behaviour is the
// reference: the busy checks (but see CheckUpload), the start-print
// parameters, the plate mapping, and matching spools to filament presets. It
// departs from it on missing bed-mesh data, which fails the start (see Start).
type PrintService struct {
	cfg PrintConfig
}

// NewPrintService returns a PrintService for cfg.
func NewPrintService(cfg PrintConfig) *PrintService {
	if cfg.BusyChecks == 0 {
		cfg.BusyChecks = 10
	}
	if cfg.BusyInterval == 0 {
		cfg.BusyInterval = time.Second
	}
	return &PrintService{cfg: cfg}
}

// PlateLayout maps the plate name to print_layout and to the slicer bed
// type. ElegooSlicer sends "B" for Cool Plate and "A" otherwise
// (PrintHost.cpp perform_job → params.bedType; elegoo-link convertRequest).
func PlateLayout(plate string) (domain.PrintLayout, domain.BedType, error) {
	switch strings.ToLower(plate) {
	case "", "textured", "a":
		return domain.PlateTextured, domain.BedTexturedPEIPlate, nil
	case "smooth", "b":
		return domain.PlateSmooth, domain.BedCoolPlate, nil
	}
	return "", "", domain.Invalidf("plate %q: want textured or smooth", plate)
}

// PlateName names a print layout: "textured" or "smooth".
func PlateName(l domain.PrintLayout) string {
	if l == domain.PlateSmooth {
		return "smooth"
	}
	return "textured"
}

// StorageName names a storage: "local" or "usb".
func StorageName(s domain.Storage) string {
	if s == domain.StorageUDisk {
		return "usb"
	}
	return "local"
}

// WaitIdle is ElegooLink::isBusy: the printer must be idle, or showing a
// completed print, checked up to tries times.
func (s *PrintService) WaitIdle(ctx context.Context, tries int) error {
	var last *domain.Status
	for i := 0; i < max(tries, 1); i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.cfg.BusyInterval):
			}
		}
		st, err := s.cfg.Status.Status(ctx)
		if err != nil {
			return err
		}
		if notBusy(st) {
			return nil
		}
		last = st
	}
	return busy(last)
}

// CheckUpload decides whether a file may be uploaded as name, with one
// status check. An upload is let through while the printer is idle (or
// showing a completed print) and while it is printing, paused included,
// unless name is the file being printed. A printing printer that does not
// name its file is refused too, as the upload could replace it. Every other
// state is refused as by WaitIdle.
//
// This departs from ElegooSlicer, which refuses an upload unless the printer
// is idle (ElegooLink::sendPrintFile → isBusy). Whatever the printer itself
// refuses comes back as the upload's error.
func (s *PrintService) CheckUpload(ctx context.Context, name string) error {
	st, err := s.cfg.Status.Status(ctx)
	if err != nil {
		return err
	}
	if notBusy(st) {
		return nil
	}
	if st.MachineStatus.Status != domain.StatePrinting {
		return busy(st)
	}
	switch active := st.PrintStatus.Filename; {
	case active == "":
		return domain.Busyf("refusing to upload %s: the printer is printing and does not say which file", name)
	case baseName(active) == name:
		return domain.Busyf("refusing to replace %s: it is being printed", name)
	}
	return nil
}

// notBusy is ElegooLink::isBusy's test: idle, or showing a completed print.
func notBusy(st *domain.Status) bool {
	return st.MachineStatus.Status == domain.StateIdle || st.MachineStatus.SubStatus == subCompleted
}

// busy is the refusal of a printer in st's state.
func busy(st *domain.Status) error {
	ms := st.MachineStatus
	return domain.Busyf("printer is busy (%s %s)", ms.Status, domain.SubStateName(ms.Status, ms.SubStatus))
}

// SlotAssignment maps one G-code tool to a Canvas spool.
type SlotAssignment struct {
	T        int // G-code tool index
	Spool    int // 1-based, as shown to users
	TrayID   int
	CanvasID int
}

// slotMap turns the spool list into slot_map entries. Spools are assigned to
// the tools the file uses in ascending order (from the file's color_map);
// if that is unknown, spools[i] maps tool Ti. Without a connected Canvas
// there is no slot map (nil items): the start is single-material.
func slotMap(spools []int, toolsUsed []int, cv *domain.CanvasInfo) ([]domain.SlotMapItem, []SlotAssignment, error) {
	canvas, connected := cv.ConnectedCanvas()
	if len(spools) == 0 {
		if connected {
			return nil, nil, domain.Invalidf("a Canvas is connected: give spools, one per filament the file uses (see get_spools)")
		}
		return nil, []SlotAssignment{}, nil
	}
	if !connected {
		return nil, nil, domain.Invalidf("spools were given but no Canvas is connected")
	}
	ts := append([]int(nil), toolsUsed...)
	sort.Ints(ts)
	if len(ts) == 0 {
		for i := range spools {
			ts = append(ts, i)
		}
	}
	if len(spools) != len(ts) {
		return nil, nil, domain.Invalidf("the file uses %d filament(s) (tools %v) but %d spool(s) were given", len(ts), ts, len(spools))
	}
	var items []domain.SlotMapItem
	var outs []SlotAssignment
	for i, n := range spools {
		if n < 1 || n > len(canvas.TrayList) {
			return nil, nil, domain.Invalidf("spool %d does not exist (Spools 1-%d)", n, len(canvas.TrayList))
		}
		tray := canvas.TrayList[n-1]
		for _, t := range canvas.TrayList {
			if t.TrayID == n-1 {
				tray = t
			}
		}
		if tray.Status == 0 {
			return nil, nil, domain.Invalidf("Spool %d is empty", n) //nolint:staticcheck // ST1005: "Spool N" is the name users know
		}
		items = append(items, domain.SlotMapItem{T: ts[i], CanvasID: canvas.CanvasID, TrayID: tray.TrayID})
		outs = append(outs, SlotAssignment{T: ts[i], Spool: n, TrayID: tray.TrayID, CanvasID: canvas.CanvasID})
	}
	return items, outs, nil
}

// StartOptions are the start-print settings.
type StartOptions struct {
	// Plate is the build plate: textured (default) or smooth.
	Plate string
	// Spools is the Canvas spool (1-4) for each filament the file uses, in
	// tool order. Required when a Canvas is connected; without one the
	// start is single-material (no slot map).
	Spools []int
	// AutoLevel levels the bed before printing (printer_check).
	AutoLevel bool
	// Timelapse records a time-lapse (delay_video).
	Timelapse bool
	// BedLevelForce forces leveling even if mesh data exists.
	BedLevelForce bool
	// AutoRefill, if set, sets Canvas auto-refill before starting.
	AutoRefill *bool
}

// StartedPrint describes a started print (or, with an error, how far the
// start got).
type StartedPrint struct {
	Filename      string
	Storage       domain.Storage
	Layout        domain.PrintLayout
	AutoLevel     bool
	Timelapse     bool
	BedLevelForce bool
	// Slots is nil until the spools were mapped.
	Slots      []SlotAssignment
	AutoRefill *bool
}

// Start runs ElegooLink::sendPrintTask on a file already on the printer:
// busy check, auto-refill, start. The start command is sent once, with the
// options as given: missing bed-mesh data (domain.ErrBedMeshMissing) is
// returned, where ElegooSlicer would retry with bedlevel_force.
func (s *PrintService) Start(ctx context.Context, filename string, st domain.Storage, dir string, o StartOptions) (StartedPrint, error) {
	layout, _, err := PlateLayout(o.Plate)
	if err != nil {
		return StartedPrint{}, err
	}
	out := StartedPrint{Filename: filename, Storage: st, Layout: layout,
		AutoLevel: o.AutoLevel, Timelapse: o.Timelapse, BedLevelForce: o.BedLevelForce, AutoRefill: o.AutoRefill}

	// The Canvas is read unless the pushed status says there is none. Its
	// connected flag decides: a printer without a Canvas still lists one.
	var cv *domain.CanvasInfo
	latest := s.cfg.Status.LatestStatus(ctx)
	if pushedCanvas := latest != nil && latest.ExternalDevice.CanvasConnected(); latest == nil || pushedCanvas || len(o.Spools) > 0 {
		if cv, err = s.cfg.Canvas.CanvasStatus(ctx); err != nil && (len(o.Spools) > 0 || pushedCanvas) {
			return out, domain.Explain(err, "reading Canvas status")
		}
	}
	var used []int
	if fd, err := s.cfg.Files.FileDetail(ctx, st, filename, dir); err == nil {
		for _, cm := range fd.ColorMap {
			used = append(used, cm.T)
		}
	} else if errors.Is(err, domain.ErrFileNotFound) {
		return out, &domain.Error{Kind: domain.ErrFileNotFound, Msg: fmt.Sprintf("%s is not on the printer (%s storage)", filename, StorageName(st))}
	}
	items, slots, err := slotMap(o.Spools, used, cv)
	if err != nil {
		return out, err
	}
	out.Slots = slots

	if err := s.WaitIdle(ctx, s.cfg.BusyChecks); err != nil {
		return out, err
	}
	if _, connected := cv.ConnectedCanvas(); o.AutoRefill != nil && connected {
		if err := s.cfg.Refill.SetAutoRefill(ctx, *o.AutoRefill); err != nil {
			return out, domain.Explain(err, "setting auto-refill")
		}
	}
	p := domain.StartPrintParams{Filename: filename, Storage: st, Config: domain.PrintConfig{
		DelayVideo: o.Timelapse, PrinterCheck: o.AutoLevel, BedLevelForce: o.BedLevelForce,
		PrintLayout: layout, SlotMap: items,
	}}
	return out, s.cfg.Prints.StartPrint(ctx, p)
}

// LayerCounter looks up a file's layer count in the file list once and
// caches it; the status has only the current layer.
type LayerCounter struct {
	files domain.FileLister

	mu     sync.Mutex
	layers map[string]int // total layers by file name
}

// NewLayerCounter returns a LayerCounter that reads files.
func NewLayerCounter(files domain.FileLister) *LayerCounter {
	return &LayerCounter{files: files, layers: map[string]int{}}
}

// TotalLayers returns file's layer count, or 0 if it is unknown.
func (l *LayerCounter) TotalLayers(ctx context.Context, file string) int {
	l.mu.Lock()
	n, ok := l.layers[file]
	l.mu.Unlock()
	if ok {
		return n
	}
	n, ok = findLayers(ctx, l.files, file)
	if ok {
		l.mu.Lock()
		l.layers[file] = n
		l.mu.Unlock()
	}
	return n
}
