// Package cli is the root of the replicator command: one binary whose subcommands
// are the daemon and the admin commands.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/cmd/daemon"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/config"
)

// Version is set from main.go, which receives it via -ldflags.
var Version = "dev"

// NewRootCmd creates the root cobra command with PersistentPreRunE that
// initialises the XDG directories and loads the configuration.
func NewRootCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "replicator",
		Short:   "Elegoo Centauri Carbon 2: daemon and admin commands",
		Version: Version,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if err := config.InitDirs(); err != nil {
				return err
			}
			return config.Load()
		},
		// Silence Cobra's built-in error/usage printing so we control
		// output and the exit code in Run.
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.SetVersionTemplate("{{.Version}}\n")
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &exit.UsageError{Msg: err.Error()}
	})
	cmd.AddCommand(daemon.NewCmd())
	cmd.AddCommand(admin.NewWaitCmd())
	cmd.AddCommand(admin.NewStatusCmd())
	cmd.AddCommand(admin.NewVersionCmd())
	cmd.AddCommand(admin.NewSpoolsCmd())
	cmd.AddCommand(admin.NewTimelapseCmd())
	cmd.AddCommand(admin.NewLifetimeCmd())
	cmd.AddCommand(admin.NewMaintenanceCmd())
	cmd.AddCommand(admin.NewArtifactsCmd())
	cmd.AddCommand(admin.NewStorageUsageCmd())
	cmd.AddCommand(admin.NewQueueCmd())
	cmd.AddCommand(admin.NewPrintersCmd())
	cmd.AddCommand(admin.NewCADCmd())
	return cmd
}

// Execute runs the root command and exits with its code.
func Execute() {
	os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
}

// Run executes the root command with args and returns the exit code: the
// code a command chose (exit.Error), exit.Usage for a usage error (after
// printing the message and the usage to stderr), exit.Failure for any other
// error (after printing it), else exit.OK.
func Run(args []string, stdout, stderr io.Writer) int {
	root := NewRootCmd()
	root.Version = Version
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(rewriteFlags(root, args))

	cmd, err := root.ExecuteC()
	if err == nil {
		return exit.OK
	}
	var code *exit.Error
	if errors.As(err, &code) {
		return code.Code
	}
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", cmd.CommandPath(), err)
	var ue *exit.UsageError
	if errors.As(err, &ue) || cmd == root {
		// At the root the only error is a command that does not exist.
		_, _ = fmt.Fprint(stderr, cmd.UsageString())
		return exit.Usage
	}
	return exit.Failure
}

// rewriteFlags applies LongFlags to the arguments of the command args name,
// so `replicator wait -layer 4` works as `replicator wait --layer 4`, and `-help` and
// `-version` as they did in the commands this one replaces.
func rewriteFlags(root *cobra.Command, args []string) []string {
	sub, rest, err := root.Find(args)
	if err != nil || len(rest) > len(args) {
		return args
	}
	// Cobra defines these two only when it executes: too late for the
	// lookup in LongFlags.
	sub.InitDefaultHelpFlag()
	sub.InitDefaultVersionFlag()
	head := args[:len(args)-len(rest)]
	return append(append([]string(nil), head...), LongFlags(rest, sub.Flags())...)
}
