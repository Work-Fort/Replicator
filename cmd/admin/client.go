package admin

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// urlFlag adds the --url flag of the commands that talk to the daemon.
func urlFlag(cmd *cobra.Command) {
	cmd.Flags().String("url", "", "base URL of the daemon (default: http://127.0.0.1:<port>)")
}

// printerFlag adds the --printer flag of the commands about the records the
// daemon keeps of a printer.
func printerFlag(cmd *cobra.Command) {
	cmd.Flags().String("printer", "", "ID of the printer (prt_...) whose records are meant (default: the daemon's own printer)")
}

// daemon returns the client for the daemon the configuration points at, for
// the printer of --printer where the command has that flag.
func daemon(cmd *cobra.Command) *httpapi.Client {
	id, _ := cmd.Flags().GetString("printer") // "" without the flag
	return httpapi.NewClient(config.ClientURL(cmd.Flags())).WithToken(config.ClientToken().Reveal()).ForPrinter(id)
}

// reportNoPrinter reports whether err is that the daemon keeps no records of
// the printer of --printer, and prints it.
func reportNoPrinter(cmd *cobra.Command, c *httpapi.Client, err error) bool {
	if !errors.Is(err, domain.ErrPrinterNotFound) {
		return false
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: the replicator daemon at %s keeps no records of that printer\n", cmd.CommandPath(), c.BaseURL())
	return true
}

// reportUnreachable prints why the daemon could not be asked.
func reportUnreachable(w io.Writer, cmd *cobra.Command, c *httpapi.Client, err error) {
	if errors.Is(err, httpapi.ErrUnreachable) {
		_, _ = fmt.Fprintf(w, "%s: the replicator daemon is not reachable at %s; start it with `replicator daemon` (or its systemd unit)\n", cmd.CommandPath(), c.BaseURL())
		return
	}
	var ae *httpapi.APIError
	if errors.As(err, &ae) {
		_, _ = fmt.Fprintf(w, "%s: the replicator daemon at %s answered HTTP %d: %s\n", cmd.CommandPath(), c.BaseURL(), ae.Status, ae.Detail)
		return
	}
	_, _ = fmt.Fprintf(w, "%s: asking the replicator daemon at %s failed\n", cmd.CommandPath(), c.BaseURL())
}
