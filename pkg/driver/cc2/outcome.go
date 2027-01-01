package cc2

import (
	"errors"
	"fmt"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

var (
	// ErrSerialMismatch: another device than the paired printer answers at its
	// address. It was sent no credential.
	ErrSerialMismatch = errors.New("another device answers at the printer's address")
	// ErrEndpointUnverified: nothing at the address says that it is the paired
	// printer. It was sent no credential.
	ErrEndpointUnverified = errors.New("the printer's address could not be verified")

	// ErrNotSent: no write of the command to the printer ever began. Every such
	// error is a *NotSentError.
	ErrNotSent = errors.New("command not sent")
	// ErrRefused: the printer answered that it did not take the command. Every
	// such error is a *RefusedError.
	ErrRefused = errors.New("the printer refused the command")
	// ErrUnknown: a write to the printer began, and it is not certain what became
	// of the command. It may have been carried out.
	ErrUnknown = errors.New("it is not known what became of the command")
)

// The codes of BridgeCommandReply.error_code.
const (
	codeReadOnly       = "read_only"
	codeGeneration     = "generation_mismatch"
	codeDisconnected   = "disconnected"
	codePreempted      = "emergency_stop"
	codeInvalidCommand = "invalid_command"
	codeBadFile        = "bad_file"
	codeSerial         = "serial_mismatch"
	codeUnverified     = "endpoint_unverified"
	codeNotSent        = "not_sent"
	codeRefused        = "printer_refused"
	codeUnknown        = "outcome_unknown"
)

// NotSentError says why nothing of a command was written to the printer.
type NotSentError struct {
	// Reason is UNSPECIFIED where the contract has none that fits.
	Reason replicatorv1.BridgeNotSentReason
	code   string
	cause  error
}

func (e *NotSentError) Error() string {
	if e.cause != nil {
		return ErrNotSent.Error() + ": " + e.cause.Error()
	}
	return ErrNotSent.Error() + ": " + e.code
}

// Is matches ErrNotSent.
func (e *NotSentError) Is(target error) bool { return target == ErrNotSent }

// Unwrap returns the cause, nil if Reason says it all.
func (e *NotSentError) Unwrap() error { return e.cause }

// RefusedError is the printer's answer that it did not take a command.
type RefusedError struct {
	// Code is the printer's error_code, 0 if it gave none.
	Code  int
	cause error
}

func (e *RefusedError) Error() string { return ErrRefused.Error() + ": " + e.cause.Error() }

// Is matches ErrRefused.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// Unwrap returns the printer's answer as an error.
func (e *RefusedError) Unwrap() error { return e.cause }

func notSent(reason replicatorv1.BridgeNotSentReason, code string, cause error) *NotSentError {
	return &NotSentError{Reason: reason, code: code, cause: cause}
}

func invalid(format string, args ...any) *NotSentError {
	return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, codeInvalidCommand, fmt.Errorf(format, args...))
}

// unsent is err, which ended a command before any write, as a *NotSentError.
func unsent(err error) error {
	const disconnected = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED
	var ns *NotSentError
	switch {
	case errors.As(err, &ns):
		return ns
	case errors.Is(err, ErrSerialMismatch):
		return notSent(disconnected, codeSerial, err)
	case errors.Is(err, ErrEndpointUnverified):
		return notSent(disconnected, codeUnverified, err)
	case errors.Is(err, printer.ErrOvertaken):
		return preempted()
	case errors.Is(err, domain.ErrNotConnected), errors.Is(err, domain.ErrConnectionLost), errors.Is(err, domain.ErrClosed):
		return notSent(disconnected, codeDisconnected, err)
	}
	return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, codeNotSent, err)
}

func preempted() *NotSentError {
	return notSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, codePreempted, errors.New("an emergency stop came first"))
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
		return &RefusedError{Code: int(pe.Code), cause: err}
	case errors.As(err, &he):
		return &RefusedError{Code: int(he.Code), cause: err}
	}
	return &RefusedError{cause: err}
}

// Reply is the bridge's reply to a command that ended with err, the error of a
// verb or of Pending.Wait. An error of any other origin counts as UNKNOWN. It
// holds codes only, never the text of an error. The CC2 names no ID of the print
// when it accepts a start, so printer_job_uuid is empty.
func Reply(commandID string, err error) *replicatorv1.BridgeCommandReply {
	r := &replicatorv1.BridgeCommandReply{CommandId: commandID}
	var (
		ns      *NotSentError
		refused *RefusedError
	)
	switch {
	case err == nil:
		r.Outcome = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED
	case errors.Is(err, ErrUnknown): // first: it wins over anything it wraps
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN, codeUnknown
	case errors.As(err, &ns):
		r.Outcome, r.NotSentReason, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT, ns.Reason, ns.code
	case errors.As(err, &refused):
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED, codeRefused
		if refused.Code > 0 {
			r.ErrorCode = fmt.Sprintf("printer_error_%d", refused.Code)
		}
	default:
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN, codeUnknown
	}
	return r
}

// linkReason is the code of LinkState.reason for err.
func linkReason(err error) string {
	switch {
	case errors.Is(err, ErrSerialMismatch):
		return codeSerial
	case errors.Is(err, ErrEndpointUnverified):
		return codeUnverified
	}
	return string(domain.LinkReasonOf(err))
}
