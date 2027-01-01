// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
)

// cadFort is a daemon with live designs, and what stands in for the Pylon and the
// Sharkfin around it. They keep to the contracts of Work-Fort/Proto as far as the live
// designs use them. They know a person or agent by the token, and Replicator by its
// certificate, or in an Embedded Fort by the absence of a token.
type cadFort struct {
	t      *testing.T
	iss    *oidctest.Issuer
	daemon *testDaemon

	mu        sync.Mutex
	next      int
	endpoints map[string]*pylonv1.EndpointEntry
	targets   map[string]string // endpoint IDs by preview ref
	sessions  map[string]*sharkfinv1.LiveDesignSession
	readers   map[string]map[string]bool // subjects by channel
	writers   map[string]map[string]bool
}

const cadSource, cadProject = "replicator", "prj_cad"

// newCADFort starts one. A Connected Fort has its services behind mutual TLS, an
// Embedded one has them on loopback without it.
func newCADFort(t *testing.T, connected bool, mod func(*ServerConfig)) *cadFort {
	t.Helper()
	f := &cadFort{
		t: t, iss: oidctest.New(t), endpoints: map[string]*pylonv1.EndpointEntry{}, targets: map[string]string{},
		sessions: map[string]*sharkfinv1.LiveDesignSession{}, readers: map[string]map[string]bool{}, writers: map[string]map[string]bool{},
	}
	cad := config.CADSettings{PylonSource: cadSource, PylonProject: cadProject, PreviewBind: "127.0.0.1"}
	serve := func(h http.Handler) string {
		server := httptest.NewServer(h)
		t.Cleanup(server.Close)
		return server.URL
	}
	if connected {
		ca := newTestCA(t)
		cad.CACert, cad.ClientCert, cad.ClientKey = ca.file, "", ""
		cad.ClientCert, cad.ClientKey = ca.issue("replicator")
		serve = func(h http.Handler) string {
			cert, key := ca.issue("127.0.0.1")
			pair, err := tls.LoadX509KeyPair(cert, key)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewUnstartedServer(h)
			server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.pool}
			server.StartTLS()
			t.Cleanup(server.Close)
			return server.URL
		}
	}
	// service reports whether a request is Replicator's own.
	service := func(r *http.Request) bool {
		if r.Header.Get("Authorization") != "" {
			if r.TLS != nil && len(r.TLS.PeerCertificates) != 0 {
				t.Errorf("%s %s has the token of a caller and Replicator's certificate", r.Method, r.URL.Path)
			}
			return false
		}
		return r.TLS == nil || len(r.TLS.PeerCertificates) != 0 && r.TLS.PeerCertificates[0].Subject.CommonName == "replicator"
	}
	cad.PylonURL, cad.SharkfinURL = serve(f.pylon(service)), serve(f.sharkfin(service))
	f.daemon = startDaemon(t, func(cfg *ServerConfig) {
		cfg.CAD, cfg.CADSweep = cad, 50*time.Millisecond
		cfg.OIDC = config.OIDCSettings{Issuer: f.iss.URL}
		if mod != nil {
			mod(cfg)
		}
	})
	return f
}

func (f *cadFort) lock() func() { f.mu.Lock(); return f.mu.Unlock }

// allow sets who may read a channel and who may write there, too.
func (f *cadFort) allow(channel string, readers, writers []string) {
	defer f.lock()()
	f.readers[channel], f.writers[channel] = map[string]bool{}, map[string]bool{}
	for _, s := range writers {
		f.readers[channel][s], f.writers[channel][s] = true, true
	}
	for _, s := range readers {
		f.readers[channel][s] = true
	}
}

func (f *cadFort) newID(prefix string) string {
	f.next++
	return prefix + strconv.Itoa(f.next)
}

func readWire(t *testing.T, r *http.Request, into proto.Message) {
	b, err := io.ReadAll(r.Body)
	if err == nil && len(b) > 0 {
		err = wire.Unmarshal(b, into)
	}
	if err != nil {
		t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
	}
}

func writeWire(t *testing.T, w http.ResponseWriter, code int, m proto.Message) {
	b, err := wire.Marshal(m)
	if err != nil {
		t.Error(err)
	}
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func (f *cadFort) pylon(service func(*http.Request) bool) http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			defer f.lock()()
			if !service(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			h(w, r)
		})
	}
	handle("POST /v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		var in pylonv1.CreateEndpointRequest
		readWire(f.t, r, &in)
		e := in.GetEndpoint()
		if e.GetSource() != cadSource || e.GetProjectId() != cadProject || e.GetSourceRef() == "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		e.EndpointId, e.Revision = f.newID("ep_"), 1
		f.endpoints[e.GetEndpointId()] = e
		writeWire(f.t, w, http.StatusCreated, &pylonv1.CreateEndpointResponse{Endpoint: e})
	})
	handle("GET /v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		out := &pylonv1.ListEndpointsResponse{}
		for _, e := range f.endpoints {
			if e.GetSourceRef() == r.URL.Query().Get("source_ref") {
				out.Endpoints = append(out.Endpoints, e)
			}
		}
		writeWire(f.t, w, http.StatusOK, out)
	})
	handle("GET /v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeWire(f.t, w, http.StatusOK, &pylonv1.GetEndpointResponse{Endpoint: f.endpoints[r.PathValue("id")]})
	})
	handle("PATCH /v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in pylonv1.UpdateEndpointRequest
		readWire(f.t, r, &in)
		e := f.endpoints[r.PathValue("id")]
		if in.GetBaseRevision() != e.GetRevision() {
			http.Error(w, "stale_revision", http.StatusConflict)
			return
		}
		e.Address, e.Revision = in.GetEndpoint().GetAddress(), e.GetRevision()+1
		writeWire(f.t, w, http.StatusOK, &pylonv1.UpdateEndpointResponse{Endpoint: e})
	})
	handle("DELETE /v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		delete(f.endpoints, r.PathValue("id"))
		writeWire(f.t, w, http.StatusOK, &pylonv1.DeleteEndpointResponse{})
	})
	handle("POST /v1/preview-targets", func(w http.ResponseWriter, r *http.Request) {
		var in pylonv1.CreatePreviewTargetRequest
		readWire(f.t, r, &in)
		ref := f.newID("pvref_")
		f.targets[ref] = in.GetLocal().GetEndpointId()
		writeWire(f.t, w, http.StatusCreated, &pylonv1.CreatePreviewTargetResponse{PreviewRef: ref})
	})
	handle("DELETE /v1/preview-targets/{ref}", func(w http.ResponseWriter, r *http.Request) {
		delete(f.targets, r.PathValue("ref"))
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// address is where Pylon finds what a live design in Chat shows.
func (f *cadFort) address(session string) (string, bool) {
	defer f.lock()()
	e := f.endpoints[f.targets[f.sessions[session].GetPreviewRef()]]
	if e == nil {
		return "", false
	}
	return net.JoinHostPort(e.GetAddress().GetHost(), strconv.Itoa(int(e.GetAddress().GetPort()))), true
}

func (f *cadFort) sharkfin(service func(*http.Request) bool) http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request, subject string)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			defer f.lock()()
			// The signature is the daemon's to check, which these tests do elsewhere.
			var claims struct{ Sub string }
			if parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "."); len(parts) == 3 {
				b, _ := base64.RawURLEncoding.DecodeString(parts[1])
				_ = json.Unmarshal(b, &claims)
			}
			if service(r) == (claims.Sub != "") {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			h(w, r, claims.Sub)
		})
	}
	// session calls h with a session that is the caller's own.
	session := func(h func(w http.ResponseWriter, s *sharkfinv1.LiveDesignSession)) func(http.ResponseWriter, *http.Request, string) {
		return func(w http.ResponseWriter, r *http.Request, subject string) {
			s := f.sessions[r.PathValue("id")]
			switch {
			case s == nil || !f.readers[s.GetChannelId()][subject]:
				http.Error(w, "not found", http.StatusNotFound)
			case s.GetOwnerIdentityId() != subject:
				http.Error(w, "forbidden", http.StatusForbidden)
			default:
				h(w, s)
			}
		}
	}
	handle("POST /api/v1/live-designs", func(w http.ResponseWriter, r *http.Request, subject string) {
		var in sharkfinv1.StartLiveDesignRequest
		readWire(f.t, r, &in)
		if !f.writers[in.GetChannel()][subject] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if in.GetKind() != "cad_live" || f.targets[in.GetPreviewRef()] == "" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		s := &sharkfinv1.LiveDesignSession{
			Id: f.newID("ld_"), ChannelId: in.GetChannel(), OwnerIdentityId: subject, Title: in.GetTitle(), Kind: in.GetKind(), Status: "live", Revision: 1,
			MessageId: int64(f.next), Source: &sharkfinv1.LiveDesignSession_PreviewRef{PreviewRef: in.GetPreviewRef()},
		}
		f.sessions[s.GetId()] = s
		writeWire(f.t, w, http.StatusCreated, s)
	})
	handle("PATCH /api/v1/live-designs/{id}", session(func(w http.ResponseWriter, s *sharkfinv1.LiveDesignSession) {
		switch {
		case !f.writers[s.GetChannelId()][s.GetOwnerIdentityId()]:
			http.Error(w, "forbidden", http.StatusForbidden)
		case s.GetStatus() != "live":
			http.Error(w, "ended", http.StatusConflict)
		default:
			s.Revision++
			writeWire(f.t, w, http.StatusOK, s)
		}
	}))
	handle("POST /api/v1/live-designs/{id}/end", session(func(w http.ResponseWriter, s *sharkfinv1.LiveDesignSession) {
		s.Status = "ended"
		writeWire(f.t, w, http.StatusOK, s)
	}))
	handle("DELETE /api/v1/messages/{id}/reactions/{emoji}", func(w http.ResponseWriter, r *http.Request, subject string) {
		for _, s := range f.sessions {
			if strconv.FormatInt(s.GetMessageId(), 10) == r.PathValue("id") && f.writers[s.GetChannelId()][subject] {
				_, _ = io.WriteString(w, `{"changed":false}`)
				return
			}
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	handle("POST /api/v1/live-designs/access-check", func(w http.ResponseWriter, r *http.Request, subject string) {
		if subject != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var in sharkfinv1.CheckLiveDesignAccessRequest
		readWire(f.t, r, &in)
		out := &sharkfinv1.CheckLiveDesignAccessResponse{}
		for _, s := range f.sessions {
			if s.GetPreviewRef() == in.GetPreviewRef() && s.GetStatus() == "live" && in.GetIssuer() == f.iss.URL && f.readers[s.GetChannelId()][in.GetSubject()] {
				out.Allowed, out.Status, out.SessionId = true, "live", s.GetId()
			}
		}
		writeWire(f.t, w, http.StatusOK, out)
	})
	return mux
}

// agent and person are callers of the daemon.
func (f *cadFort) agent(subject string) *cadCaller {
	return &cadCaller{f, f.iss.Sign("ed", oidctest.Claims{"sub": subject, "type": "agent"})}
}

func (f *cadFort) person(subject string) *cadCaller {
	return &cadCaller{f, f.iss.Sign("ed", oidctest.Claims{"sub": subject, "type": "user"})}
}

type cadCaller struct {
	f     *cadFort
	token string
}

// do sends a request to the daemon and returns the status, and the code of a problem.
func (c *cadCaller) do(method, path string, in, out any) (int, string) {
	c.f.t.Helper()
	return sendCAD(c.f.t, method, c.f.daemon.url+path, c.token, in, out)
}

func sendCAD(t *testing.T, method, url, token string, in, out any) (int, string) {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if b, err = io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	var problem struct{ Code, Type string }
	if resp.StatusCode >= 300 {
		_ = json.Unmarshal(b, &problem)
	} else if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: %v in %s", method, url, err, b)
		}
	}
	return resp.StatusCode, problem.Code
}

// worker is an agent at work on one design: over REST, or as a client of the MCP server.
type cadWorker struct {
	*cadCaller
	mcp    bool
	design httpapi.CADDesign
}

// tool calls a tool, and returns the text of an error.
func (c *cadCaller) tool(name string, args map[string]any, out any) string {
	c.f.t.Helper()
	var reply struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
		Error *struct{ Message string }
	}
	request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}}
	if code, _ := c.do(http.MethodPost, httpapi.CADMCPPath, request, &reply); code != http.StatusOK {
		c.f.t.Fatalf("%s: HTTP %d\n%s", name, code, c.f.daemon.log)
	}
	switch {
	case reply.Error != nil:
		return reply.Error.Message
	case len(reply.Result.Content) != 1:
		c.f.t.Fatalf("%s: %+v", name, reply)
	case reply.Result.IsError:
		return reply.Result.Content[0].Text
	}
	if out != nil {
		if err := json.Unmarshal([]byte(reply.Result.Content[0].Text), out); err != nil {
			c.f.t.Fatalf("%s: %v", name, err)
		}
	}
	return ""
}

func (w *cadWorker) start(channel, title string) {
	w.f.t.Helper()
	if w.mcp {
		if fail := w.tool("cad_start", map[string]any{"channel": channel, "title": title}, &w.design); fail != "" {
			w.f.t.Fatalf("start: %s\n%s", fail, w.f.daemon.log)
		}
	} else if code, _ := w.do(http.MethodPost, httpapi.CADPath, httpapi.CADStart{Channel: channel, Title: title}, &w.design); code != http.StatusCreated {
		w.f.t.Fatalf("start: HTTP %d\n%s", code, w.f.daemon.log)
	}
}

func (w *cadWorker) path(rest string) string { return httpapi.CADPath + "/" + w.design.ID + rest }

// claim takes the design over from an earlier worker of the same agent.
func (w *cadWorker) claim() {
	w.f.t.Helper()
	if w.mcp {
		if fail := w.tool("cad_claim", map[string]any{"design_id": w.design.ID}, &w.design); fail != "" {
			w.f.t.Fatalf("claim: %s", fail)
		}
	} else if code, problem := w.do(http.MethodPost, w.path("/claim"), struct{}{}, &w.design); code != http.StatusOK {
		w.f.t.Fatalf("claim: HTTP %d %s", code, problem)
	}
}

// try does the next step, and returns why it was refused.
func (w *cadWorker) try(op string, args map[string]any) (httpapi.CADStepResult, string) {
	w.f.t.Helper()
	var out httpapi.CADStepResult
	var fail string
	if w.mcp {
		all := map[string]any{"design_id": w.design.ID, "generation": w.design.Generation, "step": w.design.Step + 1}
		for k, v := range args {
			all[k] = v
		}
		fail = w.tool("cad_"+op, all, &out)
	} else {
		if args == nil {
			args = map[string]any{}
		}
		raw, _ := json.Marshal(args)
		code, problem := w.do(http.MethodPost, w.path("/steps"), httpapi.CADStep{Generation: w.design.Generation, Step: w.design.Step + 1, Op: op, Args: raw}, &out)
		if code != http.StatusOK {
			fail = fmt.Sprintf("HTTP %d %s", code, problem)
		}
	}
	if fail == "" {
		w.design.Step = out.Step
	}
	return out, fail
}

func (w *cadWorker) step(op string, args map[string]any) {
	w.f.t.Helper()
	began := time.Now()
	out, fail := w.try(op, args)
	if fail != "" {
		w.f.t.Fatalf("%s: %s\n%s", op, fail, w.f.daemon.log)
	}
	w.f.t.Logf("%-20s %5d ms %.100s", op, time.Since(began).Milliseconds(), out.Result)
}

// testCA issues certificates.
type testCA struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
	file string
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &testCA{t: t, key: key, pool: x509.NewCertPool(), file: filepath.Join(t.TempDir(), "ca.pem")}
	ca.cert = &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca.cert, ca.cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	if ca.cert, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	ca.pool.AddCert(ca.cert)
	writePEM(t, ca.file, "CERTIFICATE", der)
	return ca
}

func writePEM(t *testing.T, file, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// issue returns the files of a certificate for name and its key.
func (ca *testCA) issue(name string) (certFile, keyFile string) {
	ca.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		ca.t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca.cert, key.Public(), ca.key)
	if err != nil {
		ca.t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		ca.t.Fatal(err)
	}
	dir := ca.t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	writePEM(ca.t, certFile, "CERTIFICATE", der)
	writePEM(ca.t, keyFile, "PRIVATE KEY", keyDER)
	return certFile, keyFile
}
