package domain

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// publicErr is an adapter-style error with a message of its own for clients.
type publicErr struct{ raw, public string }

func (e *publicErr) Error() string  { return e.raw }
func (e *publicErr) Public() string { return e.public }

func TestPublicMessage(t *testing.T) {
	raw := errors.New("open /some/path: permission denied")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"plain error", raw, InternalMessage},
		{"wrapped plain error", fmt.Errorf("reading: %w", raw), InternalMessage},
		{"invalid", Invalidf("spool %d does not exist", 5), "spool 5 does not exist"},
		{"busy", Busyf("printer is busy (%s)", "printing"), "printer is busy (printing)"},
		{"unavailable", Unavailablef("no slicer here"), "no slicer here"},
		{"wrapped public error", fmt.Errorf("upload: %w", Invalidf("bad name")), "bad name"},
		{"adapter error", &publicErr{"raw 192.0.2.10", "the printer refused it"}, "the printer refused it"},
		{"wrapped sentinel", fmt.Errorf("dial 192.0.2.10: %w", ErrUnauthorized), "the printer rejected the access code"},
		{"explain, plain cause dropped", Explain(raw, "sliced, but the upload failed"), "sliced, but the upload failed"},
		{"explain, sentinel cause appended", Explain(ErrUnauthorized, "connecting"), "connecting: the printer rejected the access code"},
		{"explain, public cause appended", Explain(Invalidf("bad plate"), "starting"), "starting: bad plate"},
		{"explain, adapter cause appended", Explain(&publicErr{"raw", "refused"}, "starting"), "starting: refused"},
		{"nested explain, inner cause dropped", Explain(Explain(raw, "inner"), "outer"), "outer: inner"},
		{"not connected, reason appended", &Error{Kind: ErrNotConnected, Msg: "not connected to the printer", Cause: ErrTooManyClients},
			"not connected to the printer: the printer allows only a few registered clients and its limit is reached; close another client (a second slicer, pycentauri) and retry"},
		{"not connected, no reason", &Error{Kind: ErrNotConnected, Msg: "not connected to the printer"}, "not connected to the printer"},
		{"deadline", fmt.Errorf("waiting: %w", context.DeadlineExceeded), "timed out"},
		{"cancelled", context.Canceled, "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PublicMessage(tc.err); got != tc.want {
				t.Errorf("PublicMessage = %q, want %q", got, tc.want)
			}
			if got, want := IsPublic(tc.err), tc.err != nil && tc.want != InternalMessage; got != want {
				t.Errorf("IsPublic = %v, want %v", got, want)
			}
		})
	}
}

// Every sentinel a client can run into has a text of its own, and none of
// them is the internal one.
func TestSentinelMessages(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"ErrTooManyClients", ErrTooManyClients},
		{"ErrUnauthorized", ErrUnauthorized},
		{"ErrRegistrationTimeout", ErrRegistrationTimeout},
		{"ErrNoPrinter", ErrNoPrinter},
		{"ErrNotConnected", ErrNotConnected},
		{"ErrConnectionLost", ErrConnectionLost},
		{"ErrClosed", ErrClosed},
		{"ErrFileNotFound", ErrFileNotFound},
		{"ErrNoThumbnail", ErrNoThumbnail},
		{"ErrBedMeshMissing", ErrBedMeshMissing},
		{"ErrBusy", ErrBusy},
		{"ErrUnavailable", ErrUnavailable},
		{"ErrInvalidInput", ErrInvalidInput},
		{"context.DeadlineExceeded", context.DeadlineExceeded},
		{"context.Canceled", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PublicMessage(tc.err)
			if got == "" || got == InternalMessage {
				t.Errorf("PublicMessage = %q, want a text of its own", got)
			}
			if !IsPublic(tc.err) {
				t.Error("IsPublic = false")
			}
			if wrapped := PublicMessage(fmt.Errorf("at 192.0.2.10: %w", tc.err)); wrapped != got {
				t.Errorf("wrapped: %q, want %q", wrapped, got)
			}
		})
	}
	seen := map[string]string{}
	for _, s := range sentinelMessages {
		if prev, dup := seen[s.msg]; dup {
			t.Errorf("%v and %s share the message %q", s.err, prev, s.msg)
		}
		seen[s.msg] = s.err.Error()
	}
}

func TestErrorConstructors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		kind error
		msg  string
	}{
		{"Invalidf", Invalidf("plate %q: want textured or smooth", "x"), ErrInvalidInput, `plate "x": want textured or smooth`},
		{"Busyf", Busyf("printer is busy (%s %s)", "printing", "printing"), ErrBusy, "printer is busy (printing printing)"},
		{"Unavailablef", Unavailablef("no display"), ErrUnavailable, "no display"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, tc.kind) {
				t.Errorf("errors.Is(%v) = false", tc.kind)
			}
			if tc.err.Error() != tc.msg || PublicMessage(tc.err) != tc.msg {
				t.Errorf("Error %q, public %q, want %q", tc.err, PublicMessage(tc.err), tc.msg)
			}
			var e *Error
			if !errors.As(fmt.Errorf("wrapped: %w", tc.err), &e) || !errors.Is(e.Kind, tc.kind) || e.Cause != nil {
				t.Errorf("errors.As: %+v", e)
			}
			for _, other := range []error{ErrInvalidInput, ErrBusy, ErrUnavailable, ErrNoPrinter, ErrRejected} {
				if !errors.Is(other, tc.kind) && errors.Is(tc.err, other) {
					t.Errorf("errors.Is(%v) = true", other)
				}
			}
		})
	}
}

func TestErrorWrapping(t *testing.T) {
	raw := errors.New("open /some/path: permission denied")
	for _, tc := range []struct {
		name      string
		err       *Error
		wantError string
		wantIs    []error
		wantNot   []error
		unwrapLen int
	}{
		{"message only", &Error{Msg: "m"}, "m", nil, []error{ErrInvalidInput, raw}, 0},
		{"kind only", &Error{Kind: ErrBusy, Msg: "m"}, "m", []error{ErrBusy}, []error{raw}, 1},
		{"cause only", &Error{Msg: "m", Cause: raw}, "m: open /some/path: permission denied", []error{raw}, []error{ErrBusy}, 1},
		{"kind and cause", &Error{Kind: ErrNoPrinter, Msg: "m", Cause: raw}, "m: open /some/path: permission denied",
			[]error{ErrNoPrinter, raw}, []error{ErrBusy}, 2},
		{"cause's kind kept", &Error{Msg: "m", Cause: fmt.Errorf("dial: %w", ErrTooManyClients)},
			"m: dial: " + ErrTooManyClients.Error(), []error{ErrTooManyClients}, []error{ErrUnauthorized}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.wantError {
				t.Errorf("Error = %q, want %q", got, tc.wantError)
			}
			if got := len(tc.err.Unwrap()); got != tc.unwrapLen {
				t.Errorf("Unwrap has %d errors, want %d", got, tc.unwrapLen)
			}
			for _, target := range tc.wantIs {
				if !errors.Is(tc.err, target) {
					t.Errorf("errors.Is(%v) = false", target)
				}
			}
			for _, target := range tc.wantNot {
				if errors.Is(tc.err, target) {
					t.Errorf("errors.Is(%v) = true", target)
				}
			}
		})
	}
}

// Explain keeps the cause for the log and for errors.Is, and shows a client
// only what was written for it.
func TestExplain(t *testing.T) {
	raw := errors.New("open /some/path: permission denied")
	for _, tc := range []struct {
		name       string
		cause      error
		wantError  string
		wantPublic string
		wantIs     error
	}{
		{"plain cause", raw, "reading Canvas status: open /some/path: permission denied", "reading Canvas status", raw},
		{"sentinel cause", ErrConnectionLost, "reading Canvas status: " + ErrConnectionLost.Error(),
			"reading Canvas status: the printer connection was lost during the request", ErrConnectionLost},
		{"public cause", Busyf("printer is busy"), "reading Canvas status: printer is busy",
			"reading Canvas status: printer is busy", ErrBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Explain(tc.cause, "reading %s status", "Canvas")
			if err.Error() != tc.wantError {
				t.Errorf("Error = %q, want %q", err, tc.wantError)
			}
			if got := PublicMessage(err); got != tc.wantPublic {
				t.Errorf("PublicMessage = %q, want %q", got, tc.wantPublic)
			}
			if !errors.Is(err, tc.wantIs) {
				t.Errorf("errors.Is(%v) = false", tc.wantIs)
			}
		})
	}
}
