package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

// recorder is a stub domain.Notifier: it keeps what it was asked to send.
type recorder struct {
	mu    sync.Mutex
	calls int
	sent  []domain.Notification
	// fail, if set, decides each call (1-based); a non-nil error fails it.
	fail func(call int) error
}

func (r *recorder) Notify(_ context.Context, n domain.Notification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.fail != nil {
		if err := r.fail(r.calls); err != nil {
			return err
		}
	}
	r.sent = append(r.sent, n)
	return nil
}

func (r *recorder) titles() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return titles(r.sent)
}

// newTest starts a NotifyService that delivers to a fresh recorder.
func newTest(t *testing.T, cfg NotifyConfig) (*NotifyService, *recorder) {
	t.Helper()
	r := &recorder{}
	cfg.Notifier = r
	return NewNotifyService(context.Background(), cfg), r
}

// st builds a status from JSON fragments.
func st(t *testing.T, s string) *domain.Status {
	t.Helper()
	out, err := printer.DecodeStatus([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func statusJSON(state, sub, progress int, file, uuid string, exc string, activeTray int) string {
	if exc == "" {
		exc = "[]"
	}
	b, _ := json.Marshal(map[string]any{
		"machine_status": map[string]any{"status": state, "sub_status": sub, "progress": progress, "exception_status": json.RawMessage(exc)},
		"print_status":   map[string]any{"filename": file, "uuid": uuid},
		"canvas_info": map[string]any{"active_canvas_id": 0, "active_tray_id": activeTray, "canvas_list": []any{
			map[string]any{"canvas_id": 0, "tray_list": []any{
				map[string]any{"tray_id": 0, "brand": "ELEGOO", "filament_name": "PLA+", "filament_color": "#FF0000", "status": 1},
				map[string]any{"tray_id": 1, "brand": "ELEGOO", "filament_name": "PLA+", "filament_color": "#FF0000", "status": 1},
			}},
		}},
	})
	return string(b)
}

func titles(ns []domain.Notification) string {
	var t []string
	for _, n := range ns {
		t = append(t, n.Title)
	}
	return strings.Join(t, "|")
}

// kinds has the kind of each title that transitions gives.
var kinds = map[string]domain.NotificationKind{
	"Print started":     domain.NotifyPrintStarted,
	"Print paused":      domain.NotifyPrintPaused,
	"Print finished":    domain.NotifyPrintFinished,
	"Print stopped":     domain.NotifyPrintStopped,
	"Print failed":      domain.NotifyPrintFailed,
	"Emergency stop":    domain.NotifyEmergencyStop,
	"Printer exception": domain.NotifyPrinterException,
	"Spool switched":    domain.NotifySpoolSwitched,
}

func TestTransitions(t *testing.T) {
	idle := snap(st(t, statusJSON(1, 0, 0, "", "", "", 0)))
	printing := snap(st(t, statusJSON(2, 2075, 10, "part.gcode", "u1", "", 0)))
	for _, tc := range []struct {
		name       string
		prev, cur  snapshot
		want       string
		wantSubstr string
	}{
		{"start", idle, printing, "Print started", "part.gcode"},
		{"progress", printing, snap(st(t, statusJSON(2, 2075, 20, "part.gcode", "u1", "", 0))), "", ""},
		{"pause", printing, snap(st(t, statusJSON(2, 2502, 30, "part.gcode", "u1", "", 0))), "Print paused", "30%"},
		{"runout", printing, snap(st(t, statusJSON(2, 2505, 30, "part.gcode", "u1", "[1211]", 0))), "Print paused", "1211"},
		{"finished sub", printing, snap(st(t, statusJSON(2, 2077, 100, "part.gcode", "u1", "", 0))), "Print finished", "part.gcode"},
		{"finished state", snap(st(t, statusJSON(2, 2075, 100, "part.gcode", "u1", "", 0))), idle, "Print finished", "part.gcode"},
		{"stopped", printing, snap(st(t, statusJSON(2, 2504, 10, "part.gcode", "u1", "", 0))), "Print stopped", "10%"},
		{"failed", printing, idle, "Print failed", "10%"},
		{"after stop", snap(st(t, statusJSON(2, 2504, 10, "part.gcode", "u1", "", 0))), idle, "", ""},
		{"estop", printing, snap(st(t, statusJSON(14, 0, 10, "part.gcode", "u1", "", 0))), "Emergency stop", ""},
		{"exception", printing, snap(st(t, statusJSON(2, 2075, 10, "part.gcode", "u1", "[1301]", 0))), "Printer exception", "1301"},
		{"spool switch", printing, snap(st(t, statusJSON(2, 2075, 10, "part.gcode", "u1", "", 1))), "Spool switched", "Spool 1 to Spool 2"},
		{"spool change idle", idle, snap(st(t, statusJSON(1, 0, 0, "", "", "", 1))), "", ""},
		{"exception still listed", snap(st(t, statusJSON(2, 2075, 10, "part.gcode", "u1", "[1263]", 0))),
			snap(st(t, statusJSON(2, 2075, 11, "part.gcode", "u1", "[1263]", 0))), "", ""},
		{"pause with a runout still listed", snap(st(t, statusJSON(2, 2075, 10, "part.gcode", "u1", "[109]", 0))),
			snap(st(t, statusJSON(2, 2502, 10, "part.gcode", "u1", "[109]", 0))), "Print paused", "at 10%."},
		{"spool switch while paused", snap(st(t, statusJSON(2, 2502, 10, "part.gcode", "u1", "", 0))),
			snap(st(t, statusJSON(2, 2502, 10, "part.gcode", "u1", "", 1))), "Spool switched", "while part.gcode was paused"},
		{"new job", printing, snap(st(t, statusJSON(2, 2075, 0, "next.gcode", "u2", "", 0))), "Print started", "next.gcode"},
	} {
		// What the status raises: the codes it lists that prev did not.
		var raised []int
		fresh := map[int]bool{}
		for _, c := range tc.cur.Exceptions {
			if !slices.Contains(tc.prev.Exceptions, c) {
				raised = append(raised, c)
				fresh[c] = true
			}
		}
		got := transitions(tc.prev, tc.cur, raised, fresh)
		if titles(got) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, titles(got), tc.want)
			continue
		}
		for _, n := range got {
			if n.Kind != kinds[n.Title] || n.Kind == "" {
				t.Errorf("%s: %q has the kind %q", tc.name, n.Title, n.Kind)
			}
		}
		if tc.wantSubstr != "" && !strings.Contains(got[0].Message, tc.wantSubstr) {
			t.Errorf("%s: message %q lacks %q", tc.name, got[0].Message, tc.wantSubstr)
		}
	}
}

func TestNotifierSendsAndDedupes(t *testing.T) {
	n, ns := newTest(t, NotifyConfig{})

	seq := []string{
		statusJSON(1, 0, 0, "", "", "", 0),                  // baseline
		statusJSON(2, 2075, 1, "part.gcode", "u1", "", 0),   // started
		statusJSON(2, 2075, 50, "part.gcode", "u1", "", 0),  // -
		statusJSON(2, 2075, 50, "part.gcode", "u1", "", 1),  // switched to Spool 2
		statusJSON(2, 2075, 60, "part.gcode", "u1", "", 0),  // back to Spool 1: already used
		statusJSON(2, 2075, 70, "part.gcode", "u1", "", 1),  // Spool 2 again: deduped
		statusJSON(2, 2077, 100, "part.gcode", "u1", "", 1), // finished
		statusJSON(2, 2075, 100, "part.gcode", "u1", "", 1), // bounce
		statusJSON(2, 2077, 100, "part.gcode", "u1", "", 1), // finished again: deduped
		statusJSON(1, 0, 0, "", "", "", 1),                  // idle after finish: no failure
		statusJSON(2, 2075, 1, "part.gcode", "u2", "", 1),   // started again (new job)
		statusJSON(2, 2077, 100, "part.gcode", "u2", "", 1), // finished
	}
	for _, s := range seq {
		n.Observe(st(t, s))
	}
	n.Close()
	want := "Print started|Spool switched|Print finished|Print started|Print finished"
	if got := ns.titles(); got != want {
		t.Errorf("sent %q\nwant %q", got, want)
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if len(ns.sent) > 0 {
		if first := ns.sent[0]; first.Priority == 0 || len(first.Tags) == 0 {
			t.Errorf("first notification %+v", first)
		}
	}
	n.Observe(st(t, seq[1])) // after Close: ignored, no panic
}

// The incident: a print paused on an extrusion failure, a spool was loaded
// by hand at the printer and the print resumed, with the printer still
// listing the exception.
func TestNotifierManualSpoolChangeWhilePaused(t *testing.T) {
	for _, tc := range []struct {
		name string
		seq  []string
		want string
	}{
		{"tray changes in place", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 0),       // baseline
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 0), // paused on the exception
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 1), // Spool 2 loaded by hand
			statusJSON(2, 2075, 41, "part.gcode", "u1", "[1263]", 1), // resumed; 1263 still listed
			statusJSON(2, 2075, 60, "part.gcode", "u1", "[1263]", 1),
			statusJSON(2, 2502, 60, "part.gcode", "u1", "[1263]", 1), // the operator pauses
		}, "Print paused|Printer exception|Spool switched|Print paused"},
		{"through no active tray", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 0),
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 0),
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", -1), // unloading
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 1),
			statusJSON(2, 2075, 41, "part.gcode", "u1", "[1263]", 1),
		}, "Print paused|Printer exception|Spool switched"},
		{"through the filament states", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 0),
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 0),
			statusJSON(3, 1133, 40, "part.gcode", "u1", "[1263]", -1), // filament operating: loading
			statusJSON(4, 1136, 40, "", "", "[1263]", 1),              // loading completed, no file name
			statusJSON(2, 2505, 40, "part.gcode", "u1", "[1263]", 1),  // paused again
			statusJSON(2, 2075, 41, "part.gcode", "u1", "[1263]", 1),  // resumed: not a new start
		}, "Print paused|Printer exception|Spool switched"},
		{"back to a spool used before", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 0),
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 1), // auto-refill to Spool 2
			statusJSON(2, 2502, 41, "part.gcode", "u1", "", 1), // paused
			statusJSON(2, 2502, 41, "part.gcode", "u1", "", 0), // back to Spool 1 by hand: told, though used before
			statusJSON(2, 2075, 42, "part.gcode", "u1", "", 0),
		}, "Spool switched|Print paused|Spool switched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, ns := newTest(t, NotifyConfig{})
			for _, s := range tc.seq {
				n.Observe(st(t, s))
			}
			n.Close()
			if got := ns.titles(); got != tc.want {
				t.Errorf("sent %q\nwant %q", got, tc.want)
			}
			ns.mu.Lock()
			defer ns.mu.Unlock()
			for _, sent := range ns.sent {
				// The operator's pause is not blamed on the stale exception.
				if sent.Title == "Print paused" && strings.Contains(sent.Message, "60%") && strings.Contains(sent.Message, "Reason") {
					t.Errorf("the later pause gives a reason: %q", sent.Message)
				}
			}
		})
	}
}

// An exception the printer still lists after a reconnect is not new; one it
// raises again, with a later time, is.
func TestNotifierExceptionRaisedAgain(t *testing.T) {
	withTime := func(base string, at int64) *domain.Status {
		s := st(t, base)
		s.Exception = &domain.Exception{ExceptionCode: map[string]domain.ExceptionInfo{"1263": {Time: at}}}
		return s
	}
	base := statusJSON(2, 2075, 40, "part.gcode", "u1", "[1263]", 0)
	n, ns := newTest(t, NotifyConfig{})
	n.Observe(withTime(base, 100)) // baseline: listed, not told
	n.Observe(withTime(base, 100))
	n.Reset()
	n.Observe(withTime(base, 100)) // after a reconnect: still not told
	n.Observe(withTime(base, 250)) // raised again
	n.Observe(withTime(base, 250))
	n.Close()
	if got := ns.titles(); got != "Printer exception" {
		t.Errorf("sent %q, want one Printer exception", got)
	}
}

func TestNotifierBaselineMidPrint(t *testing.T) {
	n, ns := newTest(t, NotifyConfig{})
	n.Observe(st(t, statusJSON(2, 2075, 40, "part.gcode", "u1", "", 0)))
	n.Observe(st(t, statusJSON(2, 2075, 41, "part.gcode", "u1", "", 0)))
	n.Observe(st(t, statusJSON(2, 2502, 41, "part.gcode", "u1", "[109]", 0)))
	n.Close()
	if got := ns.titles(); got != "Print paused" {
		t.Errorf("sent %q", got)
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if len(ns.sent) == 1 && !strings.Contains(ns.sent[0].Message, "Filament runout") {
		t.Errorf("message %q", ns.sent[0].Message)
	}
}

// noCanvasJSON is a printing status without canvas_info, as a full status
// read in the middle of a print comes.
func noCanvasJSON(progress int) string {
	b, _ := json.Marshal(map[string]any{
		"machine_status": map[string]any{"status": 2, "sub_status": 2075, "progress": progress, "exception_status": []int{}},
		"print_status":   map[string]any{"filename": "part.gcode", "uuid": "u1"},
	})
	return string(b)
}

// partialCanvasJSON is a printing status whose canvas_info lacks
// active_tray_id: a pushed delta of the tray list merged into a status that
// had no canvas_info.
func partialCanvasJSON(progress int) string {
	b, _ := json.Marshal(map[string]any{
		"machine_status": map[string]any{"status": 2, "sub_status": 2075, "progress": progress, "exception_status": []int{}},
		"print_status":   map[string]any{"filename": "part.gcode", "uuid": "u1"},
		"canvas_info": map[string]any{"canvas_list": []any{
			map[string]any{"canvas_id": 0, "tray_list": []any{
				map[string]any{"tray_id": 2, "brand": "ELEGOO", "filament_name": "PLA+", "status": 0},
			}},
		}},
	})
	return string(b)
}

// The source of a switch is the spool last active, across a spell with none
// active and statuses that do not say which is; with none known, the message
// names no source.
func TestNotifierSpoolSwitchSource(t *testing.T) {
	for _, tc := range []struct {
		name string
		seq  []string
		want []string // the Spool switched messages
	}{
		{"spool 3 runs out, the printer switches to spool 2", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 2),  // baseline on Spool 3
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 2),  // -
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", -1), // ran out: no active spool
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 1),  // the printer switched to Spool 2
		}, []string{"Switched from Spool 3 to Spool 2 (ELEGOO PLA+ #FF0000) during part.gcode."}},
		{"through a status without the Canvas and one without the active spool", []string{
			statusJSON(2, 2075, 40, "part.gcode", "u1", "", 2), // on Spool 3
			noCanvasJSON(41),      // a full status drops the Canvas
			partialCanvasJSON(41), // the tray list is pushed: no active_tray_id
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", -1), // no active spool
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 1),  // Spool 2
		}, []string{"Switched from Spool 3 to Spool 2 (ELEGOO PLA+ #FF0000) during part.gcode."}},
		{"previous spool unknown", []string{
			noCanvasJSON(40),      // baseline in the middle of a print: no Canvas
			partialCanvasJSON(41), // no active_tray_id
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", -1),
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 1),
		}, []string{"Switched to Spool 2 (ELEGOO PLA+ #FF0000) during part.gcode."}},
		{"the Canvas first seen in the middle of a print is no switch", []string{
			noCanvasJSON(40),
			statusJSON(2, 2075, 41, "part.gcode", "u1", "", 1),
		}, nil},
		{"the load at the start of a print is no switch", []string{
			statusJSON(1, 0, 0, "", "", "", -1),
			statusJSON(2, 2075, 0, "part.gcode", "u1", "", -1),
			statusJSON(2, 2075, 0, "part.gcode", "u1", "", 1),
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, ns := newTest(t, NotifyConfig{})
			for _, s := range tc.seq {
				n.Observe(st(t, s))
			}
			n.Close()
			ns.mu.Lock()
			defer ns.mu.Unlock()
			var got []string
			for _, sent := range ns.sent {
				if sent.Title == "Spool switched" {
					got = append(got, sent.Message)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("switch messages %q\nwant %q", got, tc.want)
			}
		})
	}
}

// The firmware flips to printing before it reports the file name; the start
// notification waits for the name, and falls back to "the print" if the name
// never comes.
func TestNotifierStartWaitsForName(t *testing.T) {
	idle := statusJSON(1, 0, 0, "", "", "", 0)
	noName := statusJSON(2, 2075, 0, "", "", "", 0)
	named := statusJSON(2, 2075, 1, "/local/jig.gcode", "u1", "", 0)
	for _, tc := range []struct {
		name    string
		seq     []string
		advance time.Duration // clock step before the last status
		want    string
	}{
		{"name arrives", []string{idle, noName, noName, named, named}, 0, "Printing jig.gcode."},
		{"name never comes", []string{idle, noName, noName}, startNameWait, "Printing the print."},
		{"ends first", []string{idle, noName, idle}, 0, "Printing the print."},
		{"name in first status", []string{idle, named}, 0, "Printing jig.gcode."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, ns := newTest(t, NotifyConfig{})
			clock := time.Unix(0, 0)
			n.now = func() time.Time { return clock }
			for i, s := range tc.seq {
				if i == len(tc.seq)-1 {
					clock = clock.Add(tc.advance)
				}
				n.Observe(st(t, s))
			}
			n.mu.Lock()
			held := n.pendingStart != nil
			n.mu.Unlock()
			if held {
				t.Fatal("start notification still held")
			}
			n.Close()
			ns.mu.Lock()
			defer ns.mu.Unlock()
			var starts []string
			for _, n := range ns.sent {
				if n.Title == "Print started" {
					starts = append(starts, n.Message)
				}
			}
			if len(starts) != 1 || starts[0] != tc.want {
				t.Errorf("start messages %q, want one %q", starts, tc.want)
			}
		})
	}
}
