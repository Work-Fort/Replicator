//go:build linux

package e2e_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// The lifetime print time: a baseline read off the printer's screen (`replicator
// lifetime set`) plus the jobs of the printer's history (method 1036) that
// ended after the time the reading covers, recorded by the daemon as it sees
// them. The values are made up.

// lifetimeAt is the time the tests' readings cover, in UTC (the commands
// run with TZ=UTC).
var lifetimeAt = time.Date(2025, 3, 4, 20, 15, 0, 0, time.UTC)

// historyPrinter is a fake printer whose history the test sets.
type historyPrinter struct {
	fp    *fakePrinter
	mu    sync.Mutex
	tasks []historyTask
}

func withHistory(fp *fakePrinter) *historyPrinter {
	hp := &historyPrinter{fp: fp}
	fp.answer(methodHistory, func(json.RawMessage) map[string]any {
		hp.mu.Lock()
		defer hp.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"history_task_list": hp.tasks})
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	})
	return hp
}

func (hp *historyPrinter) set(tasks ...historyTask) {
	hp.mu.Lock()
	hp.tasks = tasks
	hp.mu.Unlock()
}

func (hp *historyPrinter) reads() int { return len(hp.fp.RequestsFor(methodHistory)) }

// ended is a history entry that ended after (relative to lifetimeAt) and
// took dur.
func ended(id string, after, dur time.Duration, status int) historyTask {
	end := lifetimeAt.Add(after).Unix()
	return historyTask{TaskID: id, TaskName: id + ".gcode", Begin: end - int64(dur/time.Second), End: end, Status: status}
}

// apiLifetime is GET /v1/lifetime.
type apiLifetime struct {
	Set          bool   `json:"set"`
	Total        string `json:"total"`
	TotalS       int64  `json:"total_s"`
	Live         string `json:"live"`
	LiveS        int64  `json:"live_s"`
	BaselineS    int64  `json:"baseline_s"`
	VerifiedAt   string `json:"verified_at"`
	PrintsSince  int    `json:"prints_since"`
	PrintsSinceS int64  `json:"prints_since_s"`
	Prints       []struct {
		TaskID    string `json:"task_id"`
		DurationS int64  `json:"duration_s"`
		Status    int    `json:"status"`
	} `json:"prints"`
	MilestoneStepH int `json:"milestone_step_h"`
	NextMilestoneH int `json:"next_milestone_h"`
	LastMilestone  *struct {
		Hours    int  `json:"hours"`
		Notified bool `json:"notified"`
	} `json:"last_milestone"`
	Calibrations []struct {
		BaselineS  int64  `json:"baseline_s"`
		VerifiedAt string `json:"verified_at"`
	} `json:"calibrations"`
}

func (d *daemon) lifetime() apiLifetime {
	d.t.Helper()
	var out apiLifetime
	d.getJSON("/v1/lifetime", &out)
	return out
}

// restartForHistory stops the daemon and starts it again, and returns once
// the new one has read the history, as it does on connecting, and counts
// prints jobs since the baseline.
func restartForHistory(n *rig, hp *historyPrinter, prints int) {
	n.t.Helper()
	before := hp.reads()
	n.down()
	n.daemon = n.up()
	eventually(n.t, "the history read on connecting", func() bool { return hp.reads() > before })
	eventually(n.t, "the jobs of the history to be recorded", func() bool { return n.lifetime().PrintsSince == prints })
}

// TestLifetime: the counter before a baseline, a baseline alone, prints that
// ended before and after the reading (failed and cancelled ones count), a
// job that dropped off the history after it was recorded, a second reading,
// --json and replicator status.
func TestLifetime(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	hp := withHistory(n.fp)
	n.sb.set("TZ", "UTC")
	n.run()

	r := n.sb.run("lifetime", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t, "lifetime  not set: read the counter off the printer's screen and run `replicator lifetime set <duration> [--at <time>]`")

	// A baseline alone.
	r = n.sb.run("lifetime", "set", "100h05m", "--at", "2025-03-04 20:15", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"lifetime  100 h 05 min (screen)",
		"live      100 h 05 min (incl. print in progress)",
		"baseline  100 h 05 min, verified 2025-03-04 20:15",
		"since     +0 prints, 0 h 00 min",
		"milestone next at 150 h, last 100 h",
		"history   read: 0 prints new to the daemon")

	// Prints ended before and after the reading; the daemon reads them when
	// it connects again.
	hp.set(
		ended("t-before", -time.Minute, time.Hour, 1),
		ended("t-after", time.Hour, 2*time.Hour, 1),
		ended("t-cancelled", 3*time.Hour, 20*time.Minute, 3),
	)
	restartForHistory(n, hp, 2)
	if l := n.lifetime(); l.Total != "102 h 25 min" || l.PrintsSince != 2 {
		t.Errorf("after the prints: %+v", l)
	}

	// t-after drops off the history; it is still counted.
	hp.set(ended("t-cancelled", 3*time.Hour, 20*time.Minute, 3), ended("t-late", 6*time.Hour, time.Hour, 1))
	restartForHistory(n, hp, 3)
	r = n.sb.run("lifetime", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"lifetime  103 h 25 min (screen)",
		"live      103 h 25 min (incl. print in progress)",
		"baseline  100 h 05 min, verified 2025-03-04 20:15",
		"since     +3 prints, 3 h 20 min",
		"milestone next at 150 h, last 100 h")

	r = n.sb.run("lifetime", "--json", "--url", n.url)
	r.wantExit(t, 0)
	var got apiLifetime
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("--json: %v: %s", err, r.stdout)
	}
	if !got.Set || got.TotalS != (103*60+25)*60 || got.LiveS != got.TotalS || got.Live != "103 h 25 min" || got.BaselineS != (100*60+5)*60 || got.VerifiedAt != "2025-03-04T20:15:00Z" ||
		got.PrintsSince != 3 || got.PrintsSinceS != 200*60 || len(got.Prints) != 3 ||
		got.Prints[0].TaskID != "t-after" || got.Prints[1].Status != 3 || got.Prints[2].TaskID != "t-late" ||
		got.MilestoneStepH != 50 || got.NextMilestoneH != 150 || len(got.Calibrations) != 1 {
		t.Errorf("--json: %s", r.stdout)
	}

	r = n.sb.run("status", "--url", n.url)
	r.wantExit(t, 0)
	if want := "lifetime      103 h 25 min live, 103 h 25 min on screen (verified 2025-03-04 20:15, +3 prints)"; !strings.Contains(r.stdout, "\n"+want+"\n") {
		t.Errorf("replicator status lacks %q:\n%s", want, r.stdout)
	}

	// A second reading, later: it replaces the baseline, and only the prints
	// that ended after it are added. Both readings are kept.
	r = n.sb.run("lifetime", "set", "105:00", "--at", "2025-03-05 00:15", "--json", "--url", n.url)
	r.wantExit(t, 0)
	var res struct {
		apiLifetime
		Backfilled int `json:"backfilled"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("set --json: %v: %s", err, r.stdout)
	}
	if res.Total != "106 h 00 min" || res.PrintsSince != 1 || res.Prints[0].TaskID != "t-late" || len(res.Calibrations) != 2 ||
		res.Calibrations[0].BaselineS != 105*3600 || res.Calibrations[1].BaselineS != (100*60+5)*60 {
		t.Errorf("after the second reading: %s", r.stdout)
	}

	// Refused: a reading in the future, a counter that is not one.
	r = n.sb.run("lifetime", "set", "10h", "--at", time.Now().UTC().Add(48*time.Hour).Format("2006-01-02 15:04"), "--url", n.url)
	r.wantExit(t, 1)
	r = n.sb.run("lifetime", "set", "ten hours", "--url", n.url)
	r.wantExit(t, 2)
	n.stopClean()
}

// TestLifetimeMilestone: the total passes 150 h when a print ends (the
// printer reported neither its start nor its elapsed time while it ran), and
// the daemon records it, as not notified: it has no notifier. A restart
// changes nothing.
func TestLifetimeMilestone(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	hp := withHistory(n.fp)
	n.sb.set("TZ", "UTC")
	n.run()

	r := n.sb.run("lifetime", "set", "149h30m", "--at", "2025-03-04 20:15", "--url", n.url)
	r.wantExit(t, 0)

	// A print runs and finishes; the printer writes it to the history. The
	// daemon reads the history a few seconds after the print ended.
	n.startJob()
	hp.set(ended("job-1", time.Hour, 45*time.Minute, 1))
	n.finishJob()
	eventually(t, "the milestone recorded", func() bool { l := n.lifetime(); return l.LastMilestone != nil && l.LastMilestone.Hours == 150 })
	if l := n.lifetime(); l.LastMilestone == nil || l.LastMilestone.Hours != 150 || l.LastMilestone.Notified || l.NextMilestoneH != 200 {
		t.Errorf("after the milestone: %+v", l)
	}

	// The history is read again after a restart; the milestone stays.
	restartForHistory(n, hp, 1)
	if l := n.lifetime(); l.LastMilestone == nil || l.LastMilestone.Hours != 150 || l.NextMilestoneH != 200 {
		t.Errorf("after a restart: %+v", l)
	}
	n.stopClean()
}

// TestLifetimeLive: the live figure while idle, printing and paused. The
// print's start comes from its history entry; the live figure passes 150 h
// mid-print and the milestone is recorded then. The live figure does
// not jump at the end.
func TestLifetimeLive(t *testing.T) {
	t.Parallel()
	n := newRig(t, statusIdle)
	hp := withHistory(n.fp)
	n.sb.set("TZ", "UTC")
	n.run()

	r := n.sb.run("lifetime", "set", "149h30m", "--at", "2025-03-04 20:15", "--url", n.url)
	r.wantExit(t, 0)
	if l := n.lifetime(); l.LiveS != l.TotalS || l.TotalS != (149*60+30)*60 {
		t.Errorf("idle: %+v", l)
	}

	// A print started 45 min 30 s ago (the half minute keeps the figures
	// below off a minute boundary). The daemon reads the history a few
	// seconds after the start, finds the start time, and the live figure is
	// past 150 h.
	begin := time.Now().Add(-45*time.Minute - 30*time.Second).Unix()
	hp.set(historyTask{TaskID: "job-1", TaskName: "bracket.gcode", Begin: begin})
	n.startJob()
	eventually(t, "the milestone recorded", func() bool { l := n.lifetime(); return l.LastMilestone != nil && l.LastMilestone.Hours == 150 })
	l := n.lifetime()
	if l.TotalS != (149*60+30)*60 || l.LiveS < l.TotalS+45*60+30 || l.LiveS > l.TotalS+46*60 ||
		l.LastMilestone == nil || l.LastMilestone.Hours != 150 || l.LastMilestone.Notified || l.NextMilestoneH != 200 {
		t.Errorf("printing: %+v", l)
	}
	r = n.sb.run("lifetime", "--url", n.url)
	r.wantExit(t, 0)
	r.wantStdout(t,
		"lifetime  149 h 30 min (screen)",
		"live      150 h 15 min (incl. print in progress)",
		"baseline  149 h 30 min, verified 2025-03-04 20:15",
		"since     +0 prints, 0 h 00 min",
		"milestone next at 200 h, last 150 h")
	r = n.sb.run("status", "--url", n.url)
	r.wantExit(t, 0)
	if want := "\nlifetime      150 h 15 min live, 149 h 30 min on screen (verified 2025-03-04 20:15, +0 prints)\n"; !strings.Contains(r.stdout, want) {
		t.Errorf("replicator status lacks %q:\n%s", want, r.stdout)
	}
	// Paused: it keeps counting.
	n.pushState(deltaPause, "the pause", func(s apiStatus) bool { return s.SubState == "paused" })
	before := n.lifetime().LiveS
	time.Sleep(1100 * time.Millisecond)
	if l := n.lifetime(); l.LiveS <= before {
		t.Errorf("paused: live %d, was %d; want it growing", l.LiveS, before)
	}

	// The print ends; its history entry is end minus start. The live figure
	// just before the end is the total after it.
	end := time.Now().Unix()
	hp.set(historyTask{TaskID: "job-1", TaskName: "bracket.gcode", Begin: begin, End: end, Status: 1})
	last := n.lifetime().LiveS
	n.finishJob()
	eventually(t, "the print recorded", func() bool { return n.lifetime().PrintsSince == 1 })
	l = n.lifetime()
	if want := (149*60+30)*60 + end - begin; l.TotalS != want || l.LiveS != want {
		t.Errorf("after the end: total %d, live %d; want both %d", l.TotalS, l.LiveS, want)
	}
	if d := l.TotalS - last; d < -2 || d > 2 {
		t.Errorf("live %d just before the end, total %d after: a jump of %d s", last, l.TotalS, d)
	}

	n.stopClean()
}

// TestLifetimeConfig: a milestone step that is not a whole number of hours is
// refused: the daemon says so and exits.
func TestLifetimeConfig(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want string
		env        []string
	}{
		{"a bad step", "replicator daemon: lifetime.milestone.step: \"fifty\" is not a whole number of hours",
			[]string{"REPLICATOR_LIFETIME_MILESTONE_STEP", "fifty", "REPLICATOR_HOST", "printer.example", "REPLICATOR_ACCESS_CODE", "codeAA"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := runDaemon(t, newSandbox(t).set(tc.env...))
			r.wantExit(t, 1)
			if got := lines(r.stderr); len(got) != 1 || !strings.HasPrefix(got[0], tc.want) {
				t.Errorf("stderr:\n%s\nwant one line starting with %q", r.stderr, tc.want)
			}
		})
	}
}
