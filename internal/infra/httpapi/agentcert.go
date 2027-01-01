// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// CADAgentHandler is all that the listener for agents with a client certificate serves:
// the live designs and the health check. It has nothing of the printers. Who calls is
// what the certificate says and nothing else: a token is not looked at, or passed on.
func CADAgentHandler(cad CAD, version, suffix string, health http.Handler) http.Handler {
	mux := http.NewServeMux()
	registerCADRoutes(mux, cad, version)
	mux.Handle("GET /v1/health", health)
	mux.HandleFunc("/", handleUnrouted)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := agentOf(r.TLS, suffix, time.Now())
		if err != nil {
			noStore(w)
			writeProblem(w, err)
			return
		}
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey, caller)))
	})
}

// agentOf is the agent whose verified client certificate the connection has. With a
// suffix it is the one label before it in a DNS name of the certificate, and without one
// the certificate's common name. Sharkfin finds the same name by the same rules, so this
// has to stay as it is there: it is how Sharkfin knows the owner of a live design.
func agentOf(state *tls.ConnectionState, suffix string, now time.Time) (domain.Caller, error) {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	leaf := state.VerifiedChains[0][0]
	if now.After(leaf.NotAfter) { // since the connection was made
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	if suffix == "" {
		if name := strings.TrimSpace(leaf.Subject.CommonName); name != "" {
			return domain.MTLSAgent(name), nil
		}
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	suffix = "." + strings.TrimPrefix(suffix, ".")
	for _, dns := range leaf.DNSNames {
		if label, ok := strings.CutSuffix(dns, suffix); ok && label != "" && label != "*" && !strings.Contains(label, ".") {
			return domain.MTLSAgent(label), nil
		}
	}
	return domain.Caller{}, domain.ErrUnauthenticated
}
