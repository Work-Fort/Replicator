// Package sharkfin delivers notifications as messages in a Sharkfin channel.
// It implements domain.Notifier.
//
// It only sends: a message is text, and for the kinds of notification it knows
// a read-only card that says the same, each with at most a plain link to the
// web UI. It has no callback, input or command, and nothing is read back, so
// nothing in the chat can reach the printer.
package sharkfin

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/structpb"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultTimeout bounds one delivery.
const DefaultTimeout = 10 * time.Second

// Config is what a Notifier works with. URL and Channel are required.
type Config struct {
	// URL is the server's base URL.
	URL string
	// Channel is the name of the channel.
	Channel string
	// Token is sent as the bearer token. Empty: none.
	Token string
	// ScopeURL is the link at the end of each message, and of its card where
	// a card may hold it. Empty: none.
	ScopeURL string
	// CACert is a PEM file of authorities to trust beside the system's.
	CACert string
	// ClientCert and ClientKey are the PEM files of the client certificate.
	// They are read again for each connection, so a renewed one is picked up.
	ClientCert, ClientKey string
	// Timeout bounds one delivery. 0: DefaultTimeout.
	Timeout time.Duration
}

// Notifier posts notifications to one channel.
type Notifier struct {
	endpoint, token, scopeURL string
	http                      *http.Client

	// The message whose delivery failed last, and its idempotency key: it may
	// have arrived all the same, and sent again with the same key it is not
	// posted twice.
	mu                  sync.Mutex
	failedBody, failKey string
}

var _ domain.Notifier = (*Notifier)(nil)

// errClientCert: the files of the client certificate cannot be used.
var errClientCert = errors.New("the client certificate")

// New returns a notifier. It fails if a certificate cannot be read.
func New(cfg Config) (*Notifier, error) {
	if cfg.URL == "" || cfg.Channel == "" {
		return nil, errors.New("sharkfin: no URL or no channel")
	}
	tlsConfig, err := clientTLS(cfg)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     tlsConfig,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: DefaultTimeout,
		MaxIdleConns:        1,
		IdleConnTimeout:     30 * time.Second,
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Notifier{
		endpoint: strings.TrimRight(cfg.URL, "/") + "/api/v1/channels/" + url.PathEscape(cfg.Channel) + "/messages",
		token:    cfg.Token, scopeURL: cfg.ScopeURL,
		http: &http.Client{
			Transport: transport, Timeout: timeout,
			// No redirect is followed: the token and the message go to the
			// configured server only.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func clientTLS(cfg Config) (*tls.Config, error) {
	out := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CACert != "" {
		pem, err := os.ReadFile(cfg.CACert)
		if err != nil {
			return nil, fmt.Errorf("sharkfin: the CA certificate: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("sharkfin: the CA certificate: no certificate in %s", cfg.CACert)
		}
		out.RootCAs = pool
	}
	if cfg.ClientCert != "" || cfg.ClientKey != "" {
		load := func() (*tls.Certificate, error) {
			c, err := tls.LoadX509KeyPair(cfg.ClientCert, cfg.ClientKey)
			if err != nil {
				return nil, fmt.Errorf("sharkfin: %w: %w", errClientCert, err)
			}
			return &c, nil
		}
		if _, err := load(); err != nil {
			return nil, err
		}
		out.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }
	}
	return out, nil
}

// Notify posts n to the channel. A refusal that sending again will not change
// wraps domain.ErrNotificationRejected. No error holds the token, an address
// or what the server wrote.
func (n *Notifier) Notify(ctx context.Context, note domain.Notification) error {
	text := n.format(note)
	key := n.keyFor(text)
	body, err := wire.Marshal(&sharkfinv1.SendMessageRequest{
		Body:           text,
		IdempotencyKey: &key,
		// Present and empty: an "@name" in the name of a file tags nobody.
		Mentions:    &structpb.ListValue{},
		ServiceCard: n.card(note),
	})
	if err != nil {
		return fmt.Errorf("sharkfin: the message cannot be encoded: %w", domain.ErrNotificationRejected)
	}
	err = n.post(ctx, body)
	if err != nil && !errors.Is(err, domain.ErrNotificationRejected) {
		n.setFailed(text, key)
	} else {
		n.setFailed("", "")
	}
	return err
}

// keyFor is the idempotency key for text: a new one, or that of the delivery
// that failed last if it is the same message.
func (n *Notifier) keyFor(text string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.failKey != "" && n.failedBody == text {
		return n.failKey
	}
	return uuid.NewString()
}

func (n *Notifier) setFailed(text, key string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.failedBody, n.failKey = text, key
}

func (n *Notifier) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("sharkfin: the configured URL is not valid: %w", domain.ErrNotificationRejected)
	}
	req.Header.Set("Content-Type", "application/json")
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	resp, err := n.http.Do(req)
	if err != nil {
		return sendError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	// Read a short answer to its end, so the connection can be used again.
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
	return statusError(resp.StatusCode)
}

// statusError maps the status of an answer, nil for a success.
func statusError(code int) error {
	status := strings.TrimSpace(fmt.Sprintf("HTTP %d %s", code, http.StatusText(code)))
	switch {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests, code >= 500:
		return fmt.Errorf("sharkfin: the server answered %s", status)
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return fmt.Errorf("sharkfin: %w: %s (check sharkfin.token, and that it may post to the channel)", domain.ErrNotificationRejected, status)
	case code == http.StatusNotFound:
		return fmt.Errorf("sharkfin: %w: %s (check sharkfin.url and the channel)", domain.ErrNotificationRejected, status)
	case code >= 300 && code < 400:
		return fmt.Errorf("sharkfin: %w: %s, and redirects are not followed (check sharkfin.url)", domain.ErrNotificationRejected, status)
	}
	return fmt.Errorf("sharkfin: %w: %s", domain.ErrNotificationRejected, status)
}

// sendError says why a request got no answer. The error of the HTTP client is
// not wrapped: it holds the URL, and often an address.
func sendError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("sharkfin: %w", ctx.Err())
	}
	var (
		timeout   net.Error
		dns       *net.DNSError
		verify    *tls.CertificateVerificationError
		record    tls.RecordHeaderError
		operation *net.OpError
	)
	switch {
	case errors.Is(err, errClientCert):
		return errors.New("sharkfin: the client certificate cannot be read (check sharkfin.client_cert and sharkfin.client_key)")
	case errors.As(err, &verify):
		return errors.New("sharkfin: the server's certificate is not trusted (check sharkfin.ca_cert)")
	case errors.As(err, &record):
		return errors.New("sharkfin: the server does not speak TLS (check sharkfin.url)")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("sharkfin: the server did not answer in time")
	case errors.As(err, &dns):
		return errors.New("sharkfin: the server's name cannot be resolved")
	case errors.As(err, &operation) && operation.Op == "remote error":
		return errors.New("sharkfin: the server refused the TLS connection (check sharkfin.client_cert)")
	}
	return errors.New("sharkfin: the server cannot be reached")
}

// format is the message: "**Title** - Message", and the link.
func (n *Notifier) format(note domain.Notification) string {
	var parts []string
	if t := plain(note.Title); t != "" {
		parts = append(parts, "**"+t+"**")
	}
	if m := plain(note.Message); m != "" {
		parts = append(parts, m)
	}
	out := strings.Join(parts, " - ")
	if n.scopeURL != "" {
		out += "\n\n" + n.scopeURL
	}
	return out
}

// oneLine is s as valid UTF-8 on one line, without control characters.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// plain is s on one line, with what Markdown would take for a format, a link
// or HTML escaped: the name of a file can hold anything.
func plain(s string) string {
	runes := []rune(oneLine(s))
	word := func(i int) bool {
		return i >= 0 && i < len(runes) && (unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]))
	}
	var b strings.Builder
	for i, r := range runes {
		// A "_" inside a word is no format, and stays readable.
		if strings.ContainsRune("\\`*[]<>~", r) || (r == '_' && (!word(i-1) || !word(i+1))) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
