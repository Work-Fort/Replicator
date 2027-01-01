//go:build linux

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// The daemon is status-only: it reads from the printer and never controls it
// or writes to it, whatever a client asks and whatever the printer reports.

// readMethods are the printer methods that only read. Whatever else the
// daemon sent would be a command or a write.
var readMethods = []int{
	methodAttributes, methodStatus, methodHistory, methodFileList, methodFileDetail, methodCanvas,
}

// wantOnlyReads checks that the printer was sent reads and nothing else.
func (f *fakePrinter) wantOnlyReads() {
	f.t.Helper()
	for _, r := range f.Requests() {
		if !slices.Contains(readMethods, r.Method) {
			f.t.Errorf("the printer was sent method %d: %s", r.Method, r.Raw)
		}
	}
}

// printerHTTP stands in for the printer's HTTP service: it serves the
// timelapse videos, and records every other request (an upload is one).
type printerHTTP struct {
	port int

	mu        sync.Mutex
	videos    map[string][]byte
	downloads []string
	writes    []string
}

func newPrinterHTTP(t *testing.T) *printerHTTP {
	t.Helper()
	p := &printerHTTP{videos: map[string][]byte{}}
	var srv *httptest.Server
	listening(func() { srv = httptest.NewServer(http.HandlerFunc(p.handle)) })
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if p.port, err = strconv.Atoi(port); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *printerHTTP) handle(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/download" {
		p.writes = append(p.writes, r.Method+" "+r.URL.Path)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	name := r.URL.Query().Get("file_name")
	p.downloads = append(p.downloads, name)
	b, ok := p.videos[name]
	if !ok || r.URL.Query().Get("X-Token") != printertest.AccessCode {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	_, _ = w.Write(b)
}

// use points the daemon of sb at the service the documented way, with
// REPLICATOR_HTTP_PORT.
func (p *printerHTTP) use(sb *sandbox) *sandbox {
	return sb.set("REPLICATOR_HTTP_PORT", strconv.Itoa(p.port))
}

// wantNoWrites checks that the service was asked for downloads only.
func (p *printerHTTP) wantNoWrites(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.writes) != 0 {
		t.Errorf("the printer's HTTP service was sent %q", p.writes)
	}
}

// send sends a request with a body to the daemon and reads the answer to
// its end.
func (d *daemon) send(method, path string, body []byte) response {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), eventTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, d.url+path, bytes.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: string(got)}
}

// apiProblem is an error response of the REST API (RFC 7807).
type apiProblem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

// wantProblem checks that r is the error response status with the kind and
// the detail.
func wantProblem(t *testing.T, r response, status int, kind, detail string) {
	t.Helper()
	var p apiProblem
	if err := json.Unmarshal([]byte(r.body), &p); err != nil {
		t.Fatalf("HTTP %d: decoding %s: %v", r.status, r.body, err)
	}
	if r.status != status || p.Status != status || p.Type != "urn:replicator:error:"+kind || p.Detail != detail {
		t.Errorf("HTTP %d %s\nwant HTTP %d, type urn:replicator:error:%s, detail %q", r.status, r.body, status, kind, detail)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type %q, want application/problem+json", ct)
	}
}

// errControlDenied is the detail of every refused control request.
const errControlDenied = "printer control is disabled: this daemon is status-only, and nothing was sent to the printer"

// TestControlIsDenied: every request that would control the printer or write
// to it is answered 403 with the reason, whether the printer is idle or
// printing, and nothing of it reaches the printer: no command on its
// connection, and no request at its HTTP service.
func TestControlIsDenied(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]string{"idle": statusIdle, "printing": statusPrinting} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fp, web := newPrinter(t, status), newPrinterHTTP(t)
			d := startDaemon(t, web.use(newSandbox(t).usePrinter(fp)))
			d.awaitConnected()
			for _, tc := range []struct{ method, path, body string }{
				{http.MethodPost, "/v1/print/start", `{"file":"bracket.gcode","slot_map":[{"t":0,"tray_id":1}]}`},
				{http.MethodPost, "/v1/print/pause", ""},
				{http.MethodPost, "/v1/print/resume", ""},
				{http.MethodPost, "/v1/print/stop", ""},
				{http.MethodPost, "/v1/printers", "{}"},
				{http.MethodPost, "/v1/printers/prt_e2e/print/start", "{}"},
				{http.MethodPost, "/v1/jobs/pjob_1/start", "{}"},
				{http.MethodPut, "/v1/printers/prt_e2e/status", "{}"},
				{http.MethodDelete, "/v1/printers/prt_e2e", ""},
				{http.MethodPut, "/v1/canvas/auto-refill", `{"enabled":true}`},
				{http.MethodPost, "/v1/canvas/load", `{"canvas_id":0,"tray_id":0}`},
				{http.MethodPut, "/v1/files/part.gcode", "G1 X1 Y1\n"},
				{http.MethodDelete, "/v1/files/bracket.gcode", ""},
				{http.MethodPost, "/v1/timelapses/job-1/generate", ""},
				{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"start_print"}}`},
			} {
				t.Run(tc.method+" "+tc.path, func(t *testing.T) {
					wantProblem(t, d.send(tc.method, tc.path, []byte(tc.body)), http.StatusForbidden, "control_denied", errControlDenied)
				})
			}
			d.stopClean()
			fp.wantOnlyReads()
			web.wantNoWrites(t)
		})
	}
}

// TestJamFallbackNeverActs: with jam.fallback.enable on, Spool 2 near its end
// by its tally and Spool 3 holding the same filament, the printer pauses on
// "Toolhead extrusion failed" (1263): the case the jam fallback was made for.
// The daemon says at its start that the setting is ignored, reports the
// fallback as off, and sends the printer neither a load nor a resume.
func TestJamFallbackNeverActs(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, midPrintStatus(2075, 59, ""))
	fp.setCanvas(canvasOn2)
	fp.setDetail(detail200g)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_JAM_FALLBACK_ENABLE", "true")
	d := startDaemon(t, sb)
	d.awaitConnected()
	d.wantLog("WARN", "jam.fallback.enable is ignored: the daemon is status-only and does not control the printer")
	d.awaitSpools("the print to be accounted to Spool 2", func(s apiSpools) bool { return len(s.Spools) == 4 && s.Spools[1].UsedG == 118 })
	sb.run("spools", "set", "2", "--used", "940", "--url", d.url).wantExit(t, 0)

	fp.become(midPrintStatus(2502, 59, "1263"), `{"machine_status":{"sub_status":2502,"exception_status":[1263]}}`)
	d.awaitReading("the pause", func(r apiReading) bool { return r.Status != nil && r.Status.SubState == "paused" })
	time.Sleep(time.Second) // an actuator would act in here

	if f := d.spools().JamFallback; f.Enabled || f.Armed || f.Last != nil {
		t.Errorf("the jam fallback: %+v, want it off and never run", f)
	}
	d.stopClean()
	for _, method := range []int{methodLoad, methodResume} {
		if reqs := fp.RequestsFor(method); len(reqs) != 0 {
			t.Errorf("the printer was sent method %d: %s", method, reqs[0].Raw)
		}
	}
	fp.wantOnlyReads()
}
