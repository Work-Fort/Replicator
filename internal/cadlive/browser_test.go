// SPDX-License-Identifier: Apache-2.0

package cadlive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The tests of this file run the real editor in a real browser. They need
// CADLIVE_BROWSER=1, Chrome or Chromium, and the upstream build, which is
// downloaded once to .cache at the repository's root:
//
//	CADLIVE_BROWSER=1 go test ./internal/cadlive
//
// They don't run in parallel: each editor holds a 277 MB wasm module and draws
// in software.
//
// CADLIVE_VIDEO=<file>.mp4 also records the model being built, at the speed a
// person can follow. That needs ffmpeg.
func requireBrowser(t *testing.T) {
	t.Helper()
	if os.Getenv("CADLIVE_BROWSER") == "" {
		t.Skip("set CADLIVE_BROWSER=1 to run the editor in a browser")
	}
}

// openUpstream fetches and opens the upstream build once for all tests. It
// stays open until the test process ends.
var openUpstream = sync.OnceValues(func() (*Bundle, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	file, err := FetchBundle(ctx, filepath.Join("..", "..", ".cache"))
	if err != nil {
		return nil, err
	}
	return OpenBundle(file)
})

func upstream(t *testing.T) *Bundle {
	t.Helper()
	b, err := openUpstream()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// preview stands in for Pylon's preview proxy: its content security policy and
// isolation headers, no credentials passed on, and no service workers.
type preview struct {
	*httptest.Server
	serviceWorkers atomic.Int32 // Registrations refused.
}

func newPreview(t *testing.T, target http.Handler, parent string) *preview {
	t.Helper()
	backend := httptest.NewServer(target)
	t.Cleanup(backend.Close)
	to, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.Out.Host = r.In.Host
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
		},
		ModifyResponse: func(r *http.Response) error {
			// As previewPolicy in Pylon's internal/routes/preview_proxy.go.
			r.Header.Set("Content-Security-Policy", "default-src 'self' blob: data:; "+
				"script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:; style-src 'self' 'unsafe-inline'; "+
				"connect-src 'self' ws://"+r.Request.Host+"; worker-src 'self' blob:; object-src 'none'; "+
				"base-uri 'self'; form-action 'self'; frame-ancestors "+parent)
			r.Header.Set("Cross-Origin-Opener-Policy", "same-origin")
			r.Header.Set("Cross-Origin-Resource-Policy", "same-origin")
			r.Header.Set("Referrer-Policy", "no-referrer")
			r.Header.Set("Cache-Control", "no-store")
			return nil
		},
	}
	p := &preview{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Service-Worker") != "" {
			p.serviceWorkers.Add(1)
			http.Error(w, "service workers are not allowed here", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

// newPane serves a page that shows src the way Chat's live design pane does:
// another origin, in a sandboxed frame. src is set once the pane's own origin
// is known, because the frame's policy names it.
func newPane(t *testing.T, src *string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!DOCTYPE html><style>html,body,iframe{margin:0;border:0;width:100%%;height:100%%;display:block;overflow:hidden}</style>
<iframe sandbox="allow-scripts allow-same-origin allow-forms allow-modals allow-downloads allow-pointer-lock" referrerpolicy="no-referrer" src="%s"></iframe>`, *src)
	}))
	t.Cleanup(server.Close)
	// localhost and 127.0.0.1 are different sites to the browser.
	return strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
}

// browser drives one tab over the DevTools protocol.
type browser struct {
	t      *testing.T
	conn   *websocket.Conn
	closed chan struct{} // Closed once DevTools is disconnected.
	stop   func()        // Ends the browser and waits for it. May be called again.

	mu      sync.Mutex
	events  []string // What DevTools reported that may explain a failure.
	next    int
	waiting map[int]chan json.RawMessage
	onFrame func(data []byte, at float64)
}

func startBrowser(t *testing.T) *browser {
	t.Helper()
	program := os.Getenv("CHROME")
	for _, name := range []string{"chromium", "google-chrome", "chrome"} {
		if program == "" {
			program, _ = exec.LookPath(name)
		}
	}
	if program == "" {
		t.Fatal("no Chrome or Chromium: set CHROME to one")
	}
	profile := t.TempDir()
	// Not ended by the test's context but by stop, which can then tell a browser
	// that went away by itself.
	// #nosec G204 -- a browser the person running the tests chose.
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), program,
		"--headless=new", "--no-sandbox", "--no-first-run", "--disable-background-networking",
		"--disable-dev-shm-usage", "--remote-debugging-port=0", "--user-data-dir="+profile,
		"--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--ignore-gpu-blocklist",
		"--hide-scrollbars", "--window-size=1280,800", "about:blank")
	// Wait returns once every process of the browser has let go of stderr, so
	// its memory is free again by then, or after this delay.
	cmd.WaitDelay = 10 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, closed: make(chan struct{}), waiting: map[int]chan json.RawMessage{}}
	b.stop = sync.OnceFunc(func() {
		early := b.conn != nil && b.isClosed()
		_ = cmd.Process.Kill()
		err := cmd.Wait()
		if b.conn != nil {
			_ = b.conn.Close()
			<-b.closed
		}
		if early {
			b.note("the browser went away by itself: %v", err)
		}
	})
	t.Cleanup(func() {
		b.stop()
		if t.Failed() {
			out := stderr.Bytes()
			t.Logf("browser events:\n%s\nbrowser stderr, last part:\n%s",
				strings.Join(b.events, "\n"), out[max(0, len(out)-16<<10):])
		}
	})

	var port string
	for deadline := time.Now().Add(20 * time.Second); port == ""; time.Sleep(50 * time.Millisecond) {
		if data, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort")); err == nil {
			port, _, _ = strings.Cut(string(data), "\n")
		}
		if time.Now().After(deadline) {
			t.Fatal("the browser did not start")
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+port+"/json/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var tabs []struct {
		Type string `json:"type"`
		URL  string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tabs); err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs {
		if tab.Type == "page" {
			conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), tab.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			b.conn = conn
			break
		}
	}
	if b.conn == nil {
		t.Fatal("the browser has no tab")
	}
	go b.read()
	b.call("Page.enable", nil)
	b.call("Inspector.enable", nil)
	// The pane's frame is another site, so it may have a process and a target of
	// its own. This reports its crash too.
	b.call("Target.setDiscoverTargets", map[string]any{"discover": true})
	return b
}

func (b *browser) isClosed() bool {
	select {
	case <-b.closed:
		return true
	default:
		return false
	}
}

// note keeps something to log if the test fails.
func (b *browser) note(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

func (b *browser) read() {
	defer close(b.closed)
	for {
		var m struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := b.conn.ReadJSON(&m); err != nil {
			return // The browser was stopped.
		}
		b.mu.Lock()
		reply, onFrame := b.waiting[m.ID], b.onFrame
		delete(b.waiting, m.ID)
		b.mu.Unlock()
		switch {
		case m.Method == "Inspector.targetCrashed", m.Method == "Target.targetCrashed", m.Method == "Inspector.detached":
			b.note("%s %s", m.Method, m.Params)
		case reply != nil:
			if m.Error != nil {
				b.t.Errorf("DevTools: %s", m.Error)
			}
			reply <- m.Result
		case m.Method == "Page.screencastFrame" && onFrame != nil:
			var frame struct {
				Data      []byte `json:"data"`
				SessionID int    `json:"sessionId"`
				Metadata  struct {
					Timestamp float64 `json:"timestamp"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(m.Params, &frame); err != nil {
				b.t.Errorf("DevTools: %v", err)
				continue
			}
			onFrame(frame.Data, frame.Metadata.Timestamp)
			b.send("Page.screencastFrameAck", map[string]any{"sessionId": frame.SessionID})
		}
	}
}

func (b *browser) send(method string, params any) chan json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	reply := make(chan json.RawMessage, 1)
	b.waiting[b.next] = reply
	if params == nil {
		params = struct{}{}
	}
	if err := b.conn.WriteJSON(map[string]any{"id": b.next, "method": method, "params": params}); err != nil {
		b.t.Logf("DevTools %s: %v", method, err)
	}
	return reply
}

func (b *browser) call(method string, params any) json.RawMessage {
	b.t.Helper()
	select {
	case result := <-b.send(method, params):
		return result
	case <-b.closed:
		b.t.Fatalf("DevTools %s: the browser is gone", method)
		return nil
	case <-time.After(20 * time.Second):
		b.t.Fatalf("DevTools %s: no answer", method)
		return nil
	}
}

func (b *browser) open(address string) {
	b.t.Helper()
	b.call("Page.navigate", map[string]any{"url": address})
}

// isTrue evaluates an expression of the test's own in the tab.
func (b *browser) isTrue(expression string) bool {
	b.t.Helper()
	var reply struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b.call("Runtime.evaluate", map[string]any{"expression": expression}), &reply); err != nil {
		b.t.Fatal(err)
	}
	return reply.Result.Value == true
}

func (b *browser) screenshot(format string) []byte {
	b.t.Helper()
	var shot struct {
		Data []byte `json:"data"`
	}
	if err := json.Unmarshal(b.call("Page.captureScreenshot", map[string]any{"format": format}), &shot); err != nil {
		b.t.Fatal(err)
	}
	return shot.Data
}

// record films the tab until the function it returns is called, which writes
// the video to file. Frames keep the times at which the browser drew them.
func (b *browser) record(file string) func() {
	b.t.Helper()
	dir := b.t.TempDir()
	var mu sync.Mutex
	var times []float64
	b.mu.Lock()
	b.onFrame = func(data []byte, at float64) {
		mu.Lock()
		defer mu.Unlock()
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%06d.jpg", len(times))), data, 0o600); err != nil {
			b.t.Error(err)
			return
		}
		times = append(times, at)
	}
	b.mu.Unlock()
	b.call("Page.startScreencast", map[string]any{"format": "jpeg", "quality": 92})
	return func() {
		b.t.Helper()
		// The screencast leaves out the last thing drawn: take that one here.
		at, last := float64(time.Now().UnixMilli())/1000, b.screenshot("jpeg")
		b.call("Page.stopScreencast", nil)
		b.mu.Lock()
		onFrame := b.onFrame
		b.onFrame = nil
		b.mu.Unlock()
		mu.Lock()
		if len(times) > 0 {
			at = max(at, times[len(times)-1]+0.05)
		}
		mu.Unlock()
		onFrame(last, at)
		mu.Lock()
		defer mu.Unlock()
		if len(times) < 2 {
			b.t.Fatalf("recorded %d frames", len(times))
		}
		var list strings.Builder
		for i := range times {
			length := 2.0 // Hold the last frame.
			if i+1 < len(times) {
				length = times[i+1] - times[i]
			}
			fmt.Fprintf(&list, "file '%06d.jpg'\nduration %.4f\n", i, length)
		}
		fmt.Fprintf(&list, "file '%06d.jpg'\n", len(times)-1) // ffmpeg ignores the last duration otherwise.
		input := filepath.Join(dir, "frames.txt")
		if err := os.WriteFile(input, []byte(list.String()), 0o600); err != nil {
			b.t.Fatal(err)
		}
		// #nosec G204 -- the file is the one the person running the tests named.
		out, err := exec.CommandContext(b.t.Context(), "ffmpeg", "-y", "-loglevel", "error",
			"-f", "concat", "-i", input, "-vf", "fps=30,scale=trunc(iw/2)*2:trunc(ih/2)*2",
			"-c:v", "libx264", "-crf", "20", "-pix_fmt", "yuv420p", "-movflags", "+faststart", file).CombinedOutput()
		if err != nil {
			b.t.Fatalf("ffmpeg: %v\n%s", err, out)
		}
		b.t.Logf("recorded %d frames, %.0f s, to %s", len(times), times[len(times)-1]-times[0], file)
	}
}

// TestCADLiveProof models a part from an empty design in the real editor, as
// Chat shows it, and brings it back in another browser.
func TestCADLiveProof(t *testing.T) {
	requireBrowser(t)
	s := NewSession(upstream(t))
	var src string
	pane := newPane(t, &src)
	p := newPreview(t, s, pane)
	src = p.URL + "/"
	b := startBrowser(t)
	ctx := testContext(t, 4*time.Minute)

	video := os.Getenv("CADLIVE_VIDEO")
	speed, pause := 5.0, time.Duration(0)
	if video != "" {
		speed, pause = 1, 700*time.Millisecond
	}

	b.open(pane)
	ready, err := s.WaitReady(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("editor %s, cross-origin isolated: %t, SharedArrayBuffer: %t", ready.Version, ready.CrossOriginIsolated, ready.SharedArrayBuffer)
	if ready.CrossOriginIsolated || ready.SharedArrayBuffer {
		t.Error("the page is cross-origin isolated, which a preview is not: this proves nothing about it")
	}

	do := func(c Command) json.RawMessage {
		t.Helper()
		reply, err := s.Do(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%-16s %.160s", c.op(), reply)
		time.Sleep(pause)
		return reply
	}
	body := func(volume float64, faces int) {
		t.Helper()
		d, err := s.Inspect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Bodies) != 1 || d.Bodies[0].Faces != faces || !d.Bodies[0].Closed || math.Abs(d.Bodies[0].Volume-volume) > 0.01 {
			t.Fatalf("bodies %+v, want one closed body of %.2f mm³ with %d faces", d.Bodies, volume, faces)
		}
		for _, f := range d.Timeline {
			if f.Error != nil {
				t.Errorf("feature %s: %s", f.Name, *f.Error)
			}
		}
	}

	empty, err := s.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.Bodies)+len(empty.Timeline) != 0 {
		t.Fatalf("the design is not empty: %+v", empty)
	}
	// What the page refuses, whatever the server sends: this goes around the
	// Go types on purpose.
	for _, bad := range []struct {
		op   string
		args any
	}{
		{"eval", map[string]any{"code": "1"}},
		{"constructor", struct{}{}},
		{"finish_sketch", map[string]any{"code": "1"}},
		{"circle", map[string]any{"center": []any{0, "alert(1)"}, "radius": 1}},
	} {
		if _, err := s.run(ctx, bad.op, bad.args); err == nil || !strings.Contains(err.Error(), ErrRefused.Error()) {
			t.Errorf("%s %v: %v, want it refused", bad.op, bad.args, err)
		}
	}

	var stop func()
	if video != "" {
		stop = b.record(video)
		time.Sleep(time.Second)
	}
	do(Cursor{Show: true, Speed: speed, FollowCamera: true})
	do(SketchOnPlane{Plane: PlaneXY, Name: "Base"})
	do(Rectangle{Corner: [2]float64{30, 20}})
	do(FinishSketch{})
	do(Extrude{Distance: 12, Operation: NewBody, Name: "Block"})
	do(View{View: "home"})
	body(60*40*12, 6)

	var selection struct {
		Items []struct {
			Kind    string `json:"kind"`
			Surface struct {
				Normal [3]float64 `json:"normal"`
			} `json:"surface"`
		} `json:"items"`
	}
	if err := json.Unmarshal(do(SelectFace{Body: "Body1", Point: [3]float64{0, 0, 12}}), &selection); err != nil {
		t.Fatal(err)
	}
	if len(selection.Items) != 1 || selection.Items[0].Kind != "face" || selection.Items[0].Surface.Normal != [3]float64{0, 0, 1} {
		t.Errorf("selected %+v, want the top face", selection.Items)
	}
	do(SketchOnSelection{Name: "Boss sketch"})
	do(Circle{Radius: 12})
	do(FinishSketch{})
	do(Extrude{Distance: 15, Operation: Join, Name: "Boss"})
	do(View{View: "home"})
	boss := 60*40*12 + math.Pi*12*12*15
	body(boss, 8)

	do(SelectFace{Body: "Body1", Point: [3]float64{0, 0, 27}})
	do(SketchOnSelection{Name: "Bore sketch"})
	do(Circle{Radius: 7})
	do(FinishSketch{})
	do(Extrude{Distance: 20, Reverse: true, Operation: Cut, Name: "Bore"})
	do(View{View: "home"})
	bore := boss - math.Pi*7*7*20
	body(bore, 10)

	do(Fillet{Edge: [3]float64{30, -20, 6}, Radius: 8, Name: "Corner"})
	part := bore - (1-math.Pi/4)*8*8*12
	body(part, 11)

	do(Orbit{Yaw: 360, Seconds: 1 + 7*(5-speed)/4})
	if stop != nil {
		stop()
	}

	// The design outlives the page: it is brought back into a fresh one from
	// what the server kept, without running a step again.
	kept, err := s.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.current()
	if err != nil {
		t.Fatal(err)
	}
	b.stop() // A new browser, so that two editors never share the memory.
	select {
	case <-old.gone:
		t.Logf("the first page is gone: %v", old.reason)
	case <-time.After(30 * time.Second):
		t.Fatal("the first page is still connected 30 s after its browser ended")
	}
	b = startBrowser(t)
	b.open(pane)
	if _, err := s.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.Inspect(ctx); err != nil || len(fresh.Timeline) != 0 {
		t.Fatalf("the new page starts with %+v, %v; want an empty design", fresh, err)
	}
	if err := s.Import(ctx, kept); err != nil {
		t.Fatal(err)
	}
	body(part, 11)
	back, err := s.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if back != kept {
		t.Errorf("the design changed on its way through export and import:\n%s\n\n%s", kept.Text, back.Text)
	}

	if v := s.Violations(); len(v) != 0 {
		t.Errorf("the preview's content security policy blocked %+v", v)
	}
	if n := p.serviceWorkers.Load(); n != 0 {
		t.Errorf("the host page tried to register %d service workers", n)
	}
}

// TestUpstreamPageLoadsWithoutServiceWorker loads upstream's own page, which
// does register a service worker, where that is refused with 403.
func TestUpstreamPageLoadsWithoutServiceWorker(t *testing.T) {
	requireBrowser(t)
	p := newPreview(t, upstream(t), "'none'")
	b := startBrowser(t)
	b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `window.blocked = [];
		addEventListener("securitypolicyviolation", (e) => blocked.push(e.effectiveDirective + " " + e.blockedURI));`})
	b.open(p.URL + "/index.html?embed=editor")
	deadline := time.Now().Add(time.Minute)
	for !b.isTrue(`!!window.solidcraft && !document.getElementById("solidcraft_loading")`) || p.serviceWorkers.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the editor did not start; %d service workers refused", p.serviceWorkers.Load())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !b.isTrue(`blocked.length === 0`) {
		t.Error("the preview's content security policy blocked something")
	}
}
