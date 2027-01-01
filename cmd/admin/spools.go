package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewSpoolsCmd creates the spools subcommand: the per-slot filament tallies
// and the jam fallback, read from the daemon, and `spools set`,
// which sets a tally by hand.
//
// Exit 0: done. Exit 1: the daemon refused the request (the message says
// why). Exit 2: bad usage, or no daemon (or one without spool tracking).
func NewSpoolsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "spools",
		Short: "Show how much filament each Canvas spool has used, and the jam fallback",
		Long: "Asks the running daemon for the tally of each Canvas slot's spool (capacity, grams used and left) and for the\n" +
			"jam fallback, which is off: the daemon does not control the printer.\n\n" +
			"The jam change fallback (jam fallback for short) is for the end of a spool. The filament has a kink there: usually\n" +
			"the printer pulls it through the PTFE tube and switches to the next spool itself, a clean run-out. When the kink\n" +
			"jams instead, the print pauses on exception 1263 and the printer does not switch: load a backup spool of the same\n" +
			"filament and resume at the printer.\n\n" +
			"Usage that comes from prints is an estimate: the file's filament weight times the print's progress, credited to\n" +
			"the spool that was active. `replicator spools set` sets a tally by hand.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			usage, err := c.SpoolUsage(ctx)
			if err != nil {
				return daemonFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), usage)
			} else {
				printSpools(cmd.OutOrStdout(), usage)
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(newSpoolsSetCmd())
	return cmd
}

func newSpoolsSetCmd() *cobra.Command {
	var (
		used, capacity float64
		reset, asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "set <spool>",
		Short: "Set or reset the tally of one Canvas spool (1-4) by hand",
		Long: "Sets what the daemon records for the spool in a Canvas slot. Nothing is sent to the printer.\n\n" +
			"  replicator spools set 2 --used 640              Spool 2 has 640 g used\n" +
			"  replicator spools set 2 --used 640 --capacity 750\n" +
			"  replicator spools set 3 --reset                 a new spool is in slot 3\n\n" +
			"--used is the weight that is gone: the capacity minus what is left on the spool. --capacity 0 goes back to the\n" +
			"configured capacity. --reset starts the tally over and is applied before --used.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exit.Usagef("want one argument: the spool, 1-4")
			}
			if n, err := strconv.Atoi(args[0]); err != nil || n < 1 || n > 4 {
				return exit.Usagef("spool %q: want 1-4", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			spool, _ := strconv.Atoi(args[0])
			var set httpapi.SpoolSet
			set.Reset = reset
			if cmd.Flags().Changed("used") {
				if used < 0 {
					return exit.Usagef("--used %g: want 0 or more grams", used)
				}
				set.UsedG = &used
			}
			if cmd.Flags().Changed("capacity") {
				if capacity < 0 {
					return exit.Usagef("--capacity %g: want a weight in grams, or 0 for the configured capacity", capacity)
				}
				set.CapacityG = &capacity
			}
			if !set.Reset && set.UsedG == nil && set.CapacityG == nil {
				return exit.Usagef("nothing to set: give --used, --capacity or --reset")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			tally, err := c.SetSpool(ctx, spool, set)
			if err != nil {
				return daemonFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), tally)
			} else {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), spoolLine(*tally))
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().Float64Var(&used, "used", 0, "grams of the spool that are used")
	cmd.Flags().Float64Var(&capacity, "capacity", 0, "the spool's capacity in grams (0: the configured capacity)")
	cmd.Flags().BoolVar(&reset, "reset", false, "start the tally over, as for a new spool")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// daemonFailure reports why the daemon could not be asked or what it
// refused, and returns the exit code: Failure when the daemon refused the
// request and said why, Usage when there is no daemon to talk to or it did
// not answer as one with spool tracking does.
func daemonFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	if reportNoPrinter(cmd, c, err) {
		return exit.Code(exit.Usage)
	}
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusUnprocessableEntity || ae.Status == http.StatusConflict):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), ae.Public())
		return exit.Code(exit.Failure)
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the replicator daemon at %s has no spool tracking (an older build?)\n", cmd.CommandPath(), c.BaseURL())
		return exit.Code(exit.Usage)
	}
	reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
	return exit.Code(exit.Usage)
}

func printJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// spoolLine is one slot's tally in words.
func spoolLine(t httpapi.SpoolTally) string {
	return fmt.Sprintf("spool %d       %s", t.Spool, tallyText(t))
}

// tallyText is a slot's tally without its slot number: the grams, the
// filament and the slot's state.
func tallyText(t httpapi.SpoolTally) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%.0f of %.0f g used, %.0f g left (%s)", t.UsedG, t.CapacityG, t.RemainingG, t.Basis)
	if d := strings.TrimSpace(t.Material + " " + t.Color); d != "" {
		b.WriteString(", " + d)
	}
	if t.State != "" {
		b.WriteString(", " + t.State)
	}
	if t.Active {
		b.WriteString(", active")
	}
	if t.Finished {
		b.WriteString(", finished")
	}
	return b.String()
}

func printSpools(w io.Writer, u *httpapi.SpoolUsage) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	for _, t := range u.Spools {
		p("%s", spoolLine(t))
	}
	if len(u.Spools) == 0 {
		p("no spool has a tally yet")
	}
	if pr := u.Print; pr != nil {
		p("%s", printUsageLine(*pr))
	}
	p("%s", fallbackLine(u.JamFallback))
	if l := u.JamFallback.Last; l != nil {
		p("%s", lastFallbackLine(*l))
	}
}

// printUsageLine is the running print's filament need in words.
func printUsageLine(pr httpapi.PrintUsage) string {
	if pr.Tracked {
		return fmt.Sprintf("print         %s, %d %% accounted, about %.0f of %.0f g still needed", pr.File, pr.Progress, pr.RemainingG, pr.TotalG)
	}
	return fmt.Sprintf("print         %s, not accounted (the file's filament weight is unknown)", pr.File)
}

// fallbackLine is the state of the jam fallback in words.
func fallbackLine(c httpapi.JamFallbackOutlook) string {
	switch {
	case c.InProgress != "":
		return fmt.Sprintf("jam fallback  in progress (%s)", c.InProgress)
	case c.Armed:
		return fmt.Sprintf("jam fallback  armed: spool %d → spool %d (within %g %% of the capacity, on exception %s)", c.FromSpool, c.ToSpool, c.MarginPct, codes(c.Exceptions))
	case !c.Enabled:
		return "jam fallback  off"
	}
	return "jam fallback  not armed: " + c.Reason
}

// lastFallbackLine is the last jam fallback that was looked at.
func lastFallbackLine(l httpapi.JamFallback) string {
	line := fmt.Sprintf("last          %s, %s", l.At, l.State)
	if l.FromSpool > 0 && l.ToSpool > 0 {
		line += fmt.Sprintf(", spool %d → spool %d", l.FromSpool, l.ToSpool)
	}
	if l.Reason != "" {
		line += ": " + l.Reason
	}
	return line
}

// tallyOf is the tally of the spool in slot n (1-4), if the report has one.
func tallyOf(u *httpapi.SpoolUsage, n int) (httpapi.SpoolTally, bool) {
	for _, t := range u.Spools {
		if n > 0 && t.Spool == n {
			return t, true
		}
	}
	return httpapi.SpoolTally{}, false
}

func codes(list []int) string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, strconv.Itoa(c))
	}
	return strings.Join(out, ", ")
}
