package httpapi

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
)

type contextKey string

const requestIDKey contextKey = "request_id"

// newRequestID generates a request ID here, at the infra layer: "req_" and
// a UUID.
func newRequestID() string { return "req_" + uuid.New().String() }

// WithRequestID generates a unique request ID, stores it in context, and
// sets the X-Request-ID response header. Outermost layer so all downstream
// middleware and handlers can read it.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := newRequestID()
		w.Header().Set("X-Request-ID", reqID)
		ctx := context.WithValue(r.Context(), requestIDKey, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequestIDFromContext returns the request ID WithRequestID stored, or "".
func RequestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.written = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.written = true
	return r.ResponseWriter.Write(b)
}

// Flush passes a flush on, so a streamed answer (a timelapse download) reaches
// the client as it is written.
func (r *statusRecorder) Flush() {
	r.written = true
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack hands the connection over to a WebSocket.
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil {
		r.status, r.written = http.StatusSwitchingProtocols, true
	}
	return c, rw, err
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// WithRequestLogging logs every request with its status, duration and
// request ID. The status requests and the health checks are logged at debug:
// a waiting `replicator wait` asks every few seconds.
func WithRequestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		level := slog.LevelInfo
		if rec.status < 400 && r.Method == http.MethodGet && (r.URL.Path == "/v1/status" || r.URL.Path == "/v1/health" || r.URL.Path == "/ui/health" || isPrinterStatusPath(r.URL.Path) || isStatsRoute(r.Method, r.URL.Path)) {
			level = slog.LevelDebug
		}
		slog.Log(r.Context(), level, "request",
			"method", r.Method,
			"path", logPath(r),
			"status", rec.status,
			"duration", time.Since(start),
			"request_id", RequestIDFromContext(r.Context()),
		)
	})
}

// WithPanicRecovery turns a panic in a handler into a 500 and a log line.
func WithPanicRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer recoverPanic(w, r)
		next.ServeHTTP(w, r)
	})
}

// recoverPanic is deferred around a handler.
func recoverPanic(w http.ResponseWriter, r *http.Request) {
	err := recover()
	if err == nil {
		return
	}
	if e, ok := err.(error); ok && errors.Is(e, http.ErrAbortHandler) {
		// A handler breaking off its response on purpose (a download that
		// failed halfway): the server closes the connection.
		panic(err)
	}
	slog.ErrorContext(r.Context(), "panic recovered",
		"error", err,
		"method", r.Method,
		"path", logPath(r),
		"request_id", RequestIDFromContext(r.Context()),
	)
	if rec, ok := w.(*statusRecorder); ok && !rec.written {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// WithMiddleware applies the full stack: RequestID → Logging → PanicRecovery.
func WithMiddleware(next http.Handler) http.Handler {
	return WithRequestID(WithRequestLogging(WithPanicRecovery(next)))
}

// WithLoopbackGuard keeps a listener that is bound to loopback safe from
// web pages: the API has no authentication, so a request is only served
// when it was addressed to a loopback name (its Host header) and, if a
// browser sent it, came from a loopback page (its Origin header). That
// shuts out DNS rebinding and cross-site requests. Only the GET of a download
// link may come from any page: the signed link is what authorizes it, and it
// changes nothing. A listener bound wider is the operator's choice and is not
// guarded.
func WithLoopbackGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden: this listener serves loopback only", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && (r.Method != http.MethodGet || !isObjectsPath(r.URL.Path)) {
			u, err := url.Parse(origin)
			if err != nil || !isLoopbackHost(u.Host) {
				http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// IsLoopbackBind reports whether a bind address is a loopback one.
func IsLoopbackBind(bind string) bool { return isLoopbackHost(bind) }

// isLoopbackHost reports whether a host (with or without a port) is
// "localhost" or a loopback IP address.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Unbounded lifts the server's read and write deadlines for one handler:
// a timelapse download, which can take minutes and is streamed.
func Unbounded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		// A writer that cannot change its deadlines keeps the server's.
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		next.ServeHTTP(w, r)
	})
}
