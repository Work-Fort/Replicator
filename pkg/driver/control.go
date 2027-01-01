package driver

import (
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
)

// Capability is what is known of whether a printer itself accepts control, on the
// connection there is now.
type Capability int

const (
	// ControlUnknown: not confirmed yet.
	ControlUnknown Capability = iota
	// ControlAccepted: confirmed.
	ControlAccepted
	// ControlDeveloperModeOff: the printer said that its Developer Mode is off.
	ControlDeveloperModeOff
	// ControlUnconfirmable: the printer does not say.
	ControlUnconfirmable
)

// Availability is what a driver reports of a printer. allowed is what the user set
// on this machine, and comes first: a printer that is only to be watched never
// counts as one with a problem. Without a connection nothing is known.
func Availability(allowed, up bool, c Capability) replicatorv1.PrinterControlAvailability {
	switch {
	case !allowed:
		return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY
	case !up:
		return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNSPECIFIED
	case c == ControlAccepted:
		return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE
	case c == ControlDeveloperModeOff:
		return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_DEVELOPER_MODE_OFF
	case c == ControlUnconfirmable:
		return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNAVAILABLE
	}
	return replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNSPECIFIED
}
