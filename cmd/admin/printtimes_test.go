package admin

import (
	"bytes"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// fakeZone is a fixed zone, so the tests do not depend on the machine's time
// zone or on the real clock.
var fakeZone = time.FixedZone("fake+2", 2*60*60)

func fakeNow(h, m int) time.Time {
	return time.Date(2026, time.November, 23, h, m, 0, 0, fakeZone)
}

func TestPrintTimes(t *testing.T) {
	printing := domain.PrintStatus{Filename: "bracket.gcode", PrintDuration: 4320, RemainingTimeSec: 8400}
	cases := []struct {
		name  string
		ps    domain.PrintStatus
		state domain.MachineState
		now   time.Time
		want  string
	}{
		{
			name:  "printing with elapsed, total and end",
			ps:    printing,
			state: domain.StatePrinting,
			now:   fakeNow(12, 0),
			want: "elapsed       1h12m0s of about 3h32m0s\n" +
				"ends          Mon 23 Nov 2026 14:20\n",
		},
		{
			name:  "not printing: nothing",
			ps:    printing,
			state: domain.StateIdle,
			now:   fakeNow(12, 0),
			want:  "",
		},
		{
			name:  "no file: nothing",
			ps:    domain.PrintStatus{PrintDuration: 4320, RemainingTimeSec: 8400},
			state: domain.StatePrinting,
			now:   fakeNow(12, 0),
			want:  "",
		},
		{
			name:  "zero values: nothing",
			ps:    domain.PrintStatus{Filename: "bracket.gcode"},
			state: domain.StatePrinting,
			now:   fakeNow(12, 0),
			want:  "",
		},
		{
			name:  "no remaining time: elapsed only",
			ps:    domain.PrintStatus{Filename: "bracket.gcode", PrintDuration: 60},
			state: domain.StatePrinting,
			now:   fakeNow(12, 0),
			want:  "elapsed       1m0s\n",
		},
		{
			name:  "no elapsed time: end only",
			ps:    domain.PrintStatus{Filename: "bracket.gcode", RemainingTimeSec: 3600},
			state: domain.StatePrinting,
			now:   fakeNow(12, 0),
			want:  "ends          Mon 23 Nov 2026 13:00\n",
		},
		{
			name:  "end past midnight",
			ps:    domain.PrintStatus{Filename: "bracket.gcode", PrintDuration: 600, RemainingTimeSec: 3600},
			state: domain.StatePrinting,
			now:   fakeNow(23, 30),
			want: "elapsed       10m0s of about 1h10m0s\n" +
				"ends          Tue 24 Nov 2026 00:30\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var b bytes.Buffer
			printTimes(&b, c.ps, c.state, c.now)
			if got := b.String(); got != c.want {
				t.Fatalf("got\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

// TestPrintTimesSample is the text `replicator status` prints for a print under way
// (the lines around the new ones are the existing ones).
func TestPrintTimesSample(t *testing.T) {
	ps := domain.PrintStatus{Filename: "bracket.gcode", PrintDuration: 4320, RemainingTimeSec: 8400}
	var b bytes.Buffer
	b.WriteString("state         printing\n")
	b.WriteString("file          bracket.gcode, layer 4, 8 %\n")
	printTimes(&b, ps, domain.StatePrinting, fakeNow(12, 0))
	b.WriteString("nozzle        210 / 215 °C\n")
	want := "state         printing\n" +
		"file          bracket.gcode, layer 4, 8 %\n" +
		"elapsed       1h12m0s of about 3h32m0s\n" +
		"ends          Mon 23 Nov 2026 14:20\n" +
		"nozzle        210 / 215 °C\n"
	if got := b.String(); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}
