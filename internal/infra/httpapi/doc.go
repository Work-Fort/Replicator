// Package httpapi implements the daemon's REST API: the handlers, the
// middleware, the mapping of domain errors to HTTP status codes, and the
// client side of the same API.
//
// The API is status-only. It serves what the daemon reads from the printer
// and the daemon's own records (the spool tallies, the lifetime counter, the
// maintenance log), and keeps files of its own (the artifacts); it commands nothing at the printer and writes nothing to
// it, and answers a request that would with 403 (see Register). Client is the
// adapter the admin commands use.
package httpapi
