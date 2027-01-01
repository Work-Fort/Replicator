package service

import (
	"context"
	"path"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// MachineConfig configures a MachineService. Every port is required.
type MachineConfig struct {
	Status   domain.StatusReader
	Canvas   domain.CanvasReader
	Machine  domain.MachineController
	Filament domain.FilamentController
	Files    domain.FileDeleter
}

// MachineService guards the commands that must not run during a print:
// moving the axes, loading and unloading filament (which the printer does
// take while the print is paused), deleting the file that is being printed.
type MachineService struct {
	cfg MachineConfig
}

// NewMachineService returns a MachineService over cfg's ports.
func NewMachineService(cfg MachineConfig) *MachineService {
	return &MachineService{cfg: cfg}
}

// EnsureNotPrinting fails while a print is running.
func (s *MachineService) EnsureNotPrinting(ctx context.Context) error {
	st := s.cfg.Status.LatestStatus(ctx)
	if st == nil {
		var err error
		if st, err = s.cfg.Status.Status(ctx); err != nil {
			return err
		}
	}
	if st.MachineStatus.Status == domain.StatePrinting {
		return domain.Busyf("the printer is printing; pause or stop the print first")
	}
	return nil
}

// EnsureFilamentChange fails while a print is running. A paused print is
// let through: the printer loads and unloads filament then, as from its own
// screen (Elegoo's LAN web UI enables both in idle, paused and interruption).
func (s *MachineService) EnsureFilamentChange(ctx context.Context) error {
	st := s.cfg.Status.LatestStatus(ctx)
	if st == nil {
		var err error
		if st, err = s.cfg.Status.Status(ctx); err != nil {
			return err
		}
	}
	if st.MachineStatus.Status == domain.StatePrinting && !st.Paused() {
		return domain.Busyf("the printer is printing; pause or stop the print first")
	}
	return nil
}

// HomeAxes homes the given axes. Refused while printing.
func (s *MachineService) HomeAxes(ctx context.Context, axes string) error {
	if err := s.EnsureNotPrinting(ctx); err != nil {
		return err
	}
	return s.cfg.Machine.HomeAxes(ctx, axes)
}

// MoveAxis jogs one axis by a relative distance in mm. Refused while
// printing.
func (s *MachineService) MoveAxis(ctx context.Context, axis string, distance float64) error {
	if err := s.EnsureNotPrinting(ctx); err != nil {
		return err
	}
	return s.cfg.Machine.MoveAxis(ctx, axis, distance)
}

// spoolTray resolves a 1-based spool to canvas and tray IDs.
func (s *MachineService) spoolTray(ctx context.Context, spool int) (int, int, error) {
	cv, err := s.cfg.Canvas.CanvasStatus(ctx)
	if err != nil {
		return 0, 0, err
	}
	cn, ok := cv.ConnectedCanvas()
	if !ok {
		return 0, 0, domain.Invalidf("no Canvas is connected")
	}
	for _, t := range cn.TrayList {
		if t.TrayID == spool-1 {
			return cn.CanvasID, t.TrayID, nil
		}
	}
	return 0, 0, domain.Invalidf("Spool %d does not exist", spool) //nolint:staticcheck // ST1005: "Spool N" is the name users know
}

// loadedSpool returns the spool fed to the toolhead (tray status 2), else
// the active one, else 0.
func loadedSpool(cv *domain.CanvasInfo) int {
	for _, cn := range cv.CanvasList {
		for _, t := range cn.TrayList {
			if t.Status == 2 {
				return t.TrayID + 1
			}
		}
	}
	if cv.ActiveTrayID >= 0 {
		return cv.ActiveTrayID + 1
	}
	return 0
}

// LoadFilament loads filament from a Canvas spool (1-4) into the toolhead.
// Refused while a print is running; allowed while it is paused.
func (s *MachineService) LoadFilament(ctx context.Context, spool int) error {
	if err := s.EnsureFilamentChange(ctx); err != nil {
		return err
	}
	canvasID, tray, err := s.spoolTray(ctx, spool)
	if err != nil {
		return err
	}
	return s.cfg.Filament.LoadFilament(ctx, canvasID, tray)
}

// UnloadFilament unloads filament from the toolhead back to its Canvas
// spool: spool (1-4), or the loaded one if spool is 0. It returns the spool
// it unloaded. Refused while a print is running; allowed while it is paused.
func (s *MachineService) UnloadFilament(ctx context.Context, spool int) (int, error) {
	if err := s.EnsureFilamentChange(ctx); err != nil {
		return 0, err
	}
	if spool == 0 {
		cv, err := s.cfg.Canvas.CanvasStatus(ctx)
		if err != nil {
			return 0, err
		}
		spool = loadedSpool(cv)
		if spool == 0 {
			return 0, domain.Invalidf("no spool is loaded; give spool")
		}
	}
	canvasID, tray, err := s.spoolTray(ctx, spool)
	if err != nil {
		return 0, err
	}
	return spool, s.cfg.Filament.UnloadFilament(ctx, canvasID, tray)
}

// DeleteFiles deletes print files from the printer. It refuses to delete the
// file being printed.
func (s *MachineService) DeleteFiles(ctx context.Context, storage domain.Storage, filenames []string) error {
	st, err := s.cfg.Status.Status(ctx)
	if err != nil {
		return err
	}
	if active := st.PrintStatus.Filename; active != "" && st.MachineStatus.Status == domain.StatePrinting {
		for _, f := range filenames {
			if path.Base(f) == path.Base(active) {
				return domain.Busyf("refusing to delete %s: it is being printed", f)
			}
		}
	}
	return s.cfg.Files.DeleteFiles(ctx, storage, filenames)
}
