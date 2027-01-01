package domain

import (
	"strings"
	"time"
)

// DefaultSpoolCapacityG is the net weight of a spool that nobody said
// anything else about: the common 1 kg spool.
const DefaultSpoolCapacityG = 1000.0

// Tray "status" values (see Tray.Status).
const (
	TrayEmpty  = 0
	TrayReady  = 1 // filament in the Canvas
	TrayLoaded = 2 // fed to the toolhead
)

// SpoolUsage is the tally of the spool that sits in one Canvas slot: who it
// is, as the Canvas reported it, and how much of it the prints have used.
//
// UsedG is an estimate wherever it came from prints (see PrintTally): the
// printer reports no extrusion counter. The part of UsedG a person set by
// hand is exact as far as they weighed it; EstimatedG says how much of UsedG
// the prints added since.
type SpoolUsage struct {
	CanvasID int
	TrayID   int // 0-based: TrayID 0 is Spool 1
	// Present: the slot held filament at the last status.
	Present  bool
	Material string
	Color    string
	Name     string
	Brand    string
	// CapacityG is the capacity set by hand for this spool; 0 means the
	// configured capacity of its slot.
	CapacityG float64
	// UsedG is how much of the spool is used, in grams.
	UsedG float64
	// EstimatedG is the part of UsedG that was added from print estimates.
	EstimatedG float64
	// Finished: the spool ran out (the jam fallback took it out of use).
	Finished bool
	// LowNotified: "Spool nearly empty" was sent for this spool.
	LowNotified bool
	UpdatedAt   time.Time
}

// SpoolNumber is the 1-based Spool number users see.
func (s *SpoolUsage) SpoolNumber() int { return s.TrayID + 1 }

// Identifies reports whether the tally is of the spool tray t holds: the
// same material, colour, name and brand.
func (s *SpoolUsage) Identifies(t Tray) bool {
	return s.Material == t.FilamentType && s.Color == t.FilamentColor && s.Name == t.FilamentName && s.Brand == t.Brand
}

// NewSpool makes the tally that of a new spool in the slot: nothing used.
// A capacity set by hand was the old spool's and goes too.
func (s *SpoolUsage) NewSpool(t Tray) {
	s.Material, s.Color, s.Name, s.Brand = t.FilamentType, t.FilamentColor, t.FilamentName, t.Brand
	s.CapacityG, s.UsedG, s.EstimatedG = 0, 0, 0
	s.Finished, s.LowNotified = false, false
}

// SameFilament is the rule a spool must meet to take over from another: the
// same material and the same colour, both known. It is what the Canvas's own
// auto-refill is described as doing ("switch to filament with identical
// properties", Elegoo's LAN web UI).
func SameFilament(a, b Tray) bool {
	norm := func(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }
	return norm(a.FilamentType) != "" && norm(a.FilamentColor) != "" &&
		norm(a.FilamentType) == norm(b.FilamentType) && norm(a.FilamentColor) == norm(b.FilamentColor)
}

// PrintTally is how far the running print's filament has been accounted to
// the slots. A print's use is estimated: the file's filament weight (the
// slicer's figure, from the printer's file details) times the progress the
// printer reports, in whole percent, credited to the slot that was active
// over each step of progress.
type PrintTally struct {
	// Job is the print's UUID, or its file name where the printer gives none.
	Job      string
	Filename string
	// TotalG is the file's filament weight in grams; 0 while it is unknown
	// (the print is then not accounted).
	TotalG float64
	// Filaments is how many filaments (G-code tools) the file uses.
	Filaments int
	// Progress is the percent that has been accounted.
	Progress int
	// CanvasID and TrayID are the slot that was active at Progress; TrayID
	// is -1 if none was.
	CanvasID int
	TrayID   int
	// Ended: the print was seen to end; the next print is a new job even
	// under the same name.
	Ended bool
	// AddedG is what was accounted since the tally was last stored, whichever slot
	// it came from. It goes to the printer's filament total.
	AddedG    float64
	UpdatedAt time.Time
}

// RemainingG is what the print still needs, by the same estimate.
func (p *PrintTally) RemainingG() float64 {
	if p.Ended || p.TotalG <= 0 {
		return 0
	}
	return p.TotalG * float64(100-min(max(p.Progress, 0), 100)) / 100
}

// Paused reports whether a print is paused: the printer is in its printing
// state with sub-status "paused" (2502) or "interruption" (2505, a pause the
// printer made itself over the filament). Elegoo's LAN web UI offers loading
// and unloading filament in exactly these two, besides idle.
func (s *Status) Paused() bool {
	return s.MachineStatus.Status == StatePrinting && IsPausedSubStatus(s.MachineStatus.SubStatus)
}

// IsPausedSubStatus reports whether sub is one of the two paused sub-statuses.
func IsPausedSubStatus(sub int) bool { return sub == SubPaused || sub == SubInterruption }

// Sub-status codes of a print (the web UI's enum; see SubStateName).
const (
	SubPausing      = 2501
	SubPaused       = 2502
	SubInterruption = 2505
	SubResuming     = 2401
	SubResumed      = 2402
	SubPrinting     = 2075
	SubCompleted    = 2077
	SubStopping     = 2503
	SubStopped      = 2504
)

// Job names the print a status shows: its UUID, else its file name.
func (s *Status) Job() string {
	if s.PrintStatus.UUID != "" {
		return s.PrintStatus.UUID
	}
	return s.PrintStatus.Filename
}

// ActiveTray returns the active Canvas slot of a status and its tray, or
// ok false when there is no Canvas or no slot is active.
func (s *Status) ActiveTray() (canvasID int, tray Tray, ok bool) {
	return s.CanvasInfo.Active()
}

// Active returns the active slot and its tray.
func (cv *CanvasInfo) Active() (canvasID int, tray Tray, ok bool) {
	if cv == nil || cv.ActiveTrayID < 0 {
		return 0, Tray{}, false
	}
	for _, c := range cv.CanvasList {
		if c.CanvasID != cv.ActiveCanvasID && len(cv.CanvasList) > 1 {
			continue
		}
		for _, t := range c.TrayList {
			if t.TrayID == cv.ActiveTrayID {
				return c.CanvasID, t, true
			}
		}
	}
	return 0, Tray{}, false
}
