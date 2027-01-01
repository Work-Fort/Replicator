package cc2

import (
	"context"
	"errors"
	"fmt"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// What all drivers share, under the names it has always had here.
type (
	// NotSentError is driver.NotSentError.
	NotSentError = driver.NotSentError
	// RefusedError is driver.RefusedError.
	RefusedError = driver.RefusedError
	// File is driver.File.
	File = driver.File
	// FetchOptions is driver.FetchOptions.
	FetchOptions = driver.FetchOptions
)

// The errors of package driver.
var (
	ErrSerialMismatch     = driver.ErrSerialMismatch
	ErrEndpointUnverified = driver.ErrEndpointUnverified
	ErrNotSent            = driver.ErrNotSent
	ErrRefused            = driver.ErrRefused
	ErrUnknown            = driver.ErrUnknown
)

// Fetch is driver.Fetch.
func Fetch(ctx context.Context, cmd *replicatorv1.BridgeUploadCommand, opts FetchOptions) (*File, error) {
	return driver.Fetch(ctx, cmd, opts)
}

// Reply is driver.Reply.
func Reply(commandID string, err error) *replicatorv1.BridgeCommandReply {
	return driver.Reply(commandID, err)
}

// unsent is err, which ended a command before any write, as a *NotSentError.
func unsent(err error) error {
	const disconnected = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED
	var ns *NotSentError
	switch {
	case errors.As(err, &ns):
		return ns
	case errors.Is(err, ErrSerialMismatch):
		return driver.NotSent(disconnected, driver.CodeSerial, err)
	case errors.Is(err, ErrEndpointUnverified):
		return driver.NotSent(disconnected, driver.CodeUnverified, err)
	case errors.Is(err, printer.ErrOvertaken):
		return driver.Preempted()
	case errors.Is(err, domain.ErrNotConnected), errors.Is(err, domain.ErrConnectionLost), errors.Is(err, domain.ErrClosed):
		return driver.NotSent(disconnected, driver.CodeDisconnected, err)
	}
	return driver.NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, driver.CodeNotSent, err)
}

// outcome is what err says became of a command, as one of the package's errors.
// What is not certain is ErrUnknown.
func outcome(err error) error {
	var (
		pe *printer.PrinterError
		he *printer.HTTPError
	)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrNotSent), errors.Is(err, ErrNotSent):
		return unsent(err)
	case !printer.Refused(err):
		return fmt.Errorf("%w: %w", ErrUnknown, err)
	case errors.As(err, &pe):
		return driver.Refused(int(pe.Code), err)
	case errors.As(err, &he):
		return driver.Refused(int(he.Code), err)
	}
	return driver.Refused(0, err)
}

// linkReason is the code of LinkState.reason for err.
func linkReason(err error) string {
	switch {
	case errors.Is(err, ErrSerialMismatch):
		return driver.CodeSerial
	case errors.Is(err, ErrEndpointUnverified):
		return driver.CodeUnverified
	}
	return string(domain.LinkReasonOf(err))
}
