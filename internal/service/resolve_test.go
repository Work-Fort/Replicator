package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/elegooslicer"
)

const (
	fakeCode = "t3stc0de"
	fakeSN   = "F01TESTSERIAL01"
)

// newPrinterList returns the printer list at path as the port it implements.
func newPrinterList(t *testing.T, path string) domain.PrinterDirectory {
	t.Helper()
	return elegooslicer.NewPrinterList(path)
}

func TestResolvePrinter(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	replicator := func(host string) string {
		return `{"host":"` + host + `","accessCode":"` + fakeCode + `","serialNumber":"` + fakeSN + `","printerModel":"Elegoo Centauri Carbon 2"}`
	}
	one := write("one.json", `{"a":{"host":"192.0.2.11","accessCode":"x","printerModel":"Elegoo Neptune 4"},"b":`+replicator("192.0.2.10")+`}`)
	two := write("two.json", `{"a":`+replicator("192.0.2.11")+`,"b":`+replicator("192.0.2.10")+`}`)
	none := write("none.json", `{"a":{"host":"192.0.2.11","accessCode":"x","printerModel":"Elegoo Neptune 4"}}`)
	noCodeList := write("nocode.json", `{"a":{"host":"192.0.2.10","accessCode":"","serialNumber":"`+fakeSN+`","printerModel":"Elegoo Centauri Carbon 2"}}`)
	missing := filepath.Join(dir, "missing.json")

	const (
		noHost = "no printer host: set host in the config file (or REPLICATOR_HOST), or add exactly one Centauri Carbon 2 in ElegooSlicer"
		noCode = "no access code: set access.code in the secrets file (or REPLICATOR_ACCESS_CODE), or add the printer in ElegooSlicer"
	)

	for _, tc := range []struct {
		name, address, code, list string
		wantHost                  string
		wantPort                  int
		wantCode                  string
		wantSN                    bool
		// wantPublic is the whole message a client is shown for the failure.
		wantPublic string
	}{
		{"sole CC2", "", "", one, "192.0.2.10", 0, fakeCode, true, ""},
		{"sole CC2, code override", "", "other", one, "192.0.2.10", 0, "other", true, ""},
		{"two CC2s", "", "", two, "", 0, "", false, noHost},
		{"no CC2", "", "", none, "", 0, "", false, noHost},
		{"no list, no host", "", fakeCode, missing, "", 0, "", false, noHost},
		{"host in list", "192.0.2.10", "", two, "192.0.2.10", 0, fakeCode, true, ""},
		{"host in list, code override", "192.0.2.10", "other", two, "192.0.2.10", 0, "other", true, ""},
		{"host:port in list", "192.0.2.10:11883", "", two, "192.0.2.10", 11883, fakeCode, true, ""},
		{"host with code, no list", "printer.example", "c0de", missing, "printer.example", 0, "c0de", false, ""},
		{"host:port with code, no list", "printer.example:1883", "c0de", missing, "printer.example", 1883, "c0de", false, ""},
		{"[v6]:port with code, no list", "[2001:db8::1]:1883", "c0de", missing, "2001:db8::1", 1883, "c0de", false, ""},
		{"host, no code", "printer.example", "", missing, "", 0, "", false, noCode},
		{"host:port, no code", "printer.example:1883", "", missing, "", 0, "", false, noCode},
		{"host not in list, no code", "192.0.2.99", "", two, "", 0, "", false, noCode},
		{"host in list without code, code given", "192.0.2.10", "c0de", noCodeList, "192.0.2.10", 0, "c0de", true, ""},
		{"host in list without code, no code", "192.0.2.10", "", noCodeList, "", 0, "", false, noCode},
		{"sole CC2 without code, code given", "", "c0de", noCodeList, "192.0.2.10", 0, "c0de", true, ""},
		{"sole CC2 without code, no code", "", "", noCodeList, "", 0, "", false, noCode},
		{"bad port", "printer.example:mqtt", fakeCode, one, "", 0, "", false,
			`no printer host: printer address "printer.example:mqtt": bad port`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, err := ResolvePrinter(context.Background(), newPrinterList(t, tc.list), PrinterSettings{Address: tc.address, AccessCode: tc.code})
			if tc.wantPublic != "" {
				if err == nil {
					t.Fatalf("no error, want %q", tc.wantPublic)
				}
				if !errors.Is(err, domain.ErrNoPrinter) {
					t.Errorf("err %v is not domain.ErrNoPrinter", err)
				}
				if got := domain.PublicMessage(err); got != tc.wantPublic {
					t.Errorf("public message %q, want %q", got, tc.wantPublic)
				}
				if strings.Contains(err.Error(), fakeCode) || strings.Contains(err.Error(), fakeSN) {
					t.Errorf("access code or serial number leaked in %q", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if o.Host != tc.wantHost || o.Port != tc.wantPort || o.AccessCode != tc.wantCode || (o.SerialNumber == fakeSN) != tc.wantSN {
				t.Errorf("got host %q port %d code %q sn %q", o.Host, o.Port, o.AccessCode, o.SerialNumber)
			}
		})
	}
}

// TestResolvePrinterSerial: the configured serial number wins over the
// printer list's and needs no list.
func TestResolvePrinterSerial(t *testing.T) {
	const mySN = "F01TESTSERIAL99"
	dir := t.TempDir()
	list := filepath.Join(dir, "list.json")
	if err := os.WriteFile(list, []byte(`{"a":{"host":"192.0.2.10","accessCode":"`+fakeCode+`","serialNumber":"`+fakeSN+`","printerModel":"Elegoo Centauri Carbon 2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, list string
		set        PrinterSettings
		wantCode   string
	}{
		{"no list", filepath.Join(dir, "missing.json"), PrinterSettings{Address: "192.0.2.10", AccessCode: "c0de", SerialNumber: mySN}, "c0de"},
		{"host in list", list, PrinterSettings{Address: "192.0.2.10", SerialNumber: mySN}, fakeCode},
		{"sole CC2", list, PrinterSettings{SerialNumber: mySN}, fakeCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ep, err := ResolvePrinter(context.Background(), newPrinterList(t, tc.list), tc.set)
			if err != nil {
				t.Fatal(err)
			}
			if ep.Host != "192.0.2.10" || ep.AccessCode != tc.wantCode || ep.SerialNumber != mySN {
				t.Errorf("got host %q code %q sn %q", ep.Host, ep.AccessCode, ep.SerialNumber)
			}
		})
	}
}
