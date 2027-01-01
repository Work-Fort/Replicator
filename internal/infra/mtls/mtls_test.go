// SPDX-License-Identifier: Apache-2.0

package mtls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// authority issues certificates into the files of a directory.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T, file string) *authority {
	t.Helper()
	a := &authority{t: t}
	a.cert, a.key = a.sign(&x509.Certificate{Subject: pkix.Name{CommonName: "ca"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, file, "")
	return a
}

func (a *authority) sign(c *x509.Certificate, certFile, keyFile string) (*x509.Certificate, *ecdsa.PrivateKey) {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	c.SerialNumber, c.NotBefore, c.NotAfter = big.NewInt(time.Now().UnixNano()), time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	parent, by := a.cert, a.key
	if parent == nil {
		parent, by = c, key
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, key.Public(), by)
	if err != nil {
		a.t.Fatal(err)
	}
	write(a.t, certFile, "CERTIFICATE", der)
	if keyFile != "" {
		b, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			a.t.Fatal(err)
		}
		write(a.t, keyFile, "PRIVATE KEY", b)
	}
	out, err := x509.ParseCertificate(der)
	if err != nil {
		a.t.Fatal(err)
	}
	return out, key
}

func write(t *testing.T, file, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (a *authority) issue(name, certFile, keyFile string, usage x509.ExtKeyUsage) {
	a.t.Helper()
	a.sign(&x509.Certificate{Subject: pkix.Name{CommonName: name}, DNSNames: []string{"server.example"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}, certFile, keyFile)
}

// TestServerReadsItsFilesAgain: renewed certificates and another authority count from the
// next connection on, and a renewal that is not complete changes nothing.
func TestServerReadsItsFilesAgain(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	first, second := newAuthority(t, file("ca.pem")), newAuthority(t, file("ca2.pem"))
	first.issue("one", file("s.pem"), file("s.key"), x509.ExtKeyUsageServerAuth)
	first.issue("agent", file("c.pem"), file("c.key"), x509.ExtKeyUsageClientAuth)
	first.issue("server", file("w.pem"), file("w.key"), x509.ExtKeyUsageServerAuth)
	second.issue("agent", file("c2.pem"), file("c2.key"), x509.ExtKeyUsageClientAuth)
	pool := x509.NewCertPool()
	pool.AddCert(first.cert)
	pool.AddCert(second.cert)

	var log bytes.Buffer
	config, err := Server(file("ca.pem"), file("s.pem"), file("s.key"), slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.TLS.VerifiedChains[0][0].Subject.CommonName)
	}))
	server.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	server.TLS = config
	server.StartTLS()
	defer server.Close()
	sessions := tls.NewLRUClientSessionCache(4)
	// call returns the name of the server's certificate, "" if the client is refused.
	call := func(client string) string {
		t.Helper()
		cert, key := "", ""
		if client != "" {
			cert, key = file(client+".pem"), file(client+".key")
		}
		c, err := Client("", cert, key)
		if err != nil {
			t.Fatal(err)
		}
		c.RootCAs, c.ServerName, c.ClientSessionCache = pool, "server.example", sessions
		transport := &http.Transport{TLSClientConfig: c}
		defer transport.CloseIdleConnections()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			return ""
		}
		defer func() { _ = resp.Body.Close() }()
		if b, _ := io.ReadAll(resp.Body); string(b) != "agent" {
			t.Errorf("the server knows %q", b)
		}
		return resp.TLS.PeerCertificates[0].Subject.CommonName
	}
	want := func(when string, clients map[string]string) {
		t.Helper()
		for client, want := range clients {
			if got := call(client); got != want {
				t.Errorf("%s, client %q: answered by %q, want %q", when, client, got, want)
			}
		}
	}
	want("at first", map[string]string{"c": "one", "c2": "", "": "", "w": ""})

	first.issue("two", file("s.pem"), file("s.key"), x509.ExtKeyUsageServerAuth)
	want("after a renewal", map[string]string{"c": "two"})

	first.issue("three", file("s.pem"), file("other.key"), x509.ExtKeyUsageServerAuth) // not its key
	want("in the middle of one", map[string]string{"c": "two", "c2": ""})
	if !strings.Contains(log.String(), "the last ones stay") || strings.Contains(log.String(), "BEGIN") {
		t.Errorf("the log: %s", log.String())
	}
	first.issue("four", file("s.pem"), file("s.key"), x509.ExtKeyUsageServerAuth)
	write(t, file("ca.pem"), "CERTIFICATE", second.cert.Raw)
	want("with another authority", map[string]string{"c": "", "c2": "four"})
}

func TestFilesThatCannotBeUsed(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{bad, filepath.Join(dir, "none.pem")} {
		for what, f := range map[string]func() error{
			"ca":          func() error { _, err := Client(file, "", ""); return err },
			"client":      func() error { _, err := Client("", file, file); return err },
			"server":      func() error { _, err := Server(file, file, file, slog.New(slog.DiscardHandler)); return err },
			"server's ca": func() error { _, err := Server(file, "", "", slog.New(slog.DiscardHandler)); return err },
		} {
			if err := f(); err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("%s from %s: %v", what, filepath.Base(file), err)
			}
		}
	}
}
