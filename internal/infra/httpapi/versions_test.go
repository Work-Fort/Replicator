package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// stubVersions is the daemon's side of a versions report.
type stubVersions struct {
	v   *domain.DaemonVersions
	err error
}

func (s stubVersions) DaemonVersions(context.Context) (*domain.DaemonVersions, error) {
	return s.v, s.err
}

var (
	testBuild   = domain.BuildInfo{Version: "v-daemon", GoVersion: "go-test", Revision: "abc123", Modified: true, OS: "linux", Arch: "arm64"}
	testPrinter = domain.PrinterVersions{
		Model: "Centauri Carbon 2", Name: "CC2", Firmware: "01.02.03", MCUFirmware: "mcu-4", SOCFirmware: "soc-5",
		HardwareVersion: "hw-2", ProtocolVersion: "1.0",
	}
)

// GET /v1/versions: the daemon's build, the link and the printer's
// versions, as the port gave them; nothing else of the printer.
func TestVersionsRoute(t *testing.T) {
	t.Run("connected", func(t *testing.T) {
		srv := newAPI(t, Config{Versions: stubVersions{v: &domain.DaemonVersions{
			Build: testBuild, Link: domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1"}, Printer: &testPrinter,
		}}}, nil)
		resp, body := getJSON(t, srv.URL+"/v1/versions", nil)
		const want = `{"daemon":{"version":"v-daemon","go_version":"go-test","revision":"abc123","modified":true,"os":"linux","arch":"arm64"},` +
			`"link":{"state":"up","connected":true,"host":"printer.example"},` +
			`"printer":{"model":"Centauri Carbon 2","name":"CC2","firmware":"01.02.03","mcu_firmware":"mcu-4","soc_firmware":"soc-5","hardware_version":"hw-2","protocol_version":"1.0"}}`
		if resp.StatusCode != http.StatusOK || !sameDoc(t, body, want) {
			t.Errorf("HTTP %d %s\nwant %s", resp.StatusCode, body, want)
		}
	})

	t.Run("not connected", func(t *testing.T) {
		srv := newAPI(t, Config{Versions: stubVersions{v: &domain.DaemonVersions{
			Build: domain.BuildInfo{Version: "v-daemon"}, Link: domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrUnauthorized},
		}}}, nil)
		resp, body := getJSON(t, srv.URL+"/v1/versions", nil)
		const want = `{"daemon":{"version":"v-daemon"},"link":{"state":"down","connected":false,"reason":"unauthorized","message":"the printer rejected the access code"}}`
		if resp.StatusCode != http.StatusOK || !sameDoc(t, body, want) {
			t.Errorf("HTTP %d %s\nwant %s", resp.StatusCode, body, want)
		}
	})

	// What the printer's error says is told only as far as it was written
	// for a client.
	t.Run("the printer does not answer", func(t *testing.T) {
		srv := newAPI(t, Config{Versions: stubVersions{v: &domain.DaemonVersions{
			Build: domain.BuildInfo{Version: "v-daemon"}, Link: domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"},
			PrinterErr: errors.New("dial tcp 192.0.2.7:1883: secret detail"),
		}}}, nil)
		_, body := getJSON(t, srv.URL+"/v1/versions", nil)
		if !strings.Contains(body, `"printer_error":"internal error"`) || strings.Contains(body, "secret detail") || strings.Contains(body, `"printer":`) {
			t.Errorf("body %s, want the printer's error as an internal error and no printer", body)
		}
	})

	t.Run("no such route without the port", func(t *testing.T) {
		srv := newAPI(t, Config{}, nil)
		if resp, _ := getJSON(t, srv.URL+"/v1/versions", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("HTTP %d, want 404", resp.StatusCode)
		}
	})
}

func sameDoc(t *testing.T, got, want string) bool {
	t.Helper()
	var g map[string]any
	var w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: %v", got, err)
	}
	delete(g, "$schema")
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: %v", want, err)
	}
	return reflect.DeepEqual(any(g), w)
}

// The client reads back what the daemon's service said.
func TestClientDaemonVersions(t *testing.T) {
	t.Run("round trip", func(t *testing.T) {
		in := &domain.DaemonVersions{Build: testBuild, Link: domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}, Printer: &testPrinter}
		srv := newAPI(t, Config{Versions: stubVersions{v: in}}, nil)
		got, err := NewClient(srv.URL).DaemonVersions(t.Context())
		if err != nil || !reflect.DeepEqual(got, in) {
			t.Errorf("got %+v, %v\nwant %+v", got, err, in)
		}
	})

	t.Run("not connected, with the reason", func(t *testing.T) {
		srv := newAPI(t, Config{Versions: stubVersions{v: &domain.DaemonVersions{
			Build: testBuild, Link: domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrTooManyClients},
		}}}, nil)
		got, err := NewClient(srv.URL).DaemonVersions(t.Context())
		if err != nil || got.Printer != nil || got.PrinterErr != nil || got.Link.Phase != domain.LinkDown || !errors.Is(got.Link.Err, domain.ErrTooManyClients) {
			t.Errorf("got %+v, %v, want the link down for too many clients", got, err)
		}
	})

	t.Run("the printer's error", func(t *testing.T) {
		srv := newAPI(t, Config{Versions: stubVersions{v: &domain.DaemonVersions{
			Build: testBuild, Link: domain.LinkState{Phase: domain.LinkUp}, PrinterErr: domain.ErrConnectionLost,
		}}}, nil)
		got, err := NewClient(srv.URL).DaemonVersions(t.Context())
		if err != nil || got.Printer != nil || domain.PublicMessage(got.PrinterErr) != "the printer connection was lost during the request" {
			t.Errorf("got %+v, %v, want the printer's error in its public words", got, err)
		}
	})

	// A daemon of a build without the route still says which version it is
	// and where its link stands: what a mismatch of versions is told by.
	t.Run("a daemon without the route", func(t *testing.T) {
		for name, link := range map[string]domain.LinkState{
			"connected":     {Phase: domain.LinkUp, Host: "printer.example"},
			"not connected": {Phase: domain.LinkDown, Err: domain.ErrUnauthorized},
		} {
			t.Run(name, func(t *testing.T) {
				srv := newAPI(t, Config{Version: "v-old", Feed: &stubFeed{update: service.StatusUpdate{Link: link}}}, nil)
				got, err := NewClient(srv.URL).DaemonVersions(t.Context())
				if err != nil || got.Build != (domain.BuildInfo{Version: "v-old"}) || got.Link.Phase != link.Phase || got.Printer != nil {
					t.Fatalf("got %+v, %v, want the version and the link from /v1/info", got, err)
				}
				const why = "this daemon's version does not report the printer's versions"
				if msg := domain.PublicMessage(got.PrinterErr); link.Up() && msg != why || !link.Up() && got.PrinterErr != nil {
					t.Errorf("the printer's error %q for a link that is %s", msg, link.Phase)
				}
			})
		}
	})

	t.Run("no daemon", func(t *testing.T) {
		url := unusedURL(t)
		_, err := NewClient(url).DaemonVersions(t.Context())
		want := "the replicator daemon is not reachable at " + url + "; start it with `replicator daemon` (or its systemd unit), or set url to where it runs"
		if !errors.Is(err, ErrUnreachable) || domain.PublicMessage(err) != want {
			t.Errorf("error %v (public: %q), want %q", err, domain.PublicMessage(err), want)
		}
	})

	t.Run("something else answers", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "nothing of replicator here: secret detail", http.StatusBadGateway)
		}))
		t.Cleanup(srv.Close)
		_, err := NewClient(srv.URL).DaemonVersions(t.Context())
		want := "the replicator daemon at " + srv.URL + " answered HTTP Bad Gateway; check that url points at a replicator daemon"
		if domain.PublicMessage(err) != want {
			t.Errorf("error %v (public: %q), want %q", err, domain.PublicMessage(err), want)
		}
	})

	t.Run("no answer in time", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })
		ctx, cancel := context.WithTimeout(t.Context(), 0)
		defer cancel()
		_, err := NewClient(srv.URL).DaemonVersions(ctx)
		if want := "the replicator daemon at " + srv.URL + " did not answer: timed out"; domain.PublicMessage(err) != want {
			t.Errorf("error %v (public: %q), want %q", err, domain.PublicMessage(err), want)
		}
	})
}
