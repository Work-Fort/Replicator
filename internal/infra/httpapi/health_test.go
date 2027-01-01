package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// stubHealth is a domain.HealthChecker that answers with err.
type stubHealth struct{ err error }

func (s stubHealth) Ping(context.Context) error { return s.err }

// newHealthChecker returns a health check that fails with err (nil: passes).
func newHealthChecker(err error) domain.HealthChecker { return stubHealth{err: err} }

func TestHandleHealth(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantCode int
		wantBody string
	}{
		{"healthy", nil, http.StatusOK, `{"status":"healthy"}`},
		{"not connected", domain.ErrNotConnected, http.StatusServiceUnavailable, `{"status":"unhealthy"}`},
		{"any failure", errors.New("dial tcp 192.0.2.10:1883: connection refused"), http.StatusServiceUnavailable, `{"status":"unhealthy"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(t, HandleHealth(newHealthChecker(tc.err)), http.MethodGet, "/v1/health", nil)
			if rec.Code != tc.wantCode {
				t.Errorf("status %d, want %d", rec.Code, tc.wantCode)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q, want application/json", ct)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != tc.wantBody {
				t.Errorf("body %s, want %s", got, tc.wantBody)
			}
		})
	}
}
