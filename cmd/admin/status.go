package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewStatusCmd creates the status subcommand: what a printer is doing, read
// from the daemon over the status contract (workfort.replicator.v1).
//
// Exit 0: the daemon is connected to the printer. Exit 1: it is not. Exit 2:
// bad usage, no such printer, or no daemon.
func NewStatusCmd() *cobra.Command {
	var asJSON bool
	var printerID string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the daemon, its printer connection and the printer's status",
		Long: "Asks the running daemon for a printer's status: the connection, whether the status is current, the state, the\n" +
			"temperatures and the progress. The operator also sees the daemon's version, the lifetime and maintenance lines, the\n" +
			"active spool and the jam fallback (see `replicator spools`).\n\n" +
			"Exit 0: connected to the printer. Exit 1: not connected. Exit 2: bad usage, no such printer, or the daemon is not\n" +
			"running.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			id := printerID
			if id == "" {
				list, err := c.Printers(ctx, &replicatorv1.ListPrintersRequest{})
				if err != nil {
					reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
					return exit.Code(exit.Usage)
				}
				if id, err = onlyPrinter(list); err != nil {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
					return exit.Code(exit.Usage)
				}
			}
			resp, err := c.PrinterStatus(ctx, &replicatorv1.GetPrinterStatusRequest{PrinterId: id})
			if err != nil {
				reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
				return exit.Code(exit.Usage)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(resp)
				if err != nil {
					return err
				}
				// Indented here: protojson's own spacing varies on purpose.
				var buf bytes.Buffer
				if err := json.Indent(&buf, b, "", "  "); err != nil {
					return err
				}
				_, _ = fmt.Fprintln(out, buf.String())
			} else {
				printStatus(out, c, resp.GetStatus(), readExtra(ctx, c.ForPrinter(id), resp.GetStatus()))
			}
			if resp.GetStatus().GetLink().GetPhase() != replicatorv1.LinkPhase_LINK_PHASE_UP {
				return exit.Code(exit.Failure)
			}
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().StringVar(&printerID, "printer", "", "ID of the printer (prt_...); needed only when there are several")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON (PrinterStatusResponse of workfort.replicator.v1)")
	return cmd
}

// onlyPrinter is the ID of the list's one printer. With several the caller
// has to choose.
func onlyPrinter(list *replicatorv1.ListPrintersResponse) (string, error) {
	switch p := list.GetPrinters(); len(p) {
	case 0:
		return "", errors.New("the daemon has no printer you may read")
	case 1:
		return p[0].GetPrinterId(), nil
	default:
		ids := make([]string, len(p))
		for i := range p {
			ids[i] = p[i].GetPrinterId()
		}
		return "", fmt.Errorf("there are several printers; choose one with --printer: %s", strings.Join(ids, ", "))
	}
}

// readExtra reads what only the operator may, and what is there for the real
// printer only: the daemon keeps spools and hours for no other.
func readExtra(ctx context.Context, c *httpapi.Client, st *replicatorv1.PrinterStatus) statusExtra {
	var e statusExtra
	var err error
	var ae *httpapi.APIError
	if e.info, err = c.Info(ctx); err != nil && errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		return e
	}
	if st.GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2 {
		return e
	}
	e.records = true
	// Each of these is extra: without it the status is still printed, with a
	// line that says it could not be read.
	e.spools, e.spoolsErr = c.SpoolUsage(ctx)
	e.lifetime, e.lifetimeErr = c.Lifetime(ctx)
	e.maintenance, e.maintenanceErr = c.Maintenance(ctx)
	return e
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// statusExtra is what replicator status reads from the daemon besides the
// printer's status, each with the error that kept it from being read.
type statusExtra struct {
	// info is nil when it could not be read, or not by this caller.
	info *httpapi.Info
	// records says whether the rest was asked for at all.
	records     bool
	spools      *httpapi.SpoolUsage
	spoolsErr   error
	lifetime    *httpapi.Lifetime
	lifetimeErr error
	// maintenance is the maintenance reminder.
	maintenance    *httpapi.Maintenance
	maintenanceErr error
}

// maintenanceShown reports whether the status shows the maintenance line:
// not with the reminder off (interval 0), nor for a daemon from before it
// (404).
func (e statusExtra) maintenanceShown() bool {
	var ae *httpapi.APIError
	if errors.As(e.maintenanceErr, &ae) && ae.Status == http.StatusNotFound {
		return false
	}
	return e.maintenanceErr != nil || (e.maintenance != nil && e.maintenance.IntervalH > 0)
}

// routineShown reports whether the status shows the routine maintenance
// lines (the latest entry of each task), whatever the reminder's interval.
func (e statusExtra) routineShown() bool {
	return e.maintenanceErr == nil && e.maintenance != nil && len(e.maintenance.Routine) > 0
}

// lifetimeShown reports whether the status shows the lifetime line: not for
// a daemon from before the counter (404), which has none.
func (e statusExtra) lifetimeShown() bool {
	var ae *httpapi.APIError
	return !errors.As(e.lifetimeErr, &ae) || ae.Status != http.StatusNotFound
}

// enumWord is an enum value in words: PRINTER_STATE_IDLE is "idle". One that
// this build does not know, or that is not given, is "unknown".
func enumWord(name, prefix string) string {
	w, ok := strings.CutPrefix(name, prefix)
	if !ok || w == "UNSPECIFIED" {
		return "unknown"
	}
	return strings.ToLower(w)
}

func printStatus(w io.Writer, c *httpapi.Client, st *replicatorv1.PrinterStatus, extra statusExtra) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if extra.info != nil {
		p("daemon        %s at %s", extra.info.Version, c.BaseURL())
		p("notifier      %s", yesNo(extra.info.Features.Notifier))
	}
	name := st.GetPrinterId()
	if n := st.GetDisplayName(); n != "" {
		name += " (" + n + ")"
	}
	p("printer       %s", name)
	link := enumWord(st.GetLink().GetPhase().String(), "LINK_PHASE_")
	if r := st.GetLink().GetReason(); r != "" {
		link += " (" + r + ")"
	}
	p("link          %s since %s", link, timeText(st.GetLink().GetSince()))
	freshness := enumWord(st.GetFreshness().String(), "OBSERVATION_FRESHNESS_")
	if st.GetObservedAt() != nil {
		freshness += ", observed " + timeText(st.GetObservedAt())
	}
	p("status        %s", freshness)
	if extra.records {
		if extra.lifetimeShown() {
			p("%s", lifetimeLine(extra.lifetime, extra.lifetimeErr, time.Local))
		}
		if extra.maintenanceShown() {
			p("%s", maintenanceLine(extra.maintenance, extra.maintenanceErr, time.Local))
		}
		if extra.routineShown() {
			for _, r := range extra.maintenance.Routine {
				p("routine       %s", routineLine(r, extra.maintenance.LifetimeSet, time.Local))
			}
		}
	}
	state := enumWord(st.GetState().String(), "PRINTER_STATE_")
	if st.SubStatus != nil && st.GetDriver() == replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2 {
		if sub := domain.SubStateName(domain.StatePrinting, int(st.GetSubStatus())); sub != "" && sub != state {
			state += " (" + sub + ")"
		}
	}
	p("state         %s", state)
	printProgress(w, st)
	printTemperature(w, "nozzle", st.GetNozzleTemp())
	printTemperature(w, "bed", st.GetBedTemp())
	printTemperature(w, "chamber", st.GetChamberTemp())
	if extra.records && st.GetLink().GetPhase() == replicatorv1.LinkPhase_LINK_PHASE_UP {
		printMaterial(w, extra.spools, extra.spoolsErr)
	}
	for _, code := range st.GetExceptionCodes() {
		p("exception     %d: %s", code, domain.ExceptionName(int(code)))
	}
}

func timeText(t *timestamppb.Timestamp) string {
	if t == nil {
		return "unknown"
	}
	return t.AsTime().Format(time.RFC3339)
}

// printProgress writes the print's file, layer and percent, and its times
// while the status is current: an old remaining time gives a wrong end.
func printProgress(w io.Writer, st *replicatorv1.PrinterStatus) {
	pr := st.GetProgress()
	if pr == nil {
		return
	}
	line := pr.GetJobName()
	if line == "" {
		line = "unknown"
	}
	if pr.CurrentLayer != nil {
		line += fmt.Sprintf(", layer %d", pr.GetCurrentLayer())
		if pr.TotalLayers != nil {
			line += fmt.Sprintf(" of %d", pr.GetTotalLayers())
		}
	}
	if pr.Percent != nil {
		line += fmt.Sprintf(", %d %%", pr.GetPercent())
	}
	_, _ = fmt.Fprintf(w, "file          %s\n", line)
	if st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH {
		return
	}
	switch st.GetState() {
	case replicatorv1.PrinterState_PRINTER_STATE_PREPARING, replicatorv1.PrinterState_PRINTER_STATE_PRINTING,
		replicatorv1.PrinterState_PRINTER_STATE_PAUSED:
		printTimes(w, domain.PrintStatus{Filename: line, PrintDuration: pr.GetElapsedSeconds(), RemainingTimeSec: pr.GetRemainingSeconds()},
			domain.StatePrinting, time.Now())
	}
}

// printTemperature writes a sensor as "current / target °C", with "-" for
// what is not reported.
func printTemperature(w io.Writer, name string, t *replicatorv1.TemperatureReading) {
	if t == nil {
		return
	}
	current := "-"
	if t.CurrentC != nil {
		current = fmt.Sprintf("%.0f", t.GetCurrentC())
	}
	if t.TargetC != nil {
		current += fmt.Sprintf(" / %.0f", t.GetTargetC())
	}
	_, _ = fmt.Fprintf(w, "%-13s %s °C\n", name, current)
}

// printMaterial writes what the printer prints from and what the jam
// fallback would do, in the words of `replicator spools`:
//
//	spool 2       950 of 1000 g used, 50 g left (estimated), PETG #000000, loaded, active
//	print         bracket.gcode, 40 % accounted, about 120 of 200 g still needed
//	jam fallback  armed: spool 2 → spool 3 (within 10 % of the capacity, on exception 1263)
//	next          spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready
//	backup        spool 3: 120 of 1000 g used, 880 g left (set), PETG #000000, ready
//
// The spool line is the active spool's tally ("spool         none active"
// without one). The print line is there while the daemon accounts a print.
// The fallback line is always there; the next line is the spool the fallback
// would load, armed or not, whenever there is one. The backup lines are
// every spool the fallback could load for the active spool, armed or not (the
// daemon's own target rule), one line each, or "backup        none"; they are
// there whenever a spool is active and the daemon reports them. A last line
// follows for the last fallback that was looked at.
func printMaterial(w io.Writer, u *httpapi.SpoolUsage, err error) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if err != nil || u == nil {
		p("spools        %s", spoolsUnreadable(err))
		return
	}
	switch t, ok := tallyOf(u, u.ActiveSpool); {
	case ok:
		p("%s", spoolLine(t))
	case u.ActiveSpool > 0:
		p("spool %d       active, no tally yet", u.ActiveSpool)
	default:
		p("spool         none active")
	}
	if pr := u.Print; pr != nil {
		p("%s", printUsageLine(*pr))
	}
	ch := u.JamFallback
	p("%s", fallbackLine(ch))
	if ch.InProgress == "" {
		if t, ok := tallyOf(u, ch.ToSpool); ok {
			p("next          spool %d: %s", t.Spool, tallyText(t))
		}
	}
	for _, line := range backupLines(u) {
		p("%s", line)
	}
	if l := ch.Last; l != nil {
		p("%s", lastFallbackLine(*l))
	}
}

// backupLines are the spools the jam fallback could load for the
// active spool, one line each, or "backup        none". Nothing without an
// active spool, or from a daemon that does not report them.
func backupLines(u *httpapi.SpoolUsage) []string {
	b := u.JamFallback.Backups
	if u.ActiveSpool <= 0 || b == nil {
		return nil
	}
	if len(b) == 0 {
		return []string{"backup        none"}
	}
	out := make([]string, 0, len(b))
	for _, n := range b {
		if t, ok := tallyOf(u, n); ok {
			out = append(out, fmt.Sprintf("backup        spool %d: %s", n, tallyText(t)))
		} else {
			out = append(out, fmt.Sprintf("backup        spool %d: no tally yet", n))
		}
	}
	return out
}

// spoolsUnreadable says why the spool report could not be read.
func spoolsUnreadable(err error) string {
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return "could not be read: the daemon has no spool tracking (an older build?)"
	case errors.As(err, &ae):
		return fmt.Sprintf("could not be read: the daemon answered HTTP %d: %s", ae.Status, ae.Public())
	}
	return "could not be read from the daemon"
}
