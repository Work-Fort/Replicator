package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// requests returns the requests at the HTTP service that were no download.
func (h *httpService) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.writes)
}

// writeEntry writes a printer list with one entry, for the fake printer's
// host, and returns its path.
func writeEntry(t *testing.T, accessCode, serial string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "printer_list.json")
	entry := fmt.Sprintf(`{"a":{"host":"127.0.0.1","accessCode":%q,"serialNumber":%q,"printerModel":"Elegoo Centauri Carbon 2"}}`, accessCode, serial)
	if err := os.WriteFile(path, []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// wantNoSerial checks that neither the API nor the log holds the serial
// number.
func (d *testDaemon) wantNoSerial() {
	d.t.Helper()
	for _, path := range []string{"/v1/info", "/v1/status", "/v1/versions", "/v1/printers"} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, d.url+path, nil)
		if err != nil {
			d.t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			d.t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			d.t.Errorf("GET %s: %d, %v", path, resp.StatusCode, err)
		}
		if strings.Contains(string(body), printertest.SerialNumber) {
			d.t.Errorf("GET %s holds the serial number:\n%s", path, body)
		}
	}
	if log := d.log.String(); strings.Contains(log, printertest.SerialNumber) {
		d.t.Errorf("the serial number is in the log:\n%s", log)
	}
}

// TestSerialNumberNeedsNoHTTP: with a serial number from printer.serial or
// from a printer list entry (also one without an access code), the daemon
// connects over MQTT alone and sends the printer's HTTP service nothing.
func TestSerialNumberNeedsNoHTTP(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(t *testing.T, cfg *ServerConfig)
	}{
		{"printer.serial, no printer list", func(_ *testing.T, cfg *ServerConfig) {
			cfg.PrinterSerial = config.NewSecret(printertest.SerialNumber)
		}},
		{"printer.serial wins over the printer list", func(t *testing.T, cfg *ServerConfig) {
			cfg.PrinterSerial = config.NewSecret(printertest.SerialNumber)
			cfg.PrinterList = writeEntry(t, "", "F01TESTSERIAL99")
		}},
		{"printer list entry without an access code", func(t *testing.T, cfg *ServerConfig) {
			cfg.PrinterList = writeEntry(t, "", printertest.SerialNumber)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			web := &httpService{}
			port := web.start(t)
			d := startDaemon(t, func(cfg *ServerConfig) {
				cfg.PrinterOptions, cfg.PrinterHTTPPort = nil, port
				tc.mod(t, cfg)
			})
			d.awaitUp()
			d.wantNoSerial()
			if err := d.stop(); err != nil {
				t.Errorf("RunServer = %v", err)
			}
			if got := web.requests(); len(got) != 0 {
				t.Errorf("the printer's HTTP service got %v, want nothing", got)
			}
		})
	}
}

// awaitReason follows the status feed until the link is down for reason (""
// for any), and returns the message a client is shown.
func (d *testDaemon) awaitReason(reason string) string {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var after uint64
	for {
		u, err := d.client.Status(ctx, after, httpapi.MaxLongPoll)
		if err != nil {
			d.t.Fatalf("status: %v\n%s", err, d.log.String())
		}
		if u.Link.Phase.String() == "down" {
			info, err := d.client.Info(ctx)
			if err != nil {
				d.t.Fatal(err)
			}
			if reason == "" || info.Printer.Reason == reason {
				return info.Printer.Message
			}
		}
		after = u.Seq
	}
}

// TestNoSerialNumberAsksOverHTTP is the other side of
// TestSerialNumberNeedsNoHTTP: without a serial number the daemon asks the
// HTTP service, so a request there would have been seen.
func TestNoSerialNumberAsksOverHTTP(t *testing.T) {
	web := &httpService{}
	port := web.start(t)
	d := startDaemon(t, func(cfg *ServerConfig) { cfg.PrinterOptions, cfg.PrinterHTTPPort = nil, port })
	d.awaitReason("")
	if got := web.requests(); !slices.Contains(got, "GET /system/info") {
		t.Errorf("the printer's HTTP service got %v, want GET /system/info", got)
	}
}

// TestNoAccessCodeAnywhere: a printer list entry without an access code, and
// none configured, is no printer: nothing is dialed.
func TestNoAccessCodeAnywhere(t *testing.T) {
	web := &httpService{}
	port := web.start(t)
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.PrinterOptions, cfg.PrinterHTTPPort, cfg.AccessCode = nil, port, config.Secret{}
		cfg.PrinterList = writeEntry(t, "", printertest.SerialNumber)
	})
	if got := d.awaitReason("no_printer"); !strings.HasPrefix(got, "no access code: ") {
		t.Errorf("link message %q", got)
	}
	d.wantNoSerial()
	if n, got := len(d.fp.Connects()), web.requests(); n != 0 || len(got) != 0 {
		t.Errorf("%d MQTT connections and HTTP requests %v, want none", n, got)
	}
}
