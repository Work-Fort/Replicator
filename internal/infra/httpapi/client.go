package httpapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// ErrUnreachable: the daemon did not answer at all (it is not running, or
// the URL is wrong).
var ErrUnreachable = errors.New("the replicator daemon is not reachable")

// Client talks to a daemon's REST API, on this machine or another. The
// admin commands use it instead of a printer connection of
// their own.
type Client struct {
	base string
	http *http.Client
	// printerID is the printer whose records are asked for (ForPrinter).
	printerID string
}

// NewClient returns a client for the daemon at base, e.g.
// "http://127.0.0.1:3266".
func NewClient(base string) *Client {
	// No overall timeout: the status request is a long poll, bounded by its
	// context.
	return &Client{base: base, http: &http.Client{}}
}

// WithTLS has the client use t for the connections to an https daemon, and returns it. It
// comes before WithToken.
func (c *Client) WithTLS(t *tls.Config) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = t
	c.http.Transport = transport
	return c
}

// WithToken makes the client send token with every request to the daemon,
// and returns it. "" sends none.
func (c *Client) WithToken(token string) *Client {
	if base, err := url.Parse(c.base); err == nil && token != "" {
		next := c.http.Transport
		if next == nil {
			next = http.DefaultTransport
		}
		c.http.Transport = bearer{token: token, scheme: base.Scheme, host: base.Host, next: next}
	}
	return c
}

// bearer adds the token to the requests to the daemon, and not to those a
// redirect sends elsewhere.
type bearer struct {
	token, scheme, host string
	next                http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme == b.scheme && r.URL.Host == b.host {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(r)
}

// BaseURL is the daemon's address.
func (c *Client) BaseURL() string { return c.base }

// apiError reads an error response.
func apiError(status int, body []byte) *APIError {
	var p struct {
		Type   string `json:"type"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(body, &p)
	kind := strings.TrimPrefix(p.Type, errorTypePrefix)
	if p.Code != "" {
		kind = p.Code // the contract's own word for it (common.v1.Problem)
	}
	return &APIError{Status: status, Kind: kind, Detail: p.Detail}
}

func (c *Client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

// do sends one JSON request and decodes the answer into out (if not nil).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	_, err := c.send(ctx, method, path, query, in, out)
	return err
}

// send is do, and returns the status of an answer that is no error, too.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, in, out any) (int, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reqBody io.Reader
	if in != nil {
		var b []byte
		var err error
		if m, ok := in.(proto.Message); ok {
			b, err = protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
		} else {
			b, err = json.Marshal(in)
		}
		if err != nil {
			return 0, fmt.Errorf("daemon: encoding the request of %s: %w", path, err)
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
	default:
		return 0, apiError(resp.StatusCode, body)
	}
	if out == nil {
		return resp.StatusCode, nil
	}
	if m, ok := out.(proto.Message); ok {
		err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, m)
	} else {
		err = json.Unmarshal(body, out)
	}
	if err != nil {
		return 0, fmt.Errorf("daemon: decoding the response of %s: %w", path, err)
	}
	return resp.StatusCode, nil
}

// Info asks the daemon what it is.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var out Info
	if err := c.get(ctx, "/v1/info", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Health reports whether the daemon's health check passes.
func (c *Client) Health(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/health", nil)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK, nil
}

// Status reads the status feed: at once with after 0, else once the
// reading's Seq differs from after or wait has passed.
func (c *Client) Status(ctx context.Context, after uint64, wait time.Duration) (service.StatusUpdate, error) {
	q := url.Values{}
	if after != 0 {
		q.Set("after", strconv.FormatUint(after, 10))
		q.Set("wait", strconv.Itoa(int(min(wait, MaxLongPoll)/time.Second)))
	}
	var out StatusReading
	if err := c.get(ctx, "/v1/status", q, &out); err != nil {
		return service.StatusUpdate{}, err
	}
	return out.toDomain(), nil
}

// ListFiles lists the printer's files through the daemon. It implements
// domain.FileLister.
func (c *Client) ListFiles(ctx context.Context, p domain.FileListParams) (*domain.FileList, error) {
	q := url.Values{}
	if p.Storage == domain.StorageUDisk {
		q.Set("storage", "usb")
	}
	if p.Offset > 0 {
		q.Set("offset", strconv.Itoa(p.Offset))
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	var out FileList
	if err := c.get(ctx, "/v1/files", q, &out); err != nil {
		return nil, err
	}
	return out.toDomain(), nil
}

// followRetry is the pause before the status feed is asked again after the
// daemon did not answer.
const followRetry = time.Second

// Follower follows the daemon's status feed with a long poll. It implements
// domain.StatusFollower, so the wait logic runs on it as it would on a
// printer connection.
type Follower struct {
	c *Client

	mu      sync.Mutex
	reading service.StatusUpdate
	err     error // the last request failed with it; nil while the daemon answers
	nudge   chan struct{}
	done    chan struct{}
}

// Follow starts following the feed from first (a reading already taken)
// until ctx is done.
func (c *Client) Follow(ctx context.Context, first service.StatusUpdate) *Follower {
	f := &Follower{c: c, reading: first, nudge: make(chan struct{}, 1), done: make(chan struct{})}
	go f.run(ctx)
	return f
}

func (f *Follower) run(ctx context.Context) {
	defer close(f.done)
	for ctx.Err() == nil {
		f.mu.Lock()
		after := f.reading.Seq
		f.mu.Unlock()
		u, err := f.c.Status(ctx, after, MaxLongPoll)
		if ctx.Err() != nil {
			return
		}
		f.mu.Lock()
		f.err = err
		if err == nil {
			f.reading = u
		}
		f.mu.Unlock()
		select {
		case f.nudge <- struct{}{}:
		default:
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(followRetry):
			}
		}
	}
}

// Nudge is signalled whenever a new reading arrived.
func (f *Follower) Nudge() <-chan struct{} { return f.nudge }

// Reading returns the latest reading.
func (f *Follower) Reading() service.StatusUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reading
}

// Connected reports whether the daemon answers and its printer connection
// is up.
func (f *Follower) Connected(context.Context) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err == nil && f.reading.Link.Up()
}

// LatestStatus returns the latest status of the live connection, or nil
// while there is none: a status from before a lost connection decides
// nothing.
func (f *Follower) LatestStatus(context.Context) *domain.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil || !f.reading.Link.Up() {
		return nil
	}
	return f.reading.Status
}
