package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// SpoolConfig configures a SpoolService. Store and Files are required.
type SpoolConfig struct {
	// Store keeps the tallies, PrinterID's. Required, both.
	Store     domain.SpoolStore
	PrinterID string
	// Canvas reads the Canvas where the status does not carry it (see
	// SpoolService). Without it the service knows the Canvas only from the
	// statuses that do.
	Canvas domain.CanvasReader
	// Files reads a print file's filament weight.
	Files domain.FileDetailReader
	// Announce, if set, takes the service's notifications ("Spool nearly
	// empty").
	Announce func(domain.Notification)
	// DefaultCapacityG is a spool's capacity in grams where its slot has
	// none (default domain.DefaultSpoolCapacityG). SlotCapacityG is the
	// capacity per slot, by 0-based tray ID.
	DefaultCapacityG float64
	SlotCapacityG    map[int]float64
	// Logger defaults to discard.
	Logger *slog.Logger
}

// SpoolService keeps a tally of how much filament each Canvas slot's spool
// has used, across prints and restarts. It is a StatusObserver: it follows
// the status stream on a worker of its own (Run).
//
// What it counts is an estimate. The printer reports no extrusion counter,
// so a print's use is the file's filament weight (the slicer's figure, from
// the printer's file details) times the progress the printer reports in
// whole percent, credited to the slot that was active over each step.
//
// Which slot is active, and which spools are in the slots, is the Canvas's
// state. A status carries it only once the printer has pushed it, and a full
// status read drops it again, so a daemon that starts or reconnects in the
// middle of a print may see no Canvas in the stream for as long as nothing
// about the Canvas changes. The service therefore reads the Canvas itself
// (SpoolConfig.Canvas) whenever a status comes without it and the Canvas
// read last may be out of date: on the first status of a connection, and
// when the printer's state, the print or its progress has changed since.
type SpoolService struct {
	cfg SpoolConfig
	log *slog.Logger
	q   *statusQueue

	// The worker's own state (Account): whether the Canvas was read on this
	// connection, and what the status showed when it was.
	canvasRead bool
	canvasAt   canvasMoment

	mu     sync.Mutex
	canvas *domain.CanvasInfo // the latest known: of a status, or read
	// detailAt remembers the progress at which a job's file details were
	// last asked for and not had, so they are asked for once per percent.
	detailJob string
	detailAt  int
}

// NewSpoolService returns a SpoolService over cfg's ports.
func NewSpoolService(cfg SpoolConfig) *SpoolService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.DefaultCapacityG <= 0 {
		cfg.DefaultCapacityG = domain.DefaultSpoolCapacityG
	}
	return &SpoolService{cfg: cfg, log: cfg.Logger, q: newStatusQueue(), detailAt: -1}
}

// Observe queues one merged status for the worker.
func (s *SpoolService) Observe(st *domain.Status) {
	if st != nil {
		s.q.push(st)
	}
}

// Reset leaves the tallies alone: they are of the spools and the print,
// which a lost connection does not change, and what the print did meanwhile
// is accounted from the next status. The Canvas may have changed unseen,
// though: it is read again with the next status that does not carry it.
func (s *SpoolService) Reset() { s.q.push(nil) }

// Run accounts every observed status until ctx is done.
func (s *SpoolService) Run(ctx context.Context) {
	for {
		st, ok := s.q.next(ctx, nil)
		if !ok {
			return
		}
		if err := s.Account(ctx, st); err != nil && ctx.Err() == nil {
			s.log.Warn("spool tracking: accounting a status failed", "error", err)
		}
	}
}

// Capacity is the capacity of the spool u tallies: the one set for it by
// hand, else its slot's, else the default.
func (s *SpoolService) Capacity(u *domain.SpoolUsage) float64 {
	if u.CapacityG > 0 {
		return u.CapacityG
	}
	if g := s.cfg.SlotCapacityG[u.TrayID]; g > 0 {
		return g
	}
	return s.cfg.DefaultCapacityG
}

// Account takes one status into the tallies: which spools are in the slots,
// and what the running print used since the status before. Run calls it for
// every status, in order; nil is a reset (see Reset).
func (s *SpoolService) Account(ctx context.Context, st *domain.Status) error {
	if st == nil {
		s.canvasRead = false
		return nil
	}
	cv, fresh := s.canvasFor(ctx, st)
	if cv == nil && s.cfg.Canvas != nil {
		// The Canvas is still to be read. A print accounted now would have
		// its progress so far credited to no slot; it waits for the status
		// that the Canvas is known with.
		return nil
	}
	if fresh {
		if err := s.syncSlots(ctx, cv); err != nil {
			return err
		}
	}
	tally, err := s.accountPrint(ctx, st, cv)
	if err != nil {
		return err
	}
	return s.warnLow(ctx, st, tally, cv)
}

// canvasMoment is what a status showed when the Canvas was last read: while
// it stays the same, nothing a spool change goes with has happened.
type canvasMoment struct {
	state    domain.MachineState
	sub      int
	job      string
	progress int
}

// canvasFor returns the Canvas that goes with a status: the status's own,
// else one read from the printer if the one known may be out of date, else
// the one known (nil if none). fresh says the Canvas is the status's own or
// was read just now. A failed read leaves the Canvas known as it is and is
// tried again with the next status.
func (s *SpoolService) canvasFor(ctx context.Context, st *domain.Status) (cv *domain.CanvasInfo, fresh bool) {
	at := canvasMoment{st.MachineStatus.Status, st.MachineStatus.SubStatus, st.Job(), st.MachineStatus.Progress}
	cv = st.CanvasInfo
	if cv == nil {
		if s.cfg.Canvas == nil || (s.canvasRead && at == s.canvasAt) {
			return s.Canvas(), false
		}
		read, err := s.cfg.Canvas.CanvasStatus(ctx)
		if err != nil || read == nil {
			s.log.Debug("spool tracking: reading the Canvas failed; it is read again with the next status", "error", err)
			return s.Canvas(), false
		}
		cv = read
	}
	s.canvasRead, s.canvasAt = true, at
	s.mu.Lock()
	s.canvas = cv
	s.mu.Unlock()
	return cv, true
}

// syncSlots brings the tallies in line with the spools the Canvas reports.
// A new spool in a slot starts a new tally. It shows in two ways: the slot
// was empty and now holds filament, or the filament it holds is another
// (material, colour, name or brand changed). A spool of the same filament
// swapped in while the daemon was not watching cannot be told from the old
// one: that is what Set is for.
func (s *SpoolService) syncSlots(ctx context.Context, cv *domain.CanvasInfo) error {
	for _, c := range cv.CanvasList {
		for _, t := range c.TrayList {
			present := t.Status != domain.TrayEmpty
			u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, c.CanvasID, t.TrayID)
			switch {
			case errors.Is(err, domain.ErrNotFound):
				u = &domain.SpoolUsage{CanvasID: c.CanvasID, TrayID: t.TrayID, Present: present}
				if present {
					u.NewSpool(t)
				}
			case err != nil:
				return err
			case present && u.Present && !u.Identifies(t) && u.Material == "" && u.Color == "" && u.Name == "" && u.Brand == "":
				// The tally had no filament to its name yet: the Canvas had
				// not read the spool, or the tally was set by hand before the
				// first status. The spool is the same; it has a name now.
				u.Material, u.Color, u.Name, u.Brand = t.FilamentType, t.FilamentColor, t.FilamentName, t.Brand
			case present && (!u.Present || !u.Identifies(t)):
				s.log.Info("spool tracking: new spool", "spool", t.SpoolNumber(),
					"material", t.FilamentType, "color", t.FilamentColor, "name", t.FilamentName,
					"was_empty", !u.Present, "old_used_g", u.UsedG)
				u.NewSpool(t)
				u.Present = true
			case present == u.Present:
				continue
			default:
				u.Present = present
			}
			if err := s.cfg.Store.SaveSpool(ctx, s.cfg.PrinterID, u); err != nil {
				return err
			}
		}
	}
	return nil
}

// printEnded reports whether a status shows that there is no print any more:
// the printer is idle, or the print completed or was stopped. A printer that
// is off loading filament or homing in the middle of a paused print is not
// that.
func printEnded(st *domain.Status) bool {
	sub := st.MachineStatus.SubStatus
	return st.MachineStatus.Status == domain.StateIdle ||
		sub == domain.SubCompleted || sub == domain.SubStopping || sub == domain.SubStopped
}

// accountPrint credits what the print used since the last status to the
// slot that was active, and returns the print's tally (nil without one).
func (s *SpoolService) accountPrint(ctx context.Context, st *domain.Status, cv *domain.CanvasInfo) (*domain.PrintTally, error) {
	tally, err := s.cfg.Store.GetPrintTally(ctx, s.cfg.PrinterID)
	if errors.Is(err, domain.ErrNotFound) {
		tally, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	job, progress := st.Job(), min(max(st.MachineStatus.Progress, 0), 100)
	printing := st.MachineStatus.Status == domain.StatePrinting

	if !printing || job == "" || printEnded(st) {
		if tally == nil || tally.Ended || !printEnded(st) {
			return tally, nil
		}
		// The print is over. One that completed used the whole file,
		// whatever percent was seen last; one that was stopped used what was
		// accounted.
		if st.MachineStatus.SubStatus == domain.SubCompleted && (job == "" || job == tally.Job) {
			if err := s.credit(ctx, tally, 100); err != nil {
				return nil, err
			}
		}
		tally.Ended = true
		return tally, s.cfg.Store.SavePrintTally(ctx, s.cfg.PrinterID, tally)
	}

	canvasID, tray, active := cv.Active()
	// A new print: another job, or the same name again (the printer gives
	// some prints no UUID) after its last print ended or with less progress.
	fresh := tally == nil || tally.Job != job ||
		(st.PrintStatus.UUID == "" && (tally.Ended || progress < tally.Progress))
	if fresh {
		tally = &domain.PrintTally{Job: job, Filename: st.PrintStatus.Filename, TrayID: -1}
		if active {
			tally.CanvasID, tally.TrayID = canvasID, tray.TrayID
		}
	}
	changed := fresh || tally.Ended
	tally.Ended = false
	if tally.Filename == "" && st.PrintStatus.Filename != "" {
		tally.Filename, changed = st.PrintStatus.Filename, true
	}

	if tally.TotalG <= 0 && tally.Filename != "" && s.detailDue(job, progress) {
		fd, err := s.fileDetail(ctx, tally.Filename)
		switch {
		case err != nil:
			s.log.Debug("spool tracking: no file details; the print is not accounted yet", "file", tally.Filename, "error", err)
		case fd.TotalFilamentUsed <= 0:
			s.log.Debug("spool tracking: the file details give no filament weight; the print is not accounted", "file", tally.Filename)
		default:
			tally.TotalG, tally.Filaments, changed = fd.TotalFilamentUsed, len(fd.ColorMap), true
			// A print first seen part-way (the daemon was not running when
			// it started): what it used so far went through the active
			// slot if the file uses one filament. With several, there is
			// no telling which slot took what, and the past is left out.
			if fresh && progress > 0 && tally.Filaments > 1 {
				tally.Progress = progress
			}
		}
	}

	before := tally.Progress
	if err := s.credit(ctx, tally, progress); err != nil {
		return nil, err
	}
	changed = changed || tally.Progress != before
	// From here on the active slot takes the print's use. While no slot is
	// active (a spool change passes through that) the last one stays.
	if active && (tally.CanvasID != canvasID || tally.TrayID != tray.TrayID) {
		tally.CanvasID, tally.TrayID, changed = canvasID, tray.TrayID, true
	}
	if !changed {
		return tally, nil
	}
	return tally, s.cfg.Store.SavePrintTally(ctx, s.cfg.PrinterID, tally)
}

// detailDue reports whether to ask for the file details now: once per job
// and percent of progress.
func (s *SpoolService) detailDue(job string, progress int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detailJob == job && s.detailAt == progress {
		return false
	}
	s.detailJob, s.detailAt = job, progress
	return true
}

// fileDetail reads a print file's details from the internal storage, else
// from the USB disk.
func (s *SpoolService) fileDetail(ctx context.Context, filename string) (*domain.FileDetail, error) {
	fd, err := s.cfg.Files.FileDetail(ctx, domain.StorageLocal, strings.TrimPrefix(filename, "/"), "")
	if errors.Is(err, domain.ErrFileNotFound) {
		if usb, uerr := s.cfg.Files.FileDetail(ctx, domain.StorageUDisk, path.Base(filename), "/"); uerr == nil {
			return usb, nil
		}
	}
	return fd, err
}

// credit accounts the print's progress up to percent: the step since the
// tally's progress, in grams, goes to the slot the tally names. Without a
// file weight nothing is accounted and the progress stays where it is, so
// the step is credited once the weight is known.
func (s *SpoolService) credit(ctx context.Context, tally *domain.PrintTally, percent int) error {
	if tally.TotalG <= 0 || percent <= tally.Progress {
		return nil
	}
	grams := tally.TotalG * float64(percent-tally.Progress) / 100
	tally.Progress = percent
	tally.AddedG += grams // whichever spool it came from, and whatever becomes of that
	if tally.TrayID < 0 {
		return nil // no Canvas slot was active: the filament came from elsewhere
	}
	u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, tally.CanvasID, tally.TrayID)
	if errors.Is(err, domain.ErrNotFound) {
		u, err = &domain.SpoolUsage{CanvasID: tally.CanvasID, TrayID: tally.TrayID, Present: true}, nil
	}
	if err != nil {
		return err
	}
	u.UsedG += grams
	u.EstimatedG += grams
	return s.cfg.Store.SaveSpool(ctx, s.cfg.PrinterID, u)
}

// warnLow sends "Spool nearly empty", once per spool, when what is left of
// the active spool by its tally is less than the running print still needs.
// With a file of several filaments the need is the whole print's, an upper
// bound for any one of them.
func (s *SpoolService) warnLow(ctx context.Context, st *domain.Status, tally *domain.PrintTally, cv *domain.CanvasInfo) error {
	if tally == nil || tally.Ended || tally.TotalG <= 0 || st.MachineStatus.Status != domain.StatePrinting {
		return nil
	}
	canvasID, tray, ok := cv.Active()
	if !ok {
		return nil
	}
	u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, canvasID, tray.TrayID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	capacity, need := s.Capacity(u), tally.RemainingG()
	left := max(capacity-u.UsedG, 0)
	if u.LowNotified || u.Finished || need <= 0 || left >= need {
		return nil
	}
	u.LowNotified = true
	if err := s.cfg.Store.SaveSpool(ctx, s.cfg.PrinterID, u); err != nil {
		return err
	}
	msg := fmt.Sprintf("Spool %d%s has about %.0f g left by its tally (%.0f of %.0f g used); %s still needs about %.0f g.",
		u.SpoolNumber(), describeSpool(u), left, u.UsedG, capacity, fileName(tally.Filename), need)
	s.log.Info("spool tracking: spool nearly empty", "spool", u.SpoolNumber(), "left_g", left, "need_g", need)
	if s.cfg.Announce != nil {
		s.cfg.Announce(domain.Notification{Kind: domain.NotifySpoolNearlyEmpty, Title: "Spool nearly empty", Message: msg, Priority: 4, Tags: []string{"warning"}})
	}
	return nil
}

// describeSpool is " (PETG #000000)" for a spool whose filament is known.
func describeSpool(u *domain.SpoolUsage) string {
	if d := strings.TrimSpace(u.Material + " " + u.Color); d != "" {
		return " (" + d + ")"
	}
	return ""
}

func fileName(f string) string {
	if f == "" {
		return "the print"
	}
	return path.Base(f)
}

// SpoolTally is one slot's tally as it is shown.
type SpoolTally struct {
	Spool    int // 1-based
	TrayID   int
	CanvasID int
	// State is the slot's state as the Canvas reports it now: "empty",
	// "ready" or "loaded"; "" when no status has said.
	State string
	// Present: the slot holds a spool, as far as is known.
	Present  bool
	Active   bool
	Material string
	Color    string
	Name     string
	Brand    string
	// CapacityG is the capacity in use; CapacitySet says it was set by hand
	// for this spool.
	CapacityG   float64
	CapacitySet bool
	UsedG       float64
	RemainingG  float64
	// EstimatedG is the part of UsedG that came from print estimates; the
	// rest was set by hand.
	EstimatedG float64
	Finished   bool
}

// PrintUsage is the running print as the tracking sees it.
type PrintUsage struct {
	File string
	// TotalG is the file's filament weight; Tracked is false while it is
	// unknown and the print is not accounted.
	TotalG     float64
	Tracked    bool
	Progress   int
	RemainingG float64
}

// SpoolReport is every tally and the running print.
type SpoolReport struct {
	Spools []SpoolTally
	// ActiveSpool is 1-based, 0 if none.
	ActiveSpool int
	// Print is nil when no print is being accounted.
	Print *PrintUsage
}

func trayStateName(status int) string {
	switch status {
	case domain.TrayEmpty:
		return "empty"
	case domain.TrayReady:
		return "ready"
	case domain.TrayLoaded:
		return "loaded"
	}
	return fmt.Sprintf("status %d", status)
}

func (s *SpoolService) tallyOf(u *domain.SpoolUsage) SpoolTally {
	capacity := s.Capacity(u)
	return SpoolTally{
		Spool: u.SpoolNumber(), TrayID: u.TrayID, CanvasID: u.CanvasID, Present: u.Present,
		Material: u.Material, Color: u.Color, Name: u.Name, Brand: u.Brand,
		CapacityG: capacity, CapacitySet: u.CapacityG > 0, UsedG: u.UsedG,
		RemainingG: max(capacity-u.UsedG, 0), EstimatedG: u.EstimatedG, Finished: u.Finished,
	}
}

// liveTally is tallyOf with the slot's state in cv, the Canvas of the latest
// status (nil before one).
func (s *SpoolService) liveTally(cv *domain.CanvasInfo, u *domain.SpoolUsage) SpoolTally {
	t := s.tallyOf(u)
	if cv == nil {
		return t
	}
	for _, c := range cv.CanvasList {
		for _, tr := range c.TrayList {
			if c.CanvasID == u.CanvasID && tr.TrayID == u.TrayID {
				t.State, t.Present = trayStateName(tr.Status), tr.Status != domain.TrayEmpty
			}
		}
	}
	if canvasID, tray, ok := cv.Active(); ok && canvasID == u.CanvasID && tray.TrayID == u.TrayID {
		t.Active = true
	}
	return t
}

// Canvas returns the Canvas as it was last known, from a status or read
// from the printer; nil before either.
func (s *SpoolService) Canvas() *domain.CanvasInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.canvas
}

// Report returns every slot's tally, with the slots' state as the Canvas
// was last known, and the running print. Every slot the Canvas has is
// listed, with a tally or without one.
func (s *SpoolService) Report(ctx context.Context) (*SpoolReport, error) {
	list, err := s.cfg.Store.ListSpools(ctx, s.cfg.PrinterID)
	if err != nil {
		return nil, err
	}
	cv := s.Canvas()
	list = withUntallied(list, cv)
	out := &SpoolReport{Spools: make([]SpoolTally, 0, len(list))}
	for _, u := range list {
		t := s.liveTally(cv, u)
		if t.Active {
			out.ActiveSpool = t.Spool
		}
		out.Spools = append(out.Spools, t)
	}
	tally, err := s.cfg.Store.GetPrintTally(ctx, s.cfg.PrinterID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if tally != nil && !tally.Ended {
		out.Print = &PrintUsage{
			File: tally.Filename, TotalG: tally.TotalG, Tracked: tally.TotalG > 0,
			Progress: tally.Progress, RemainingG: tally.RemainingG(),
		}
	}
	return out, nil
}

// withUntallied adds to the tallies, in the order of the slots, one of
// nothing used for every slot of cv that has none: the slot is there, with
// the spool the Canvas reports in it, whether anything was counted or not.
func withUntallied(list []*domain.SpoolUsage, cv *domain.CanvasInfo) []*domain.SpoolUsage {
	if cv == nil {
		return list
	}
	for _, c := range cv.CanvasList {
		for _, t := range c.TrayList {
			if slices.ContainsFunc(list, func(u *domain.SpoolUsage) bool { return u.CanvasID == c.CanvasID && u.TrayID == t.TrayID }) {
				continue
			}
			u := &domain.SpoolUsage{CanvasID: c.CanvasID, TrayID: t.TrayID, Present: t.Status != domain.TrayEmpty}
			if u.Present {
				u.NewSpool(t)
			}
			list = append(list, u)
		}
	}
	slices.SortStableFunc(list, func(a, b *domain.SpoolUsage) int {
		return cmp.Or(cmp.Compare(a.CanvasID, b.CanvasID), cmp.Compare(a.TrayID, b.TrayID))
	})
	return list
}

// Level is the tally of the spool in a slot, for the jam fallback's decision.
func (s *SpoolService) Level(ctx context.Context, canvasID, trayID int) (domain.SpoolLevel, error) {
	u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, canvasID, trayID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.SpoolLevel{}, nil
	}
	if err != nil {
		return domain.SpoolLevel{}, err
	}
	return domain.SpoolLevel{Tracked: u.Present, UsedG: u.UsedG, CapacityG: s.Capacity(u), Finished: u.Finished}, nil
}

// MarkFinished records that the spool in a slot ran out.
func (s *SpoolService) MarkFinished(ctx context.Context, canvasID, trayID int) error {
	u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, canvasID, trayID)
	if err != nil {
		return err
	}
	u.Finished = true
	return s.cfg.Store.SaveSpool(ctx, s.cfg.PrinterID, u)
}

// SpoolUpdate is a change made to a slot's tally by hand. Nil fields stay
// as they are.
type SpoolUpdate struct {
	// Reset starts the tally over, as for a new spool: nothing used, not
	// finished, and a "nearly empty" notification may be sent again. It is
	// applied before UsedG.
	Reset bool
	// UsedG sets how much of the spool is used, in grams.
	UsedG *float64
	// CapacityG sets the spool's capacity in grams; 0 goes back to the
	// configured capacity of the slot.
	CapacityG *float64
}

// maxSpool bounds the spool number of an update: a Canvas has four slots.
const maxSpool = 4

// Set changes the tally of Spool spool (1-based) by hand: for a spool that
// was put in part-used, a spool swapped while the daemon could not see it,
// or a tally that has drifted from the scale.
func (s *SpoolService) Set(ctx context.Context, spool int, upd SpoolUpdate) (*SpoolTally, error) {
	if spool < 1 || spool > maxSpool {
		return nil, domain.Invalidf("spool %d does not exist (Spools 1-%d)", spool, maxSpool)
	}
	if !upd.Reset && upd.UsedG == nil && upd.CapacityG == nil {
		return nil, domain.Invalidf("nothing to set: give used_g, capacity_g or reset")
	}
	if upd.UsedG != nil && *upd.UsedG < 0 {
		return nil, domain.Invalidf("used_g %g: want 0 or more grams", *upd.UsedG)
	}
	if upd.CapacityG != nil && *upd.CapacityG < 0 {
		return nil, domain.Invalidf("capacity_g %g: want a weight in grams, or 0 for the configured capacity", *upd.CapacityG)
	}
	canvasID := 0
	if cv := s.Canvas(); cv != nil {
		canvasID = cv.ActiveCanvasID
		if len(cv.CanvasList) == 1 {
			canvasID = cv.CanvasList[0].CanvasID
		}
	}
	u, err := s.cfg.Store.GetSpool(ctx, s.cfg.PrinterID, canvasID, spool-1)
	if errors.Is(err, domain.ErrNotFound) {
		// No status has shown the slot yet. The tally is of the spool that
		// is in it; the first status gives it its filament.
		u, err = &domain.SpoolUsage{CanvasID: canvasID, TrayID: spool - 1, Present: true}, nil
	}
	if err != nil {
		return nil, err
	}
	if upd.Reset {
		u.UsedG, u.EstimatedG, u.Finished, u.LowNotified = 0, 0, false, false
	}
	if upd.UsedG != nil {
		// A weight somebody gives is taken as it is: nothing of it is an
		// estimate any more, and the spool is in use again.
		u.UsedG, u.EstimatedG, u.Finished, u.LowNotified = *upd.UsedG, 0, false, false
	}
	if upd.CapacityG != nil {
		u.CapacityG = *upd.CapacityG
	}
	if err := s.cfg.Store.SaveSpool(ctx, s.cfg.PrinterID, u); err != nil {
		return nil, err
	}
	s.log.Info("spool tracking: tally set by hand", "spool", spool, "used_g", u.UsedG, "capacity_g", s.Capacity(u), "reset", upd.Reset)
	t := s.liveTally(s.Canvas(), u)
	return &t, nil
}
