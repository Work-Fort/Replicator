package domain

import (
	"errors"
	"testing"
)

func TestLinkPhaseString(t *testing.T) {
	for _, tc := range []struct {
		phase LinkPhase
		want  string
	}{
		{LinkConnecting, "connecting"},
		{LinkUp, "up"},
		{LinkDown, "down"},
		{LinkPhase(99), "connecting"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			if got := tc.phase.String(); got != tc.want {
				t.Errorf("String = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLinkStateUp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state LinkState
		want  bool
	}{
		{"zero value is connecting", LinkState{}, false},
		{"connecting", LinkState{Phase: LinkConnecting}, false},
		{"up", LinkState{Phase: LinkUp, Host: "printer.example", ClientID: "1_PC_1234567890"}, true},
		{"down", LinkState{Phase: LinkDown, Err: errors.New("dial failed")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.state.Up(); got != tc.want {
				t.Errorf("Up = %v, want %v", got, tc.want)
			}
		})
	}
	if (LinkState{}).Phase != LinkConnecting {
		t.Error("the zero LinkState is not LinkConnecting")
	}
}
