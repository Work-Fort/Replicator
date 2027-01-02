package sharkfin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const token = "sfk-test-token"

var finished = domain.Notification{Kind: domain.NotifyPrintFinished, Title: "Print finished", Message: "bracket.gcode is done.", Priority: 4, Tags: []string{"tag"}, Key: "finished"}

// call is one request the fake server got.
type call struct {
	method, path, auth, contentType string
	body                            []byte
}

// server is a fake Sharkfin. It answers with the statuses in turn, the last
// one from then on.
type server struct {
	*httptest.Server
	mu       sync.Mutex
	calls    []call
	statuses []int
	header   http.Header
}

func newServer(t *testing.T, statuses ...int) *server {
	t.Helper()
	s := &server{statuses: statuses, header: http.Header{}}
	s.Server = httptest.NewUnstartedServer(s)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	t.Cleanup(s.Close)
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call{r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
	status := s.statuses[0]
	if len(s.statuses) > 1 {
		s.statuses = s.statuses[1:]
	}
	for k, v := range s.header {
		w.Header()[k] = v
	}
	w.WriteHeader(status)
	// A server that repeats what it was sent.
	_, _ = io.WriteString(w, `{"id":"1","seq":"2"} `+r.Header.Get("Authorization"))
}

func (s *server) got() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]call(nil), s.calls...)
}

func newNotifier(t *testing.T, cfg Config) *Notifier {
	t.Helper()
	n, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.http.CloseIdleConnections)
	return n
}

// message decodes a body strictly: a field that is not of the contract fails.
func message(t *testing.T, body []byte) *sharkfinv1.SendMessageRequest {
	t.Helper()
	m := &sharkfinv1.SendMessageRequest{}
	if err := protojson.Unmarshal(body, m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return m
}

func TestNotifySendsATypedMessage(t *testing.T) {
	s := newServer(t, http.StatusCreated)
	s.Start()
	n := newNotifier(t, Config{URL: s.URL + "/chat/", Channel: "3d printer", Token: token})
	if err := n.Notify(context.Background(), finished); err != nil {
		t.Fatal(err)
	}
	calls := s.got()
	if len(calls) != 1 {
		t.Fatalf("%d requests, want 1", len(calls))
	}
	c := calls[0]
	if c.method != http.MethodPost || c.path != "/chat/api/v1/channels/3d%20printer/messages" || c.auth != "Bearer "+token || c.contentType != "application/json" {
		t.Errorf("the request: %+v", c)
	}
	m := message(t, c.body)
	if want := "**Print finished** - bracket.gcode is done."; m.GetBody() != want {
		t.Errorf("body %q, want %q", m.GetBody(), want)
	}
	// Text and the read-only card, in snake_case: no A2UI, no thread, no attachment.
	var raw map[string]any
	if err := json.Unmarshal(c.body, &raw); err != nil {
		t.Fatal(err)
	}
	for k := range raw {
		if k != "body" && k != "idempotency_key" && k != "mentions" && k != "service_card" {
			t.Errorf("the message has the field %q: %s", k, c.body)
		}
	}
	if m.GetIdempotencyKey() == "" {
		t.Error("no idempotency key")
	}
	if mentions, ok := raw["mentions"].([]any); !ok || len(mentions) != 0 {
		t.Errorf("mentions %v, want an empty list, which tags nobody", raw["mentions"])
	}
}

func TestNotifyWithoutAToken(t *testing.T) {
	s := newServer(t, http.StatusOK)
	s.Start()
	if err := newNotifier(t, Config{URL: s.URL, Channel: "c"}).Notify(context.Background(), finished); err != nil {
		t.Fatal(err)
	}
	if got := s.got()[0].auth; got != "" {
		t.Errorf("Authorization %q, want none", got)
	}
}

func TestFormat(t *testing.T) {
	for _, tc := range []struct{ name, scope, title, message, want string }{
		{"plain", "", "Print started", "Printing bracket_v2.gcode.", "**Print started** - Printing bracket_v2.gcode."},
		{"with the link", "https://fort.example/replicator", "Print started", "Printing a.gcode.", "**Print started** - Printing a.gcode.\n\nhttps://fort.example/replicator"},
		{"no message", "", "Emergency stop", "", "**Emergency stop**"},
		{"no title", "", "", "Hello.", "Hello."},
		{"markdown in a file name", "", "T", "[x](y) _a_ **b** `c` <d> ~e~ \\", `**T** - \[x\](y) \_a\_ \*\*b\*\* \` + "`c\\`" + ` \<d\> \~e\~ \\`},
		{"on one line", "", "T", " a\n\n# b\r\tc\x00d ", "**T** - a # b c d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &Notifier{scopeURL: tc.scope}
			if got := n.format(domain.Notification{Title: tc.title, Message: tc.message}); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// wantClean checks that err names neither the token nor an address.
func wantClean(t *testing.T, err error, addrs ...string) {
	t.Helper()
	for _, secret := range append(addrs, token, "127.0.0.1", "http://", "https://", "/api/v1") {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error holds %q: %v", secret, err)
		}
	}
}

func TestStatuses(t *testing.T) {
	for status, final := range map[int]bool{
		301: true, 307: true, 400: true, 401: true, 403: true, 404: true, 413: true, 422: true,
		408: false, 429: false, 500: false, 502: false, 503: false, 504: false,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			s := newServer(t, status)
			s.Start()
			err := newNotifier(t, Config{URL: s.URL, Channel: "c", Token: token}).Notify(context.Background(), finished)
			if err == nil || errors.Is(err, domain.ErrNotificationRejected) != final {
				t.Fatalf("HTTP %d: %v, want final = %t", status, err, final)
			}
			wantClean(t, err)
			if n := len(s.got()); n != 1 {
				t.Errorf("%d requests, want 1: the caller tries again", n)
			}
		})
	}
}

// TestRedirectsAreNotFollowed: neither the token nor the message goes to
// where a redirect points, be it another host or the same.
func TestRedirectsAreNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		other := newServer(t, http.StatusOK)
		other.Start()
		s := newServer(t, status, http.StatusOK)
		s.Start()
		for _, to := range []string{other.URL + "/x", s.URL + "/x"} {
			s.mu.Lock()
			s.calls, s.statuses = nil, []int{status, http.StatusOK}
			s.header.Set("Location", to)
			s.mu.Unlock()
			err := newNotifier(t, Config{URL: s.URL, Channel: "c", Token: token}).Notify(context.Background(), finished)
			if !errors.Is(err, domain.ErrNotificationRejected) {
				t.Fatalf("HTTP %d: %v", status, err)
			}
			wantClean(t, err, to)
			if len(s.got()) != 1 || len(other.got()) != 0 {
				t.Errorf("HTTP %d to %s was followed", status, to)
			}
		}
	}
}

// TestIdempotencyKey: a message sent again after a failure keeps its key; the
// same text later on is another message.
func TestIdempotencyKey(t *testing.T) {
	s := newServer(t, 503, 200, 200, 503, 422, 200)
	s.Start()
	n := newNotifier(t, Config{URL: s.URL, Channel: "c"})
	for range 6 {
		_ = n.Notify(context.Background(), finished)
	}
	var keys []string
	for _, c := range s.got() {
		keys = append(keys, message(t, c.body).GetIdempotencyKey())
	}
	if len(keys) != 6 || keys[0] != keys[1] || keys[1] == keys[2] || keys[2] == keys[3] || keys[3] != keys[4] || keys[4] == keys[5] {
		t.Errorf("keys %q", keys)
	}
}

func TestNoAnswer(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		s := newServer(t, 200)
		s.Start()
		addr := s.URL
		s.Close()
		err := newNotifier(t, Config{URL: addr, Channel: "c", Token: token}).Notify(context.Background(), finished)
		if err == nil || errors.Is(err, domain.ErrNotificationRejected) {
			t.Fatal(err)
		}
		wantClean(t, err)
	})
	slow := func(t *testing.T) string {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })
		return srv.URL
	}
	t.Run("timeout", func(t *testing.T) {
		n := newNotifier(t, Config{URL: slow(t), Channel: "c", Token: token, Timeout: 50 * time.Millisecond})
		err := n.Notify(context.Background(), finished)
		if err == nil || errors.Is(err, domain.ErrNotificationRejected) || !strings.Contains(err.Error(), "in time") {
			t.Fatal(err)
		}
		wantClean(t, err)
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := newNotifier(t, Config{URL: slow(t), Channel: "c"}).Notify(ctx, finished)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
	t.Run("the default timeout", func(t *testing.T) {
		if got := newNotifier(t, Config{URL: "https://chat.example", Channel: "c"}).http.Timeout; got != 10*time.Second {
			t.Errorf("%s", got)
		}
	})
}

// pki is a made-up authority and the files of the certificates it signs.
type pki struct {
	t    *testing.T
	dir  string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newPKI(t *testing.T) *pki {
	p := &pki{t: t, dir: t.TempDir()}
	p.cert, p.key = p.sign("ca", nil)
	return p
}

func (p *pki) path(name string) string { return filepath.Join(p.dir, name) }

// sign makes a certificate with its key and writes both, name.crt and name.key.
func (p *pki) sign(name string, change func(*x509.Certificate)) (*x509.Certificate, *ecdsa.PrivateKey) {
	p.t.Helper()
	must := func(err error) {
		if err != nil {
			p.t.Fatal(err)
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if change != nil {
		change(tmpl)
	}
	parent, signer := p.cert, p.key
	if parent == nil {
		tmpl.IsCA, tmpl.BasicConstraintsValid, tmpl.KeyUsage = true, true, x509.KeyUsageCertSign
		parent, signer = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	must(err)
	cert, err := x509.ParseCertificate(der)
	must(err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	must(err)
	must(os.WriteFile(p.path(name+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	must(os.WriteFile(p.path(name+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600))
	return cert, key
}

func TestMutualTLS(t *testing.T) {
	p := newPKI(t)
	p.sign("server", nil)
	p.sign("client", nil)
	pair, err := tls.LoadX509KeyPair(p.path("server.crt"), p.path("server.key"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(p.cert)
	s := newServer(t, http.StatusOK)
	var mu sync.Mutex
	var names []string
	s.TLS = &tls.Config{
		Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert,
		VerifyConnection: func(cs tls.ConnectionState) error {
			mu.Lock()
			defer mu.Unlock()
			names = append(names, cs.PeerCertificates[0].Subject.CommonName)
			return nil
		},
	}
	s.StartTLS()
	full := Config{URL: s.URL, Channel: "c", Token: token, CACert: p.path("ca.crt"), ClientCert: p.path("client.crt"), ClientKey: p.path("client.key")}

	n := newNotifier(t, full)
	if err := n.Notify(context.Background(), finished); err != nil {
		t.Fatal(err)
	}
	// A renewed certificate is used from the next connection on.
	p.sign("client", func(c *x509.Certificate) { c.Subject.CommonName = "renewed" })
	n.http.CloseIdleConnections()
	if err := n.Notify(context.Background(), finished); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(names) != 2 || names[0] != "client" || names[1] != "renewed" {
		t.Errorf("client certificates %q", names)
	}
	mu.Unlock()

	sent := len(s.got())
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"an unknown authority":  {func(c *Config) { c.CACert = "" }, "not trusted"},
		"no client certificate": {func(c *Config) { c.ClientCert, c.ClientKey = "", "" }, "refused the TLS connection"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := full
			tc.change(&cfg)
			err := newNotifier(t, cfg).Notify(context.Background(), finished)
			if err == nil || errors.Is(err, domain.ErrNotificationRejected) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
			wantClean(t, err)
		})
	}
	t.Run("the client certificate is gone", func(t *testing.T) {
		if err := os.Remove(p.path("client.key")); err != nil {
			t.Fatal(err)
		}
		n.http.CloseIdleConnections()
		err := n.Notify(context.Background(), finished)
		if err == nil || !strings.Contains(err.Error(), "client certificate cannot be read") {
			t.Fatal(err)
		}
		wantClean(t, err, p.dir)
	})
	if got := len(s.got()); got != sent {
		t.Errorf("%d requests got through", got-sent)
	}
}

func TestNewFails(t *testing.T) {
	p := newPKI(t)
	empty := p.path("empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, cfg := range map[string]Config{
		"no URL":              {Channel: "c"},
		"no channel":          {URL: "https://chat.example"},
		"no CA file":          {URL: "https://chat.example", Channel: "c", CACert: p.path("none")},
		"an empty CA file":    {URL: "https://chat.example", Channel: "c", CACert: empty},
		"a cert without key":  {URL: "https://chat.example", Channel: "c", ClientCert: p.path("ca.crt")},
		"no client cert file": {URL: "https://chat.example", Channel: "c", ClientCert: p.path("none"), ClientKey: p.path("ca.key")},
	} {
		cfg.Token = token
		if _, err := New(cfg); err == nil || strings.Contains(err.Error(), token) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestErrorHidesTheURL: the client's own error names the URL and the address.
func TestErrorHidesTheURL(t *testing.T) {
	inner := &url.Error{Op: "Post", URL: "https://chat.internal.example/api/v1", Err: &net.OpError{Op: "dial", Err: errors.New("10.1.2.3 refused")}}
	err := sendError(context.Background(), inner)
	wantClean(t, err, "chat.internal.example", "10.1.2.3")
	if errors.Is(err, inner) {
		t.Error("the client's error is wrapped")
	}
}
