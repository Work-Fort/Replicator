package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestSplitPrinterAddress(t *testing.T) {
	for _, tc := range []struct {
		name, addr string
		wantHost   string
		wantPort   int
		wantErr    string
		// wantAddress is what Address gives back for the split endpoint.
		wantAddress string
	}{
		{"name", "printer.example", "printer.example", 0, "", "printer.example"},
		{"name, spaces around", "  printer.example\n", "printer.example", 0, "", "printer.example"},
		{"IPv4", "192.0.2.10", "192.0.2.10", 0, "", "192.0.2.10"},
		{"name and port", "printer.example:1883", "printer.example", 1883, "", "printer.example:1883"},
		{"IPv4 and port", "192.0.2.10:11883", "192.0.2.10", 11883, "", "192.0.2.10:11883"},
		{"highest port", "192.0.2.10:65535", "192.0.2.10", 65535, "", "192.0.2.10:65535"},
		{"bare IPv6", "2001:db8::1", "2001:db8::1", 0, "", "2001:db8::1"},
		{"bracketed IPv6 and port", "[2001:db8::1]:1883", "2001:db8::1", 1883, "", "[2001:db8::1]:1883"},
		{"empty port", "printer.example:", "printer.example", 0, "", "printer.example"},
		{"empty", "", "", 0, "", ""},
		{"port not a number", "printer.example:mqtt", "", 0, "bad port", ""},
		{"port 0", "printer.example:0", "", 0, "bad port", ""},
		{"port too big", "printer.example:65536", "", 0, "bad port", ""},
		{"negative port", "printer.example:-1", "", 0, "bad port", ""},
		{"bracket without port", "[2001:db8::1]", "", 0, "want host or host:port", ""},
		{"unclosed bracket", "[2001:db8::1:1883", "", 0, "want host or host:port", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, port, err := SplitPrinterAddress(tc.addr)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				if !errors.Is(err, ErrInvalidInput) {
					t.Errorf("err %v is not ErrInvalidInput", err)
				}
				if PublicMessage(err) != err.Error() {
					t.Errorf("public message %q, want %q", PublicMessage(err), err)
				}
				if host != "" || port != 0 {
					t.Errorf("got %q %d with an error", host, port)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if host != tc.wantHost || port != tc.wantPort {
				t.Errorf("got %q %d, want %q %d", host, port, tc.wantHost, tc.wantPort)
			}
			if got := (PrinterEndpoint{Host: host, Port: port}).Address(); got != tc.wantAddress {
				t.Errorf("Address = %q, want %q", got, tc.wantAddress)
			}
		})
	}
}

func TestPrinterEndpointAddress(t *testing.T) {
	for _, tc := range []struct {
		name string
		ep   PrinterEndpoint
		want string
	}{
		{"host", PrinterEndpoint{Host: "printer.example"}, "printer.example"},
		{"host and port", PrinterEndpoint{Host: "printer.example", Port: 1883}, "printer.example:1883"},
		{"IPv6", PrinterEndpoint{Host: "2001:db8::1"}, "2001:db8::1"},
		{"IPv6 and port", PrinterEndpoint{Host: "2001:db8::1", Port: 1883}, "[2001:db8::1]:1883"},
		{"access code left out", PrinterEndpoint{Host: "192.0.2.10", Port: 1883, AccessCode: "t3stc0de", SerialNumber: "F01TESTSERIAL01"}, "192.0.2.10:1883"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ep.Address(); got != tc.want {
				t.Errorf("Address = %q, want %q", got, tc.want)
			}
		})
	}
}
