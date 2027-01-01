package domain

import (
	"context"
	"io"
)

// LinkPhase is where the printer connection stands.
type LinkPhase int

const (
	// LinkConnecting: no connection yet, and the first dial has not failed.
	LinkConnecting LinkPhase = iota
	// LinkUp: connected and registered.
	LinkUp
	// LinkDown: the last dial failed or the connection was lost; it is
	// retried.
	LinkDown
)

func (p LinkPhase) String() string {
	switch p {
	case LinkUp:
		return "up"
	case LinkDown:
		return "down"
	}
	return "connecting"
}

// LinkState describes the one printer connection the daemon holds.
type LinkState struct {
	Phase LinkPhase
	// Gen numbers the connection attempt the state is about, from 1. 0: not
	// given.
	Gen uint64
	// Host and ClientID are set while the link is up.
	Host     string
	ClientID string
	// Err is why the link is down (the dial error, or what dropped the
	// connection). Nil otherwise.
	Err error
	// Reason is why the link is down where only the code is known, not an error.
	Reason LinkReason
}

// Up reports whether the connection is open.
func (s LinkState) Up() bool { return s.Phase == LinkUp }

// HealthChecker reports whether the service can do its work.
type HealthChecker interface {
	// Ping fails when the printer connection is not up.
	Ping(ctx context.Context) error
}

// LocalFiles looks at files on the host the service runs on.
type LocalFiles interface {
	// Size returns the size of the regular file at path. It fails with an
	// ErrInvalidInput error if there is no such file or it is not a regular
	// file.
	Size(ctx context.Context, path string) (int64, error)
}

// SlicerProbe reports whether the slicer can be used on this host.
type SlicerProbe interface {
	// Available fails with an ErrUnavailable error when the slicer is not
	// installed.
	Available(ctx context.Context) error
}

// Spooler keeps a stream on this host's disk for as long as it is needed:
// an upload on its way through the daemon to the printer.
type Spooler interface {
	// Spool writes r to a new file and returns its path, its size and a
	// function that removes it.
	Spool(ctx context.Context, r io.Reader) (path string, size int64, remove func(), err error)
}
