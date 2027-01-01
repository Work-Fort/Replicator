// SPDX-License-Identifier: Apache-2.0

// Package mtls makes the TLS configurations with client certificates: the one of a
// client that presents its own, and the one of a server that asks for them. The files of
// the certificates are read again for each connection, so a renewed one is picked up.
package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
)

// Client returns the configuration of a client. ca is a PEM file of authorities to trust
// beside the system's, and cert and key are the files of the certificate to present to a
// server that asks for one. Each may be "". No error holds what is in a file.
func Client(ca, cert, key string) (*tls.Config, error) {
	t := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if err := addCA(pool, ca); err != nil {
			return nil, err
		}
		t.RootCAs = pool
	}
	if cert != "" {
		load := func() (*tls.Certificate, error) {
			c, err := tls.LoadX509KeyPair(cert, key)
			if err != nil {
				return nil, fmt.Errorf("the client certificate: %w", err)
			}
			return &c, nil
		}
		if _, err := load(); err != nil {
			return nil, err
		}
		t.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }
	}
	return t, nil
}

func addCA(pool *x509.CertPool, file string) error {
	pem, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("the CA certificate: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA certificate: there is none in the file")
	}
	return nil
}

// Server returns the configuration of a server that refuses every client without a
// certificate of an authority in the PEM file ca, and of none else: the system's do not
// count. cert and key are the files of the server's own certificate. While the files
// cannot be used, such as in the middle of a renewal, the last ones that could are.
func Server(ca, cert, key string, log *slog.Logger) (*tls.Config, error) {
	load := func() (*tls.Config, error) {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, fmt.Errorf("the server certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if err := addCA(pool, ca); err != nil {
			return nil, err
		}
		return &tls.Config{
			MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, NextProtos: []string{"http/1.1"},
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
			// Every connection is checked against the authorities of now.
			SessionTicketsDisabled: true,
		}, nil
	}
	first, err := load()
	if err != nil {
		return nil, err
	}
	var last atomic.Pointer[tls.Config]
	last.Store(first)
	out := first.Clone()
	out.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		now, err := load()
		if err != nil {
			log.Warn("the certificates of the listener for agents cannot be read again: the last ones stay", "error", err)
			return last.Load(), nil
		}
		last.Store(now)
		return now, nil
	}
	return out, nil
}
