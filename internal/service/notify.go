// Package service holds the tool's logic. Its types depend only on the ports
// in internal/domain: the printer, the slicer, the local files and the
// notification service are handed in by the commands.
//
//   - Watcher keeps the daemon's one status stream open; StatusFeed hands
//     each status to the notifier and to any number of readers.
//   - NotifyService turns the status stream into notifications and delivers
//     them with retries.
//   - WaitService blocks until a print reaches a layer or a state (replicator wait).
//   - PrintService starts prints and guards the commands that must not run
//     during one.
//   - ResolvePrinter works out which printer to dial.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// startNameWait is how long a "Print started" notification waits for the
// file name. The status that flips the printer to printing often arrives
// before the one that carries the name.
const startNameWait = 30 * time.Second

// NotifyConfig configures a NotifyService.
type NotifyConfig struct {
	// Notifier delivers the notifications (required).
	Notifier domain.Notifier
	// Logger defaults to discard.
	Logger *slog.Logger

	// A delivery that fails is retried, waiting RetryMin (default 5s) at
	// first and doubling up to RetryMax (default 2m), for up to RetryFor
	// (default 1h) before it is dropped. A failure the notifier reports as
	// domain.ErrNotificationRejected (a wrong destination or credential) is not retried.
	RetryMin, RetryMax, RetryFor time.Duration
}

// NotifyService turns the printer's status stream into notifications:
// print started, finished, stopped, failed, paused (with the filament runout
// reason), new exception codes, and a switch to a spool not yet used in the
// job (the printer's own auto-refill at a clean run-out) or made while the
// print is paused (by hand, or the jam fallback's load; the jam fallback
// tells its own steps, under titles of its own). Each fires on a state
// transition; terminal events fire at most once per job. An exception is
// told when it is raised, not for as long as the printer keeps listing it.
type NotifyService struct {
	cfg NotifyConfig
	log *slog.Logger

	mu     sync.Mutex
	prev   *snapshot
	job    string
	sent   map[string]bool
	closed bool
	// watch tells the exceptions that are raised from those still listed;
	// fresh holds the ones raised since the print last ran on (see Observe).
	watch domain.ExceptionWatch
	fresh map[int]bool

	// pendingStart is a "Print started" held until the file name is known.
	pendingStart *domain.Notification
	pendingAt    time.Time
	now          func() time.Time

	queue chan domain.Notification
	done  chan struct{}
	// cancelSend ends the sender's context when Close gives up flushing; it
	// aborts deliveries and retries.
	cancelSend context.CancelFunc
}

// NewNotifyService starts a notifier. Call Close to stop it. The sender it
// starts keeps ctx's values but not its cancellation: it is its own
// subsystem, which outlives any one status and stops when Close says so.
func NewNotifyService(ctx context.Context, cfg NotifyConfig) *NotifyService {
	if cfg.RetryMin <= 0 {
		cfg.RetryMin = 5 * time.Second
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = 2 * time.Minute
	}
	cfg.RetryMax = max(cfg.RetryMax, cfg.RetryMin)
	if cfg.RetryFor <= 0 {
		cfg.RetryFor = time.Hour
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	n := &NotifyService{
		cfg: cfg, log: cfg.Logger, sent: map[string]bool{}, now: time.Now,
		queue: make(chan domain.Notification, 32), done: make(chan struct{}),
	}
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	n.cancelSend = cancel
	go n.sender(sctx)
	return n
}

// Observe feeds one merged status. The first call only sets the baseline.
func (n *NotifyService) Observe(st *domain.Status) {
	if st == nil {
		return
	}
	cur := snap(st)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	prev := n.prev
	raised := n.watch.Observe(st)
	if prev != nil {
		cur.carry(*prev)
	}
	// An exception counts as the reason of a pause from the status that
	// raises it until the print runs on, or the code is no longer listed.
	if prev != nil && prev.paused() && !cur.paused() {
		n.fresh = nil
	}
	for c := range n.fresh {
		if !slices.Contains(cur.Exceptions, c) {
			delete(n.fresh, c)
		}
	}
	for _, c := range raised {
		if n.fresh == nil {
			n.fresh = map[int]bool{}
		}
		n.fresh[c] = true
	}
	n.prev = &cur
	if prev == nil {
		// Baseline. After a Reset on the same job, keep its dedupe, so
		// finished/stopped/failed still go out at most once per job.
		if j := cur.job(); j == "" || j != n.job {
			n.resetJob(cur)
		}
		return
	}
	if j := cur.job(); cur.State == domain.StatePrinting && j != "" && j != n.job {
		n.resetJob(cur)
	}
	if p := n.pendingStart; p != nil &&
		(cur.Filename != "" || cur.State != domain.StatePrinting || n.now().Sub(n.pendingAt) >= startNameWait) {
		if cur.Filename != "" {
			p.Message = startMessage(cur)
		}
		n.pendingStart = nil
		n.sent[keyStarted] = true
		n.enqueue(*p)
	}
	for _, ev := range transitions(*prev, cur, raised, n.fresh) {
		if ev.Key == keyStarted {
			n.resetJob(cur)
			if cur.Filename == "" {
				n.pendingStart, n.pendingAt = &ev, n.now()
				continue
			}
		}
		if ev.Key != "" {
			if n.sent[ev.Key] {
				continue
			}
			n.sent[ev.Key] = true
		}
		n.enqueue(ev)
	}
}

// Reset makes the next status a baseline again, as after a reconnect: what
// changed while the connection was down is not reported. A held "Print
// started" is sent now.
func (n *NotifyService) Reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	n.prev = nil
	n.watch.Reset()
	n.fresh = nil
	if p := n.pendingStart; p != nil {
		n.pendingStart = nil
		n.sent[keyStarted] = true
		n.enqueue(*p)
	}
}

// Send queues a notification of another service (the spool tracking, the
// jam fallback) behind those already queued. It is dropped once
// the notifier is closed.
func (n *NotifyService) Send(ev domain.Notification) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return
	}
	n.enqueue(ev)
}

func (n *NotifyService) enqueue(ev domain.Notification) {
	select {
	case n.queue <- ev:
	default:
		n.log.Warn("notification queue full; dropping", "title", ev.Title)
	}
}

// resetJob starts per-job dedupe for cur's job. The spool in use at the
// start does not count as a switch.
func (n *NotifyService) resetJob(cur snapshot) {
	n.job, n.sent = cur.job(), map[string]bool{}
	for _, sp := range cur.usedSpools() {
		n.sent[spoolKey(sp)] = true
	}
}

// Close stops the sender after flushing queued notifications (up to a few
// seconds).
func (n *NotifyService) Close() {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return
	}
	n.closed = true
	if p := n.pendingStart; p != nil {
		n.pendingStart = nil
		n.enqueue(*p)
	}
	close(n.queue)
	n.mu.Unlock()
	select {
	case <-n.done:
	case <-time.After(5 * time.Second):
		n.cancelSend() // abandon what is left
		<-n.done
	}
	n.cancelSend()
}

func (n *NotifyService) sender(ctx context.Context) {
	defer close(n.done)
	for ev := range n.queue {
		n.deliver(ctx, ev)
	}
}

// deliver sends one notification, retrying transient failures with backoff.
func (n *NotifyService) deliver(ctx context.Context, ev domain.Notification) {
	wait, start := n.cfg.RetryMin, time.Now()
	for {
		err := n.cfg.Notifier.Notify(ctx, ev)
		if err == nil {
			n.log.Info("notification sent", "title", ev.Title)
			return
		}
		if ctx.Err() != nil {
			n.log.Warn("notification send abandoned at shutdown", "title", ev.Title, "err", err)
			return
		}
		if !retryable(err) || time.Since(start)+wait > n.cfg.RetryFor {
			n.log.Warn("notification send failed; dropping", "title", ev.Title, "err", err)
			return
		}
		n.log.Warn("notification send failed; retrying", "title", ev.Title, "err", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			n.log.Warn("notification send abandoned at shutdown", "title", ev.Title)
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, n.cfg.RetryMax)
	}
}

// retryable: a failure is worth repeating unless the notifier says the
// message was refused for good.
func retryable(err error) bool { return !errors.Is(err, domain.ErrNotificationRejected) }

// snapshot is the part of the status the notifier compares.
type snapshot struct {
	State      domain.MachineState
	Sub        int
	Progress   int
	Filename   string
	UUID       string
	Exceptions []int
	ActiveTray int // tray_id, -1 if none or no Canvas
	// LastTray is the last tray that was active: ActiveTray, or the one
	// before it while none is (a spool change passes through "none"); -1
	// if none has been seen.
	LastTray int
	// noTray says the Canvas itself reported no active tray (as opposed to
	// a status without the Canvas, or a Canvas without active_tray_id).
	noTray bool
	// Gap says the Canvas reported no active tray during the running print,
	// since the last tray that was active, or, if none is known, since the
	// print was first seen.
	Gap   bool
	Trays map[int]domain.Tray
}

// filamentOperation reports whether the printer is loading or unloading
// filament.
func filamentOperation(s domain.MachineState) bool {
	return s == domain.StateFilamentOperating || s == domain.StateFilamentOperating2 || s == domain.StateExtruderOperating
}

// carry takes over from the snapshot before what a status in the middle of
// a spool change does not say. A paused print whose printer goes off to load
// or unload filament is still that paused print: it has not ended, and it
// does not start again when the printer comes back. And while no tray is
// active, the last one that was is remembered, so the change is seen whole.
func (s *snapshot) carry(prev snapshot) {
	if prev.State == domain.StatePrinting && prev.paused() && filamentOperation(s.State) {
		s.State, s.Sub = prev.State, prev.Sub
		if s.Filename == "" && s.UUID == "" {
			s.Filename, s.UUID = prev.Filename, prev.UUID
		}
	}
	if s.ActiveTray < 0 {
		s.LastTray = prev.LastTray
		// A gap counts in the print it is seen in, once the print is under
		// way (not the load at its start).
		if s.State == domain.StatePrinting && s.job() != "" && s.job() == prev.job() {
			s.Gap = prev.Gap || (s.noTray && s.Progress > 0)
		}
	}
}

func snap(st *domain.Status) snapshot {
	s := snapshot{
		State: st.MachineStatus.Status, Sub: st.MachineStatus.SubStatus,
		Progress: st.MachineStatus.Progress,
		Filename: st.PrintStatus.Filename, UUID: st.PrintStatus.UUID,
		Exceptions: st.ExceptionCodes(), ActiveTray: -1, LastTray: -1,
	}
	if cv := st.CanvasInfo; cv != nil {
		// A Canvas pushed without active_tray_id says nothing of the active
		// tray: its 0 is not Spool 1.
		if !cv.ActiveTrayMissing {
			s.ActiveTray, s.LastTray = cv.ActiveTrayID, cv.ActiveTrayID
			s.noTray = cv.ActiveTrayID < 0
		}
		s.Trays = map[int]domain.Tray{}
		for _, c := range cv.CanvasList {
			if c.CanvasID != cv.ActiveCanvasID && len(cv.CanvasList) > 1 {
				continue
			}
			for _, t := range c.TrayList {
				s.Trays[t.TrayID] = t
			}
		}
	}
	return s
}

func (s snapshot) job() string {
	if s.UUID != "" {
		return s.UUID
	}
	return s.Filename
}

func (s snapshot) usedSpools() []int {
	if s.ActiveTray < 0 {
		return nil
	}
	return []int{s.ActiveTray + 1}
}

func (s snapshot) paused() bool  { return s.Sub == 2502 || s.Sub == 2505 }
func (s snapshot) stopped() bool { return s.Sub == 2503 || s.Sub == 2504 }
func (s snapshot) name() string {
	if s.Filename == "" {
		return "the print"
	}
	return path.Base(s.Filename)
}

const (
	keyStarted  = "started"
	keyFinished = "finished"
	keyStopped  = "stopped"
	keyFailed   = "failed"
)

func spoolKey(spool int) string { return "spool:" + strconv.Itoa(spool) }

// transitions returns the notifications for one status change. Keyed
// notifications are deduped per job by the caller. raised are the exception
// codes this status raises; fresh are those raised since the print last ran
// on, which is what a pause can be blamed on: a code that is merely still
// listed from an earlier pause is neither announced nor given as a reason.
func transitions(prev, cur snapshot, raised []int, fresh map[int]bool) []domain.Notification {
	var out []domain.Notification
	mentioned := map[int]bool{}

	printing := cur.State == domain.StatePrinting
	wasPrinting := prev.State == domain.StatePrinting
	newJob := printing && wasPrinting && cur.job() != "" && prev.job() != "" && cur.job() != prev.job()

	if printing && (!wasPrinting || newJob) {
		out = append(out, domain.Notification{
			Kind: domain.NotifyPrintStarted, Title: "Print started", Message: startMessage(cur),
			Priority: 3, Tags: []string{"printer"}, Key: keyStarted,
		})
	}

	if printing && cur.paused() && !prev.paused() {
		msg := "Paused " + cur.name() + fmt.Sprintf(" at %d%%.", cur.Progress)
		prio, tags := 4, []string{"pause_button"}
		var reasons []string
		for _, c := range cur.Exceptions {
			if domain.IsFilamentRunout(c) && fresh[c] {
				reasons = append(reasons, fmt.Sprintf("%s (%d)", domain.ExceptionName(c), c))
				mentioned[c] = true
			}
		}
		if len(reasons) > 0 {
			msg += " Reason: " + strings.Join(reasons, ", ") + "."
			prio, tags = 5, []string{"warning", "pause_button"}
		}
		out = append(out, domain.Notification{Kind: domain.NotifyPrintPaused, Title: "Print paused", Message: msg, Priority: prio, Tags: tags})
	}

	finished := (cur.Sub == 2077 && prev.Sub != 2077) ||
		(wasPrinting && !printing && cur.State != domain.StateEmergencyStop && !prev.stopped() && max(prev.Progress, cur.Progress) >= 100)
	stopped := cur.stopped() && !prev.stopped()
	switch {
	case finished:
		out = append(out, domain.Notification{
			Kind: domain.NotifyPrintFinished, Title: "Print finished", Message: prev.nameOr(cur) + " is done.",
			Priority: 4, Tags: []string{"white_check_mark"}, Key: keyFinished,
		})
	case stopped:
		out = append(out, domain.Notification{
			Kind: domain.NotifyPrintStopped, Title: "Print stopped", Message: fmt.Sprintf("%s was stopped at %d%%.", prev.nameOr(cur), prev.Progress),
			Priority: 3, Tags: []string{"stop_sign"}, Key: keyStopped,
		})
	case wasPrinting && !printing && !prev.stopped() && prev.Sub != 2077:
		msg := fmt.Sprintf("%s ended at %d%% (printer state: %s).", prev.nameOr(cur), prev.Progress, cur.State)
		kind, title := domain.NotifyPrintFailed, "Print failed"
		if cur.State == domain.StateEmergencyStop {
			kind, title = domain.NotifyEmergencyStop, "Emergency stop"
			msg = fmt.Sprintf("Emergency stop during %s at %d%%.", prev.nameOr(cur), prev.Progress)
		}
		out = append(out, domain.Notification{Kind: kind, Title: title, Message: msg, Priority: 5, Tags: []string{"rotating_light"}, Key: keyFailed})
	case cur.State == domain.StateEmergencyStop && prev.State != domain.StateEmergencyStop:
		out = append(out, domain.Notification{Kind: domain.NotifyEmergencyStop, Title: "Emergency stop", Message: "The printer is in emergency stop.", Priority: 5, Tags: []string{"rotating_light"}})
	}

	for _, c := range raised {
		if mentioned[c] {
			continue
		}
		out = append(out, domain.Notification{
			Kind: domain.NotifyPrinterException, Title: "Printer exception", Message: fmt.Sprintf("%s (code %d).", domain.ExceptionName(c), c),
			Priority: 5, Tags: []string{"warning"},
		})
	}

	// A switch: the active tray is another than the last one that was, or,
	// with none known before, a tray became active after the Canvas reported
	// none during the print. The source is the last tray that was active,
	// across any gap with none; unknown, it is not named.
	if printing && cur.ActiveTray >= 0 && cur.ActiveTray != prev.LastTray && (prev.LastTray >= 0 || prev.Gap) {
		sp := cur.ActiveTray + 1
		msg := fmt.Sprintf("Switched to Spool %d", sp)
		if prev.LastTray >= 0 {
			msg = fmt.Sprintf("Switched from Spool %d to Spool %d", prev.LastTray+1, sp)
		}
		if t, ok := cur.Trays[cur.ActiveTray]; ok {
			if d := strings.TrimSpace(strings.Join([]string{t.Brand, t.FilamentName, t.FilamentColor}, " ")); d != "" {
				msg += " (" + d + ")"
			}
		}
		// During a running print only the first switch to a spool is told
		// (the printer's auto-refill at a clean run-out; a multi-colour
		// print would flood). A switch made while the print is paused is
		// somebody's doing (by hand, or the jam fallback's load) and always
		// told.
		key, during := spoolKey(sp), " during "+cur.name()+"."
		if cur.paused() {
			key, during = "", " while "+cur.name()+" was paused."
		}
		out = append(out, domain.Notification{
			Kind: domain.NotifySpoolSwitched, Title: "Spool switched", Message: msg + during,
			Priority: 3, Tags: []string{"arrows_counterclockwise"}, Key: key,
		})
	}
	return out
}

func startMessage(s snapshot) string { return "Printing " + s.name() + "." }

// nameOr names the job from prev, falling back to cur (the firmware may clear
// the file name when a print ends).
func (s snapshot) nameOr(cur snapshot) string {
	if s.Filename != "" {
		return s.name()
	}
	return cur.name()
}
