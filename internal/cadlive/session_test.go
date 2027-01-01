// SPDX-License-Identifier: Apache-2.0

package cadlive

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func testContext(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	t.Cleanup(cancel)
	return ctx
}

// dial opens the page's socket as a browser page of origin would.
func dial(t *testing.T, server *httptest.Server, origin string) (*websocket.Conn, int) {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(),
		"ws"+strings.TrimPrefix(server.URL, "http")+"/cadlive/session", http.Header{"Origin": {origin}})
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if resp == nil {
			t.Fatal(err)
		}
		return nil, resp.StatusCode
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, resp.StatusCode
}

func write(t *testing.T, conn *websocket.Conn, message string) {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		t.Fatal(err)
	}
}

func newServer(t *testing.T) (*Session, *httptest.Server) {
	t.Helper()
	s := NewSession(http.NotFoundHandler())
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return s, server
}

func TestSessionRunsTypedStepsInOrder(t *testing.T) {
	s, server := newServer(t)
	ctx := testContext(t, 10*time.Second)
	if _, err := s.Do(ctx, FinishSketch{}); !errors.Is(err, ErrNoPage) {
		t.Fatalf("a step without a page: %v, want ErrNoPage", err)
	}
	conn, _ := dial(t, server, server.URL)
	write(t, conn, `{"type":"ready","version":"1"}`)
	if ready, err := s.WaitReady(ctx); err != nil || ready.Version != "1" {
		t.Fatalf("WaitReady = %+v, %v", ready, err)
	}

	steps := make(chan string, 2)
	go func() {
		for range 2 {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			steps <- strings.TrimSpace(string(data))
			var step struct{ Seq int }
			_ = json.Unmarshal(data, &step)
			// An answer to another step is passed over.
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"result","seq":99,"ok":true,"result":"forged"}`))
			reply, _ := json.Marshal(map[string]any{"type": "result", "seq": step.Seq, "ok": step.Seq == 1, "result": "done", "error": "no such face"})
			_ = conn.WriteMessage(websocket.TextMessage, reply)
		}
	}()
	got, err := s.Do(ctx, Circle{Center: [2]float64{1, 2}, Radius: 3})
	if err != nil || string(got) != `"done"` {
		t.Fatalf("Do = %s, %v", got, err)
	}
	if step, want := <-steps, `{"seq":1,"op":"circle","args":{"center":[1,2],"radius":3}}`; step != want {
		t.Errorf("the page got %s, want %s", step, want)
	}
	if _, err := s.Do(ctx, FinishSketch{}); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no such face") {
		t.Errorf("a refused step: %v", err)
	}
}

func TestSessionStopsWaitingWhenThePageGoes(t *testing.T) {
	s, server := newServer(t)
	ctx := testContext(t, 10*time.Second)
	conn, _ := dial(t, server, server.URL)
	write(t, conn, `{"type":"ready"}`)
	if _, err := s.WaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _, _ = conn.ReadMessage()
		_ = conn.Close()
	}()
	// The error also says how the page went away.
	var reason *websocket.CloseError
	if _, err := s.Do(ctx, FinishSketch{}); !errors.Is(err, ErrNoPage) || !errors.As(err, &reason) {
		t.Errorf("Do = %v, want ErrNoPage and a websocket.CloseError", err)
	}
	if _, err := s.Do(ctx, FinishSketch{}); !errors.Is(err, ErrNoPage) || !errors.As(err, &reason) {
		t.Errorf("the next Do = %v, want the same", err)
	}
	// Another page takes the place of the one that left.
	again, _ := dial(t, server, server.URL)
	write(t, again, `{"type":"failed","error":"no WebGL"}`)
	if _, err := s.WaitReady(ctx); err == nil || !strings.Contains(err.Error(), "no WebGL") {
		t.Errorf("WaitReady = %v, want the page's reason", err)
	}
}

func TestSessionRefusesOtherPages(t *testing.T) {
	_, server := newServer(t)
	if _, status := dial(t, server, "https://other.example"); status != http.StatusForbidden {
		t.Errorf("a page of another origin: %d, want 403", status)
	}
	if _, status := dial(t, server, server.URL); status != http.StatusSwitchingProtocols {
		t.Fatalf("the first page: %d, want 101", status)
	}
	if _, status := dial(t, server, server.URL); status != http.StatusConflict {
		t.Errorf("a second page: %d, want 409", status)
	}
}

// A viewer may open the socket, so what it sends must not act as a command.
func TestSessionDropsAPageThatSendsAnythingElse(t *testing.T) {
	for _, message := range []string{
		`{"type":"step","seq":1,"op":"extrude","args":{}}`,
		`{"seq":1,"op":"extrude"}`,
		`not json`,
	} {
		_, server := newServer(t)
		conn, _ := dial(t, server, server.URL)
		write(t, conn, message)
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		_, _, err := conn.ReadMessage()
		if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("after %s the page is still connected: %v", message, err)
		}
	}
}

func TestSessionHasNoCommandRoute(t *testing.T) {
	_, server := newServer(t)
	for _, path := range []string{"/", "/cadlive/session", "/cadlive/step", "/cadlive/adapter.js"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d, want 405", path, resp.StatusCode)
		}
	}
}

func TestCommandsAreCheckedBeforeTheyAreSent(t *testing.T) {
	s, _ := newServer(t)
	for _, c := range []Command{
		Cursor{Speed: 0}, Cursor{Speed: math.NaN()},
		SketchOnPlane{Plane: "XY; alert(1)", Name: "a"}, SketchOnPlane{Plane: PlaneXY},
		SketchOnSelection{}, SelectFace{}, SelectFace{Body: "Body1", Point: [3]float64{math.Inf(1)}},
		Rectangle{}, Circle{},
		Extrude{Distance: 1, Operation: "explode", Name: "a"},
		Extrude{Distance: -1, Operation: Join, Name: "a"},
		Fillet{Name: "a"}, View{View: "sideways"}, Orbit{Seconds: 31}, Orbit{},
	} {
		if _, err := s.Do(t.Context(), c); err == nil || errors.Is(err, ErrNoPage) {
			t.Errorf("%#v: %v, want it refused", c, err)
		}
	}
	for _, d := range []Document{
		{Name: "a"}, {Name: "a", Text: `{"format":"step"}`}, {Text: `{"format":"solidcraft/1"}`},
		{Name: "a", Text: strings.Repeat(" ", maxDocument+1)},
	} {
		if err := s.Import(t.Context(), d); err == nil || errors.Is(err, ErrNoPage) {
			t.Errorf("importing a bad design: %v, want it refused", err)
		}
	}
}

func testArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBundleServesTheArchivesFilesUnchanged(t *testing.T) {
	wasm := strings.Repeat("\x00asm", 5000)
	file := filepath.Join(t.TempDir(), "web.zip")
	archive := testArchive(t, map[string]string{
		bundleRoot + "/build.json": "{}", bundleRoot + "/app_bg.wasm": wasm, "outside.txt": "no",
	})
	if err := os.WriteFile(file, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBundle(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	get := func(path, encoding string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		return w
	}
	if w := get("/app_bg.wasm", ""); w.Body.String() != wasm || w.Header().Get("Content-Type") != "application/wasm" {
		t.Errorf("plain: %d bytes, %v", w.Body.Len(), w.Header())
	}
	w := get("/app_bg.wasm", "gzip, br")
	if w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() >= len(wasm) {
		t.Fatalf("gzip: %d bytes, %v", w.Body.Len(), w.Header())
	}
	z, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || string(got) != wasm { // Checks the trailer too.
		t.Errorf("gzip: %d bytes, %v", len(got), err)
	}
	for _, path := range []string{"/outside.txt", "/../outside.txt", "/"} {
		if w := get(path, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, w.Code)
		}
	}
}

func TestFetchVerifiesTheDownload(t *testing.T) {
	content := []byte("the archive")
	hash := sha256.Sum256(content)
	sum := hex.EncodeToString(hash[:])
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = w.Write(content)
	}))
	defer server.Close()

	file := filepath.Join(t.TempDir(), "cache", "web.zip")
	if _, err := fetch(t.Context(), server.URL, strings.Repeat("0", 64), 100, file); err == nil {
		t.Error("a wrong checksum was accepted")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "*")); len(left) != 0 {
		t.Errorf("a refused download left %v", left)
	}
	for range 2 {
		if _, err := fetch(t.Context(), server.URL, sum, 100, file); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 2 {
		t.Errorf("downloaded %d times, want 2: the kept file is used again", asked)
	}
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(t.Context(), server.URL, sum, 100, file); err == nil {
		t.Error("a changed file in the cache was accepted")
	}
}
