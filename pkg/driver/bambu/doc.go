// Package bambu is the driver of Bambu Lab printers in LAN-Only Mode, for programs
// that bridge a printer on the user's own network to Replicator
// (workfort.replicator.v1, bridge.proto), and for Replicator itself. It talks to the
// printer only: never to the vendor's cloud, and with none of the vendor's software.
// It stores nothing and knows nothing of Replicator's server, database or
// configuration.
//
//	p, err := bambu.Pair(ctx, host, serial, bambu.PairOptions{}) // once, and a person confirms it
//	d, err := bambu.New(bambu.Config{Host: host, PinnedSerial: p.SerialNumber, PinnedCertSHA256: p.CertSHA256, AccessCode: code, AllowControl: allowed})
//	go d.Run(ctx, bambu.Handler{OnLink: link, OnTelemetry: telemetry})
//
// # Trust
//
// The printer's certificate is its own, and everybody on the network can read the
// serial number in it: a name in a certificate proves nothing. So Pair keeps the
// SHA-256 of the certificate (and of its public key), and each connection, for MQTT,
// for the FTPS commands and for the FTPS data, compares it during the TLS handshake,
// before a user name, the access code or a byte of a file is sent. Another
// certificate is ErrCertMismatch, whatever its name, and gets nothing.
//
// Nothing here replaces a pin by itself: not a search of the network, not another
// address, not another access code. Only Driver.Repair does, which a program calls
// when its user has said that they reset or replaced the printer.
//
// Discover is a hint where the printer may be. Nothing in it is authenticated.
//
// # Control
//
// A Driver is read-only unless Config.AllowControl says otherwise, and the printer has
// said, on the connection there is now, that its Developer Mode is on: without that
// the firmware refuses commands. Until then, and for a printer that does not say, it
// can be watched only. BridgeLinkUpdate.control_availability tells which it is, while
// the link stays up. The verbs are all a Driver can do to a printer: there is no
// other way to publish. Each is for one connection, by its local_link_gen, is checked
// again right before it is written, runs once, and is never repeated.
//
// The printers have no emergency stop on the network. EmergencyStop sends the same
// stop as Cancel, ahead of everything that waits.
//
// # Files
//
// The printer starts a print only from a sliced 3MF file. A plain G-code file is put
// into one, unchanged, on its way to the printer.
//
// # Outcomes
//
// They are those of package driver.
package bambu
