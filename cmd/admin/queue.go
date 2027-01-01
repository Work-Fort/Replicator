package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewQueueCmd creates the queue subcommand: the print queues of the daemon.
// Confirming a start, reconciling and resuming are only for a person who is
// signed in, never for a command with a token, so they are not here.
//
// Exit 0: done. Exit 1: the daemon refused the request, or failed. Exit 2: bad
// usage, or no daemon (or one without print queues).
func NewQueueCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "queue",
		Short: "Show and change the print queues, and stop a printer",
		Long: "The print queues of the daemon's printers. Nothing here starts or resumes a print: only a person who has looked\n" +
			"at the printer can, and not from a command.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newQueueListCmd(), newQueueGetCmd(), newQueueEnqueueCmd(), newQueueReorderCmd(),
		newQueuePauseCmd(), newQueueCancelCmd(), newQueueEmergencyStopCmd())
	return cmd
}

const (
	printerArg = "the printer's ID"
	jobArg     = "the job's ID"
)

var jobStatusWords = map[replicatorv1.JobStatus]string{
	replicatorv1.JobStatus_JOB_STATUS_QUEUED:                "queued",
	replicatorv1.JobStatus_JOB_STATUS_AWAITING_CONFIRMATION: "awaiting confirmation",
	replicatorv1.JobStatus_JOB_STATUS_DISPATCHING:           "dispatching",
	replicatorv1.JobStatus_JOB_STATUS_PRINTING:              "printing",
	replicatorv1.JobStatus_JOB_STATUS_PAUSED:                "paused",
	replicatorv1.JobStatus_JOB_STATUS_COMPLETED:             "completed",
	replicatorv1.JobStatus_JOB_STATUS_FAILED:                "failed",
	replicatorv1.JobStatus_JOB_STATUS_CANCELLED:             "cancelled",
	replicatorv1.JobStatus_JOB_STATUS_DISPATCH_UNKNOWN:      "dispatch unknown (may be printing)",
}

// jobStatusWord is s in words. One that this build does not know says, like
// DISPATCH_UNKNOWN, that the print may be running.
func jobStatusWord(s replicatorv1.JobStatus) string {
	if word, ok := jobStatusWords[s]; ok {
		return word
	}
	return fmt.Sprintf("unknown status %d (may be printing)", int32(s))
}

func newQueueListCmd() *cobra.Command {
	var (
		asJSON bool
		in     replicatorv1.ListJobsRequest
	)
	cmd := &cobra.Command{
		Use:   "list <printer_id>",
		Short: "List the jobs of a printer: its queue, then those that ended",
		Args:  oneArg(printerArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkPageSize(in.GetPageSize()); err != nil {
				return err
			}
			in.PrinterId = args[0]
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			page, err := c.ListJobs(ctx, &in)
			if err != nil {
				return queueFailure(cmd, c, err)
			}
			return showJobs(cmd, page, asJSON)
		},
	}
	urlFlag(cmd)
	pageFlags(cmd, &in.PageSize, &in.PageToken)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func showJobs(cmd *cobra.Command, page *replicatorv1.ListJobsResponse, asJSON bool) error {
	w := cmd.OutOrStdout()
	if asJSON {
		return printProto(w, page)
	}
	if len(page.GetJobs()) == 0 {
		_, _ = fmt.Fprintln(w, "no print jobs")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "POS\tID\tSTATUS\tPRINTABLE\tCREATED\tBY")
		for _, j := range page.GetJobs() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", jobPosition(j), j.GetJobId(), jobStatusWord(j.GetStatus()), j.GetPrintableArtifactId(),
				j.GetCreatedAt().AsTime().Local().Format("2006-01-02 15:04"), orDash(j.GetCreatedBy()))
		}
		_ = tw.Flush()
		_, _ = fmt.Fprintf(w, "queue version: %d\n", page.GetJobs()[0].GetQueueVersion())
	}
	printNextPage(w, page.GetNextPageToken())
	return nil
}

// jobPosition is the place of j in the queue, "-" once it has ended.
func jobPosition(j *replicatorv1.PrintJob) string {
	if j.GetPosition() == 0 {
		return "-"
	}
	return strconv.Itoa(int(j.GetPosition()))
}

// newJobCmd is a command about one job, which it prints.
func newJobCmd(use, short, long string, call func(c *httpapi.Client, ctx context.Context, jobID string) (*replicatorv1.PrintJobResponse, error)) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   use + " <job_id>",
		Short: short,
		Long:  long,
		Args:  oneArg(jobArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			got, err := call(c, ctx, args[0])
			if err != nil {
				return queueFailure(cmd, c, err)
			}
			return showJob(cmd, got, asJSON)
		},
	}
	urlFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newQueueGetCmd() *cobra.Command {
	return newJobCmd("get", "Show one print job", "", (*httpapi.Client).GetJob)
}

func newQueuePauseCmd() *cobra.Command {
	return newJobCmd("pause", "Pause a job that is printing",
		"Asks the printer to pause a job that is printing. The status changes once the printer reports it, so the one shown\n"+
			"can still be the one before.", (*httpapi.Client).PauseJob)
}

func newQueueCancelCmd() *cobra.Command {
	return newJobCmd("cancel", "Cancel a job that waits, is printing or is paused",
		"Cancels a job. One that waits is cancelled at once. For one on the printer the status changes once the printer\n"+
			"reports it, so the one shown can still be the one before.", (*httpapi.Client).CancelJob)
}

func showJob(cmd *cobra.Command, got *replicatorv1.PrintJobResponse, asJSON bool) error {
	w := cmd.OutOrStdout()
	if asJSON {
		return printProto(w, got)
	}
	j, o := got.GetJob(), got.GetJob().GetOptions()
	refill := "as the printer is set"
	if o != nil && o.AutoRefill != nil {
		refill = yesNo(*o.AutoRefill)
	}
	leveling := yesNo(o.GetBedLeveling())
	if o.GetBedLevelForce() {
		leveling += ", forced"
	}
	slots := make([]string, 0, len(o.GetSlotMap()))
	for _, m := range o.GetSlotMap() {
		slots = append(slots, fmt.Sprintf("%d=%d:%d", m.GetTool(), m.GetUnitId(), m.GetSlotId()))
	}
	rows := [][2]string{
		{"id", j.GetJobId()},
		{"printer", j.GetPrinterId()},
		{"status", jobStatusWord(j.GetStatus())},
		{"position", jobPosition(j)},
		{"version", fmt.Sprintf("%d (of the queue)", j.GetQueueVersion())},
		{"printable", j.GetPrintableArtifactId()},
		{"sha256", j.GetPrintableSha256()},
		{"source", orDash(j.GetSourceArtifactId())},
		{"plate", o.GetBedType()},
		{"leveling", leveling},
		{"timelapse", yesNo(o.GetTimelapse())},
		{"slots", orDash(strings.Join(slots, " "))},
		{"refill", refill},
		{"created", j.GetCreatedAt().AsTime().Local().Format(time.RFC3339)},
		{"updated", j.GetUpdatedAt().AsTime().Local().Format(time.RFC3339)},
		{"by", orDash(j.GetCreatedBy())},
	}
	if j.GetDispatchFenceReason() != "" {
		rows = append(rows, [2]string{"reason", j.GetDispatchFenceReason()})
	}
	for _, row := range rows {
		_, _ = fmt.Fprintf(w, "%-9s %s\n", row[0], row[1])
	}
	return nil
}

// parseSlots reads the values of --slot.
func parseSlots(values []string) ([]*replicatorv1.SlotMapping, error) {
	var out []*replicatorv1.SlotMapping
	seen := map[int32]bool{}
	for _, v := range values {
		tool, place, ok := strings.Cut(v, "=")
		unit, slot, ok2 := strings.Cut(place, ":")
		var n [3]int32
		for i, s := range []string{tool, unit, slot} {
			// 31 bits: an int32 that is not negative, without a sign.
			u, err := strconv.ParseUint(s, 10, 31)
			if err != nil {
				ok = false
			}
			n[i] = int32(u)
		}
		if !ok || !ok2 {
			return nil, exit.Usagef("--slot %q: want tool=unit:slot, three numbers from 0, for example 0=0:2", v)
		}
		if seen[n[0]] {
			return nil, exit.Usagef("--slot %q: tool %d has a slot already", v, n[0])
		}
		seen[n[0]] = true
		out = append(out, &replicatorv1.SlotMapping{Tool: n[0], UnitId: n[1], SlotId: n[2]})
	}
	return out, nil
}

func newQueueEnqueueCmd() *cobra.Command {
	var (
		printable, source string
		slots             []string
		refill, asJSON    bool
		opts              replicatorv1.PrintOptions
	)
	cmd := &cobra.Command{
		Use:   "enqueue <printer_id> --printable <artifact_id> --bed-type <plate>",
		Short: "Add a print of a stored G-code file at the end of a printer's queue",
		Long: "Adds a job at the end of a printer's queue. It starts nothing. The file has to be stored on the daemon first, with\n" +
			"`replicator artifacts upload --kind gcode`.",
		Args: oneArg(printerArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if printable == "" {
				return exit.Usagef("--printable is required: the ID of a stored G-code file")
			}
			if opts.GetBedType() == "" {
				return exit.Usagef("--bed-type is required: the plate on the printer, for example \"Textured PEI Plate\"")
			}
			in := &replicatorv1.EnqueueJobRequest{PrinterId: args[0], PrintableArtifactId: printable, Options: &opts}
			if cmd.Flags().Changed("source") {
				if source == "" {
					return exit.Usagef("--source is empty: leave it out where the source is not known")
				}
				in.SourceArtifactId = &source
			}
			// Left out is not false: the printer then keeps its own setting.
			if cmd.Flags().Changed("auto-refill") {
				opts.AutoRefill = &refill
			}
			var err error
			if opts.SlotMap, err = parseSlots(slots); err != nil {
				return err
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			got, err := c.EnqueueJob(ctx, in)
			if err != nil {
				return queueFailure(cmd, c, err)
			}
			return showJob(cmd, got, asJSON)
		},
	}
	urlFlag(cmd)
	f := cmd.Flags()
	f.StringVar(&printable, "printable", "", "ID of the stored G-code file to print (required)")
	f.StringVar(&source, "source", "", "ID of the stored file the G-code was made from")
	f.StringVar(&opts.BedType, "bed-type", "", "the plate, for example \"Textured PEI Plate\" (required)")
	f.BoolVar(&opts.BedLeveling, "bed-leveling", false, "level the bed before the print")
	f.BoolVar(&opts.BedLevelForce, "bed-level-force", false, "level it also when the printer has a stored mesh")
	f.BoolVar(&opts.Timelapse, "timelapse", false, "record a timelapse")
	f.StringArrayVar(&slots, "slot", nil, "the material slot of a tool, as tool=unit:slot (once for each tool; default: no material unit)")
	f.BoolVar(&refill, "auto-refill", false, "--auto-refill=true or =false: go on with another slot of the same material (default: as the printer is set)")
	f.BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newQueueReorderCmd() *cobra.Command {
	var (
		version int64
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "reorder <printer_id> --expected-version <n> <job_id>...",
		Short: "Put the jobs that wait in a new order",
		Long: "Puts the jobs of a printer that wait in the order given, which has to name each of them once. The version is the one\n" +
			"that `replicator queue list` shows: if the queue has changed since, nothing is moved.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "" {
				return exit.Usagef("want %s, then the IDs of the jobs in their new order", printerArg)
			}
			seen := map[string]bool{}
			for _, id := range args[1:] {
				if id == "" || seen[id] {
					return exit.Usagef("job ID %q is empty or there twice", id)
				}
				seen[id] = true
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if version < 1 {
				return exit.Usagef("--expected-version is required: the queue version that `replicator queue list` shows, 1 or more")
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			page, err := c.ReorderQueue(ctx, &replicatorv1.ReorderQueueRequest{PrinterId: args[0], ExpectedQueueVersion: version, JobIds: args[1:]})
			if err != nil {
				return queueFailure(cmd, c, err)
			}
			return showJobs(cmd, page, asJSON)
		},
	}
	urlFlag(cmd)
	cmd.Flags().Int64Var(&version, "expected-version", 0, "the queue version the new order is for (required)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newQueueEmergencyStopCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "emergency-stop <printer_id>",
		Short: "Stop a printer now",
		Long: "Asks the daemon once to stop a printer now, whatever it does. Exit 0 means that the stop was sent, not that the\n" +
			"printer stands still. On any other exit it may not have been sent, and it is not sent later.",
		Args: oneArg(printerArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			if err := c.EmergencyStop(ctx, args[0]); err != nil {
				code := queueFailure(cmd, c, err)
				if !errors.Is(err, domain.ErrInvalidInput) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the printer may still be moving: stop it at the printer, or run this again\n", cmd.CommandPath())
				}
				return code
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "emergency stop sent  %s\n", args[0])
			return nil
		},
	}
	urlFlag(cmd)
	return cmd
}

// queueFailure reports an error of the queue commands and returns the exit
// code. A request that does not fit the state now is shown with its code.
func queueFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	var ae *httpapi.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusConflict && ae.Kind != "" {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s (%s)\n", cmd.CommandPath(), ae.Public(), ae.Kind)
		return exit.Code(exit.Failure)
	}
	return requestFailure(cmd, c, "print queues", err)
}
