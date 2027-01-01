package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Target is what to wait for.
type WaitTarget struct {
	// Layer: return once print_status.current_layer >= Layer. Ignored when
	// Finished is set.
	Layer int
	// Finished waits for the print to complete instead of a layer.
	Finished bool
	// Idle waits until the printer is idle: homing, heating and any print
	// done. Layer and Finished are ignored.
	Idle bool
	// BedBelow, if set, waits until the bed's current temperature is <= it (°C).
	// BedAbove, if set, waits until it is >= it. Both ignore Layer, Finished
	// and Idle.
	BedBelow, BedAbove *float64
}

// Bed reports whether t waits on the bed temperature.
func (t WaitTarget) Bed() bool { return t.BedBelow != nil || t.BedAbove != nil }

func (t WaitTarget) bedWant() string {
	if t.BedBelow != nil {
		return fmt.Sprintf("≤ %g", *t.BedBelow)
	}
	return fmt.Sprintf("≥ %g", *t.BedAbove)
}

// Outcome is the verdict on one status.
type WaitOutcome int

const (
	// Pending: keep waiting.
	WaitPending WaitOutcome = iota
	// Reached: the target was met (exit 0).
	WaitReached
	// Ended: the print ended or stopped before the target (exit 1).
	WaitEnded
)

// Sub-status codes (see domain.SubStateName).
const (
	subPausing   = 2501
	subPaused    = 2502
	subPaused2   = 2505
	subCompleted = 2077
	subStopping  = 2503
	subStopped   = 2504
)

// Decide judges one status. seenPrinting says whether an earlier status in
// this run showed the printer printing. raised are the exception codes this
// status raises (domain.ExceptionWatch): a code the printer merely still
// lists, from before the wait began or from a pause the print was resumed
// from, ends nothing. The reason is a one-line text for Reached (what was
// reached) or Ended (why not).
func DecideWait(st *domain.Status, t WaitTarget, seenPrinting bool, raised []int) (WaitOutcome, string) {
	if st == nil {
		return WaitPending, ""
	}
	ms, ps := st.MachineStatus, st.PrintStatus
	state, sub := ms.Status, ms.SubStatus
	layer := ps.CurrentLayer
	printing := state == domain.StatePrinting

	if t.Bed() {
		temp := st.HeaterBed.Temperature
		if (t.BedBelow != nil && temp <= *t.BedBelow) || (t.BedAbove != nil && temp >= *t.BedAbove) {
			return WaitReached, fmt.Sprintf("bed %.1f °C (%s)", temp, t.bedWant())
		}
		return WaitPending, ""
	}

	if t.Idle {
		switch state {
		case domain.StateEmergencyStop:
			return WaitEnded, fmt.Sprintf("emergency stop at layer %d", layer)
		case domain.StateIdle:
			return WaitReached, "printer idle"
		}
		return WaitPending, "" // printing, paused, homing, heating, ...
	}

	if state == domain.StateEmergencyStop {
		return WaitEnded, fmt.Sprintf("emergency stop at layer %d", layer)
	}
	if sub == subCompleted || (seenPrinting && !printing && ms.Progress >= 100 && state == domain.StateIdle) {
		if t.Finished {
			return WaitReached, "print finished"
		}
		if layer >= t.Layer {
			return WaitReached, fmt.Sprintf("layer %d reached", layer)
		}
		return WaitEnded, fmt.Sprintf("print finished at layer %d before layer %d", layer, t.Layer)
	}
	if sub == subStopping || sub == subStopped {
		return WaitEnded, fmt.Sprintf("print stopped at layer %d", layer)
	}
	if len(raised) > 0 && (printing || seenPrinting) {
		return WaitEnded, fmt.Sprintf("printer exception %s (code %d) at layer %d", domain.ExceptionName(raised[0]), raised[0], layer)
	}
	if printing {
		if !t.Finished && layer >= t.Layer {
			return WaitReached, fmt.Sprintf("layer %d reached", layer)
		}
		if sub == subPausing || sub == subPaused || sub == subPaused2 {
			return WaitEnded, fmt.Sprintf("print paused at layer %d", layer)
		}
		return WaitPending, ""
	}
	if seenPrinting {
		return WaitEnded, fmt.Sprintf("print ended (printer %s) at layer %d", state, layer)
	}
	if state == domain.StateIdle {
		return WaitEnded, "printer idle, no print running"
	}
	return WaitPending, "" // e.g. homing or heating before the print starts
}

// Result is what Wait returns.
type WaitResult struct {
	Outcome WaitOutcome
	Reason  string
	File    string
	Layer   int // current_layer at the verdict
}

// Options tunes Wait.
type WaitOptions struct {
	// Poll is how often LatestStatus is checked besides pushes (default 1 s).
	Poll time.Duration
	// StaleAfter ends the wait when the connection has been down this long (default 2 min).
	StaleAfter time.Duration
	// Nudge, if set, wakes Wait early when a status is pushed.
	Nudge <-chan struct{}
}

// WaitService blocks until a print reaches a layer or a state. It follows
// the printer's live status and never sends a command.
type WaitService struct {
	status domain.StatusFollower
	files  domain.FileLister
}

// NewWaitService returns a WaitService that follows status and looks layer
// totals up in files.
func NewWaitService(status domain.StatusFollower, files domain.FileLister) *WaitService {
	return &WaitService{status: status, files: files}
}

// Wait follows the status until t is met or the print ends. A timeout or
// cancelled ctx gives Ended with the reason.
func (w *WaitService) Wait(ctx context.Context, t WaitTarget, o WaitOptions) WaitResult {
	if o.Poll == 0 {
		o.Poll = time.Second
	}
	if o.StaleAfter == 0 {
		o.StaleAfter = 2 * time.Minute
	}
	tick := time.NewTicker(o.Poll)
	defer tick.Stop()
	seen := false
	lastUp := time.Now()
	var last *domain.Status
	// The first status only says which exceptions are already listed.
	var watch domain.ExceptionWatch
	for {
		if w.status.Connected(ctx) {
			lastUp = time.Now()
		} else if time.Since(lastUp) > o.StaleAfter {
			return WaitResult{Outcome: WaitEnded, Reason: "lost the printer connection for " + o.StaleAfter.String()}
		}
		if st := w.status.LatestStatus(ctx); st != nil {
			var raised []int
			if st != last {
				raised = watch.Observe(st)
			}
			last = st
			out, why := DecideWait(st, t, seen, raised)
			if st.MachineStatus.Status == domain.StatePrinting {
				seen = true
			}
			if out != WaitPending {
				return WaitResult{Outcome: out, Reason: why, File: st.PrintStatus.Filename, Layer: st.PrintStatus.CurrentLayer}
			}
		}
		select {
		case <-ctx.Done():
			r := WaitResult{Outcome: WaitEnded}
			if last != nil {
				r.File, r.Layer = last.PrintStatus.Filename, last.PrintStatus.CurrentLayer
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) && t.Bed() {
				if last != nil {
					r.Reason = fmt.Sprintf("timeout: bed %.1f °C, waiting for %s", last.HeaterBed.Temperature, t.bedWant())
				} else {
					r.Reason = "timeout: no bed temperature received, waiting for " + t.bedWant()
				}
			} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				r.Reason = fmt.Sprintf("timeout at layer %d", r.Layer)
			} else {
				r.Reason = "interrupted"
			}
			return r
		case <-tick.C:
		case <-o.Nudge:
		}
	}
}

// reportLookupTimeout bounds the layer-count lookup of Report.
const reportLookupTimeout = 5 * time.Second

// Report formats the one-line result of a wait (see WaitLine). For a layer
// that was reached it adds the file's layer count, read from the file list
// while the connection is still up. The lookup is short and runs even if
// ctx has just ended.
func (w *WaitService) Report(ctx context.Context, r WaitResult, t WaitTarget) string {
	total := 0
	if r.Outcome == WaitReached && !t.Finished && !t.Idle && !t.Bed() && w.status.Connected(ctx) {
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportLookupTimeout)
		total = w.TotalLayers(lctx, r.File)
		cancel()
	}
	return WaitLine(r, t, total)
}

// TotalLayers looks up a file's layer count in the file list (the status has
// only the current layer). It returns 0 if unknown. Read-only.
func (w *WaitService) TotalLayers(ctx context.Context, file string) int {
	n, _ := findLayers(ctx, w.files, file)
	return n
}

// findLayers pages through the printer's internal storage for file and
// returns its layer count and whether the file was found.
func findLayers(ctx context.Context, files domain.FileLister, file string) (int, bool) {
	if file == "" {
		return 0, false
	}
	for off := 0; off < 500; off += 100 {
		fl, err := files.ListFiles(ctx, domain.FileListParams{Storage: domain.StorageLocal, Offset: off, Limit: 100})
		if err != nil {
			return 0, false
		}
		for _, f := range fl.Files {
			if f.Filename == file || strings.TrimPrefix(file, "/") == f.Filename {
				return f.Layer, true
			}
		}
		if off+len(fl.Files) >= fl.Total || len(fl.Files) == 0 {
			break
		}
	}
	return 0, false
}

// WaitLine formats the one-line result, e.g.
// "layer 4 of 50 reached (fit-tubes-black.gcode)".
func WaitLine(r WaitResult, t WaitTarget, total int) string {
	if t.Bed() {
		return r.Reason
	}
	file := ""
	if r.File != "" {
		file = " (" + path.Base(r.File) + ")"
	}
	if r.Outcome == WaitReached {
		if t.Idle {
			return "printer idle" + file
		}
		if t.Finished {
			return "print finished" + file
		}
		if total > 0 {
			return fmt.Sprintf("layer %d of %d reached%s", r.Layer, total, file)
		}
		return fmt.Sprintf("layer %d reached%s", r.Layer, file)
	}
	return r.Reason + file
}
