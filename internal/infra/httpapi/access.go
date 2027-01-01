package httpapi

import (
	"context"
	"net/http"
	"path"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	callerKey contextKey = "caller"
	tokenKey  contextKey = "token"
)

// callerOf is the caller WithAccess found. Without it, it is nobody, who may
// read nothing.
func callerOf(ctx context.Context) domain.Caller {
	c, _ := ctx.Value(callerKey).(domain.Caller)
	return c
}

// credentialOf is the caller with the token that it was found by.
func credentialOf(ctx context.Context) domain.Credential {
	token, _ := ctx.Value(tokenKey).(string)
	return domain.Credential{Caller: callerOf(ctx), Token: token}
}

// Authenticator finds the caller a bearer token belongs to.
type Authenticator interface {
	// Authenticate fails with domain.ErrUnauthenticated.
	Authenticate(ctx context.Context, token string) (domain.Caller, error)
}

// WithAccess finds out who sent a request, and lets a caller that is not the
// operator through to the printers' status, the artifacts, the print queues,
// the bridges, the change of an access code, the statistics and maintenance of each
// printer and the live CAD designs only, which decide themselves what it may do there:
// not to the printer's files and timelapses, the daemon's records or the old
// single-printer status, which know no permission per printer. The health checks are
// open.
func WithAccess(auth Authenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if read && (r.URL.Path == "/v1/health" || r.URL.Path == "/ui/health") {
			next.ServeHTTP(w, r)
			return
		}
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		caller, err := auth.Authenticate(r.Context(), token)
		switch {
		case err != nil:
			w.Header().Set("WWW-Authenticate", "Bearer")
		case caller.Operator, isArtifactPath(r.URL.Path), isQueueRoute(r.Method, r.URL.Path), isCredentialRoute(r.Method, r.URL.Path), isStatsRoute(r.Method, r.URL.Path), isCADPath(r.URL.Path), read && r.URL.Path == BridgePath:
		case !read:
			err = domain.ErrControlDenied
		case r.URL.Path != "/v1/printers" && !isPrinterStatusPath(r.URL.Path):
			err = domain.ErrAccessDenied
		}
		if err != nil {
			noStore(w)
			writeProblem(w, err)
			return
		}
		ctx := context.WithValue(r.Context(), callerKey, caller)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, tokenKey, token)))
	})
}

// isPrinterStatusPath reports whether p is /v1/printers/{printer_id}/status.
func isPrinterStatusPath(p string) bool {
	ok, _ := path.Match("/v1/printers/*/status", p)
	return ok && path.Clean(p) == p
}
