package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

// readMethods are the printer methods that only read. Anything else the
// daemon sent would be a command or a write.
var readMethods = []printer.Method{
	printer.MethodGetSystemInfo, printer.MethodGetBasicInfo, printer.MethodGetHistoryTask,
	printer.MethodGetFileList, printer.MethodGetFileDetail, printer.MethodGetCanvasInfo,
}

// wantOnlyReads checks that the printer was sent reads and nothing else.
func (d *testDaemon) wantOnlyReads() {
	d.t.Helper()
	for _, r := range d.fp.Requests() {
		if !slices.Contains(readMethods, printer.Method(r.Method)) {
			d.t.Errorf("the printer was sent method %d: %s", r.Method, r.Raw)
		}
	}
}

// httpService stands in for the printer's HTTP service (uploads and
// downloads) and counts what is not a download.
type httpService struct {
	mu     sync.Mutex
	writes []string
	// download answers a download, and upload a PUT of an upload.
	download, upload http.HandlerFunc
}

func (h *httpService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/download" && h.download != nil {
		h.download(w, r)
		return
	}
	if r.Method == http.MethodPut && r.URL.Path == "/upload" && h.upload != nil {
		h.upload(w, r)
		return
	}
	h.mu.Lock()
	h.writes = append(h.writes, r.Method+" "+r.URL.Path)
	h.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
}

// start serves h and returns its port.
func (h *httpService) start(t *testing.T) int {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestControlIsDeniedByTheDaemon: every request that would control the
// printer or write to it is answered 403, and none of it reaches the
// printer: no command on its connection, no request at its HTTP service.
func TestControlIsDeniedByTheDaemon(t *testing.T) {
	uploads := &httpService{}
	port := uploads.start(t)
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.PrinterHTTPPort, cfg.PrinterID, cfg.FakePrinters = port, "prt_real", []string{"prt_fake"}
	})
	d.awaitUp()

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/print/start", `{"file":"bracket.gcode","slot_map":[{"t":0,"tray_id":1}]}`},
		{http.MethodPost, "/v1/print/pause", ""},
		{http.MethodPost, "/v1/print/resume", ""},
		{http.MethodPost, "/v1/print/stop", ""},
		{http.MethodPut, "/v1/canvas/auto-refill", `{"enabled":true}`},
		{http.MethodPost, "/v1/canvas/load", `{"tray_id":2}`},
		{http.MethodPut, "/v1/files/part.gcode", "G1 X1 Y1\n"},
		{http.MethodDelete, "/v1/files/bracket.gcode", ""},
		{http.MethodPost, "/v1/timelapses/job-1/generate", ""},
		{http.MethodPost, "/v1/printers/prt_real/print/start", ""},
		{http.MethodPost, "/v1/printers/prt_fake/print/start", ""},
		{http.MethodPost, "/v1/printers/prt_real/status", ""},
		{http.MethodPut, "/v1/printers/prt_fake", ""},
		{http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"start_print"}}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), tc.method, d.url+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), domain.PublicMessage(domain.ErrControlDenied)) {
				t.Errorf("HTTP %d %s, want 403 and the denial", resp.StatusCode, body)
			}
		})
	}

	if err := d.stop(); err != nil {
		t.Errorf("RunServer = %v", err)
	}
	d.wantOnlyReads()
	uploads.mu.Lock()
	defer uploads.mu.Unlock()
	if len(uploads.writes) != 0 {
		t.Errorf("the printer's HTTP service was sent %q", uploads.writes)
	}
}

// recorder is a notifier that hands the notifications to the test.
type recorder chan domain.Notification

func (r recorder) Notify(_ context.Context, n domain.Notification) error {
	r <- n
	return nil
}

// await returns once a notification whose title is title has arrived.
func (r recorder) await(t *testing.T, title string) {
	t.Helper()
	timeout := time.After(testTimeout)
	for {
		select {
		case n := <-r:
			if n.Title == title {
				return
			}
		case <-timeout:
			t.Fatalf("no notification %q", title)
		}
	}
}

// Spool 2 is loaded, Spool 3 holds the same filament: a spare.
const canvasSpare = `{"active_canvas_id":0,"active_tray_id":1,"auto_refill":false,"canvas_list":[{"canvas_id":0,"connected":1,"tray_list":[
{"tray_id":0,"status":0},
{"tray_id":1,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":2},
{"tray_id":2,"brand":"ELEGOO","filament_type":"PETG","filament_name":"Rapid PETG","filament_color":"#000000","status":1},
{"tray_id":3,"status":0}]}]}`

// jamStatus is the printer in bracket.gcode, with its sub-status and the
// exceptions it lists.
func jamStatus(sub int, codes string) string {
	return fmt.Sprintf(`{"machine_status":{"status":2,"sub_status":%d,"progress":50,"exception_status":[%s]},
"print_status":{"filename":"bracket.gcode","uuid":"job-1","current_layer":2,"state":"printing"},"canvas_info":%s,
"extruder":{"temperature":240,"target":240},"heater_bed":{"temperature":80,"target":80},
"external_device":{"u_disk":false,"camera":true,"type":"0"}}`, sub, codes, canvasSpare)
}

// TestDaemonWiresNoActuator: with the jam fallback enabled in the
// configuration, and the printer in the very state it was made for (the
// loaded spool near its end, a spare of the same filament, the print paused
// on the extrusion failure), the daemon notifies and sends the printer
// nothing: no filament load, no resume, no command of any kind.
func TestDaemonWiresNoActuator(t *testing.T) {
	notes := make(recorder, 64)
	d := startDaemonWith(t, jamStatus(2075, ""), map[int]string{
		int(printer.MethodGetCanvasInfo):  `{"canvas_info":` + canvasSpare + `}`,
		int(printer.MethodGetFileDetail):  `{"filename":"bracket.gcode","layer":50,"total_filament_used":200,"color_map":[{"t":0,"color":"#000000","name":"PETG"}]}`,
		int(printer.MethodGetHistoryTask): `{"history_task_list":[]}`,
	}, func(cfg *ServerConfig) {
		cfg.Notifier = notes
		cfg.Spools = config.SpoolSettings{
			DefaultCapacityG: 1000, JamFallbackEnabled: true,
			JamFallbackMarginPct: config.DefaultJamFallbackMargin, JamFallbackExceptions: []int{config.DefaultJamFallbackException},
		}
	})
	d.awaitUp()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	// The print is accounted to Spool 2, whose tally is then near its end.
	for {
		u, err := d.client.SpoolUsage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if u.Print != nil && u.Print.Tracked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	used := 950.0
	if _, err := d.client.SetSpool(ctx, 2, httpapi.SpoolSet{UsedG: &used}); err != nil {
		t.Fatal(err)
	}

	// The pause on the exception, then another exception: once that one is
	// notified, the pause has been through every observer's queue.
	d.setStatus(jamStatus(2502, "1263"))
	d.fp.Push(1, `{"machine_status":{"sub_status":2502,"exception_status":[1263]}}`)
	notes.await(t, "Print paused")
	d.setStatus(jamStatus(2502, "1263,206"))
	d.fp.Push(2, `{"machine_status":{"exception_status":[1263,206]}}`)
	notes.await(t, "Printer exception")
	time.Sleep(300 * time.Millisecond) // an actuator would act in here

	u, err := d.client.SpoolUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f := u.JamFallback; f.Enabled || f.Armed || f.Last != nil {
		t.Errorf("jam fallback = %+v, want it off and never run", f)
	}
	if err := d.stop(); err != nil {
		t.Errorf("RunServer = %v", err)
	}
	for _, m := range []printer.Method{printer.MethodLoadFilament, printer.MethodResumePrint} {
		if n := len(d.fp.RequestsFor(int(m))); n != 0 {
			t.Errorf("method %d was sent %d time(s), want never", m, n)
		}
	}
	d.wantOnlyReads()
	if log := d.log.String(); !strings.Contains(log, "jam.fallback.enable is ignored") || !strings.Contains(log, "notifier stopped") {
		t.Errorf("the log lacks the warning or the notifier's stop:\n%s", log)
	}
}

// TestLongDownloadOutlivesServerTimeouts: a timelapse download that takes
// longer than the server's read and write timeouts still arrives whole.
func TestLongDownloadOutlivesServerTimeouts(t *testing.T) {
	const timeout = 100 * time.Millisecond
	video := bytes.Repeat([]byte("frame"), 1000)
	up := &httpService{download: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(video[:len(video)/2])
		_ = http.NewResponseController(w).Flush()
		time.Sleep(5 * timeout)
		_, _ = w.Write(video[len(video)/2:])
	}}
	port := up.start(t)
	d := startDaemonWith(t, strings.Replace(statusPrinting, `"status":2,"sub_status":2075`, `"status":1,"sub_status":0`, 1), map[int]string{
		int(printer.MethodGetHistoryTask): `{"history_task_list":[{"task_id":"job-0","task_name":"bracket.gcode","begin_time":1795424700,"end_time":1795433400,"task_status":1,
"time_lapse_video_status":2,"time_lapse_video_url":"video/bracket.mp4","time_lapse_video_size":5000,"time_lapse_video_duration":12}]}`,
	}, func(cfg *ServerConfig) {
		cfg.ReadTimeout, cfg.WriteTimeout, cfg.PrinterHTTPPort = timeout, timeout, port
	})
	d.awaitUp()
	var got bytes.Buffer
	if _, err := d.client.DownloadTimelapse(context.Background(), "job-0", &got); err != nil || !bytes.Equal(got.Bytes(), video) {
		t.Errorf("got %d of %d bytes, %v", got.Len(), len(video), err)
	}
}

// TestPrinterRegistry: the daemon serves its printer and the simulated ones
// over the status contract, all over the one printer connection, and the
// real one goes stale and offline when that is lost.
func TestPrinterRegistry(t *testing.T) {
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.PrinterID, cfg.PrinterName, cfg.FakePrinters = "prt_real", "Workshop", []string{"prt_fake"}
	})
	d.awaitUp()
	ctx := context.Background()
	list, err := d.client.Printers(ctx, &replicatorv1.ListPrintersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if p := list.GetPrinters(); len(p) != 2 || p[0].GetPrinterId() != "prt_fake" || p[0].GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_FAKE ||
		p[1].GetPrinterId() != "prt_real" || p[1].GetDisplayName() != "Workshop" || p[1].GetDriver() != replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2 {
		t.Errorf("printers %v", p)
	}
	read := func(id string) *replicatorv1.PrinterStatus {
		t.Helper()
		r, err := d.client.PrinterStatus(ctx, &replicatorv1.GetPrinterStatusRequest{PrinterId: id})
		if err != nil {
			t.Fatal(err)
		}
		return r.GetStatus()
	}
	const fresh = replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
	before := read("prt_real")
	if before.GetFreshness() != fresh || before.GetState() != replicatorv1.PrinterState_PRINTER_STATE_PRINTING || before.GetProgress().GetPercent() != 37 {
		t.Errorf("the real printer: %v", before)
	}
	if st := read("prt_fake"); st.GetFreshness() != fresh || st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_IDLE {
		t.Errorf("the simulated printer: %v", st)
	}

	d.fp.SetRegisterReply("too many clients")
	d.fp.Kick(d.fp.Connects()[0].ClientID)
	deadline := time.Now().Add(testTimeout)
	st := read("prt_real")
	for st.GetLink().GetReason() != "too_many_clients" {
		if time.Now().After(deadline) {
			t.Fatalf("the link did not go down: %v", st)
		}
		time.Sleep(10 * time.Millisecond)
		st = read("prt_real")
	}
	if st.GetState() != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE || st.GetFreshness() != replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_STALE ||
		st.GetProgress().GetPercent() != 37 || st.GetObservedAt().AsTime().Before(before.GetObservedAt().AsTime()) {
		t.Errorf("after the loss: %v", st)
	}
	if err := d.stop(); err != nil {
		t.Errorf("RunServer = %v", err)
	}
	d.wantOnlyReads()
}

// TestBadPrinterSettings: the daemon does not start with them.
func TestBadPrinterSettings(t *testing.T) {
	for name, mod := range map[string]func(*ServerConfig){
		"printer ID":     func(c *ServerConfig) { c.PrinterID = "192.0.2.10" },
		"same ID twice":  func(c *ServerConfig) { c.PrinterID, c.FakePrinters = "prt_a", []string{"prt_a"} },
		"operator token": func(c *ServerConfig) { c.OperatorToken = config.NewSecret("short") },
	} {
		cfg := ServerConfig{Bind: "127.0.0.1", PrinterList: "/nonexistent"}
		mod(&cfg)
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		if err := RunServer(ctx, cfg); err == nil || ctx.Err() != nil || strings.Contains(err.Error(), "short\"") {
			t.Errorf("%s: RunServer = %v", name, err)
		}
		cancel()
	}
}
