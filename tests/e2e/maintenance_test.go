//go:build linux

package e2e_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The maintenance reminder: the printer is serviced at every multiple of the
// interval (`replicator maintenance interval`) in lifetime print time; a service
// (`replicator maintenance done`) covers the marks at or below its figure, and
// the maintenance is due when the live figure reaches the next. The
// values are made up.

// apiMaintenance is GET /v1/maintenance.
type apiMaintenance struct {
	IntervalH   int   `json:"interval_h"`
	LifetimeSet bool  `json:"lifetime_set"`
	LiveS       int64 `json:"live_s"`
	Recorded    bool  `json:"recorded"`
	Last        *struct {
		DoneAt    string `json:"done_at"`
		LifetimeS int64  `json:"lifetime_s"`
		Basis     string `json:"basis"`
		Note      string `json:"note"`
	} `json:"last"`
	SinceS       int64 `json:"since_s"`
	DueAtH       int   `json:"due_at_h"`
	LeftS        int64 `json:"left_s"`
	Due          bool  `json:"due"`
	LastReminder *struct {
		MarkH    int  `json:"mark_h"`
		Notified bool `json:"notified"`
	} `json:"last_reminder"`
	Services []struct {
		Basis string `json:"basis"`
	} `json:"services"`
}

func (d *daemon) maintenance() apiMaintenance {
	d.t.Helper()
	var out apiMaintenance
	d.getJSON("/v1/maintenance", &out)
	return out
}

// statusLine is the line of replicator status that starts with prefix, "" if none.
func statusLine(stdout, prefix string) string {
	for _, l := range lines(stdout) {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// TestMaintenance: the interval set; no service recorded; a service done
// earlier (--at), its figure from the baseline and the prints; the
// countdown; the mark reached mid-print by the live figure; a service clears it; a
// back-dated correction with its figure; the due mark following a changed
// interval. The CLI, --json and replicator status along the way.
func TestMaintenance(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	hp := withHistory(n.fp)
	n.sb.set("TZ", "UTC", "REPLICATOR_LIFETIME_MILESTONE_STEP", "0")
	n.run()

	// Not set up: no interval, no line in replicator status.
	r := n.sb.run("maintenance", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t, "last      no service recorded (replicator maintenance done)", "next due  reminder off (replicator maintenance interval <hours>)")
	r = n.sb.run("status", "--url", n.url)
	if got := statusLine(r.stdout, "maintenance"); got != "" {
		t.Errorf("replicator status without an interval: %q", got)
	}
	r = n.sb.run("maintenance", "interval", "100h", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t, "last      no service recorded (replicator maintenance done)", "next due  unknown: the lifetime print time is not set (replicator lifetime set)")
	r = n.sb.run("maintenance", "done", "--url", n.url)
	r.wantExit(t, 1)
	if !strings.Contains(r.stderr, "replicator lifetime set") {
		t.Errorf("done before the lifetime is set: %q", r.stderr)
	}

	// The counter read 10 min ago: no service, so the next mark above it.
	now := time.Now().UTC()
	read, serviced := now.Add(-10*time.Minute), now.Add(-5*time.Minute)
	r = n.sb.run("lifetime", "set", "230h", "--at", read.Format(time.RFC3339), "--url", n.url)
	r.wantExit(t, 0)
	r = n.sb.run("status", "--url", n.url)
	if got := statusLine(r.stdout, "maintenance"); got != "maintenance   due at 300 h, in 70 h (no service recorded: replicator maintenance done)" {
		t.Errorf("replicator status, no service: %q", got)
	}
	// The service was done 5 min ago.
	r = n.sb.run("maintenance", "done", "--at", serviced.Format(time.RFC3339), "--note", "belts", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"recorded  "+serviced.Format("2006-01-02 15:04")+", at 230 h 00 min (worked out from the recorded prints): belts",
		"last      "+serviced.Format("2006-01-02 15:04")+", at 230 h 00 min (worked out from the recorded prints): belts",
		"since     0 h 00 min of printing",
		"next due  at 300 h, in 70 h 00 min (every 100 h)")
	day := serviced.Format("2006-01-02")
	r = n.sb.run("status", "--url", n.url)
	if got, want := statusLine(r.stdout, "maintenance"), "maintenance   due at 300 h, in 70 h (last 230 h on "+day+")"; got != want {
		t.Errorf("replicator status: %q, want %q", got, want)
	}

	// A print of 69 h 30 min ended a minute ago.
	end := time.Now().Add(-time.Minute).Unix()
	long := historyTask{TaskID: "long", TaskName: "long.gcode", Begin: end - (69*60+30)*60, End: end, Status: 1}
	hp.set(long)
	restartForHistory(n, hp, 1)
	r = n.sb.run("maintenance", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"last      "+serviced.Format("2006-01-02 15:04")+", at 230 h 00 min (worked out from the recorded prints): belts",
		"since     69 h 30 min of printing",
		"next due  at 300 h, in 0 h 30 min (every 100 h)")
	r = n.sb.run("status", "--url", n.url)
	if got, want := statusLine(r.stdout, "maintenance"), "maintenance   due at 300 h, in 1 h (last 230 h on "+day+")"; got != want {
		t.Errorf("replicator status: %q, want %q", got, want)
	}
	r = n.sb.run("maintenance", "--json", "--url", n.url)
	r.wantExit(t, 0)
	var m apiMaintenance
	if err := json.Unmarshal([]byte(r.stdout), &m); err != nil || m.IntervalH != 100 || !m.Recorded || m.Last == nil || m.Last.Basis != "prints" ||
		m.Last.LifetimeS != 230*3600 || m.Last.Note != "belts" || m.SinceS != (69*60+30)*60 || m.DueAtH != 300 || m.LeftS != 30*60 || m.Due ||
		m.LastReminder != nil || len(m.Services) != 1 {
		t.Errorf("--json: %v: %s", err, r.stdout)
	}

	// A print started 31 min 30 s ago: the history read a few seconds after
	// the start finds it, and the live figure is past 300 h.
	begin := time.Now().Add(-31*time.Minute - 30*time.Second).Unix()
	hp.set(long, historyTask{TaskID: "job-1", TaskName: "bracket.gcode", Begin: begin})
	n.startJob()
	eventually(t, "the mark reached", func() bool { m := n.maintenance(); return m.Due && m.LastReminder != nil })
	m = n.maintenance()
	if !m.Due || m.LeftS > -60 || m.LastReminder == nil || m.LastReminder.MarkH != 300 || m.LastReminder.Notified {
		t.Errorf("due: %+v", m)
	}
	r = n.sb.run("status", "--url", n.url)
	if got, want := statusLine(r.stdout, "maintenance"), "maintenance   DUE at 300 h, now 300 h (last 230 h on "+day+")"; got != want {
		t.Errorf("replicator status while due: %q, want %q", got, want)
	}
	// The print ends; the daemon restarts.
	hp.set(long, historyTask{TaskID: "job-1", TaskName: "bracket.gcode", Begin: begin, End: time.Now().Unix(), Status: 1})
	n.finishJob()
	eventually(t, "the print recorded", func() bool { return n.lifetime().PrintsSince == 2 })
	restartForHistory(n, hp, 2)

	// A service: due no more; the next mark is 400 h.
	r = n.sb.run("maintenance", "done", "--note", "greased", "--url", n.url)
	r.wantExit(t, 0)
	if !strings.Contains(r.stdout, ", at 300 h 0") {
		t.Errorf("done:\n%s", r.stdout)
	}
	m = n.maintenance()
	if m.Due || m.SinceS != 0 || m.DueAtH != 400 || m.LastReminder != nil || m.Last == nil || m.Last.Basis != "live" || m.Last.Note != "greased" || len(m.Services) != 2 {
		t.Errorf("after the service: %+v", m)
	}

	// A correction, back-dated with its figure: the newest record is the
	// one in use, and its next mark (300 h) is reached already.
	r = n.sb.run("maintenance", "done", "--at", "2025-02-20 09:30", "--hours", "290h", "--url", n.url)
	r.wantExit(t, 0)
	if !strings.HasPrefix(r.stdout, "recorded  2025-02-20 09:30, at 290 h 00 min (given)\n") || !strings.Contains(r.stdout, "\nnext due  DUE at 300 h, ") {
		t.Errorf("done --hours:\n%s", r.stdout)
	}
	// Another interval: the next multiple of it above the service. Every
	// 50 h it is 300 h still; every 40 h, 320 h.
	r = n.sb.run("maintenance", "interval", "50", "--url", n.url)
	r.wantExit(t, 0)
	if m := n.maintenance(); m.IntervalH != 50 || m.DueAtH != 300 || !m.Due {
		t.Errorf("every 50 h: %+v", m)
	}
	n.sb.run("maintenance", "interval", "40", "--url", n.url).wantExit(t, 0)
	r = n.sb.run("status", "--url", n.url)
	if got := statusLine(r.stdout, "maintenance"); got != "maintenance   due at 320 h, in 20 h (last 290 h on 2025-02-20)" {
		t.Errorf("replicator status every 40 h: %q", got)
	}
	restartForHistory(n, hp, 2)
	n.stopClean()
}

// TestMaintenanceOff: no interval, then one set (whose mark is reached) and
// turned off: services are recorded, nothing is due while off, and replicator status has no maintenance line.
func TestMaintenanceOff(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	hp := withHistory(n.fp)
	n.sb.set("TZ", "UTC", "REPLICATOR_LIFETIME_MILESTONE_STEP", "0")
	n.run()

	r := n.sb.run("lifetime", "set", "230h", "--at", time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339), "--url", n.url)
	r.wantExit(t, 0)
	r = n.sb.run("maintenance", "done", "--url", n.url)
	r.wantExit(t, 0)
	// A print of 400 h ends after the service.
	end := time.Now().Unix()
	hp.set(historyTask{TaskID: "long", TaskName: "long.gcode", Begin: end - 400*3600, End: end, Status: 1})
	restartForHistory(n, hp, 1)
	for _, interval := range []string{"", "off"} {
		if interval != "" {
			// Set: 600 h is reached at once.
			n.sb.run("maintenance", "interval", "100", "--url", n.url).wantExit(t, 0)
			if m := n.maintenance(); !m.Due || m.DueAtH != 300 || m.LastReminder == nil || m.LastReminder.MarkH != 600 {
				t.Errorf("every 100 h: %+v", m)
			}
			n.sb.run("maintenance", "interval", interval, "--url", n.url).wantExit(t, 0)
		}
		r = n.sb.run("maintenance", "--url", n.url)
		r.wantExit(t, 0)
		if !strings.HasSuffix(r.stdout, "\nsince     400 h 00 min of printing\nnext due  reminder off (replicator maintenance interval <hours>)\n") {
			t.Errorf("maintenance:\n%s", r.stdout)
		}
		if m := n.maintenance(); m.IntervalH != 0 || m.Due || m.DueAtH != 0 || !m.Recorded {
			t.Errorf("off: %+v", m)
		}
		r = n.sb.run("status", "--url", n.url)
		if strings.Contains(r.stdout, "maintenance") {
			t.Errorf("replicator status:\n%s", r.stdout)
		}
		r = n.sb.run("status", "--json", "--url", n.url)
		if strings.Contains(r.stdout, "maintenance") {
			t.Errorf("replicator status --json:\n%s", r.stdout)
		}
	}
	n.stopClean()
}

// TestMaintenanceLog: the routine log through the CLI and REST: entries
// are recorded (now, back-dated with a figure), listed, filtered,
// shown as the latest per task in replicator maintenance and replicator status, and deleted;
// the service reminder is never affected.
func TestMaintenanceLog(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	n.sb.set("TZ", "UTC", "REPLICATOR_LIFETIME_MILESTONE_STEP", "0")
	n.run()

	r := n.sb.run("maintenance", "log", "add", "grease rods", "--url", n.url)
	r.wantExit(t, 1)
	if !strings.Contains(r.stderr, "replicator lifetime set") {
		t.Errorf("log add before the lifetime is set: %q", r.stderr)
	}
	n.sb.run("lifetime", "set", "230h", "--at", time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339), "--url", n.url).wantExit(t, 0)
	n.sb.run("maintenance", "interval", "100", "--url", n.url).wantExit(t, 0)

	r = n.sb.run("maintenance", "log", "add", "grease rods", "--note", "lithium", "--url", n.url)
	r.wantExit(t, 0)
	if !strings.HasPrefix(r.stdout, "recorded  #1  ") || !strings.HasSuffix(r.stdout, ", at 230 h 00 min  grease rods: lithium\n") {
		t.Errorf("log add:\n%s", r.stdout)
	}
	n.sb.run("maintenance", "log", "add", "tension belts", "--at", "2025-02-20 09:30", "--hours", "200h", "--url", n.url).wantExit(t, 0)
	n.sb.run("maintenance", "log", "add", "tension belts", "--at", "2025-03-01T10:00:00Z", "--hours", "210h", "--url", n.url).wantExit(t, 0)

	var list struct {
		Entries []struct {
			ID   int64  `json:"id"`
			Task string `json:"task"`
		} `json:"entries"`
	}
	n.getJSON("/v1/maintenance/log?task=tension+belts", &list)
	if len(list.Entries) != 2 || list.Entries[0].ID != 3 || list.Entries[1].ID != 2 {
		t.Errorf("GET /v1/maintenance/log?task: %+v", list)
	}
	n.getJSON("/v1/maintenance/log?limit=1", &list)
	if len(list.Entries) != 1 || list.Entries[0].ID != 1 {
		t.Errorf("GET /v1/maintenance/log?limit=1: %+v", list)
	}
	r = n.sb.run("maintenance", "log", "--json", "--url", n.url)
	r.wantExit(t, 0)
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil || len(list.Entries) != 3 {
		t.Errorf("log --json: %v: %s", err, r.stdout)
	}

	// The latest of each task, one line each; the reminder is untouched.
	r = n.sb.run("maintenance", "--url", n.url)
	r.wantExit(t, 0)
	ls := lines(r.stdout)
	if len(ls) != 4 || ls[0] != "last      no service recorded (replicator maintenance done)" || ls[1] != "next due  at 300 h, in 70 h 00 min (every 100 h)" ||
		!strings.HasPrefix(ls[2], "routine   grease rods: 0 h 00 min since, last ") || ls[3] != "routine   tension belts: 20 h 00 min since, last 2025-03-01 at 210 h 00 min" {
		t.Errorf("maintenance:\n%s", r.stdout)
	}
	r = n.sb.run("status", "--url", n.url)
	if got := statusLine(r.stdout, "routine       tension belts"); got != "routine       tension belts: 20 h 00 min since, last 2025-03-01 at 210 h 00 min" {
		t.Errorf("replicator status:\n%s", r.stdout)
	}
	if m := n.maintenance(); m.Recorded || m.Due || m.DueAtH != 300 || len(m.Services) != 0 {
		t.Errorf("reminder after the log: %+v", m)
	}

	// Delete one; the latest of its task is the earlier entry.
	n.sb.run("maintenance", "log", "delete", "3", "--url", n.url).wantExit(t, 0)
	r = n.sb.run("maintenance", "log", "delete", "3", "--url", n.url)
	r.wantExit(t, 1)
	if !strings.Contains(r.stderr, "no routine maintenance entry 3") {
		t.Errorf("delete again: %q", r.stderr)
	}
	n.getJSON("/v1/maintenance/log?task=tension+belts", &list)
	if len(list.Entries) != 1 || list.Entries[0].ID != 2 {
		t.Errorf("the log after the delete: %+v", list)
	}
	n.stopClean()
}
