package admin

import (
	"io"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// ectLayout is how the estimated end of a print is shown: local time, day
// first, e.g. "Mon 23 Nov 2026 14:10".
const ectLayout = "Mon 2 Jan 2006 15:04"

// printTimes writes the elapsed time and the estimated end time of
// the print in progress. Nothing is written unless the printer is printing a
// file. The elapsed line needs PrintDuration; the total after "of about" is
// PrintDuration + RemainingTimeSec, the file as a whole (TotalDuration is not
// carried by the status API). The end line needs RemainingTimeSec and is
// now + RemainingTimeSec, shown in now's location (time.Now is local time).
func printTimes(w io.Writer, ps domain.PrintStatus, state domain.MachineState, now time.Time) {
	if ps.Filename == "" || state != domain.StatePrinting {
		return
	}
	if ps.PrintDuration > 0 {
		line := "elapsed       " + durationText(ps.PrintDuration)
		if ps.RemainingTimeSec > 0 {
			line += " of about " + durationText(ps.PrintDuration+ps.RemainingTimeSec)
		}
		_, _ = io.WriteString(w, line+"\n")
	}
	if ps.RemainingTimeSec > 0 {
		end := now.Add(time.Duration(ps.RemainingTimeSec) * time.Second)
		_, _ = io.WriteString(w, "ends          "+end.Format(ectLayout)+"\n")
	}
}

// durationText formats seconds the way the rest of replicator formats durations
// (time.Duration's String).
func durationText(sec int64) string {
	return (time.Duration(sec) * time.Second).String()
}
