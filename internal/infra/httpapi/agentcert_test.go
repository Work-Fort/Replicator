// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func certState(cn string, dns ...string) *tls.ConnectionState {
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: cn}, DNSNames: dns, NotAfter: time.Now().Add(time.Hour)}
	return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}}
}

func TestAgentOfCertificate(t *testing.T) {
	unverified := certState("modeler", "modeler.agents.example")
	unverified.VerifiedChains = nil
	expired := certState("modeler", "modeler.agents.example")
	expired.VerifiedChains[0][0].NotAfter = time.Now().Add(-time.Second)
	for _, c := range []struct {
		what, suffix string
		state        *tls.ConnectionState
		want         string
	}{
		{"a DNS name", "agents.example", certState("other", "modeler.agents.example"), "mtls:modeler"},
		{"with a dot", ".agents.example", certState("", "modeler.agents.example"), "mtls:modeler"},
		{"the first that fits", "agents.example", certState("", "host.example", "a.b.agents.example", "modeler.agents.example", "b.agents.example"), "mtls:modeler"},
		{"no such name", "agents.example", certState("modeler", "modeler.example"), ""},
		{"only a common name", "agents.example", certState("modeler.agents.example"), ""},
		{"more than one label", "agents.example", certState("", "a.modeler.agents.example"), ""},
		{"no label", "agents.example", certState("", ".agents.example", "agents.example"), ""},
		{"a wildcard", "agents.example", certState("", "*.agents.example"), ""},
		{"an end that is no label", "agents.example", certState("", "modeleragents.example"), ""},
		{"a common name without a suffix", "", certState(" modeler ", "x.agents.example"), "mtls:modeler"},
		{"no common name", "", certState(" ", "x.agents.example"), ""},
		{"no TLS", "", nil, ""},
		{"not verified", "agents.example", unverified, ""},
		{"expired since", "agents.example", expired, ""},
	} {
		got, err := agentOf(c.state, c.suffix, time.Now())
		if got.Subject != c.want || (err == nil) != (c.want != "") || err != nil && !errors.Is(err, domain.ErrUnauthenticated) {
			t.Errorf("%s: %+v, %v, want %q", c.what, got, err, c.want)
		}
		if err == nil && (got.Issuer != domain.MTLSIssuer || got.Type != domain.ActorAgent || got.Operator || got.InteractiveHuman()) {
			t.Errorf("%s: %+v", c.what, got)
		}
	}
}

func TestCADAgentHandler(t *testing.T) {
	f := &fakeCAD{}
	h := CADAgentHandler(f, "test", "agents.example", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	call := func(state *tls.ConnectionState, method, path, body string) int {
		r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		r.TLS = state
		r.Header.Set("Authorization", "Bearer token-of-somebody")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	agent := certState("", "modeler.agents.example")
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/v1/health", "", 200}, {"POST", CADPath, `{"title":"t"}`, 201}, {"GET", CADPath + "/cad_1", "", 200},
		{"POST", CADMCPPath, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, 200},
		{"GET", "/v1/status", "", 404}, {"GET", "/v1/printers", "", 404}, {"GET", "/v1/artifacts", "", 404}, {"GET", "/ui/health", "", 404},
		{"GET", "/cadlive/ticket", "", 404}, {"GET", "/openapi.json", "", 404},
		{"POST", "/v1/printers/prt_a/jobs", "{}", 403}, {"POST", "/v1/printers/prt_a/emergency-stop", "{}", 403}, {"POST", "/v1/jobs/j/confirm-start", "{}", 403},
	} {
		if got := call(agent, c.method, c.path, c.body); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
		for what, state := range map[string]*tls.ConnectionState{"no certificate": nil, "one of no agent": certState("replicator")} {
			if got := call(state, c.method, c.path, c.body); got != http.StatusUnauthorized {
				t.Errorf("%s %s with %s: %d, want 401", c.method, c.path, what, got)
			}
		}
	}
	// The token of a request says nothing here, and goes nowhere.
	if f.credential.Token != "" || f.credential.Caller != domain.MTLSAgent("modeler") {
		t.Errorf("the service was given %+v", f.credential)
	}
}
