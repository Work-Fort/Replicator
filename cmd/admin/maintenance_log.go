package admin

import (
	"fmt"
	"io"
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

// newMaintenanceLogCmd creates `maintenance log`: the routine maintenance
// log (greasing the rods, tensioning the belts, ...), separate from the
// services `maintenance done` records. It lists the log; `log add` records
// an entry and `log delete` removes a wrong one.
func newMaintenanceLogCmd() *cobra.Command {
	var (
		task   string
		limit  int
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "log",
		Short: "List the routine maintenance log",
		Long: "Lists the routine maintenance log, newest first: the small jobs between services, such as greasing the rods\n" +
			"or tensioning the belts, each with when it was done and the lifetime print time then. The log is separate\n" +
			"from the services (`replicator maintenance done`): an entry never resets or affects the service reminder.\n\n" +
			"  replicator maintenance log\n" +
			"  replicator maintenance log --task \"grease rods\" --limit 5\n" +
			"  replicator maintenance log add \"tension belts\"\n" +
			"  replicator maintenance log delete 3",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 0 {
				return exit.Usagef("--limit %d: want 0 (all) or more", limit)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			l, err := c.MaintenanceLog(ctx, task, limit)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			if asJSON {
				printJSON(cmd.OutOrStdout(), l)
				return nil
			}
			if len(l.Entries) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "no routine maintenance logged (replicator maintenance log add <task>)")
				return nil
			}
			for _, e := range l.Entries {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), logEntryLine(e, time.Local))
			}
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().StringVar(&task, "task", "", "only the entries of this task (ignoring case)")
	cmd.Flags().IntVar(&limit, "limit", 0, "at most this many entries (default: all)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(newMaintenanceLogAddCmd(), newMaintenanceLogDeleteCmd())
	return cmd
}

// logEntryLine is an entry in one line:
//
//	#3  2025-06-01 14:05, at 230 h 10 min  tension belts: by hand
func logEntryLine(e httpapi.MaintenanceLogEntry, loc *time.Location) string {
	line := fmt.Sprintf("#%d  %s, at %s", e.ID, localStamp(e.At, loc), domain.FormatLifetime(e.LifetimeS))
	switch e.Basis {
	case domain.MaintenanceBasisPrints:
		line += " (worked out from the recorded prints)"
	case domain.MaintenanceBasisGiven:
		line += " (given)"
	}
	line += "  " + e.Task
	if e.Note != "" {
		line += ": " + e.Note
	}
	return line
}

func newMaintenanceLogAddCmd() *cobra.Command {
	var (
		at, hours, note string
		asJSON          bool
	)
	cmd := &cobra.Command{
		Use:   "add <task>",
		Short: "Record a routine maintenance entry",
		Long: "Records a routine maintenance task in the log, with the lifetime print time at that moment. The task is free\n" +
			"text; common ones are \"grease rods\" and \"tension belts\". Without --at it was done now; without --hours the\n" +
			"figure is the live one for now, else the one the daemon works out from the lifetime baseline and the prints it\n" +
			"has recorded (both need the lifetime print time to be set: `replicator lifetime set`). An entry never resets or affects\n" +
			"the service reminder. Nothing is sent to the printer.\n\n" +
			"  replicator maintenance log add \"grease rods\"\n" +
			"  replicator maintenance log add \"tension belts\" --at \"2025-06-01 18:30\" --note \"by hand\"\n" +
			"  replicator maintenance log add grease rods --hours 230h15m\n\n" +
			"--at takes \"YYYY-MM-DD HH:MM\" (seconds optional) in local time, or RFC 3339. --hours takes a duration\n" +
			"(230h15m) or hours:minutes (230:15). Several words are one task.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(strings.TrimSpace(strings.Join(args, " "))) == 0 {
				return exit.Usagef("want the task: what was done, e.g. \"grease rods\"")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			req := httpapi.MaintenanceLogRequest{Task: strings.Join(args, " "), Note: note}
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
				req.At = t.UTC().Format(time.RFC3339)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			e, err := c.LogMaintenance(ctx, req)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			printEntry(cmd.OutOrStdout(), "recorded", e, asJSON)
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().StringVar(&at, "at", "", "when it was done: \"YYYY-MM-DD HH:MM\" in local time, or RFC 3339 (default: now)")
	cmd.Flags().StringVar(&hours, "hours", "", "the lifetime print time then, e.g. 230h15m or 230:15 (default: the live figure now, else worked out from the recorded prints)")
	cmd.Flags().StringVar(&note, "note", "", "optional")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newMaintenanceLogDeleteCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a routine maintenance entry",
		Long: "Deletes a wrong entry of the routine log, by the id `replicator maintenance log` shows (#3 is 3). To correct an\n" +
			"entry, delete it and add it again. The services and the reminder are not affected.\n\n" +
			"  replicator maintenance log delete 3",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return exit.Usagef("want one argument: the entry's id")
			}
			if id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64); err != nil || id < 1 {
				return exit.Usagef("%q is not an entry id (a number from replicator maintenance log)", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			e, err := c.DeleteMaintenanceLogEntry(ctx, id)
			if err != nil {
				return maintenanceFailure(cmd, c, err)
			}
			printEntry(cmd.OutOrStdout(), "deleted", e, asJSON)
			return nil
		},
	}
	urlFlag(cmd)
	printerFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// printEntry writes an entry, with what was done to it ("recorded"), or as
// JSON.
func printEntry(w io.Writer, verb string, e *httpapi.MaintenanceLogEntry, asJSON bool) {
	if asJSON {
		printJSON(w, e)
		return
	}
	_, _ = fmt.Fprintf(w, "%-9s %s\n", verb, logEntryLine(*e, time.Local))
}
