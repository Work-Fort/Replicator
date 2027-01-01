package driver

import (
	"errors"
	"fmt"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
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

// The codes of BridgeCommandReply.error_code that the drivers share.
const (
	CodeReadOnly       = "read_only"
	CodeGeneration     = "generation_mismatch"
	CodeDisconnected   = "disconnected"
	CodePreempted      = "emergency_stop"
	CodeInvalidCommand = "invalid_command"
	CodeBadFile        = "bad_file"
	CodeSerial         = "serial_mismatch"
	CodeUnverified     = "endpoint_unverified"
	CodeNotSent        = "not_sent"
	CodeRefused        = "printer_refused"
	CodeUnknown        = "outcome_unknown"
	// A download that gave no file.
	CodeDownload  = "download_failed"
	CodeDigest    = "sha256_mismatch"
	CodeUntrusted = "untrusted_storage"
	// The printer does not take control, or is not known to.
	CodeDeveloperModeOff   = "developer_mode_off"
	CodeControlUnavailable = "control_unavailable"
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
	code  string // in place of Code
	cause error
}

func (e *RefusedError) Error() string { return ErrRefused.Error() + ": " + e.cause.Error() }

// Is matches ErrRefused.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

// Unwrap returns the printer's answer as an error.
func (e *RefusedError) Unwrap() error { return e.cause }

// NotSent is the error of a command of which no write began. code is one of the
// codes above.
func NotSent(reason replicatorv1.BridgeNotSentReason, code string, cause error) *NotSentError {
	return &NotSentError{Reason: reason, code: code, cause: cause}
}

// Invalid is the error of a command that no printer is given.
func Invalid(format string, args ...any) *NotSentError {
	return NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, CodeInvalidCommand, fmt.Errorf(format, args...))
}

// Preempted is the error of a command that an emergency stop overtook.
func Preempted() *NotSentError {
	return NotSent(replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNSPECIFIED, CodePreempted, errors.New("an emergency stop came first"))
}

// Refused is the error of a command that the printer refused with its own error
// code, 0 if it gave none.
func Refused(code int, cause error) *RefusedError { return &RefusedError{Code: code, cause: cause} }

// RefusedAs is Refused with one of the codes above.
func RefusedAs(code string, cause error) *RefusedError {
	return &RefusedError{code: code, cause: cause}
}

// Reply is the bridge's reply to a command that ended with err, the error of a
// verb or of Pending.Wait. An error of any other origin counts as UNKNOWN. It
// holds codes only, never the text of an error. No driver here is told an ID of the
// print when a start is accepted, so printer_job_uuid is empty.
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
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN, CodeUnknown
	case errors.As(err, &ns):
		r.Outcome, r.NotSentReason, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT, ns.Reason, ns.code
	case errors.As(err, &refused):
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED, CodeRefused
		if refused.code != "" {
			r.ErrorCode = refused.code
		} else if refused.Code > 0 {
			r.ErrorCode = fmt.Sprintf("printer_error_%d", refused.Code)
		}
	default:
		r.Outcome, r.ErrorCode = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN, CodeUnknown
	}
	return r
}
