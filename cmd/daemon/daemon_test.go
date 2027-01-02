package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
	"github.com/Work-Fort/Replicator/internal/service"
)

// testTimeout bounds a test that has gone wrong; no test waits for it.
const testTimeout = 30 * time.Second

const statusPrinting = `{"machine_status":{"status":2,"sub_status":2075,"progress":37,"exception_status":[]},
"print_status":{"filename":"bracket.gcode","uuid":"job-1","current_layer":2},
"extruder":{"temperature":240,"target":240},"heater_bed":{"temperature":80,"target":80},
"external_device":{"u_disk":false,"camera":true,"type":"0"}}`

const fileList = `{"file_list":[{"filename":"bracket.gcode","type":"file","size":2048,"layer":50}],"offset":0,"total":1}`

// syncBuffer is a log sink that is safe to read while the daemon writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// testDaemon is a daemon run in-process against a fake printer.
type testDaemon struct {
	t      *testing.T
	fp     *printertest.Printer
	client *httpapi.Client
	url    string
	log    *syncBuffer
	cancel context.CancelFunc
	done   chan error

	mu sync.Mutex
	// status is the full status the fake printer answers with.
	status string
	// answers are the fake printer's answers to other methods.
	answers map[int]string
}

// setStatus sets the full status the fake printer answers with from now on.
func (d *testDaemon) setStatus(status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status = status
}

// startDaemon runs RunServer on a free loopback port against a fake printer
// that is printing, and stops it with the test. mod may change the
// configuration.
func startDaemon(t *testing.T, mod func(*ServerConfig)) *testDaemon {
	t.Helper()
	return startDaemonWith(t, statusPrinting, nil, mod)
}

// startDaemonWith is startDaemon with the printer's full status and its
// answers (JSON objects) to other methods.
func startDaemonWith(t *testing.T, status string, answers map[int]string, mod func(*ServerConfig)) *testDaemon {
	t.Helper()
	d := &testDaemon{t: t, status: status, answers: answers, fp: printertest.New(t), log: &syncBuffer{}, done: make(chan error, 1)}
	d.fp.SetResponder(func(method int, _ json.RawMessage) map[string]any {
		d.mu.Lock()
		doc, ok := d.answers[method]
		if method == 1002 {
			doc, ok = d.status, true
		}
		d.mu.Unlock()
		if !ok && method == 1044 {
			doc, ok = fileList, true
		}
		if !ok {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(doc), &m); err != nil {
			panic(err)
		}
		return m
	})

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := ServerConfig{
		Bind:        "127.0.0.1",
		Listener:    ln,
		Version:     "test",
		Host:        net.JoinHostPort(d.fp.Host, strconv.Itoa(d.fp.Port)),
		AccessCode:  config.NewSecret(printertest.AccessCode),
		PrinterList: filepath.Join(t.TempDir(), "no-printer-list.json"),
		Logger:      slog.New(slog.NewTextHandler(d.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		PrinterOptions: func(o *printer.Options) {
			o.SerialNumber = printertest.SerialNumber
		},
		Watch: service.WatchConfig{BackoffMin: 20 * time.Millisecond, BackoffMax: 50 * time.Millisecond},
	}
	if mod != nil {
		mod(&cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.url = "http://" + ln.Addr().String()
	d.client = httpapi.NewClient(d.url)
	go func() { d.done <- RunServer(ctx, cfg) }()
	t.Cleanup(func() { _ = d.stop() })
	return d
}

// stop shuts the daemon down and returns RunServer's error.
func (d *testDaemon) stop() error {
	d.t.Helper()
	d.cancel()
	select {
	case err := <-d.done:
		d.done <- err
		return err
	case <-time.After(testTimeout):
		d.t.Fatalf("the daemon did not stop\n%s", d.log.String())
		return nil
	}
}

// awaitUp follows the status feed until the printer connection is up.
func (d *testDaemon) awaitUp() service.StatusUpdate {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var after uint64
	for {
		u, err := d.client.Status(ctx, after, httpapi.MaxLongPoll)
		if err != nil {
			d.t.Fatalf("status: %v\n%s", err, d.log.String())
		}
		if u.Link.Up() && u.Status != nil {
			return u
		}
		after = u.Seq
	}
}

// TestRunServer drives the whole daemon: one printer connection behind the
// health endpoint and the REST API.
func TestRunServer(t *testing.T) {
	d := startDaemon(t, nil)
	u := d.awaitUp()
	if u.Status.PrintStatus.Filename != "bracket.gcode" || u.Status.PrintStatus.CurrentLayer != 2 {
		t.Errorf("status = %+v", u.Status.PrintStatus)
	}

	ctx := context.Background()
	if ok, err := d.client.Health(ctx); err != nil || !ok {
		t.Errorf("health = %v, %v; want healthy", ok, err)
	}
	info, err := d.client.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != "test" || !info.Printer.Connected || info.Printer.Host != d.fp.Host {
		t.Errorf("info = %+v", info)
	}
	if info.Features.Notifier {
		t.Errorf("features = %+v, want no notifier: none is wired", info.Features)
	}
	files, err := d.client.ListFiles(ctx, domainFileParams())
	if err != nil || len(files.Files) != 1 || files.Files[0].Layer != 50 {
		t.Errorf("files = %+v, %v", files, err)
	}

	// Everything above went over one printer connection.
	if n := len(d.fp.Connects()); n != 1 {
		t.Errorf("%d printer connections, want exactly 1", n)
	}
	if err := d.stop(); err != nil {
		t.Errorf("RunServer = %v, want nil on shutdown", err)
	}
	if log := d.log.String(); strings.Contains(log, printertest.AccessCode) {
		t.Errorf("the access code is in the log:\n%s", log)
	}
}

// TestRunServerPrinterDown: without a printer the daemon still serves; the
// health check fails and the API says why, in words meant for a client.
func TestRunServerPrinterDown(t *testing.T) {
	d := startDaemon(t, func(cfg *ServerConfig) {
		cfg.AccessCode = config.NewSecret("wrong1")
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var after uint64
	for {
		u, err := d.client.Status(ctx, after, httpapi.MaxLongPoll)
		if err != nil {
			t.Fatal(err)
		}
		if u.Link.Phase.String() == "down" {
			break
		}
		after = u.Seq
	}
	if ok, err := d.client.Health(ctx); err != nil || ok {
		t.Errorf("health = %v, %v; want unhealthy", ok, err)
	}
	info, err := d.client.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Printer.Connected || info.Printer.Reason != "unauthorized" {
		t.Errorf("printer link = %+v, want down for unauthorized", info.Printer)
	}
	if want := "the printer rejected the access code"; info.Printer.Message != want {
		t.Errorf("printer link message = %q, want %q", info.Printer.Message, want)
	}
	if log := d.log.String(); strings.Contains(log, "wrong1") {
		t.Errorf("the access code is in the log:\n%s", log)
	}
}

// TestRunServerLoopbackGuard: a loopback listener refuses a request that was
// not addressed to loopback, or that a page of another origin sent.
func TestRunServerLoopbackGuard(t *testing.T) {
	d := startDaemon(t, nil)
	for _, tc := range []struct {
		name, host, origin string
		want               int
	}{
		{name: "loopback", want: http.StatusOK},
		{name: "foreign host header", host: "printer.example", want: http.StatusForbidden},
		{name: "foreign origin", origin: "https://printer.example", want: http.StatusForbidden},
		{name: "loopback origin", origin: "http://localhost:1234", want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, d.url+"/v1/info", nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.host != "" {
				req.Host = tc.host
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.want)
			}
			if resp.Header.Get("X-Request-ID") == "" {
				t.Error("no X-Request-ID header")
			}
		})
	}
}

// TestRunServerCrossOriginLinks: a page of another origin may read a signed
// download link of a daemon on loopback, as Scope's 3D preview does, and
// nothing else of it.
func TestRunServerCrossOriginLinks(t *testing.T) {
	for name, files := range map[string]config.ArtifactSettings{"fs": {Dir: t.TempDir()}, "db": {DB: true}} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testCrossOriginLinks(t, files) })
	}
}

func testCrossOriginLinks(t *testing.T, files config.ArtifactSettings) {
	const origin = "https://scope.example"
	files.LinkTTL = 2 * time.Second
	d := startDaemon(t, func(cfg *ServerConfig) { cfg.Artifacts = files })
	do := func(method, u, origin, contentType, body string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, u, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultTransport.RoundTrip(req) // follows no redirect
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(b)
	}

	const model = "solid part\nendsolid part\n"
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	_ = w.WriteField("kind", "ARTIFACT_KIND_MODEL_STL")
	f, err := w.CreateFormFile("file", "part.stl")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, model)
	_ = w.Close()
	resp, body := do(http.MethodPost, d.url+"/v1/artifacts", "", w.FormDataContentType(), form.String())
	var up replicatorv1.ArtifactResponse
	if err := protojson.Unmarshal([]byte(body), &up); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: HTTP %d %s, %v", resp.StatusCode, body, err)
	}
	linkPath := d.url + "/v1/artifacts/" + up.GetArtifact().GetArtifactId() + "/download-link"
	resp, body = do(http.MethodPost, linkPath, "", "application/json", "{}")
	var l replicatorv1.DownloadLinkResponse
	if err := protojson.Unmarshal([]byte(body), &l); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("link: HTTP %d, %v", resp.StatusCode, err)
	}
	link := l.GetUrl()

	resp, body = do(http.MethodGet, link, origin, "", "")
	if resp.StatusCode != http.StatusOK || body != model {
		t.Fatalf("the link: HTTP %d %q", resp.StatusCode, body)
	}
	for k, want := range map[string]string{
		"Access-Control-Allow-Origin":  "*",
		"Cross-Origin-Resource-Policy": "cross-origin",
		"X-Content-Type-Options":       "nosniff",
		"Content-Security-Policy":      "sandbox",
		"Cache-Control":                "private, no-store",
		"Referrer-Policy":              "no-referrer",
		"Content-Disposition":          "attachment; filename=part.stl",
		"Content-Type":                 up.GetArtifact().GetContentType(),
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("the link: %s is %q, want %q", k, got, want)
		}
	}

	// refused wants an answer that says nothing of the file or the daemon.
	refused := func(what, method, u, origin string, want int) {
		t.Helper()
		resp, body := do(method, u, origin, "", "")
		if resp.StatusCode != want || resp.Header.Get("Location") != "" || resp.Header.Get("Content-Disposition") != "" ||
			strings.Contains(body, "solid") || strings.Contains(body, "part.stl") || strings.Contains(body, "prt_") {
			t.Errorf("%s: HTTP %d %q, headers %v, want %d", what, resp.StatusCode, body, resp.Header, want)
		}
	}
	for _, path := range []string{"/v1/printers", "/v1/artifacts", "/v1/artifact-objects/../printers"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			refused(method+" "+path, method, d.url+path, origin, http.StatusForbidden)
			if resp, _ := do(method, d.url+path, origin, "", ""); resp.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s %s: a page of another origin may read the answer", method, path)
			}
		}
	}
	refused("a new link", http.MethodPost, linkPath, origin, http.StatusForbidden)
	refused("a changed link", http.MethodGet, strings.Replace(link, "signature=", "signature=A", 1), origin, http.StatusForbidden)
	refused("no signature", http.MethodGet, link[:strings.Index(link, "?")], origin, http.StatusForbidden)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		refused(method+" by another origin", method, link, origin, http.StatusForbidden)
		refused(method, method, link, "", http.StatusMethodNotAllowed)
	}
	time.Sleep(time.Until(l.GetExpiresAt().AsTime()) + 10*time.Millisecond)
	refused("an expired link", http.MethodGet, link, origin, http.StatusForbidden)
}
