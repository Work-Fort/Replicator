package domain

import "errors"

var (
	// ErrTooManyClients: the printer refused registration because its client
	// limit is reached. Nobody else was disconnected; close another client and
	// retry.
	ErrTooManyClients = errors.New("replicator: printer connection limit reached (too many clients)")
	// ErrUnauthorized: wrong access code (MQTT CONNACK refused, HTTP 401 or
	// error_code 1000).
	ErrUnauthorized = errors.New("replicator: access code rejected")
	// ErrRegistrationTimeout: no register_response within the timeout.
	ErrRegistrationTimeout = errors.New("replicator: printer registration timed out")
	// ErrNotConnected: the client is between connections (reconnecting).
	ErrNotConnected = errors.New("replicator: not connected")
	// ErrConnectionLost: the connection dropped while a request was pending.
	ErrConnectionLost = errors.New("replicator: connection lost")
	// ErrClosed: the client was closed.
	ErrClosed = errors.New("replicator: client closed")
)

var (
	// ErrFileNotFound: the print file is not on the printer.
	ErrFileNotFound = errors.New("print file not found")
	// ErrNoThumbnail: the print file has no preview image.
	ErrNoThumbnail = errors.New("thumbnail does not exist")
	// ErrBedMeshMissing: the printer has no bed mesh for the print.
	ErrBedMeshMissing = errors.New("bed mesh data missing")
	// ErrNotificationRejected: the notification service refused the message
	// for good (a wrong destination or credential); sending it again will not help.
	ErrNotificationRejected = errors.New("notification rejected")
)

var (
	// ErrNotFound: the store has no such record.
	ErrNotFound = errors.New("not found")
)
