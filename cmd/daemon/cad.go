// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/cadpage"
	"github.com/Work-Fort/Replicator/internal/infra/pylon"
	"github.com/Work-Fort/Replicator/internal/infra/sharkfin"
	"github.com/Work-Fort/Replicator/internal/service"
)

const (
	// cadPeerTimeout bounds one request to Pylon or Sharkfin.
	cadPeerTimeout = 10 * time.Second
	// cadBundleRetry is the pause before the editor is downloaded again.
	cadBundleRetry = time.Minute
)

// liveCAD is what runs the live CAD designs.
type liveCAD struct {
	service *service.CADService
	pages   *cadpage.Stage
	editor  *cadEditor
}

// openCAD opens the live designs, and goes on with those of an earlier run.
func openCAD(ctx context.Context, cfg config.CADSettings, editorDir string, sweep time.Duration, store domain.CADStore, log *slog.Logger) (*liveCAD, error) {
	own, err := cadHTTPClient(cfg, true)
	if err != nil {
		return nil, err
	}
	delegated, err := cadHTTPClient(cfg, false)
	if err != nil {
		return nil, err
	}
	if cfg.ClientCert == "" {
		log.Warn("the live CAD designs have no client certificate (cad.client_cert): Pylon and Sharkfin will not know Replicator")
	}
	if cfg.Plaintext() {
		log.Warn("the address of Sharkfin is not https: the tokens of the callers of the live CAD designs cross the network unencrypted")
	}
	if ip := net.ParseIP(cfg.PreviewBind); ip != nil && !ip.IsLoopback() {
		log.Warn("cad.preview.bind is not loopback: whoever reaches the designs' listeners there sees the designs without a check, so only Pylon may")
	}
	editor := &cadEditor{dir: editorDir, log: log}
	if cfg.Bundle != "" {
		if err := editor.open(cfg.Bundle); err != nil {
			return nil, err
		}
	}
	pages := cadpage.New(cadpage.Config{
		Editor: editor, Bind: cfg.PreviewBind, Host: cfg.PreviewHost, FirstPort: cfg.FirstPort, LastPort: cfg.LastPort, Logger: log,
	})
	out := &liveCAD{pages: pages, editor: editor, service: service.NewCADService(service.CADConfig{
		Store: store, Pages: pages, Logger: log, SweepEvery: sweep,
		Chat:     sharkfin.NewLiveDesigns(sharkfin.LiveDesignConfig{URL: cfg.SharkfinURL, Service: own, Delegated: delegated}),
		Previews: pylon.New(pylon.Config{URL: cfg.PylonURL, Source: cfg.PylonSource, ProjectID: cfg.PylonProject, HTTP: own}),
	})}
	if err := out.service.Restore(ctx); err != nil {
		pages.CloseAll()
		return nil, err
	}
	return out, nil
}

// cadHTTPClient returns a client for Pylon and Sharkfin, with the client certificate
// or without one. It follows no redirect: what it sends is for the configured servers.
func cadHTTPClient(cfg config.CADSettings, withCert bool) (*http.Client, error) {
	t := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CACert != "" {
		pem, err := os.ReadFile(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("the CA certificate: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("the CA certificate: there is none in the file")
		}
		t.RootCAs = pool
	}
	if withCert && cfg.ClientCert != "" {
		// It is read again for each connection, so a renewed one is picked up.
		load := func() (*tls.Certificate, error) {
			c, err := tls.LoadX509KeyPair(cfg.ClientCert, cfg.ClientKey)
			return &c, err
		}
		if _, err := load(); err != nil {
			return nil, fmt.Errorf("the client certificate: %w", err)
		}
		t.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }
	}
	return &http.Client{
		Timeout: cadPeerTimeout,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment, TLSClientConfig: t, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: cadPeerTimeout, IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// cadEditor serves the upstream build of the editor, and 503 until it is there.
type cadEditor struct {
	dir    string
	log    *slog.Logger
	bundle atomic.Pointer[cadpage.Bundle]
}

func (e *cadEditor) open(file string) error {
	if err := cadpage.VerifyBundle(file); err != nil {
		return err
	}
	b, err := cadpage.OpenBundle(file)
	if err != nil {
		return err
	}
	e.bundle.Store(b)
	return nil
}

// run downloads the build if none was configured, until it is there or ctx ends.
func (e *cadEditor) run(ctx context.Context) {
	for e.bundle.Load() == nil {
		file, err := cadpage.FetchBundle(ctx, e.dir)
		if err == nil {
			err = e.open(file)
		}
		if err == nil {
			e.log.Info("the editor of the live CAD designs is ready", "version", cadpage.BundleVersion)
			return
		}
		if ctx.Err() != nil {
			return
		}
		e.log.Error("the editor of the live CAD designs cannot be loaded, to be tried again", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(cadBundleRetry):
		}
	}
}

func (e *cadEditor) close() {
	if b := e.bundle.Load(); b != nil {
		_ = b.Close()
	}
}

func (e *cadEditor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b := e.bundle.Load()
	if b == nil {
		w.Header().Set("Retry-After", "3")
		http.Error(w, "the editor is not loaded yet", http.StatusServiceUnavailable)
		return
	}
	b.ServeHTTP(w, r)
}
