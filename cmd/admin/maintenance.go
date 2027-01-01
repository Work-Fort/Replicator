package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewMaintenanceCmd creates the maintenance subcommand: the printer's
// maintenance reminder, as the daemon keeps it; `maintenance done`, which
// records a service; and `maintenance interval`, which sets the interval.
//
// Exit 0: done. Exit 1: the daemon refused the request (the message says
// why). Exit 2: bad usage, or no daemon (or one without the reminder).
func NewMaintenanceCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "maintenance",
		Short: "Show the printer's maintenance reminder",
		Long: "Asks the running daemon for the maintenance reminder. The printer is serviced at fixed marks of its lifetime\n" +
			"print time (`replicator lifetime`): every multiple of the interval (`replicator maintenance interval`). A service\n" +
			"(`replicator maintenance done`) covers the marks at or below its lifetime figure; the next mark above it is due, and the\n" +
			"daemon reports it as due when the live figure reaches it.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			m, err := c.Maintenance(ctx)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), m)
			} else {
				printMaintenance(cmd.OutOrStdout(), *m, time.Local)
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(newMaintenanceDoneCmd(), newMaintenanceIntervalCmd(), newMaintenanceLogCmd())
	return cmd
}

func newMaintenanceDoneCmd() *cobra.Command {
	var (
		at, hours, note string
		asJSON          bool
	)
	cmd := &cobra.Command{
		Use:   "done",
		Short: "Record a service of the printer",
		Long: "Records a service of the printer (greasing, belt tension and so on) and the lifetime print time at that moment:\n" +
			"the reminder counts from it. --hours gives that figure; without it, a service done now takes the live figure,\n" +
			"and one done earlier (--at) the figure the daemon works out from the lifetime baseline and the prints it has\n" +
			"recorded (both need the lifetime print time to be set: `replicator lifetime set`). The newest service recorded is the\n" +
			"one in use, so a correction is recorded the same way; every service is kept. Nothing is sent to the printer.\n\n" +
			"  replicator maintenance done\n" +
			"  replicator maintenance done --at \"2025-06-01 18:30\" --note \"rods greased, belts tensioned\"\n" +
			"  replicator maintenance done --at \"2025-06-01 18:30\" --hours 230h15m\n\n" +
			"--at takes \"YYYY-MM-DD HH:MM\" (seconds optional) in local time, or RFC 3339. The default is now. --hours takes\n" +
			"a duration (230h15m) or hours:minutes (230:15).",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req := httpapi.MaintenanceDoneRequest{Note: note}
			if cmd.Flags().Changed("hours") {
				sec, err := domain.ParseLifetime(hours)
				if err != nil {
					return exit.Usagef("--hours: %s", domain.PublicMessage(err))
				}
				req.LifetimeS = &sec
			}
			if cmd.Flags().Changed("at") {
				t, err := parseAt(at, time.Local)
				if err != nil {
					return exit.Usagef("--at %q: want \"YYYY-MM-DD HH:MM\" (local time) or RFC 3339", at)
				}
				req.DoneAt = t.UTC().Format(time.RFC3339)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			res, err := c.MaintenanceDone(ctx, req)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), res)
				return nil
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "recorded  %s\n", serviceLine(res.Service, time.Local))
			printMaintenance(out, res.Maintenance, time.Local)
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().StringVar(&at, "at", "", "when the service was done: \"YYYY-MM-DD HH:MM\" in local time, or RFC 3339 (default: now)")
	cmd.Flags().StringVar(&hours, "hours", "", "the lifetime print time at the service, e.g. 230h15m or 230:15 (default: the live figure now, else worked out from the recorded prints)")
	cmd.Flags().StringVar(&note, "note", "", "what was done (optional)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newMaintenanceIntervalCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "interval <hours|off>",
		Short: "Set the maintenance interval",
		Long: "Sets the interval of the maintenance reminder: the printer is serviced at every multiple of it in lifetime\n" +
			"print time. 0 or off turns the reminder off. The daemon keeps it in its database, with the earlier settings.\n\n" +
			"  replicator maintenance interval 100h\n" +
			"  replicator maintenance interval off",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exit.Usagef("want one argument: whole hours, e.g. 100h, or off")
			}
			if _, err := parseInterval(args[0]); err != nil {
				return err
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			h, _ := parseInterval(args[0])
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			m, err := c.SetMaintenanceInterval(ctx, h)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), m)
			} else {
				printMaintenance(cmd.OutOrStdout(), *m, time.Local)
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// parseInterval reads the interval argument: whole hours, with or without
// an "h" ("100h", "100"), or "off" (0).
func parseInterval(s string) (int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "off" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "h"))
	if err != nil || n < 0 {
		return 0, exit.Usagef("%q is not whole hours (e.g. 100h) or off", s)
	}
	return n, nil
}

// maintenanceFailure reports why the daemon could not be asked or what it
// refused, and returns the exit code (see NewMaintenanceCmd).
func maintenanceFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	if reportNoPrinter(cmd, c, err) {
		return exit.Code(exit.Usage)
	}
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusUnprocessableEntity || ae.Status == http.StatusBadRequest):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), ae.Public())
		return exit.Code(exit.Failure)
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the replicator daemon at %s has no maintenance reminder (an older build?)\n", cmd.CommandPath(), c.BaseURL())
		return exit.Code(exit.Usage)
	}
	reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
	return exit.Code(exit.Usage)
}

// noService is what is said before the first service is recorded.
const noService = "no service recorded (replicator maintenance done)"

// serviceLine is a service in words: "2025-06-01 14:05, at 230 h 10 min:
// greased the rods", with how its figure was found when it was worked out.
func serviceLine(s httpapi.MaintenanceRecord, loc *time.Location) string {
	line := fmt.Sprintf("%s, at %s", localStamp(s.DoneAt, loc), domain.FormatLifetime(s.LifetimeS))
	switch s.Basis {
	case domain.MaintenanceBasisPrints:
		line += " (worked out from the recorded prints)"
	case domain.MaintenanceBasisGiven:
		line += " (given)"
	}
	if s.Note != "" {
		line += ": " + s.Note
	}
	return line
}

// printMaintenance writes the reminder in words:
//
//	last      2025-06-01 14:05, at 230 h 10 min: rods greased
//	since     38 h 00 min of printing
//	next due  at 300 h, in 31 h 50 min (every 100 h)
//
// and one line for the latest routine entry of each task (see routineLine).
func printMaintenance(w io.Writer, m httpapi.Maintenance, loc *time.Location) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if !m.Recorded || m.Last == nil {
		p("last      %s", noService)
	} else {
		p("last      %s", serviceLine(*m.Last, loc))
		if m.LifetimeSet {
			p("since     %s of printing", domain.FormatLifetime(m.SinceS))
		}
	}
	switch {
	case m.IntervalH <= 0:
		p("next due  reminder off (replicator maintenance interval <hours>)")
	case !m.LifetimeSet:
		p("next due  unknown: the lifetime print time is not set (replicator lifetime set)")
	case m.Due:
		p("next due  DUE at %d h, %s over (every %d h)", m.DueAtH, domain.FormatLifetime(-m.LeftS), m.IntervalH)
	default:
		p("next due  at %d h, in %s (every %d h)", m.DueAtH, domain.FormatLifetime(m.LeftS), m.IntervalH)
	}
	for _, r := range m.Routine {
		p("routine   %s", routineLine(r, m.LifetimeSet, loc))
	}
}

// routineLine is the latest entry of a task in one line, with the printing
// since it:
//
//	grease rods: 38 h 00 min since, last 2025-06-01 at 230 h 10 min
func routineLine(r httpapi.MaintenanceRoutine, lifetimeSet bool, loc *time.Location) string {
	last := fmt.Sprintf("last %s at %s", localDate(r.At, loc), domain.FormatLifetime(r.LifetimeS))
	if !lifetimeSet {
		return fmt.Sprintf("%s: %s", r.Task, last)
	}
	return fmt.Sprintf("%s: %s since, %s", r.Task, domain.FormatLifetime(r.SinceS), last)
}

// maintenanceLine is the reminder in one line, for replicator status:
//
//	maintenance   due at 300 h, in 70 h (last 230 h on 2025-06-01)
//	maintenance   DUE at 300 h, now 302 h (last 230 h on 2025-06-01)
func maintenanceLine(m *httpapi.Maintenance, err error, loc *time.Location) string {
	const head = "maintenance   "
	switch {
	case err != nil || m == nil:
		return head + maintenanceUnreadable(err)
	case !m.LifetimeSet:
		return head + "lifetime print time not set (replicator lifetime set)"
	}
	last := "no service recorded: replicator maintenance done"
	if m.Recorded && m.Last != nil {
		last = fmt.Sprintf("last %d h on %s", m.Last.LifetimeS/3600, localDate(m.Last.DoneAt, loc))
	}
	if m.Due {
		return fmt.Sprintf("%sDUE at %d h, now %d h (%s)", head, m.DueAtH, m.LiveS/3600, last)
	}
	return fmt.Sprintf("%sdue at %d h, in %d h (%s)", head, m.DueAtH, (m.LeftS+3599)/3600, last)
}

// localDate is an RFC 3339 time of the daemon as a date in loc.
func localDate(s string, loc *time.Location) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.In(loc).Format("2006-01-02")
}

// maintenanceUnreadable says why the reminder could not be read.
func maintenanceUnreadable(err error) string {
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return "could not be read: the daemon has no maintenance reminder (an older build?)"
	case errors.As(err, &ae):
		return fmt.Sprintf("could not be read: the daemon answered HTTP %d: %s", ae.Status, ae.Public())
	}
	return "could not be read from the daemon"
}
