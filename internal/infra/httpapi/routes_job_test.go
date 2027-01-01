package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The routes that read from the printer: a full status, the Canvas and a
// file's details.

// sendJSON sends body (JSON; nil for none) with method to url and decodes
// the JSON answer into out (if not nil and there is a body). It returns the
// response (its body already read) and the raw body.
func sendJSON(t *testing.T, method, url string, body, out any) (*http.Response, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var reqBody io.Reader
	if raw, ok := body.(string); ok {
		reqBody = strings.NewReader(raw)
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: reading the body: %v", method, url, err)
	}
	if out != nil && len(got) > 0 {
		if err := json.Unmarshal(got, out); err != nil {
			t.Fatalf("%s %s: body %s: %v", method, url, got, err)
		}
	}
	return resp, string(got)
}

// portError is one failure of a printer port and the error response it must
// become.
type portError struct {
	name       string
	err        error
	wantStatus int
	wantType   string
	wantDetail string
}

// portErrors are the failures every such route maps the same way.
func portErrors() []portError {
	return []portError{
		{
			"printer down",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: errors.New(privateText)},
			http.StatusServiceUnavailable, "urn:replicator:error:not_connected", "not connected to the printer",
		},
		{
			// The kind is the reason's (the more specific one); the words
			// are the whole message.
			"printer down for a reason",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: domain.ErrUnauthorized},
			http.StatusServiceUnavailable, "urn:replicator:error:unauthorized", "not connected to the printer: the printer rejected the access code",
		},
		{
			"connection lost", fmt.Errorf("%s: %w", privateText, domain.ErrConnectionLost),
			http.StatusServiceUnavailable, "urn:replicator:error:connection_lost", "the printer connection was lost during the request",
		},
		{
			"refused by the printer", &refusal{public: "the printer refused the request: unknown (error_code 9)"},
			http.StatusBadGateway, "urn:replicator:error:rejected", "the printer refused the request: unknown (error_code 9)",
		},
		{
			"timed out", fmt.Errorf("%s: %w", privateText, context.DeadlineExceeded),
			http.StatusGatewayTimeout, "urn:replicator:error:timeout", "timed out",
		},
		{
			"an unknown failure", errors.New(privateText),
			http.StatusInternalServerError, "urn:replicator:error:internal", "internal error",
		},
	}
}

// checkProblem checks an error response against want.
func checkProblem(t *testing.T, resp *http.Response, body string, want portError) {
	t.Helper()
	var got problemBody
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("status %d, body %q: %v", resp.StatusCode, body, err)
	}
	if resp.StatusCode != want.wantStatus || got.Status != want.wantStatus {
		t.Fatalf("status %d (body says %d), want %d: %s", resp.StatusCode, got.Status, want.wantStatus, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type %q, want application/problem+json", ct)
	}
	if got.Type != want.wantType {
		t.Errorf("type %q, want %q", got.Type, want.wantType)
	}
	if got.Detail != want.wantDetail {
		t.Errorf("detail %q, want %q", got.Detail, want.wantDetail)
	}
	if got.Title != http.StatusText(want.wantStatus) {
		t.Errorf("title %q, want %q", got.Title, http.StatusText(want.wantStatus))
	}
	for _, private := range []string{privateText, "192.0.2.10", "raw refusal"} {
		if strings.Contains(body, private) {
			t.Errorf("the body carries %q: %s", private, body)
		}
	}
}

// With refresh the status is fetched from the printer, under the feed's seq
// and link.
func TestStatusRouteRefresh(t *testing.T) {
	up := domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}
	pushed := &domain.Status{}
	pushed.MachineStatus.Status = domain.StateIdle

	t.Run("the full status, not the pushed one", func(t *testing.T) {
		feed := &stubFeed{update: service.StatusUpdate{Seq: 12, Link: up, Status: pushed}}
		printer := &stubPrinter{status: sampleStatus()}
		srv := newAPI(t, withPrinter(Config{Feed: feed}, printer), nil)

		var got StatusReading
		resp, body := getJSON(t, srv.URL+"/v1/status?refresh=true", &got)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		if got.Seq != 12 || got.Link != (Link{State: "up", Connected: true, Host: "printer.example"}) {
			t.Errorf("reading %+v, want the feed's seq 12 and its link", got)
		}
		if got.Status == nil || got.Status.State != "printing" || got.Status.CurrentLayer != 4 || got.Status.File != "bracket.gcode" {
			t.Errorf("status %+v, want the printer's full status (printing bracket.gcode, layer 4)", got.Status)
		}
		if n := printer.fullStatusCalls(); n != 1 {
			t.Errorf("%d full status fetches, want 1", n)
		}
		// The link is read at once; the request is never held.
		if calls := feed.asked(); len(calls) != 1 || calls[0] != (feedCall{}) {
			t.Errorf("feed asked %+v, want one Next(0, 0)", calls)
		}
	})

	for _, tc := range []struct {
		name, query string
		wantFetches int
	}{
		{"no refresh: the printer is not asked", "", 0},
		{"refresh=false: the printer is not asked", "?refresh=false", 0},
		{"refresh=true", "?refresh=true", 1},
		{"refresh wins over a long poll", "?refresh=true&after=6&wait=10", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			printer := &stubPrinter{status: sampleStatus()}
			srv := newAPI(t, withPrinter(Config{Feed: &stubFeed{update: service.StatusUpdate{Seq: 6, Link: up, Status: pushed}}}, printer), nil)
			resp, body := getJSON(t, srv.URL+"/v1/status"+tc.query, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			if n := printer.fullStatusCalls(); n != tc.wantFetches {
				t.Errorf("%d full status fetches, want %d", n, tc.wantFetches)
			}
		})
	}

	for _, tc := range portErrors() {
		t.Run("error: "+tc.name, func(t *testing.T) {
			captureLogs(t)
			feed := &stubFeed{update: service.StatusUpdate{Seq: 6, Link: up, Status: pushed}}
			srv := newAPI(t, withPrinter(Config{Feed: feed}, &stubPrinter{statusErr: tc.err}), nil)
			resp, body := getJSON(t, srv.URL+"/v1/status?refresh=true", nil)
			checkProblem(t, resp, body, tc)
		})
	}

	t.Run("refresh is not a boolean", func(t *testing.T) {
		printer := &stubPrinter{status: sampleStatus()}
		srv := newAPI(t, withPrinter(Config{}, printer), nil)
		resp, body := getJSON(t, srv.URL+"/v1/status?refresh=maybe", nil)
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("status %d, want 422: %s", resp.StatusCode, body)
		}
		if n := printer.fullStatusCalls(); n != 0 {
			t.Errorf("%d full status fetches for a refused request", n)
		}
	})
}

// sampleCanvas is a Canvas with two spools: Spool 1 loaded, Spool 2 empty.
func sampleCanvas() *domain.CanvasInfo {
	return &domain.CanvasInfo{
		ActiveCanvasID: 0, ActiveTrayID: 0, AutoRefill: true,
		CanvasList: []domain.Canvas{{CanvasID: 0, Connected: 1, TrayList: []domain.Tray{
			{TrayID: 0, Brand: "ELEGOO", FilamentType: "PETG", FilamentName: "PETG PRO", FilamentCode: "0x0100", FilamentColor: "#FFFFFF", MinNozzleTemp: 230, MaxNozzleTemp: 260, Status: 2},
			{TrayID: 1},
		}}},
	}
}

func TestCanvasRoute(t *testing.T) {
	t.Run("a Canvas with spools", func(t *testing.T) {
		srv := newAPI(t, withPrinter(Config{}, &stubPrinter{canvas: sampleCanvas()}), nil)

		var got map[string]any
		resp, body := getJSON(t, srv.URL+"/v1/canvas", &got)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		delete(got, "$schema")
		want := map[string]any{
			"active_canvas_id": float64(0), "active_tray_id": float64(0), "auto_refill": true,
			"canvases": []any{map[string]any{
				"canvas_id": float64(0), "connected": float64(1),
				"trays": []any{
					map[string]any{
						"tray_id": float64(0), "brand": "ELEGOO", "filament_type": "PETG", "filament_name": "PETG PRO",
						"filament_code": "0x0100", "filament_color": "#FFFFFF",
						"min_nozzle_temp": float64(230), "max_nozzle_temp": float64(260), "status": float64(2),
					},
					map[string]any{
						"tray_id": float64(1), "brand": "", "filament_type": "", "filament_name": "",
						"filament_code": "", "filament_color": "",
						"min_nozzle_temp": float64(0), "max_nozzle_temp": float64(0), "status": float64(0),
					},
				},
			}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("canvas\n got %v\nwant %v", got, want)
		}
	})

	t.Run("no Canvas is an empty list", func(t *testing.T) {
		srv := newAPI(t, withPrinter(Config{}, &stubPrinter{canvas: &domain.CanvasInfo{ActiveTrayID: -1}}), nil)
		_, body := getJSON(t, srv.URL+"/v1/canvas", nil)
		if !strings.Contains(body, `"canvases":[]`) || !strings.Contains(body, `"active_tray_id":-1`) {
			t.Errorf("body %s, want an empty canvases list and active tray -1", body)
		}
	})

	for _, tc := range portErrors() {
		t.Run("error: "+tc.name, func(t *testing.T) {
			captureLogs(t)
			srv := newAPI(t, withPrinter(Config{}, &stubPrinter{canvasErr: tc.err}), nil)
			resp, body := getJSON(t, srv.URL+"/v1/canvas", nil)
			checkProblem(t, resp, body, tc)
		})
	}
}

func TestFileDetailRoute(t *testing.T) {
	detail := &domain.FileDetail{
		Filename: "bracket.gcode", Layer: 50, PrintTime: 3600, TotalFilamentUsed: 12.5,
		ColorMap: []domain.ColorMapEntry{{T: 0, Color: "#FFFFFF", Name: "PETG"}, {T: 2, Color: "#000000", Name: "PLA"}},
		Reported: map[string]any{"raw": privateText},
	}
	for _, tc := range []struct {
		name, query string
		want        detailCall
	}{
		{"internal storage by default", "?name=bracket.gcode", detailCall{domain.StorageLocal, "bracket.gcode", ""}},
		{"local", "?name=bracket.gcode&storage=local", detailCall{domain.StorageLocal, "bracket.gcode", ""}},
		{"the USB disk, in a directory", "?name=plate+1.gcode&storage=usb&dir=%2Fjobs", detailCall{domain.StorageUDisk, "plate 1.gcode", "/jobs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &stubFiles{detail: detail}
			srv := newAPI(t, Config{Files: files}, nil)

			var got map[string]any
			resp, body := getJSON(t, srv.URL+"/v1/files/detail"+tc.query, &got)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			if asked := files.askedDetails(); len(asked) != 1 || asked[0] != tc.want {
				t.Errorf("FileDetail asked %+v, want %+v", asked, tc.want)
			}
			delete(got, "$schema")
			want := map[string]any{
				"name": "bracket.gcode", "layers": float64(50), "print_time_s": float64(3600), "filament_used": 12.5,
				"color_map": []any{
					map[string]any{"t": float64(0), "color": "#FFFFFF", "name": "PETG"},
					map[string]any{"t": float64(2), "color": "#000000", "name": "PLA"},
				},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("detail\n got %v\nwant %v", got, want)
			}
		})
	}

	t.Run("a file without filaments has an empty color map", func(t *testing.T) {
		srv := newAPI(t, Config{Files: &stubFiles{detail: &domain.FileDetail{Filename: "x.gcode"}}}, nil)
		_, body := getJSON(t, srv.URL+"/v1/files/detail?name=x.gcode", nil)
		if !strings.Contains(body, `"color_map":[]`) {
			t.Errorf("color_map is not an empty list: %s", body)
		}
	})

	errs := append([]portError{
		{
			"the file is not there", fmt.Errorf("%s: %w", privateText, domain.ErrFileNotFound),
			http.StatusNotFound, "urn:replicator:error:file_not_found", "the print file is not on the printer",
		},
		{
			"the file is not there, in the service's words",
			&domain.Error{Kind: domain.ErrFileNotFound, Msg: "none.gcode is not on the printer (local storage)"},
			http.StatusNotFound, "urn:replicator:error:file_not_found", "none.gcode is not on the printer (local storage)",
		},
	}, portErrors()...)
	for _, tc := range errs {
		t.Run("error: "+tc.name, func(t *testing.T) {
			captureLogs(t)
			srv := newAPI(t, Config{Files: &stubFiles{detailErr: tc.err}}, nil)
			resp, body := getJSON(t, srv.URL+"/v1/files/detail?name=none.gcode", nil)
			checkProblem(t, resp, body, tc)
		})
	}

	for _, tc := range []struct{ name, query string }{
		{"no name", ""},
		{"unknown storage", "?name=x.gcode&storage=floppy"},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			files := &stubFiles{detail: detail}
			srv := newAPI(t, Config{Files: files}, nil)
			resp, body := getJSON(t, srv.URL+"/v1/files/detail"+tc.query, nil)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status %d, want 422: %s", resp.StatusCode, body)
			}
			if asked := files.askedDetails(); len(asked) != 0 {
				t.Errorf("FileDetail asked %+v for a refused request", asked)
			}
		})
	}
}

// TestControlIsDenied: every request that would command the printer or write
// to it is answered with 403 and the reason, whatever its body; so is a write
// to a path the API does not have. (That nothing reaches the printer is
// tested on the daemon: the API is not handed a port that could.)
func TestControlIsDenied(t *testing.T) {
	srv := newAPI(t, Config{Timelapses: &stubTimelapses{}}, nil)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/print/start", `{"filename":"bracket.gcode","plate":"A"}`},
		{http.MethodPost, "/v1/print/start", ``},
		{http.MethodPost, "/v1/print/pause", ``},
		{http.MethodPost, "/v1/print/resume", ``},
		{http.MethodPost, "/v1/print/stop", ``},
		{http.MethodPut, "/v1/canvas/auto-refill", `{"enable":true}`},
		{http.MethodPut, "/v1/files/bracket.gcode", "G28\n"},
		{http.MethodDelete, "/v1/files/bracket.gcode", ``},
		{http.MethodPost, "/v1/timelapses/t1/generate", ``},
		{http.MethodPost, "/v1/status", `{}`},
		{http.MethodPatch, "/v1/canvas", `{}`},
		{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp, body := sendJSON(t, tc.method, srv.URL+tc.path, tc.body, nil)
			checkProblem(t, resp, body, portError{
				wantStatus: http.StatusForbidden, wantType: "urn:replicator:error:control_denied",
				wantDetail: "printer control is disabled: this daemon is status-only, and nothing was sent to the printer",
			})
		})
	}

	// A read of a path that does not exist is no control request.
	for _, path := range []string{"/v1/print/start", "/mcp", "/nothing"} {
		if resp, body := getJSON(t, srv.URL+path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status %d %q, want 404", path, resp.StatusCode, body)
		}
	}
}
