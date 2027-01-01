package elegooslicer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	fakeCode = "t3stc0de"
	fakeSN   = "F01TESTSERIAL01"
)

// newPrinterList returns the printer list at path as the port it implements.
func newPrinterList(t *testing.T, path string) domain.PrinterDirectory {
	t.Helper()
	return NewPrinterList(path)
}

func TestPrinterListLookup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "printer_list.json")
	if err := os.WriteFile(p, []byte(`{
"a":{"host":"192.0.2.11","accessCode":"","serialNumber":"F01TESTSERIAL02","printerName":"Neptune"},
"b":{"host":"192.0.2.10","accessCode":"`+fakeCode+`","serialNumber":"`+fakeSN+`","printerName":"Centauri Carbon 2 Combo","printerModel":"Elegoo Centauri Carbon 2","authMode":2}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	list := newPrinterList(t, p)
	ctx := context.Background()
	sp, err := list.Lookup(ctx, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	if sp.AccessCode != fakeCode || sp.SerialNumber != fakeSN {
		t.Errorf("got %v", sp)
	}
	for _, s := range []string{fmt.Sprint(sp), fmt.Sprintf("%v %+v %#v %s", *sp, *sp, *sp, sp)} {
		if strings.Contains(s, fakeCode) || strings.Contains(s, fakeSN) {
			t.Errorf("access code or serial number leaked in %q", s)
		}
	}
	if o := sp.Endpoint(); o.Host != "192.0.2.10" || o.AccessCode != fakeCode {
		t.Errorf("endpoint %q", o.Host)
	}
	if sp, err := list.Lookup(ctx, "192.0.2.11"); err != nil || sp.AccessCode != "" || sp.SerialNumber != "F01TESTSERIAL02" {
		t.Errorf("entry without an access code: %v, %v; want it with its serial number", sp, err)
	}
	if _, err := list.Lookup(ctx, "192.0.2.99"); err == nil {
		t.Error("expected error for unknown host")
	}
}

// TestPrinterListSoleWithoutAccessCode: the only Centauri Carbon 2 is found
// also where the list has no access code for it.
func TestPrinterListSoleWithoutAccessCode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "printer_list.json")
	if err := os.WriteFile(p, []byte(`{"a":{"host":"192.0.2.10","accessCode":"","serialNumber":"`+fakeSN+`","printerModel":"Elegoo Centauri Carbon 2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sp, err := newPrinterList(t, p).Sole(context.Background())
	if err != nil || sp.Host != "192.0.2.10" || sp.AccessCode != "" || sp.SerialNumber != fakeSN {
		t.Errorf("got %v, %v", sp, err)
	}
}
