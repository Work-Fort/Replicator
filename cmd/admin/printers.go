package admin

import (
	"fmt"
	"io"
	"text/tabwriter"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

// NewPrintersCmd creates the printers subcommand: the printers of the daemon
// that the caller may read. Nothing here reaches a printer.
//
// Exit 0: done, also without a printer. Exit 1: the daemon refused the
// request, or failed. Exit 2: bad usage, or no daemon.
func NewPrintersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "printers",
		Short: "List the printers of the daemon",
		Long:  "The daemon's printers that you may read. `replicator status --printer <printer_id>` shows what one is doing.",
		Args:  exit.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newPrintersListCmd())
	return cmd
}

func newPrintersListCmd() *cobra.Command {
	var (
		asJSON bool
		in     replicatorv1.ListPrintersRequest
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the printers you may read",
		Args:  exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPageSize(in.GetPageSize()); err != nil {
				return err
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			page, err := c.Printers(ctx, &in)
			if err != nil {
				return requestFailure(cmd, c, "list of printers", err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), page)
			}
			printPrinters(cmd.OutOrStdout(), page)
			return nil
		},
	}
	urlFlag(cmd)
	pageFlags(cmd, &in.PageSize, &in.PageToken)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON (ListPrintersResponse of workfort.replicator.v1)")
	return cmd
}

func printPrinters(w io.Writer, page *replicatorv1.ListPrintersResponse) {
	if len(page.GetPrinters()) == 0 {
		_, _ = fmt.Fprintln(w, "No printers found.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tNAME\tDRIVER")
		for _, p := range page.GetPrinters() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", p.GetPrinterId(), orDash(p.GetDisplayName()), driverWord(p.GetDriver()))
		}
		_ = tw.Flush()
	}
	if token := page.GetNextPageToken(); token != "" {
		_, _ = fmt.Fprintf(w, "Next page token: %s\n", token)
	}
}

// driverWord is d in the words of the web interface (web/src/labels.ts).
func driverWord(d replicatorv1.PrinterDriver) string {
	switch d {
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2:
		return "Elegoo Centauri Carbon 2"
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE:
		return "Simulated printer"
	case replicatorv1.PrinterDriver_PRINTER_DRIVER_BAMBU_LAN:
		return "Bambu Lab (LAN-Only Mode)"
	default:
		return "Unknown driver"
	}
}
