package domain

import "testing"

// Every machine state in shared terms. Nothing the printer is busy with but
// that has no shared state is idle.
func TestSharedState(t *testing.T) {
	for _, tc := range []struct {
		state MachineState
		sub   int
		want  PrinterState
	}{
		{StateIdle, 0, PrinterIdle},
		{StateIdle, 2077, PrinterCompleted},
		{StatePrinting, 0, PrinterPrinting},
		{StatePrinting, 2075, PrinterPrinting},
		{StatePrinting, 2401, PrinterPrinting},
		{StatePrinting, 1405, PrinterPreparing},
		{StatePrinting, 2801, PrinterPreparing},
		{StatePrinting, 2901, PrinterPreparing},
		{StatePrinting, 2501, PrinterPaused},
		{StatePrinting, 2502, PrinterPaused},
		{StatePrinting, 2505, PrinterPaused},
		{StatePrinting, 2503, PrinterStopped},
		{StatePrinting, 2504, PrinterStopped},
		{StatePrinting, 2077, PrinterCompleted},
		{StateHoming, 0, PrinterPreparing},
		{StateAutoLeveling, 0, PrinterPreparing},
		{StateEmergencyStop, 0, PrinterError},
		{StateUpdating, 2075, PrinterStateUnknown},
		{StateFilamentOperating, 0, PrinterStateUnknown},
		{StateInitializing, 0, PrinterStateUnknown},
		{MachineState(99), 0, PrinterStateUnknown},
	} {
		if got := sharedState(MachineStatus{Status: tc.state, SubStatus: tc.sub}); got != tc.want {
			t.Errorf("%v/%d: %d, want %d", tc.state, tc.sub, got, tc.want)
		}
	}
}

// An empty status says nothing: no zeros, no print.
func TestTelemetryOfNothing(t *testing.T) {
	got := TelemetryOf(&Status{})
	if got.SubStatus != nil || got.Bed != nil || got.Nozzle != nil || got.Chamber != nil || got.Progress != nil || got.ExceptionCodes != nil {
		t.Errorf("telemetry %+v, want none", got)
	}
}

func TestParsePrinterDriver(t *testing.T) {
	for _, d := range []PrinterDriver{DriverElegooCC2, DriverFake, DriverBambuLAN} {
		if got := ParsePrinterDriver(d.String()); got != d {
			t.Errorf("ParsePrinterDriver(%q) = %v", d, got)
		}
	}
	for _, name := range []string{"", "unknown", "BAMBU_LAN"} {
		if got := ParsePrinterDriver(name); got != 0 {
			t.Errorf("ParsePrinterDriver(%q) = %v", name, got)
		}
	}
}

// What the configuration does not allow is never a problem of the printer, and what
// is not known is never available.
func TestEffectiveControl(t *testing.T) {
	for _, c := range []ControlAvailability{ControlUnknown, ControlAvailable, ControlWatchOnly, ControlDeveloperModeOff, ControlUnavailable} {
		if got := EffectiveControl(false, c); got != ControlWatchOnly {
			t.Errorf("not allowed, %d: %d", c, got)
		}
		want := c
		if c == ControlWatchOnly {
			want = ControlUnknown
		}
		if got := EffectiveControl(true, c); got != want {
			t.Errorf("allowed, %d: %d, want %d", c, got, want)
		}
	}
}
