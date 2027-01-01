package driver

import (
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
)

func TestAvailability(t *testing.T) {
	const prefix = "PRINTER_CONTROL_AVAILABILITY_"
	all := []Capability{ControlUnknown, ControlAccepted, ControlDeveloperModeOff, ControlUnconfirmable}
	for i, want := range []string{"UNSPECIFIED", "AVAILABLE", "DEVELOPER_MODE_OFF", "UNAVAILABLE"} {
		if got := Availability(true, true, all[i]).String(); got != prefix+want {
			t.Errorf("%d: %s, want %s", i, got, want)
		}
		// Whoever wants to watch only has no problem, and without a connection
		// nothing is known.
		if got := Availability(false, true, all[i]); got != replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY {
			t.Errorf("%d, not allowed: %s", i, got)
		}
		if got := Availability(true, false, all[i]); got != replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_UNSPECIFIED {
			t.Errorf("%d, not connected: %s", i, got)
		}
	}
}

func TestCheckFilename(t *testing.T) {
	for name, ok := range map[string]bool{
		"attempt_1.gcode": true, "a.gcode.3mf": true,
		"": false, "..": false, "../a.gcode": false, "a/b.gcode": false, `a\b.gcode`: false, "a\r\nb.gcode": false,
		strings.Repeat("a", 300) + ".gcode": false,
	} {
		if err := CheckFilename(name); (err == nil) != ok {
			t.Errorf("CheckFilename(%q) = %v", name, err)
		}
	}
}
