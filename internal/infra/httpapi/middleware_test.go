package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer that is safe to write from a handler's
// goroutine while the test reads it.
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

// logLine is one record of the captured log.
type logLine map[string]any

// captureLogs points the default logger (the one the package logs to) at a
// buffer for the length of the test and returns a reader of its records.
func captureLogs(t *testing.T) func() []logLine {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() []logLine {
		t.Helper()
		var out []logLine
		for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var rec logLine
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("log line %q: %v", line, err)
			}
			out = append(out, rec)
		}
		return out
	}
}

// serve runs one request through h.
func serve(t *testing.T, h http.Handler, method, target string, mod func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, target, nil)
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWithRequestID(t *testing.T) {
	var inContext []string
	h := WithRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inContext = append(inContext, RequestIDFromContext(r.Context()))
		w.WriteHeader(http.StatusNoContent)
	}))

	first := serve(t, h, http.MethodGet, "/v1/info", nil).Header().Get("X-Request-ID")
	second := serve(t, h, http.MethodGet, "/v1/info", nil).Header().Get("X-Request-ID")

	if !strings.HasPrefix(first, "req_") || len(first) <= len("req_") {
		t.Errorf("X-Request-ID %q, want req_<id>", first)
	}
	if first == second {
		t.Errorf("two requests share the request ID %q", first)
	}
	if len(inContext) != 2 || inContext[0] != first || inContext[1] != second {
		t.Errorf("context IDs %q, want the header's %q and %q", inContext, first, second)
	}
}

func TestRequestIDFromContextWithoutMiddleware(t *testing.T) {
	if got := RequestIDFromContext(t.Context()); got != "" {
		t.Errorf("request ID %q without the middleware, want none", got)
	}
}

func TestWithRequestLogging(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		handler            http.HandlerFunc
		wantStatus         int
		wantLevel          string
	}{
		{"explicit status", http.MethodGet, "/v1/files", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		}, http.StatusTeapot, "INFO"},
		{"implicit 200", http.MethodGet, "/v1/info", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}, http.StatusOK, "INFO"},
		{"nothing written", http.MethodPost, "/v1/spools", func(http.ResponseWriter, *http.Request) {}, http.StatusOK, "INFO"},
		{"status poll at debug", http.MethodGet, "/v1/status", func(http.ResponseWriter, *http.Request) {}, http.StatusOK, "DEBUG"},
		{"health check at debug", http.MethodGet, "/v1/health", func(http.ResponseWriter, *http.Request) {}, http.StatusOK, "DEBUG"},
		{"failed health check at info", http.MethodGet, "/v1/health", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, http.StatusServiceUnavailable, "INFO"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rec := serve(t, WithRequestID(WithRequestLogging(tc.handler)), tc.method, tc.path, nil)

			recs := logs()
			if len(recs) != 1 {
				t.Fatalf("%d log records, want 1: %v", len(recs), recs)
			}
			got := recs[0]
			if got["msg"] != "request" || got["level"] != tc.wantLevel {
				t.Errorf("msg %v level %v, want request at %s", got["msg"], got["level"], tc.wantLevel)
			}
			if got["method"] != tc.method || got["path"] != tc.path {
				t.Errorf("method %v path %v, want %s %s", got["method"], got["path"], tc.method, tc.path)
			}
			if got["status"] != float64(tc.wantStatus) {
				t.Errorf("status %v, want %d", got["status"], tc.wantStatus)
			}
			if id := rec.Header().Get("X-Request-ID"); id == "" || got["request_id"] != id {
				t.Errorf("request_id %v, want the header's %q", got["request_id"], id)
			}
			if _, ok := got["duration"]; !ok {
				t.Error("no duration in the record")
			}
		})
	}
}

// flushRecorder notes that a flush reached the underlying writer.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushRecorder) Flush() { f.flushes++ }

// An event stream written through the logging middleware is flushed to the
// client as it is written.
func TestWithRequestLoggingPassesFlush(t *testing.T) {
	captureLogs(t)
	h := WithRequestLogging(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			t.Error("the writer handed to the handler is not a Flusher")
			return
		}
		_, _ = w.Write([]byte("data: {}\n\n"))
		fl.Flush()
	}))
	w := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/spools", nil))
	if w.flushes != 1 {
		t.Errorf("%d flushes reached the client, want 1", w.flushes)
	}
}

func TestWithPanicRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
		wantBody   string
	}{
		{"panic before a write", func(http.ResponseWriter, *http.Request) {
			panic("boom at /some/path")
		}, http.StatusInternalServerError, "internal server error\n"},
		{"panic after a write keeps what was sent", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			panic("boom at /some/path")
		}, http.StatusAccepted, ""},
		{"no panic", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("fine"))
		}, http.StatusOK, "fine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			rec := serve(t, WithMiddleware(tc.handler), http.MethodGet, "/v1/files", nil)

			if rec.Code != tc.wantStatus || rec.Body.String() != tc.wantBody {
				t.Errorf("status %d body %q, want %d %q", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantBody)
			}
			if strings.Contains(rec.Body.String(), "boom") {
				t.Errorf("the panic value reached the client: %q", rec.Body.String())
			}
			id := rec.Header().Get("X-Request-ID")
			if id == "" {
				t.Error("no X-Request-ID on the response")
			}

			var panics, requests []logLine
			for _, r := range logs() {
				switch r["msg"] {
				case "panic recovered":
					panics = append(panics, r)
				case "request":
					requests = append(requests, r)
				}
			}
			wantPanics := 0
			if strings.HasPrefix(tc.name, "panic") {
				wantPanics = 1
			}
			if len(panics) != wantPanics {
				t.Fatalf("%d panic records, want %d", len(panics), wantPanics)
			}
			for _, p := range panics {
				if p["level"] != "ERROR" || p["error"] != "boom at /some/path" || p["request_id"] != id || p["path"] != "/v1/files" {
					t.Errorf("panic record %v", p)
				}
			}
			// The request is still logged, with the status the client got.
			if len(requests) != 1 || requests[0]["status"] != float64(tc.wantStatus) {
				t.Errorf("request records %v, want one with status %d", requests, tc.wantStatus)
			}
		})
	}
}

func TestWithLoopbackGuard(t *testing.T) {
	for _, tc := range []struct {
		name, host, origin string
		want               int
	}{
		{"IPv4 loopback with port", "127.0.0.1:3266", "", http.StatusOK},
		{"IPv4 loopback", "127.0.0.1", "", http.StatusOK},
		{"other 127/8 address", "127.0.0.2:3266", "", http.StatusOK},
		{"localhost", "localhost", "", http.StatusOK},
		{"localhost with port", "localhost:3266", "", http.StatusOK},
		{"IPv6 loopback with port", "[::1]:3266", "", http.StatusOK},
		{"IPv6 loopback", "::1", "", http.StatusOK},
		{"a name (DNS rebinding)", "printer.example:3266", "", http.StatusForbidden},
		{"a name ending in localhost", "notlocalhost:3266", "", http.StatusForbidden},
		{"a LAN address", "192.0.2.10:3266", "", http.StatusForbidden},
		{"the wildcard address", "0.0.0.0:3266", "", http.StatusForbidden},
		{"loopback origin", "127.0.0.1:3266", "http://localhost:5173", http.StatusOK},
		{"loopback IP origin", "127.0.0.1:3266", "http://127.0.0.1:3266", http.StatusOK},
		{"IPv6 loopback origin", "127.0.0.1:3266", "http://[::1]:8080", http.StatusOK},
		{"cross-site origin", "127.0.0.1:3266", "https://printer.example", http.StatusForbidden},
		{"opaque origin", "127.0.0.1:3266", "null", http.StatusForbidden},
		{"unparsable origin", "127.0.0.1:3266", "http://[::1", http.StatusForbidden},
		{"foreign host, loopback origin", "printer.example", "http://localhost", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := false
			h := WithLoopbackGuard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
			rec := serve(t, h, http.MethodGet, "/v1/info", func(r *http.Request) {
				r.Host = tc.host
				if tc.origin != "" {
					r.Header.Set("Origin", tc.origin)
				}
			})
			if rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
			if served != (tc.want == http.StatusOK) {
				t.Errorf("handler reached: %v", served)
			}
		})
	}
}

// TestWithLoopbackGuardDownloadLinks: a page of any origin may GET a download
// link, and nothing else that way. The Host header is checked all the same.
func TestWithLoopbackGuardDownloadLinks(t *testing.T) {
	const link = ObjectsPath + "ver_1/attachment"
	for _, tc := range []struct {
		name, method, path, host, origin string
		want                             int
	}{
		{"cross-site link", http.MethodGet, link, "127.0.0.1:3266", "https://scope.example", http.StatusOK},
		{"link from an opaque origin", http.MethodGet, link, "127.0.0.1:3266", "null", http.StatusOK},
		{"link at a foreign host", http.MethodGet, link, "printer.example", "https://scope.example", http.StatusForbidden},
		{"HEAD", http.MethodHead, link, "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"POST", http.MethodPost, link, "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"DELETE", http.MethodDelete, link, "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"preflight", http.MethodOptions, link, "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"artifacts", http.MethodGet, "/v1/artifacts", "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"a similar path", http.MethodGet, "/v1/artifact-objects-x/y", "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"out of the links", http.MethodGet, ObjectsPath + "../printers", "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
		{"out of the links, escaped", http.MethodGet, ObjectsPath + "%2e%2e/printers", "127.0.0.1:3266", "https://scope.example", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := false
			h := WithLoopbackGuard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
			rec := serve(t, h, tc.method, tc.path, func(r *http.Request) {
				r.Host = tc.host
				r.Header.Set("Origin", tc.origin)
			})
			if rec.Code != tc.want || served != (tc.want == http.StatusOK) {
				t.Errorf("status %d, handler reached: %v, want %d", rec.Code, served, tc.want)
			}
		})
	}
}

func TestIsLoopbackBind(t *testing.T) {
	for _, tc := range []struct {
		bind string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"localhost", true},
		{"0.0.0.0", false},
		{"::", false},
		{"192.0.2.1", false},
		{"printer.example", false},
		{"", false},
	} {
		t.Run(tc.bind, func(t *testing.T) {
			if got := IsLoopbackBind(tc.bind); got != tc.want {
				t.Errorf("IsLoopbackBind(%q) = %v, want %v", tc.bind, got, tc.want)
			}
		})
	}
}

// deadlineRecorder is a writer whose deadlines can be set, as the server's
// are.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write []time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.read = append(d.read, t)
	return nil
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.write = append(d.write, t)
	return nil
}

func TestUnbounded(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })

	t.Run("lifts both deadlines before the handler runs", func(t *testing.T) {
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		var seenRead, seenWrite int
		h := Unbounded(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			seenRead, seenWrite = len(w.read), len(w.write)
			next(rw, r)
		}))
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/spools", nil))

		if seenRead != 1 || seenWrite != 1 {
			t.Fatalf("deadlines set before the handler: read %d write %d, want 1 and 1", seenRead, seenWrite)
		}
		if !w.read[0].IsZero() || !w.write[0].IsZero() {
			t.Errorf("deadlines %v %v, want none (the zero time)", w.read[0], w.write[0])
		}
		if w.Code != http.StatusAccepted {
			t.Errorf("status %d, want the handler's %d", w.Code, http.StatusAccepted)
		}
	})

	t.Run("a writer without deadlines is still served", func(t *testing.T) {
		rec := serve(t, Unbounded(next), http.MethodPost, "/v1/spools", nil)
		if rec.Code != http.StatusAccepted {
			t.Errorf("status %d, want %d", rec.Code, http.StatusAccepted)
		}
	})
}
