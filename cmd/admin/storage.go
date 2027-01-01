package admin

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

// NewStorageUsageCmd creates the storage-usage subcommand: how much the files
// the daemon stores take up.
//
// The exit codes are those of NewArtifactsCmd.
func NewStorageUsageCmd() *cobra.Command {
	var (
		asJSON bool
		in     commonv1.GetStorageUsageRequest
	)
	cmd := &cobra.Command{
		Use:   "storage-usage",
		Short: "Show how much the stored files take up",
		Long: "Shows how much the files the daemon stores take up: in all, and in each bucket (a printer, or the files of no\n" +
			"printer). \"unknown\" is a count the daemon did not give, which is not 0. \"withheld\" is one you may not read.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPageSize(in.GetPageSize()); err != nil {
				return err
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			usage, err := c.StorageUsage(ctx, &in)
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), usage)
			}
			printUsage(cmd.OutOrStdout(), usage)
			return nil
		},
	}
	urlFlag(cmd)
	pageFlags(cmd, &in.PageSize, &in.PageToken)
	cmd.Flags().StringVar(&in.BucketKind, "bucket-kind", "", "only the buckets of this kind: printer or unassigned")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// countText words a byte count. An absent one is unknown, never 0.
func countText(n *int64) string {
	if n == nil {
		return "unknown"
	}
	return byteSize(*n)
}

func printUsage(w io.Writer, u *commonv1.StorageUsage) {
	p := func(name, value string) { _, _ = fmt.Fprintf(w, "%-14s %s\n", name, value) }
	p("service", u.GetService())
	p("as of", u.GetAsOf().AsTime().Local().Format(time.RFC3339))
	if u.GetIncomplete() {
		reason := "reason unknown"
		if r := u.GetIncompleteReason(); r != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_UNSPECIFIED && commonv1.StorageIncompleteReason_name[int32(r)] != "" {
			reason = strings.ReplaceAll(strings.ToLower(strings.TrimPrefix(r.String(), "STORAGE_INCOMPLETE_REASON_")), "_", " ")
		}
		p("incomplete", reason)
	}
	switch t := u.GetFortTotals(); {
	case u.GetFortTotalsWithheld():
		p("fort totals", "withheld")
	case t == nil:
		p("fort totals", "unknown")
	default:
		_, _ = fmt.Fprintln(w, "fort totals")
		p("  live", countText(t.LiveBytes))
		p("  reclaimable", countText(t.EstimatedReclaimableBytes))
		p("  pending gc", countText(t.PendingGcBytes))
		p("  backups", countText(t.LockedBackupBytes))
	}
	p("visible live", countText(u.VisibleLiveBytes))
	_, _ = fmt.Fprintln(w)
	if len(u.GetBuckets()) == 0 {
		_, _ = fmt.Fprintln(w, "no buckets")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "KIND\tID\tLIVE\tRECLAIMABLE\tNAME")
		for _, b := range u.GetBuckets() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", b.GetKind(), b.GetId(), countText(b.LiveBytes),
				countText(b.EstimatedReclaimableBytes), orDash(b.GetName()))
		}
		_ = tw.Flush()
	}
	printNextPage(w, u.GetNextPageToken())
}
