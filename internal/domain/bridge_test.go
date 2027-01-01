package domain

import "testing"

func TestIdentifiesDevice(t *testing.T) {
	for s, want := range map[string]bool{
		"":                          false,
		"Workshop":                  false,
		"Kim's printer (2nd floor)": false,
		"CC2 v1.2.3":                false,
		"print at 12:30":            false,
		"part 10.0.0":               false,
		"CENTAURICARBON":            false,
		"attempt_5b0f6a52-8d0e-4c7b-9a14-3e2f1d0c9b8a.gcode": false,
		"192.0.2.7":                 true,
		"at 192.0.2.7:1883.":        true,
		"fe80::1":                   true,
		"[2001:db8::1]":             true,
		"::ffff:192.0.2.7":          true,
		"aa:bb:cc:dd:ee:0f":         true,
		"my AA-BB-CC-DD-EE-0F box":  true,
		"SN CC2X0123456789":         true,
		"printer_CC2X0123456789 up": true,
	} {
		if got := IdentifiesDevice(s); got != want {
			t.Errorf("IdentifiesDevice(%q) = %v, want %v", s, got, want)
		}
	}
	for s, want := range map[string]bool{"timeout": true, "printer_error_1021": true, "": false, "Timeout": false, "192.0.2.7": false, "a b": false, "a:b": false} {
		if got := CheckCode(s); got != want {
			t.Errorf("CheckCode(%q) = %v, want %v", s, got, want)
		}
	}
}
