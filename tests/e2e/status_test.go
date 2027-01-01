//go:build linux

package e2e_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// buildVersion asks the binary for its version.
func buildVersion(t *testing.T) string {
	t.Helper()
	r := newSandbox(t).run("version")
	r.wantExit(t, 0)
	return strings.TrimSpace(r.stdout)
}

// statusVaries is what of `replicator status` no test can know beforehand.
var statusVaries = regexp.MustCompile(`prt_[0-9a-f-]{36}|\d{4}-\d\d-\d\dT[0-9:]+Z`)

// statusLines checks the lines of `replicator status`. Its second line says what
// the daemon can do; it is checked for the notifier only, yes or no, which
// it ends with.
func statusLines(t *testing.T, r result, notifier string, want ...string) {
	t.Helper()
	got := lines(r.stdout)
	if len(got) < 2 || !strings.Contains(got[1], "notifier") || !strings.HasSuffix(got[1], " "+notifier) {
		t.Errorf("the second line of stdout does not say notifier %s:\n%s", notifier, r.stdout)
		return
	}
	// The ID and the times differ from run to run.
	rest := append([]string{got[0]}, got[2:]...)
	for i := range rest {
		rest[i] = statusVaries.ReplaceAllStringFunc(rest[i], func(m string) string {
			if strings.HasPrefix(m, "prt_") {
				return "{id}"
			}
			return "{time}"
		})
	}
	if !equal(rest, want) {
		t.Errorf("stdout besides its second line:\n got %q\nwant %q", rest, want)
	}
}

// decodeStatus reads what `replicator status --json` printed. A field that is
// not of the contract fails.
func decodeStatus(t *testing.T, out string) *replicatorv1.PrinterStatus {
	t.Helper()
	var r replicatorv1.PrinterStatusResponse
	if err := protojson.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("decoding %s: %v", out, err)
	}
	return r.GetStatus()
}

const endsPrefix = "ends          "

// withoutEndsLine is r with its "ends" line taken out of stdout.
func withoutEndsLine(r result) result {
	var kept []string
	for _, l := range lines(r.stdout) {
		if !strings.HasPrefix(l, endsPrefix) {
			kept = append(kept, l)
		}
	}
	r.stdout = strings.Join(kept, "\n") + "\n"
	return r
}

// checkEndsLine checks the "ends" line of stdout: the local time, to the
// minute, of `after` (the clock when the command ran) plus remaining.
func checkEndsLine(t *testing.T, stdout string, before time.Time, remaining time.Duration) {
	t.Helper()
	for _, l := range lines(stdout) {
		if !strings.HasPrefix(l, endsPrefix) {
			continue
		}
		end, err := time.ParseInLocation("Mon 2 Jan 2006 15:04", strings.TrimPrefix(l, endsPrefix), time.Local)
		if err != nil {
			t.Fatalf("ends line %q: %v", l, err)
		}
		want := before.Add(remaining)
		if d := end.Sub(want); d < -2*time.Minute || d > 2*time.Minute {
			t.Fatalf("ends line %q is %v from %v", l, d, want)
		}
		return
	}
	t.Fatalf("no ends line in stdout:\n%s", stdout)
}

// TestStatus covers `replicator status`: what the daemon and the printer are
// doing, as text and as JSON. Exit 0: connected to the printer. Exit 1: not
// connected. Exit 2: no daemon.
func TestStatus(t *testing.T) {
	t.Parallel()
	version := buildVersion(t)

	t.Run("connected", func(t *testing.T) {
		t.Parallel()
		fp := newPrinter(t, statusPrinting)
		sb := newSandbox(t).usePrinter(fp)
		d := startDaemon(t, sb)
		d.awaitConnected()

		before := time.Now()
		r := sb.run("status", "--url", d.url)
		r.wantExit(t, 0)
		// The end line depends on the clock, so it is checked apart: its
		// time must be the remaining 900 s from now, to the minute.
		checkEndsLine(t, r.stdout, before, 900*time.Second)
		statusLines(t, withoutEndsLine(r), "no",
			"daemon        "+version+" at "+d.url,
			"printer       {id}",
			"link          up since {time}",
			"status        fresh, observed {time}",
			"lifetime      not set (replicator lifetime set)",
			"state         printing",
			"file          bracket.gcode, layer 2, 37 %",
			"elapsed       10m0s of about 25m0s",
			"nozzle        240 / 240 °C",
			"bed           80 / 80 °C",
			"spool 2       0 of 1000 g used, 1000 g left (none), PETG #000000, loaded, active",
			"print         bracket.gcode, not accounted (the file's filament weight is unknown)",
			"jam fallback  off",
			"backup        none",
		)
		if r.stderr != "" {
			t.Errorf("stderr: %q, want none", r.stderr)
		}

		// The same as JSON, with the daemon found through REPLICATOR_URL.
		r = sb.fork().set("REPLICATOR_URL", d.url).run("status", "--json")
		r.wantExit(t, 0)
		st := decodeStatus(t, r.stdout)
		if st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_UP || st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH ||
			st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_PRINTING || st.GetProgress().GetJobName() != "bracket.gcode" ||
			st.GetProgress().GetCurrentLayer() != 2 || st.GetProgress().GetPercent() != 37 || st.GetNozzleTemp().GetTargetC() != 240 {
			t.Errorf("status --json: %s", r.stdout)
		}
		if strings.Contains(r.stdout, fp.Host) {
			t.Errorf("status --json holds the printer's address:\n%s", r.stdout)
		}
		if strings.Contains(r.stdout, "Ab3dEf") {
			t.Errorf("status --json holds the access code:\n%s", r.stdout)
		}
	})

	t.Run("printer down", func(t *testing.T) {
		t.Parallel()
		sb := newSandbox(t)
		d := startDaemon(t, sb)
		d.awaitDown("no_printer")

		r := sb.run("status", "--url", d.url)
		r.wantExit(t, 1)
		statusLines(t, r, "no",
			"daemon        "+version+" at "+d.url,
			"printer       {id}",
			"link          down (config_error) since {time}",
			"status        unavailable",
			"lifetime      not set (replicator lifetime set)",
			"state         offline",
		)

		r = sb.run("status", "--json", "--url", d.url)
		r.wantExit(t, 1)
		if st := decodeStatus(t, r.stdout); st.GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_DOWN || st.GetLink().GetReason() != "config_error" ||
			st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE || st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_UNAVAILABLE {
			t.Errorf("status --json: %s", r.stdout)
		}
	})

	t.Run("no daemon", func(t *testing.T) {
		t.Parallel()
		url := closedURL(t)
		for _, args := range [][]string{{"status", "--url", url}, {"status", "--json", "--url", url}} {
			r := newSandbox(t).run(args...)
			r.wantExit(t, 2)
			r.wantStdout(t)
			if got, want := lines(r.stderr), "replicator status: the replicator daemon is not reachable at "+url+"; start it with `replicator daemon` (or its systemd unit)"; len(got) != 1 || got[0] != want {
				t.Errorf("stderr:\n%s\nwant the line %q", r.stderr, want)
			}
		}
	})

	t.Run("an argument", func(t *testing.T) {
		t.Parallel()
		url, uncalled := newUncalled(t)
		r := newSandbox(t).run("status", "--url", url, "now")
		r.wantExit(t, 2)
		r.wantStdout(t)
		r.wantStderrLine(t, `replicator status: unexpected argument "now"`)
		r.wantStderrLine(t, usageLine)
		uncalled()
	})
}
