package domain

import (
	"context"
	"errors"
	"fmt"
)

// Kinds of failure a caller can act on. They classify an Error (see Invalidf
// and friends) and are checked with errors.Is; the HTTP adapter maps
// them to a status code or a message.
var (
	// ErrInvalidInput: the request itself is wrong (a bad argument, a spool
	// that does not exist, a path that is not absolute).
	ErrInvalidInput = errors.New("invalid input")
	// ErrBusy: the printer's state does not allow the request now (it is
	// printing, or busy with something else).
	ErrBusy = errors.New("printer busy")
	// ErrUnavailable: this host cannot do it at all (no slicer installed, no
	// display for the slicer's window).
	ErrUnavailable = errors.New("not available on this host")
	// ErrControlDenied: the request would command the printer, or write to
	// it, and this daemon only reads from it. Nothing was sent.
	ErrControlDenied = errors.New("printer control denied")
	// ErrNoPrinter: no printer could be worked out from the configuration.
	ErrNoPrinter = errors.New("no printer configured")
	// ErrRejected: the printer or the slicer refused or failed the request
	// and said why.
	ErrRejected = errors.New("request rejected")
)

// PublicError is an error that carries a message written for the caller of
// an API. Everything else an error says (wrapped causes, paths, addresses)
// stays in the log.
type PublicError interface {
	error
	// Public returns the message that may be shown to a client.
	Public() string
}

// Error is a failure with a message written for the caller. Kind classifies
// it; Cause, if any, is what went wrong underneath: it is part of Error()
// for the log, and only its own public message is shown to a client.
type Error struct {
	Kind  error
	Msg   string
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return e.Msg + ": " + e.Cause.Error()
	}
	return e.Msg
}

// Unwrap gives errors.Is and errors.As both the kind and the cause.
func (e *Error) Unwrap() []error {
	out := make([]error, 0, 2)
	if e.Kind != nil {
		out = append(out, e.Kind)
	}
	if e.Cause != nil {
		out = append(out, e.Cause)
	}
	return out
}

// Public is the message, followed by the cause's public message if it has
// one.
func (e *Error) Public() string {
	if e.Cause != nil && IsPublic(e.Cause) {
		return e.Msg + ": " + PublicMessage(e.Cause)
	}
	return e.Msg
}

// Invalidf is a request that is wrong in itself.
func Invalidf(format string, args ...any) error {
	return &Error{Kind: ErrInvalidInput, Msg: fmt.Sprintf(format, args...)}
}

// BadRequestf is a request that breaks the contract of its route.
func BadRequestf(format string, args ...any) error {
	return &Error{Kind: ErrBadRequest, Msg: fmt.Sprintf(format, args...)}
}

// Busyf is a request the printer's state does not allow now.
func Busyf(format string, args ...any) error {
	return &Error{Kind: ErrBusy, Msg: fmt.Sprintf(format, args...)}
}

// Unavailablef is a request this host cannot serve.
func Unavailablef(format string, args ...any) error {
	return &Error{Kind: ErrUnavailable, Msg: fmt.Sprintf(format, args...)}
}

// Explain puts a message written for the caller in front of cause. The
// result keeps cause's kind for errors.Is.
func Explain(cause error, format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...), Cause: cause}
}

// InternalMessage is what a client is told about a failure that has no
// public message. The real error goes to the log.
const InternalMessage = "internal error"

// sentinelMessages are the public messages of the sentinels, in the order
// they are checked.
var sentinelMessages = []struct {
	err error
	msg string
}{
	{ErrTooManyClients, "the printer allows only a few registered clients and its limit is reached; close another client (a second slicer, pycentauri) and retry"},
	{ErrUnauthorized, "the printer rejected the access code"},
	{ErrRegistrationTimeout, "the printer did not answer the registration in time"},
	{ErrCredentialUnreadable, "the saved access code cannot be read"},
	{ErrSerialMismatch, "another printer answers at the configured address"},
	{ErrEndpointUnverified, "the printer's address could not be verified"},
	{ErrNoPrinter, "no printer is configured"},
	{ErrNotConnected, "not connected to the printer"},
	{ErrConnectionLost, "the printer connection was lost during the request"},
	{ErrClosed, "the printer connection is closed"},
	{ErrFileNotFound, "the print file is not on the printer"},
	{ErrNoThumbnail, "the print file has no thumbnail"},
	{ErrBedMeshMissing, "the printer has no bed mesh; start the print with auto-leveling"},
	{ErrTimelapseFailed, "the printer could not build the timelapse video"},
	{ErrTimelapseNotFound, "the printer has no such timelapse"},
	{ErrControlDenied, "printer control is disabled: this daemon is status-only, and nothing was sent to the printer"},
	{ErrPrinterNotFound, "no such printer"},
	{ErrArtifactNotFound, "no such artifact"},
	{ErrJobNotFound, "no such print job"},
	{ErrCADNotFound, "no such live design"},
	{ErrCADPeer, "Chat or the preview service is not available: try again later"},
	{ErrStopNotSent, "the emergency stop could not be sent, and will not be sent later: use the printer's own switch"},
	{ErrBadRequest, "invalid request"},
	{ErrTooLarge, "the file is larger than this daemon takes"},
	{ErrBadPage, "invalid page_size or page_token"},
	{ErrUnauthenticated, "a valid token is required"},
	{ErrAccessDenied, "access denied"},
	{ErrBusy, "the printer is busy"},
	{ErrUnavailable, "not available on this host"},
	{ErrInvalidInput, "invalid input"},
	{context.DeadlineExceeded, "timed out"},
	{context.Canceled, "cancelled"},
}

// PublicMessage returns what a client may be told about err: the message of
// the outermost PublicError in its chain, else the fixed message of the
// sentinel it wraps, else InternalMessage. It never returns the text of an
// error that was not written for a client.
func PublicMessage(err error) string {
	if err == nil {
		return ""
	}
	var pe PublicError
	if errors.As(err, &pe) {
		return pe.Public()
	}
	for _, s := range sentinelMessages {
		if errors.Is(err, s.err) {
			return s.msg
		}
	}
	return InternalMessage
}

// IsPublic reports whether err has a message of its own for a client, i.e.
// PublicMessage would not fall back to InternalMessage.
func IsPublic(err error) bool { return err != nil && PublicMessage(err) != InternalMessage }
