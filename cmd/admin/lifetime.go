package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewLifetimeCmd creates the lifetime subcommand: the printer's lifetime
// print time, as the daemon keeps it, and `lifetime set`, which records a
// reading of the printer's screen.
//
// Exit 0: done. Exit 1: the daemon refused the request (the message says
// why). Exit 2: bad usage, or no daemon (or one without the counter).
func NewLifetimeCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "lifetime",
		Short: "Show the printer's lifetime print time",
		Long: "Asks the running daemon for the printer's lifetime print time: the counter last read off the printer's screen\n" +
			"(`replicator lifetime set`) plus the duration of every print that ended after that reading, finished, failed or\n" +
			"cancelled. The printer's LAN protocol does not expose the screen's counter.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			l, err := c.Lifetime(ctx)
			if err != nil {
				return lifetimeFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), l)
			} else {
				printLifetime(cmd.OutOrStdout(), *l, time.Local)
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(newLifetimeSetCmd())
	return cmd
}

func newLifetimeSetCmd() *cobra.Command {
	var (
		at     string
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "set <duration>",
		Short: "Record the lifetime counter as read off the printer's screen",
		Long: "Sets the baseline of the lifetime print time: the counter the printer's screen shows, and the time the reading\n" +
			"covers. The counter adds a print when it ends, so the reading holds every print that ended before --at and\n" +
			"none that ended after. Setting it again replaces the baseline: that is how a check against the screen is\n" +
			"recorded (the earlier readings are kept). Nothing is sent to the printer but a read of its history.\n\n" +
			"  replicator lifetime set 120h40m                          read just now\n" +
			"  replicator lifetime set 120:40 --at \"2025-03-04 20:15\"   read then (local time)\n\n" +
			"--at takes \"YYYY-MM-DD HH:MM\" (seconds optional) in local time, or RFC 3339. The default is now.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exit.Usagef("want one argument: the counter, e.g. 120h40m or 120:40")
			}
			if _, err := domain.ParseLifetime(args[0]); err != nil {
				return exit.Usagef("%s", domain.PublicMessage(err))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			seconds, _ := domain.ParseLifetime(args[0])
			req := httpapi.LifetimeSetRequest{BaselineS: seconds}
			if cmd.Flags().Changed("at") {
				t, err := parseAt(at, time.Local)
				if err != nil {
					return exit.Usagef("--at %q: want \"YYYY-MM-DD HH:MM\" (local time) or RFC 3339", at)
				}
				req.VerifiedAt = t.UTC().Format(time.RFC3339)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			res, err := c.SetLifetime(ctx, req)
			if err != nil {
				return lifetimeFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), res)
				return nil
			}
			out := cmd.OutOrStdout()
			printLifetime(out, res.Lifetime, time.Local)
			if res.BackfillError != "" {
				_, _ = fmt.Fprintf(out, "history   not read now (%s); it is read when the printer is connected\n", res.BackfillError)
			} else {
				_, _ = fmt.Fprintf(out, "history   read: %s new to the daemon\n", printCount(res.Backfilled))
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().StringVar(&at, "at", "", "the time the reading covers: \"YYYY-MM-DD HH:MM\" in local time, or RFC 3339 (default: now)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// atLayouts are the forms --at takes, besides RFC 3339.
var atLayouts = []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02T15:04:05"}

// parseAt reads --at: RFC 3339, or a date and time in loc.
func parseAt(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range atLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("not a time")
}

// lifetimeFailure reports why the daemon could not be asked or what it
// refused, and returns the exit code (see NewLifetimeCmd).
func lifetimeFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	if reportNoPrinter(cmd, c, err) {
		return exit.Code(exit.Usage)
	}
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusUnprocessableEntity || ae.Status == http.StatusBadRequest):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), ae.Public())
		return exit.Code(exit.Failure)
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the replicator daemon at %s has no lifetime counter (an older build?)\n", cmd.CommandPath(), c.BaseURL())
		return exit.Code(exit.Usage)
	}
	reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
	return exit.Code(exit.Usage)
}

func printCount(n int) string {
	if n == 1 {
		return "1 print"
	}
	return fmt.Sprintf("%d prints", n)
}

// localStamp is an RFC 3339 time of the daemon in loc, to the minute; the
// text itself if it is not one.
func localStamp(s string, loc *time.Location) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.In(loc).Format("2006-01-02 15:04")
}

// printLifetime writes the counter in words:
//
//	lifetime  134 h 25 min (screen)
//	live      135 h 10 min (incl. print in progress)
//	baseline  120 h 40 min, verified 2025-03-04 20:15
//	since     +2 prints, 13 h 45 min
//	milestone next at 150 h, last 100 h
func printLifetime(w io.Writer, l httpapi.Lifetime, loc *time.Location) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if !l.Set {
		p("lifetime  not set: read the counter off the printer's screen and run `replicator lifetime set <duration> [--at <time>]`")
		return
	}
	p("lifetime  %s (screen)", domain.FormatLifetime(l.TotalS))
	p("live      %s (incl. print in progress)", domain.FormatLifetime(liveS(l)))
	p("baseline  %s, verified %s", domain.FormatLifetime(l.BaselineS), localStamp(l.VerifiedAt, loc))
	p("since     +%s, %s", printCount(l.PrintsSince), domain.FormatLifetime(l.PrintsSinceS))
	switch {
	case l.MilestoneStepH <= 0:
		p("milestone off")
	case l.LastMilestone != nil:
		p("milestone next at %d h, last %d h", l.NextMilestoneH, l.LastMilestone.Hours)
	default:
		p("milestone next at %d h", l.NextMilestoneH)
	}
}

// liveS is the live figure; a daemon from before it has none (0), and its
// total stands in.
func liveS(l httpapi.Lifetime) int64 { return max(l.LiveS, l.TotalS) }

// lifetimeLine is the counter in one line, for replicator status:
//
//	lifetime      135 h 10 min live, 134 h 25 min on screen (verified 2025-03-04 20:15, +2 prints)
func lifetimeLine(l *httpapi.Lifetime, err error, loc *time.Location) string {
	if err != nil || l == nil {
		return "lifetime      " + lifetimeUnreadable(err)
	}
	if !l.Set {
		return "lifetime      not set (replicator lifetime set)"
	}
	return fmt.Sprintf("lifetime      %s live, %s on screen (verified %s, +%s)", domain.FormatLifetime(liveS(*l)), domain.FormatLifetime(l.TotalS),
		localStamp(l.VerifiedAt, loc), printCount(l.PrintsSince))
}

// lifetimeUnreadable says why the counter could not be read.
func lifetimeUnreadable(err error) string {
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return "could not be read: the daemon has no lifetime counter (an older build?)"
	case errors.As(err, &ae):
		return fmt.Sprintf("could not be read: the daemon answered HTTP %d: %s", ae.Status, ae.Public())
	}
	return "could not be read from the daemon"
}
