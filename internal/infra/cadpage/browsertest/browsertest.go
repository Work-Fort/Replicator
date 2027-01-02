// SPDX-License-Identifier: Apache-2.0

// Package browsertest runs the live CAD pages in a real browser, for tests.
package browsertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

	"github.com/Work-Fort/Replicator/internal/infra/cadpage"
)

// Require skips the test unless CADLIVE_BROWSER=1 is set. Tests that call it run the
// real editor in a real browser. They need Chrome or Chromium, and the upstream build,
// which is downloaded once to .cache at the repository's root:
//
//	CADLIVE_BROWSER=1 go test -run CADLive ./...
//
// They don't run in parallel: each editor holds a 292 MB wasm module and draws in
// software.
func Require(t *testing.T) {
	t.Helper()
	if os.Getenv("CADLIVE_BROWSER") == "" {
		t.Skip("set CADLIVE_BROWSER=1 to run the editor in a browser")
	}
}

// Upstream fetches the upstream build, and returns its file.
func Upstream(t *testing.T) string {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		if root == filepath.Dir(root) {
			t.Fatal("the tests do not run in the repository")
		}
		root = filepath.Dir(root)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	file, err := cadpage.FetchBundle(ctx, filepath.Join(root, ".cache"))
	if err != nil {
		t.Fatal(err)
	}
	return file
}

// Preview stands in for Pylon's preview proxy: an origin of its own, its content
// security policy and isolation headers, no credentials passed on, no service workers,
// and the registered address as the Host that the target sees.
type Preview struct {
	*httptest.Server
	// ServiceWorkers counts the registrations that were refused.
	ServiceWorkers atomic.Int32
}

// NewPreview shows the target to a pane of the origin parent. target returns its
// address now, and false once the preview is revoked.
func NewPreview(t *testing.T, target func() (string, bool), parent string) *Preview {
	t.Helper()
	proxy := &httputil.ReverseProxy{
		ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(r *httputil.ProxyRequest) {
			address, _ := target()
			r.SetURL(&url.URL{Scheme: "http", Host: address})
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
		},
		ModifyResponse: func(r *http.Response) error {
			// As previewPolicy in Pylon's internal/routes/preview_proxy.go.
			r.Header.Set("Content-Security-Policy", "default-src 'self' blob: data:; "+
				"script-src 'self' 'unsafe-inline' 'unsafe-eval' blob:; style-src 'self' 'unsafe-inline'; "+
				"connect-src 'self' ws://"+r.Request.Header.Get("X-Test-Preview")+"; worker-src 'self' blob:; object-src 'none'; "+
				"base-uri 'self'; form-action 'self'; frame-ancestors "+parent)
			r.Header.Set("Cross-Origin-Opener-Policy", "same-origin")
			r.Header.Set("Cross-Origin-Resource-Policy", "same-origin")
			r.Header.Set("Referrer-Policy", "no-referrer")
			r.Header.Set("Cache-Control", "private, no-store")
			return nil
		},
	}
	p := &Preview{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Service-Worker") != "" {
			p.ServiceWorkers.Add(1)
			http.Error(w, "service workers are not allowed here", http.StatusForbidden)
			return
		}
		if _, ok := target(); !ok {
			http.NotFound(w, r)
			return
		}
		r.Header.Set("X-Test-Preview", r.Host)
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

// NewPane serves a page that shows src the way Chat's live design pane does:
// another origin, in a sandboxed frame. src is set once the pane's own origin
// is known, because the frame's policy names it.
func NewPane(t *testing.T, src *string) string {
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

// Browser drives one tab over the DevTools protocol.
type Browser struct {
	t      *testing.T
	conn   *websocket.Conn
	closed chan struct{} // Closed once DevTools is disconnected.
	Stop   func()        // Ends the browser and waits for it. May be called again.

	mu     sync.Mutex
	events []string // What DevTools reported that may explain a failure.
	pages  int      // How many pages the tab has shown.
	next   int
	// The pane's frame: its session if it has a process of its own, or else its
	// context in the tab's.
	frame   string
	context int
	waiting map[int]chan json.RawMessage
	onFrame func(data []byte, at float64)
}

// startTimeout is how long a browser may take to start. The first start on a small CI
// runner, with nothing of the browser in the disk cache yet, can take over 20 s.
const startTimeout = 60 * time.Second

// devToolsPort waits until the browser of the profile has written its DevTools port,
// and returns it. It fails once the browser has exited, or after the timeout.
func devToolsPort(profile string, exited <-chan struct{}, timeout time.Duration) (string, error) {
	deadline := time.After(timeout)
	for {
		if data, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort")); err == nil { // #nosec G304 -- the test's own directory.
			if port, _, _ := strings.Cut(string(data), "\n"); port != "" {
				return port, nil
			}
		}
		select {
		case <-exited:
			return "", errors.New("the browser exited while it started")
		case <-deadline:
			return "", fmt.Errorf("the browser did not start in %v", timeout)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Start starts a browser with one empty tab.
func Start(t *testing.T) *Browser {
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
	// Not ended by the test's context but by Stop, which can then tell a browser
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
	var exit error // What Wait returned. Read it only once exited is closed.
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		exit = cmd.Wait()
	}()
	b := &Browser{t: t, closed: make(chan struct{}), waiting: map[int]chan json.RawMessage{}}
	b.Stop = sync.OnceFunc(func() {
		early := b.conn != nil && b.isClosed()
		_ = cmd.Process.Kill()
		<-exited
		if b.conn != nil {
			_ = b.conn.Close()
			<-b.closed
		}
		if early {
			b.note("the browser went away by itself: %v", exit)
		}
	})
	t.Cleanup(func() {
		b.Stop()
		if t.Failed() {
			out := stderr.Bytes()
			t.Logf("browser events:\n%s\nbrowser stderr, last part:\n%s",
				strings.Join(b.events, "\n"), out[max(0, len(out)-16<<10):])
		}
	})

	port, err := devToolsPort(profile, exited, startTimeout)
	if err != nil {
		select {
		case <-exited:
			t.Fatalf("%v: %v", err, cmd.ProcessState)
		default:
			t.Fatal(err)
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
	b.Call("Page.enable", nil)
	b.Call("Inspector.enable", nil)
	b.Call("Runtime.enable", nil)
	// The pane's frame is another site, so it may have a process and a target of
	// its own. This reports its crash too.
	b.Call("Target.setDiscoverTargets", map[string]any{"discover": true})
	b.Call("Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true})
	return b
}

func (b *Browser) isClosed() bool {
	select {
	case <-b.closed:
		return true
	default:
		return false
	}
}

// note keeps something to log if the test fails.
func (b *Browser) note(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.events = append(b.events, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

func (b *Browser) read() {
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
		case m.Method == "Target.attachedToTarget":
			var attached struct {
				SessionID  string `json:"sessionId"`
				TargetInfo struct {
					Type string `json:"type"`
				} `json:"targetInfo"`
			}
			if err := json.Unmarshal(m.Params, &attached); err == nil && attached.TargetInfo.Type == "iframe" {
				b.mu.Lock()
				b.frame = attached.SessionID
				b.mu.Unlock()
			}
		case m.Method == "Page.frameNavigated":
			var navigated struct {
				Frame struct {
					ParentID string `json:"parentId"`
				} `json:"frame"`
			}
			if err := json.Unmarshal(m.Params, &navigated); err == nil && navigated.Frame.ParentID == "" {
				b.mu.Lock()
				b.pages++
				b.mu.Unlock()
			}
		case m.Method == "Runtime.executionContextCreated":
			var created struct {
				Context struct {
					ID      int    `json:"id"`
					Origin  string `json:"origin"`
					AuxData struct {
						IsDefault bool `json:"isDefault"`
					} `json:"auxData"`
				} `json:"context"`
			}
			// The pane itself is at localhost.
			if err := json.Unmarshal(m.Params, &created); err == nil && created.Context.AuxData.IsDefault &&
				strings.HasPrefix(created.Context.Origin, "http://127.0.0.1:") {
				b.mu.Lock()
				b.context = created.Context.ID
				b.mu.Unlock()
			}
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

func (b *Browser) send(method string, params any) chan json.RawMessage {
	return b.sendTo("", method, params)
}

func (b *Browser) sendTo(session, method string, params any) chan json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	reply := make(chan json.RawMessage, 1)
	b.waiting[b.next] = reply
	if params == nil {
		params = struct{}{}
	}
	message := map[string]any{"id": b.next, "method": method, "params": params}
	if session != "" {
		message["sessionId"] = session
	}
	if err := b.conn.WriteJSON(message); err != nil {
		b.t.Logf("DevTools %s: %v", method, err)
	}
	return reply
}

// Call runs a DevTools method and returns its result.
func (b *Browser) Call(method string, params any) json.RawMessage {
	b.t.Helper()
	return b.wait(method, b.send(method, params))
}

// InFrame evaluates an expression of the test's own in the pane's frame, as what the
// viewer's own browser does there, and puts what it resolves to in into.
func (b *Browser) InFrame(expression string, into any) {
	b.t.Helper()
	b.mu.Lock()
	session, inTab := b.frame, b.context
	b.mu.Unlock()
	params := map[string]any{"expression": expression, "awaitPromise": true, "returnByValue": true}
	if session == "" {
		if inTab == 0 {
			b.t.Fatal("the pane has no frame of another site")
		}
		params["contextId"] = inTab
	}
	var reply struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(b.wait(expression, b.sendTo(session, "Runtime.evaluate", params)), &reply); err != nil || reply.Exception != nil {
		b.t.Fatalf("%s: %v %s", expression, err, reply.Exception)
	}
	if into != nil {
		if err := json.Unmarshal(reply.Result.Value, into); err != nil {
			b.t.Fatalf("%s: %v", expression, err)
		}
	}
}

func (b *Browser) wait(method string, reply chan json.RawMessage) json.RawMessage {
	b.t.Helper()
	select {
	case result := <-reply:
		return result
	case <-b.closed:
		b.t.Fatalf("DevTools %s: the browser is gone", method)
		return nil
	case <-time.After(20 * time.Second):
		b.t.Fatalf("DevTools %s: no answer", method)
		return nil
	}
}

// Open loads the address in the tab, and returns once the page before it is gone: a
// navigation that starts earlier can go unanswered.
func (b *Browser) Open(address string) {
	b.t.Helper()
	pages := func() int {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.pages
	}
	before := pages()
	b.Call("Page.navigate", map[string]any{"url": address})
	for deadline := time.Now().Add(20 * time.Second); pages() == before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.t.Fatalf("the tab does not show %s", address)
		}
	}
}

// IsTrue evaluates an expression of the test's own in the tab.
func (b *Browser) IsTrue(expression string) bool {
	b.t.Helper()
	var reply struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b.Call("Runtime.evaluate", map[string]any{"expression": expression}), &reply); err != nil {
		b.t.Fatal(err)
	}
	return reply.Result.Value == true
}

// Screenshot returns what the tab shows, in the format that DevTools calls it.
func (b *Browser) Screenshot(format string) []byte {
	b.t.Helper()
	var shot struct {
		Data []byte `json:"data"`
	}
	if err := json.Unmarshal(b.Call("Page.captureScreenshot", map[string]any{"format": format}), &shot); err != nil {
		b.t.Fatal(err)
	}
	return shot.Data
}

// Record films the tab until the function it returns is called, which writes
// the video to file. Frames keep the times at which the browser drew them.
func (b *Browser) Record(file string) func() {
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
	b.Call("Page.startScreencast", map[string]any{"format": "jpeg", "quality": 92})
	return func() {
		b.t.Helper()
		// The screencast leaves out the last thing drawn: take that one here.
		at, last := float64(time.Now().UnixMilli())/1000, b.Screenshot("jpeg")
		b.Call("Page.stopScreencast", nil)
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

// Serve serves h, as a target for NewPreview.
func Serve(t *testing.T, h http.Handler) func() (string, bool) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return func() (string, bool) { return server.Listener.Addr().String(), true }
}
