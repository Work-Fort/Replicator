// Package printer is a LAN client for the Elegoo Centauri Carbon 2 (CC2).
//
// It speaks the printer's own protocol the way Elegoo's software does:
// JSON-RPC over MQTT 3.1.1 on the printer's broker (port 1883, user
// "elegoo", password = access code), plus HTTP on port 80 for uploads,
// downloads and /system/info, and an MJPEG camera stream (port 8080).
// PROTOCOL.md in this directory maps every call to Elegoo's source.
//
// Connecting follows elegoo-link exactly: a unique client ID, subscriptions
// to this client's own topics only, an api_register handshake, and a
// {"type":"PING"} heartbeat every 10s. That lets it coexist with
// ElegooSlicer and other clients; when the printer's client limit is
// reached, Dial fails with ErrTooManyClients and nobody else is affected.
//
//	c, err := printer.Dial(ctx, printer.Options{Host: host, AccessCode: code})
//	st, err := c.Status(ctx)
//
// Canvas filament positions are "trays" in the protocol (TrayID, 0-based);
// users know them as Spools: TrayID 0 is Spool 1.
//
// The printer's JSON stays in this package: wire.go holds the wire types
// and converts them to and from the domain's. The Client implements the
// printer ports of internal/domain over one connection. Link is the
// daemon's single connection: the status stream and every command share it.
package printer

import "github.com/Work-Fort/Replicator/internal/domain"

// The ports the adapters implement.
var (
	_ domain.Printer        = (*Link)(nil)
	_ domain.StatusStream   = (*Link)(nil)
	_ domain.StatusFollower = (*Link)(nil)
	_ domain.HealthChecker  = (*Link)(nil)
	_ domain.StatusFollower = (*Client)(nil)
	_ domain.FileLister     = (*Client)(nil)
	_ domain.Timelapser     = (*Link)(nil)
)
