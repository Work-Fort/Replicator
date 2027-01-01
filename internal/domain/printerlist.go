package domain

import (
	"fmt"
	"strings"
)

// SlicerPrinter is a printer entry from ElegooSlicer's printer list.
type SlicerPrinter struct {
	Host         string
	AccessCode   string
	SerialNumber string
	PrinterName  string
	PrinterModel string
}

// String omits the access code and the serial number so the struct is safe
// to log.
func (p SlicerPrinter) String() string {
	return fmt.Sprintf("%s (%s, %s)", p.PrinterName, p.PrinterModel, p.Host)
}

// GoString keeps %#v from printing them too.
func (p SlicerPrinter) GoString() string { return "domain.SlicerPrinter{" + p.String() + "}" }

// IsCC2 reports whether the entry is a Centauri Carbon 2 (printerModel
// "Elegoo Centauri Carbon 2").
func (p SlicerPrinter) IsCC2() bool { return strings.Contains(p.PrinterModel, "Centauri Carbon 2") }

// Endpoint returns what it takes to reach this printer.
func (p SlicerPrinter) Endpoint() PrinterEndpoint {
	return PrinterEndpoint{Host: p.Host, AccessCode: p.AccessCode, SerialNumber: p.SerialNumber}
}

// String omits the access code so the struct is safe to log.
func (e PrinterEndpoint) String() string { return e.Host }

// GoString keeps %#v from printing the access code too.
func (e PrinterEndpoint) GoString() string { return "domain.PrinterEndpoint{" + e.Host + "}" }
