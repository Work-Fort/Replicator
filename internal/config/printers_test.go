package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPrinterID(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", state)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if err := InitStateDir(); err != nil {
		t.Fatal(err)
	}
	if id := PrinterID(); id != "" {
		t.Errorf("printer.id is not set, but is %q", id)
	}
	// No file: no ID, and none is made.
	path := filepath.Join(state, "replicator", "printer-id")
	if id, err := StatePrinterID(); err != nil || id != "" {
		t.Errorf("StatePrinterID without a file: %q, %v", id, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file was made: %v", err)
	}
	if err := os.WriteFile(path, []byte("prt_kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := StatePrinterID(); err != nil || id != "prt_kept" {
		t.Errorf("StatePrinterID: %q, %v", id, err)
	}
	// A file that cannot be read may hold the ID: that is a failure.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if id, err := StatePrinterID(); err == nil {
		t.Errorf("StatePrinterID of a directory: %q, want an error", id)
	}
	// In a directory that is closed to the daemon there is none of its files.
	if os.Geteuid() != 0 {
		if err := os.Chmod(state, 0); err != nil {
			t.Fatal(err)
		}
		id, err := StatePrinterID()
		if cerr := os.Chmod(state, 0o700); cerr != nil {
			t.Fatal(cerr)
		}
		if err != nil || id != "" {
			t.Errorf("StatePrinterID in a closed directory: %q, %v", id, err)
		}
	}
	if id := NewPrinterID(); !strings.HasPrefix(id, "prt_") || len(id) != len("prt_")+36 {
		t.Errorf("new printer ID %q", id)
	}
	t.Setenv("REPLICATOR_PRINTER_ID", "prt_mine")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if id := PrinterID(); id != "prt_mine" {
		t.Errorf("printer.id is not used: %q", id)
	}
}

func TestStatusSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "replicator"), 0o700); err != nil {
		t.Fatal(err)
	}
	const yaml = "status:\n  max:\n    age: 90\n  readers:\n    one:\n      token: secret-one\n      printers: [prt_a, prt_b]\noperator:\n  token: secret-op\n"
	path := filepath.Join(dir, "replicator", "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err == nil {
		t.Error("tokens in a file that others can read were accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPLICATOR_STATUS_READERS_TWO_TOKEN", "secret-two")
	t.Setenv("REPLICATOR_STATUS_READERS_TWO_PRINTERS", "prt_c, prt_d")
	t.Setenv("REPLICATOR_FAKE_PRINTERS", "prt_fake")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if age, err := StatusMaxAge(); err != nil || age != 90*time.Second {
		t.Errorf("max age %v, %v", age, err)
	}
	r := StatusReaders()
	if len(r) != 2 || r[0].Name != "one" || r[0].Token.Reveal() != "secret-one" || !slices.Equal(r[0].Printers, []string{"prt_a", "prt_b"}) ||
		r[1].Name != "two" || r[1].Token.Reveal() != "secret-two" || !slices.Equal(r[1].Printers, []string{"prt_c", "prt_d"}) {
		t.Errorf("readers %+v", r)
	}
	if OperatorToken().Reveal() != "secret-op" || ClientToken().Set() || !slices.Equal(FakePrinters(), []string{"prt_fake"}) {
		t.Errorf("operator %v client %v fakes %v", OperatorToken().Set(), ClientToken().Set(), FakePrinters())
	}
	for _, bad := range []string{"0", "-5", "soon"} {
		t.Setenv("REPLICATOR_STATUS_MAX_AGE", bad)
		if err := Load(); err != nil {
			t.Fatal(err)
		}
		if _, err := StatusMaxAge(); err == nil {
			t.Errorf("max age %q was accepted", bad)
		}
	}
}

func TestPrinterSerial(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	load := func() Secret {
		t.Helper()
		if err := Load(); err != nil {
			t.Fatal(err)
		}
		return PrinterSerial()
	}
	if load().Set() {
		t.Error("a serial number without any configured")
	}
	if err := os.MkdirAll(filepath.Join(dir, "replicator"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Not a secret: a file that others can read may hold it.
	if err := os.WriteFile(filepath.Join(dir, "replicator", "config.yaml"), []byte("printer:\n  serial: \"F01FILE\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := load(); got.Reveal() != "F01FILE" || strings.Contains(got.String(), "F01FILE") {
		t.Errorf("from the file: %q, printed as %q", got.Reveal(), got)
	}
	t.Setenv("REPLICATOR_PRINTER_SERIAL", " F01ENV ")
	if got := load(); got.Reveal() != "F01ENV" {
		t.Errorf("from the environment: %q", got.Reveal())
	}
}

func TestPrinterKind(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if PrinterKind() != "" || PrinterCertSHA256() != "" {
		t.Errorf("without any configured: %q, %q", PrinterKind(), PrinterCertSHA256())
	}
	t.Setenv("REPLICATOR_PRINTER_DRIVER", " bambu_lan ")
	t.Setenv("REPLICATOR_PRINTER_CERT_SHA256", " ab12 ")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if PrinterKind() != "bambu_lan" || PrinterCertSHA256() != "ab12" {
		t.Errorf("from the environment: %q, %q", PrinterKind(), PrinterCertSHA256())
	}
}
