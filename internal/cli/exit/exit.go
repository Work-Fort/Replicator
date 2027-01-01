// Package exit holds the exit codes and the errors that carry them from a
// subcommand to the root command, which turns them into the process's exit
// code. It is its own package so that the command packages (cmd/...) and the
// root (internal/cli) can both use it.
package exit

import (
	"fmt"

	"github.com/spf13/cobra"
)

// Exit codes.
const (
	OK      = 0
	Failure = 1
	// Usage: bad usage (an unknown flag, a bad value, a missing target), or
	// nothing to talk to (no daemon).
	Usage = 2
)

// UsageError is a mistake on the command line. The root answers it with the
// message and the usage on stderr, and exit code Usage.
type UsageError struct {
	Msg string
}

func (e *UsageError) Error() string { return e.Msg }

// Usagef returns a UsageError.
func Usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// Error ends the command with Code. The command has already printed what
// there is to say; the root prints nothing more.
type Error struct {
	Code int
}

func (e *Error) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// Code returns nil for OK and an *Error otherwise.
func Code(code int) error {
	if code == OK {
		return nil
	}
	return &Error{Code: code}
}

// NoArgs is cobra.NoArgs as a usage error.
func NoArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return Usagef("unexpected argument %q", args[0])
	}
	return nil
}
