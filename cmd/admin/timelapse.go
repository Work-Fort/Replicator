package admin

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/localfs"
	"github.com/Work-Fort/Replicator/internal/service"
)

// NewTimelapseCmd creates the timelapse subcommand: the timelapses of the
// printer's history (`list`), and saving their videos on this machine
// (`get`), through the daemon.
func NewTimelapseCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "timelapse",
		Short: "List the printer's timelapses and save their videos here",
		Long: "The timelapses of the prints in the printer's history, through the daemon. `replicator timelapse list` lists them;\n" +
			"`replicator timelapse get` saves the videos the printer has built in a directory of this machine.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newTimelapseListCmd(), newTimelapseGetCmd())
	return cmd
}

// fetcher is the timelapse export of the daemon the configuration points at.
func fetcher(c *httpapi.Client) *service.TimelapseFetcher {
	return service.NewTimelapseFetcher(service.TimelapseFetchConfig{Source: c, Status: c, Dir: localfs.SaveDir{}})
}

// TimelapseJSON is one timelapse as `replicator timelapse list --json` prints it.
type TimelapseJSON struct {
	TaskID string `json:"task_id"`
	File   string `json:"file"`
	Begin  string `json:"begin" doc:"RFC 3339, local time"`
	End    string `json:"end"`
	Status string `json:"status"`
	URL    string `json:"url,omitempty"`
	Output string `json:"output"`
}

func newTimelapseListCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the prints that have a timelapse, newest first",
		Long: "Lists the prints in the printer's history that have a timelapse: the task ID, the file, the start and end (local\n" +
			"time), what the printer has (none, frames: the frames only, video: the built video, failed) and the file `get`\n" +
			"saves it as. Before the video is built its extension is a guess (mp4).",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			entries, err := fetcher(c).List(ctx)
			if err != nil {
				return timelapseFailure(cmd, c, err)
			}
			if asJSON {
				out := make([]TimelapseJSON, 0, len(entries))
				for _, e := range entries {
					out = append(out, TimelapseJSON{
						TaskID: e.Task.TaskID, File: e.Task.TaskName, Begin: e.Begin.Format("2006-01-02T15:04:05Z07:00"),
						End: e.End.Format("2006-01-02T15:04:05Z07:00"), Status: e.Status.String(), URL: e.Task.TimeLapseVideoURL,
						Output: e.FileName,
					})
				}
				printJSON(cmd.OutOrStdout(), out)
				return nil
			}
			printTimelapses(cmd.OutOrStdout(), entries)
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// printTimelapses prints the list as a table.
func printTimelapses(w io.Writer, entries []service.TimelapseEntry) {
	if len(entries) == 0 {
		_, _ = fmt.Fprintln(w, "no timelapses")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "TASK\tFILE\tSTART\tEND\tSTATUS\tOUTPUT")
	for _, e := range entries {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Task.TaskID, e.Task.TaskName,
			e.Begin.Format("2006-01-02 15:04"), e.End.Format("2006-01-02 15:04"), e.Status, e.FileName)
	}
	_ = tw.Flush()
}

func newTimelapseGetCmd() *cobra.Command {
	var (
		all, waitIdle bool
		dir           string
	)
	cmd := &cobra.Command{
		Use:   "get [--all | <task-id or name>...] --out DIR",
		Short: "Save the videos of timelapses in a directory, building them on the printer first where needed",
		Long: "Saves the video of each timelapse named (by task ID, by file name with or without .gcode, or by its output name)\n" +
			"or, with --all, of every one, in DIR, as <file>-<YYYY-MM-DD-HHMM of the start, local time>.<ext>. One at a time,\n" +
			"oldest first. A timelapse whose file is in DIR already is skipped, so running it again fetches only new ones.\n" +
			"One with frames only has its video built by the printer first (minutes), as ElegooSlicer's export does.\n\n" +
			"The printer must be idle, as in ElegooSlicer: it never builds a video during a print. Without --wait-idle the\n" +
			"command refuses while it is not; with it, it waits until it is.\n\n" +
			"Exit 0: every one saved or skipped. Exit 1: the printer is not idle, or a timelapse failed (the lines say\n" +
			"which). Exit 2: bad usage, or no daemon.",
		Args: func(_ *cobra.Command, args []string) error {
			if all && len(args) > 0 {
				return exit.Usagef("give --all or timelapses, not both")
			}
			if !all && len(args) == 0 {
				return exit.Usagef("give --all or the timelapses to get (see `replicator timelapse list`)")
			}
			if dir == "" {
				return exit.Usagef("--out DIR is required")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			out, errw := cmd.OutOrStdout(), cmd.ErrOrStderr()
			results, err := fetcher(c).Fetch(ctx, service.FetchOptions{All: all, Select: args, Dir: dir, WaitIdle: waitIdle},
				func(ev service.FetchEvent) {
					_, _ = fmt.Fprintf(errw, "%s: %s\n", ev.Entry.FileName, ev.Message)
				})
			failed := false
			for _, r := range results {
				switch r.Outcome {
				case service.FetchSaved:
					_, _ = fmt.Fprintf(out, "saved    %s (%s)\n", r.Path, byteSize(r.Bytes))
				case service.FetchSkipped:
					_, _ = fmt.Fprintf(out, "skipped  %s (%s)\n", r.Path, r.Reason)
				case service.FetchFailed:
					failed = true
					_, _ = fmt.Fprintf(out, "failed   %s: %s\n", r.Entry.FileName, r.Reason)
				}
			}
			if err != nil {
				if errors.Is(err, service.ErrNotIdle) {
					_, _ = fmt.Fprintf(errw, "%s: %s (--wait-idle waits for it)\n", cmd.CommandPath(), domain.PublicMessage(err))
					return exit.Code(exit.Failure)
				}
				return timelapseFailure(cmd, c, err)
			}
			if len(results) == 0 {
				_, _ = fmt.Fprintln(out, "no timelapses")
			}
			if failed {
				return exit.Code(exit.Failure)
			}
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().BoolVar(&all, "all", false, "every timelapse in the history")
	cmd.Flags().StringVar(&dir, "out", "", "the directory to save the videos in (it must exist)")
	cmd.Flags().BoolVar(&waitIdle, "wait-idle", false, "wait for the printer to be idle instead of refusing")
	return cmd
}

// byteSize words a size: "12.3 MB".
func byteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f kB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// timelapseFailure reports an error of the timelapse commands and returns
// the exit code: Failure for what the daemon or the printer refused, Usage
// for bad input or no daemon.
func timelapseFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	var ae *httpapi.APIError
	switch {
	case errors.Is(err, domain.ErrInvalidInput) && !errors.As(err, &ae):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), domain.PublicMessage(err))
		return exit.Code(exit.Usage)
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound && ae.Kind == "":
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the replicator daemon at %s has no timelapse export (an older build?)\n", cmd.CommandPath(), c.BaseURL())
		return exit.Code(exit.Usage)
	case errors.As(err, &ae):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), ae.Public())
		return exit.Code(exit.Failure)
	case errors.Is(err, httpapi.ErrUnreachable):
		reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
		return exit.Code(exit.Usage)
	case domain.IsPublic(err):
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), domain.PublicMessage(err))
		return exit.Code(exit.Failure)
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
	return exit.Code(exit.Failure)
}
