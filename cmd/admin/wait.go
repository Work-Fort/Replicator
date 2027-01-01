package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// waitFlags are the command's flags as given.
type waitFlags struct {
	layer    int
	state    string
	idle     bool
	bedBelow float64
	bedAbove float64
	timeout  time.Duration
	host     string
}

// NewWaitCmd creates the wait subcommand: block until the printer's print
// reaches a layer (or ends) and exit with one line. Run it as a background
// shell command to be told when a print gets to, say, layer 4.
//
//	replicator wait --layer 4 [--timeout 2h]
//	replicator wait --state finished [--timeout 12h]
//	replicator wait --idle [--timeout 10m]
//	replicator wait --bed-below 35 [--timeout 1h]
//	replicator wait --bed-above 55 [--timeout 10m]
//
// Exit 0: the target was reached. Exit 1: the print finished, stopped,
// paused or errored first, the printer is idle, or the timeout passed.
// Exit 2: bad usage, no daemon, or the daemon has no printer connection.
//
// It follows the daemon's status feed over the REST API. It never dials the
// printer and sends no command: any number of waits share the daemon's one
// connection.
func NewWaitCmd() *cobra.Command {
	var f waitFlags
	cmd := &cobra.Command{
		Use:   "wait",
		Short: "Wait until the print reaches a layer or a state",
		Long: "Blocks until the printer's print reaches a layer or a state, prints one line and exits. It follows the\n" +
			"running daemon's status; it never connects to the printer itself.\n\n" +
			"Exit 0: the target was reached. Exit 1: the print finished, stopped, paused or errored first, the printer\n" +
			"is idle, or the timeout passed. Exit 2: bad usage, the daemon is not running, or it has no printer connection.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t, err := target(cmd, f)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return exit.Code(wait(ctx, cmd, daemon(cmd), t, f))
		},
	}
	urlFlag(cmd)
	fl := cmd.Flags()
	fl.IntVar(&f.layer, "layer", 0, "wait until current_layer >= N")
	fl.StringVar(&f.state, "state", "", `wait for a state instead of a layer: "finished"`)
	fl.BoolVar(&f.idle, "idle", false, "wait until the printer is idle (homing/heating done, no print running)")
	fl.Float64Var(&f.bedBelow, "bed-below", 0, "wait until the bed temperature is <= N °C")
	fl.Float64Var(&f.bedAbove, "bed-above", 0, "wait until the bed temperature is >= N °C")
	fl.DurationVar(&f.timeout, "timeout", 0, "give up after this long (0 = never), e.g. 2h")
	fl.StringVar(&f.host, "host", "", "refuse to wait unless the daemon's printer is this one (host or host:port)")
	return cmd
}

// target turns the flags into what to wait for, or a usage error.
func target(cmd *cobra.Command, f waitFlags) (service.WaitTarget, error) {
	t := service.WaitTarget{Layer: f.layer}
	below, above := cmd.Flags().Changed("bed-below"), cmd.Flags().Changed("bed-above")
	switch {
	case below || above:
		if (below && above) || f.idle || f.state != "" || f.layer != 0 {
			return t, exit.Usagef("--bed-below / --bed-above: give only one, and not with --layer, --state or --idle")
		}
		if below {
			t.BedBelow = &f.bedBelow
		} else {
			t.BedAbove = &f.bedAbove
		}
	case f.idle:
		if f.state != "" || f.layer != 0 {
			return t, exit.Usagef("--idle excludes --layer and --state")
		}
		t.Idle = true
	case f.state == "finished" && f.layer == 0:
		t.Finished = true
	case f.state != "":
		return t, exit.Usagef(`give --layer N, --state finished, --idle, --bed-below N or --bed-above N`)
	case f.layer < 1:
		return t, exit.Usagef("--layer N (N >= 1), --state finished, --idle, --bed-below N or --bed-above N is required")
	}
	return t, nil
}

// linkPoll is how long one status request is held while wait waits for the
// daemon to get its printer connection.
const linkPoll = httpapi.MaxLongPoll

// wait follows the daemon's status until t is met and prints the one-line
// verdict. It returns the exit code.
func wait(ctx context.Context, cmd *cobra.Command, c *httpapi.Client, t service.WaitTarget, f waitFlags) int {
	stdout, stderr := cmd.OutOrStdout(), cmd.ErrOrStderr()

	first, code := awaitLink(ctx, cmd, c, f, stderr)
	if code != exit.OK {
		return code
	}

	wctx := ctx
	if f.timeout > 0 {
		var cancel context.CancelFunc
		wctx, cancel = context.WithTimeout(ctx, f.timeout)
		defer cancel()
	}
	// The follower outlives the wait by the layer-count lookup of Report.
	fctx, stopFollowing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopFollowing()
	follower := c.Follow(fctx, first)

	svc := service.NewWaitService(follower, c)
	r := svc.Wait(wctx, t, service.WaitOptions{Nudge: follower.Nudge()})
	_, _ = fmt.Fprintln(stdout, svc.Report(ctx, r, t))
	if r.Outcome == service.WaitReached {
		return exit.OK
	}
	return exit.Failure
}

// awaitLink asks the daemon for its status until its printer connection is
// up, and returns that reading. A daemon that cannot be reached, or whose
// connection is down, ends the wait with exit code 2 and a line on stderr.
// Only "too many clients" is waited out, until the timeout: the daemon keeps
// retrying, and a slot frees up when another client leaves.
func awaitLink(ctx context.Context, cmd *cobra.Command, c *httpapi.Client, f waitFlags, stderr io.Writer) (service.StatusUpdate, int) {
	name := cmd.CommandPath()
	var deadline time.Time
	if f.timeout > 0 {
		deadline = time.Now().Add(f.timeout)
	}
	var after uint64
	var last domain.LinkState
	for {
		rctx, cancel := ctx, context.CancelFunc(func() {})
		if !deadline.IsZero() {
			rctx, cancel = context.WithDeadline(ctx, deadline)
		}
		u, err := c.Status(rctx, after, linkPoll)
		expired := rctx.Err() != nil
		cancel()
		if err == nil {
			last = u.Link
		}
		switch {
		case ctx.Err() != nil:
			_, _ = fmt.Fprintf(stderr, "%s: interrupted before the daemon had a printer connection\n", name)
			return u, exit.Usage
		case err != nil && !expired:
			reportUnreachable(stderr, cmd, c, err)
			return u, exit.Usage
		case err == nil && u.Link.Up():
			if f.host != "" && !sameHost(f.host, u.Link.Host) {
				_, _ = fmt.Fprintf(stderr, "%s: the daemon's printer is %s, not %s\n", name, u.Link.Host, f.host)
				return u, exit.Usage
			}
			return u, exit.OK
		case err == nil && u.Link.Phase == domain.LinkDown && !errors.Is(u.Link.Err, domain.ErrTooManyClients):
			_, _ = fmt.Fprintf(stderr, "%s: connecting: %s\n", name, domain.PublicMessage(u.Link.Err))
			return u, exit.Usage
		case expired || (!deadline.IsZero() && !time.Now().Before(deadline)):
			if errors.Is(last.Err, domain.ErrTooManyClients) {
				_, _ = fmt.Fprintf(stderr, "%s: the printer has too many clients registered; close another client (a slicer, pycentauri) and retry\n", name)
			} else {
				_, _ = fmt.Fprintf(stderr, "%s: connecting: the daemon has no printer connection yet\n", name)
			}
			return u, exit.Usage
		}
		// Connecting, or refused for too many clients: ask again when
		// something changes.
		after = u.Seq
	}
}

// sameHost reports whether two printer addresses name the same host.
func sameHost(a, b string) bool {
	ha, _, errA := domain.SplitPrinterAddress(a)
	hb, _, errB := domain.SplitPrinterAddress(b)
	return errA == nil && errB == nil && ha == hb
}
