package admin

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/service"
)

// NewVersionCmd creates the version subcommand: the build version of this
// binary, and with --all the versions of the whole chain: this binary, the
// running daemon and the printer (what the get_versions tool reports).
func NewVersionCmd() *cobra.Command {
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the build version; with --all, the daemon's and the printer's too",
		Long: "Prints the build version of this binary.\n\n" +
			"With --all it prints three: this binary's (the client), the running daemon's, with where it is and the state of its\n" +
			"printer connection, and the printer's model and firmware. For troubleshooting: a daemon that is not reachable and a\n" +
			"printer that is not connected are reported as such, and the exit code is 0 either way.",
		Args: exit.NoArgs,
		// The bare version has nothing to configure and nothing to create:
		// it skips the root's set-up. --all needs to know where the daemon
		// is.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if !all && !asJSON {
				return nil
			}
			if root := cmd.Root(); root != cmd && root.PersistentPreRunE != nil {
				return root.PersistentPreRunE(cmd, args)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			if !all && !asJSON {
				_, err := fmt.Fprintln(out, cmd.Root().Version)
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			c := daemon(cmd)
			v := service.NewVersionService(service.VersionsConfig{
				Client: config.Build(cmd.Root().Version), DaemonURL: c.BaseURL(), Daemon: c,
			}).Versions(ctx)
			if asJSON {
				printVersionsJSON(out, v)
			} else {
				printVersions(out, v)
			}
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().BoolVar(&all, "all", false, "also the running daemon's version and the printer's")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print all three as JSON")
	return cmd
}

// buildLine is a build in words: the version, and the commit if known.
func buildLine(b domain.BuildInfo) string {
	if b.Revision == "" {
		return b.Version
	}
	rev := b.Revision
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if b.Modified {
		rev += ", modified"
	}
	return b.Version + " (" + rev + ")"
}

func printVersions(w io.Writer, v domain.Versions) {
	p := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	p("client    %s", buildLine(v.Client))
	d := v.Daemon
	if d == nil {
		p("daemon    not reachable: %s", domain.PublicMessage(v.DaemonErr))
		p("printer   unknown: the daemon could not be asked")
		return
	}
	p("daemon    %s at %s", buildLine(d.Build), v.DaemonURL)
	link := httpapi.VersionsOf(d).Link
	switch pv := d.Printer; {
	case pv != nil:
		line := fmt.Sprintf("%s %q, firmware %s", pv.Model, pv.Name, pv.Firmware)
		for _, part := range []struct{ label, value string }{
			{"MCU", pv.MCUFirmware}, {"SOC", pv.SOCFirmware}, {"hardware", pv.HardwareVersion}, {"protocol", pv.ProtocolVersion},
		} {
			if part.value != "" {
				line += ", " + part.label + " " + part.value
			}
		}
		p("printer   %s", line)
	case d.PrinterErr != nil:
		p("printer   unknown: %s", domain.PublicMessage(d.PrinterErr))
	default:
		p("printer   %s", linkLine(link))
	}
	if v.Mismatch() {
		p("mismatch  the client is replicator %s and the daemon is replicator %s; they are one binary and should be the same build on both machines",
			v.Client.Version, d.Build.Version)
	}
}

func printVersionsJSON(w io.Writer, v domain.Versions) {
	doc := map[string]any{
		"client":           httpapi.BuildOf(v.Client),
		"url":              v.DaemonURL,
		"version_mismatch": v.Mismatch(),
	}
	if v.Daemon != nil {
		doc["daemon"] = httpapi.VersionsOf(v.Daemon)
	} else {
		doc["daemon_error"] = domain.PublicMessage(v.DaemonErr)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc)
}

// linkLine words the printer connection.
func linkLine(l httpapi.Link) string {
	switch {
	case l.Connected:
		return "connected (" + l.Host + ")"
	case l.State == "down":
		return "not connected: " + l.Message
	}
	return "connecting"
}
