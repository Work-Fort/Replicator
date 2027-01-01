// SPDX-License-Identifier: Apache-2.0

// Package cadlive runs the SolidCraft web editor for a live design: a Go caller
// models step by step, and a browser page shows each step as it happens.
//
// The page is the unmodified upstream build plus the small host page in host/,
// in one document without an inner frame. A Session serves both and sends the
// page typed commands over a WebSocket; the page runs them one by one against
// window.solidcraft and answers each.
//
// A Session's handler is the viewer's side only. It has no route that takes a
// command: commands come from Go, through Do and its siblings. Whatever the
// page sends is untrusted, because anyone who may see the preview can open the
// socket. It can answer the step that is waiting and nothing else.
//
// This is the proof of the editor and its adapter. One page at a time, no
// state kept across reloads, and no control listener yet.
package cadlive

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed host
var hostFiles embed.FS

const (
	// maxDocument is the editor's own limit on an imported design.
	maxDocument = 16 << 20
	// maxMessage allows for a design's text escaped as a JSON string.
	maxMessage = 2*maxDocument + 1<<20
	// maxViolations bounds what a page can make a Session keep.
	maxViolations = 100
	writeTimeout  = 10 * time.Second
)

var (
	// ErrNoPage means no page is connected and ready, or that it went away.
	ErrNoPage = errors.New("no editor page is connected")
	// ErrRefused means the page or the editor refused the step.
	ErrRefused = errors.New("the editor refused the step")
)

// Ready is what the page reports once the editor runs.
type Ready struct {
	Version             string `json:"version"`
	CrossOriginIsolated bool   `json:"cross_origin_isolated"`
	SharedArrayBuffer   bool   `json:"shared_array_buffer"`
}

// Violation is something the page's content security policy blocked.
type Violation struct {
	Directive string `json:"directive"`
	Blocked   string `json:"blocked"`
}

// Document is a design as the editor exports it. Text is the design's JSON.
type Document struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Body is a solid of the design, as the editor measures it.
type Body struct {
	Name   string  `json:"name"`
	Volume float64 `json:"volume_mm3"`
	Faces  int     `json:"faces"`
	Closed bool    `json:"closed"`
}

// Feature is an entry of the design's timeline.
type Feature struct {
	Name  string  `json:"name"`
	Type  string  `json:"type"`
	Error *string `json:"error"`
}

// Design is the state of the open design.
type Design struct {
	Name     string    `json:"name"`
	Bodies   []Body    `json:"bodies"`
	Timeline []Feature `json:"timeline"`
}

// message is anything the page sends.
type message struct {
	Type string `json:"type"`
	Ready
	Violation
	Seq    uint64          `json:"seq"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// page is one connected browser page.
type page struct {
	conn    *websocket.Conn
	ready   chan struct{} // Closed once the editor runs.
	gone    chan struct{} // Closed once the page is no longer served.
	results chan message
	info    Ready
	failure string
	reason  error // Why the page went away. Set before gone is closed.
}

// lost is the error for a page that went away.
func (p *page) lost() error { return fmt.Errorf("%w: %w", ErrNoPage, p.reason) }

// Session is one live design.
type Session struct {
	handler  http.Handler
	upgrader websocket.Upgrader

	// step is held for the length of a step: they run one at a time.
	step sync.Mutex
	seq  uint64

	mu         sync.Mutex
	page       *page
	last       *page         // The page before, once it is gone.
	connected  chan struct{} // Closed when page is set, renewed when it goes.
	violations []Violation
}

// NewSession returns a session that serves the editor from upstream, which is
// a *Bundle outside tests.
func NewSession(upstream http.Handler) *Session {
	s := &Session{connected: make(chan struct{})}
	host, err := fs.Sub(hostFiles, "host")
	if err != nil {
		panic(err) // The name is a constant of this package.
	}
	files := http.StripPrefix("/cadlive/", http.FileServerFS(host))
	mux := http.NewServeMux()
	mux.Handle("GET /cadlive/adapter.js", files)
	mux.Handle("GET /cadlive/host.css", files)
	mux.HandleFunc("GET /cadlive/session", s.servePage)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, host, "index.html")
	})
	mux.Handle("GET /", upstream)
	s.handler = mux
	return s
}

func (s *Session) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

func (s *Session) servePage(w http.ResponseWriter, r *http.Request) {
	p := &page{ready: make(chan struct{}), gone: make(chan struct{}), results: make(chan message, 16)}
	s.mu.Lock()
	if s.page != nil {
		s.mu.Unlock()
		http.Error(w, "another page already shows this design", http.StatusConflict)
		return
	}
	s.page = p
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.page, s.last = nil, p
		select {
		case <-s.connected:
			s.connected = make(chan struct{})
		default: // The upgrade failed: nobody was told of this page.
		}
		s.mu.Unlock()
		close(p.gone)
	}()

	// The upgrader refuses a page of another origin.
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		p.reason = err
		return // Upgrade has answered.
	}
	defer func() { _ = conn.Close() }()
	conn.SetReadLimit(maxMessage)
	s.mu.Lock()
	p.conn = conn
	close(s.connected)
	s.mu.Unlock()

	for {
		var m message
		if err := conn.ReadJSON(&m); err != nil {
			p.reason = err
			return
		}
		if !s.receive(p, m) {
			p.reason = fmt.Errorf("it sent an unexpected %q message", m.Type)
			return
		}
	}
}

// receive takes one message and reports whether the page may go on.
func (s *Session) receive(p *page, m message) bool {
	started := false
	select {
	case <-p.ready:
		started = true
	default:
	}
	switch m.Type {
	case "ready", "failed":
		if started {
			return false
		}
		p.info = m.Ready
		if m.Type == "failed" {
			p.failure = m.Error
			if p.failure == "" {
				p.failure = "no reason given"
			}
		}
		close(p.ready)
	case "csp":
		s.mu.Lock()
		if len(s.violations) < maxViolations {
			s.violations = append(s.violations, m.Violation)
		}
		s.mu.Unlock()
	case "result":
		// Only the waiting step takes a result, and it checks the number. Late
		// answers wait for the next step to pass over them; a page that sends
		// more than a few of those is not answering steps.
		select {
		case p.results <- m:
		default:
			return false
		}
	default:
		return false
	}
	return true
}

// Violations returns what the content security policy blocked so far.
func (s *Session) Violations() []Violation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Violation(nil), s.violations...)
}

// WaitReady waits until a page is connected and its editor runs.
func (s *Session) WaitReady(ctx context.Context) (Ready, error) {
	s.mu.Lock()
	connected := s.connected
	s.mu.Unlock()
	select {
	case <-connected:
	case <-ctx.Done():
		return Ready{}, fmt.Errorf("%w: %w", ErrNoPage, ctx.Err())
	}
	p, err := s.current()
	if err != nil {
		return Ready{}, err
	}
	select {
	case <-p.ready:
		if p.failure != "" {
			return Ready{}, fmt.Errorf("the editor did not start: %s", p.failure)
		}
		return p.info, nil
	case <-p.gone:
		return Ready{}, p.lost()
	case <-ctx.Done():
		return Ready{}, fmt.Errorf("the editor is not ready: %w", ctx.Err())
	}
}

func (s *Session) current() (*page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.page == nil && s.last != nil {
		return nil, s.last.lost()
	}
	if s.page == nil || s.page.conn == nil {
		return nil, ErrNoPage
	}
	return s.page, nil
}

// Do runs one command and returns the editor's reply once it is done, which
// with the agent's cursor shown is after the animation. An error that is not
// ErrRefused leaves open whether the editor still ran the step.
func (s *Session) Do(ctx context.Context, c Command) (json.RawMessage, error) {
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", c.op(), err)
	}
	return s.run(ctx, c.op(), c)
}

// Inspect measures the open design.
func (s *Session) Inspect(ctx context.Context) (Design, error) {
	var d Design
	return d, s.runInto(ctx, "inspect", struct{}{}, &d)
}

// Export returns the open design.
func (s *Session) Export(ctx context.Context) (Document, error) {
	var d Document
	if err := s.runInto(ctx, "export", struct{}{}, &d); err != nil {
		return Document{}, err
	}
	return d, d.validate()
}

// Import replaces the open design with d, timeline included.
func (s *Session) Import(ctx context.Context, d Document) error {
	if err := d.validate(); err != nil {
		return err
	}
	var reply struct {
		Errors int `json:"errors"`
	}
	if err := s.runInto(ctx, "import", d, &reply); err != nil {
		return err
	}
	if reply.Errors != 0 {
		return fmt.Errorf("the imported design has %d failing features", reply.Errors)
	}
	return nil
}

func (d Document) validate() error {
	if err := label("name", d.Name); err != nil {
		return fmt.Errorf("design: %w", err)
	}
	if len(d.Text) > maxDocument {
		return errors.New("design: larger than 16 MiB")
	}
	var head struct {
		Format string `json:"format"`
	}
	if err := json.Unmarshal([]byte(d.Text), &head); err != nil {
		return fmt.Errorf("design: %w", err)
	}
	if !strings.HasPrefix(head.Format, "solidcraft/") {
		return fmt.Errorf("design: unknown format %q", head.Format)
	}
	return nil
}

func (s *Session) runInto(ctx context.Context, op string, args, reply any) error {
	raw, err := s.run(ctx, op, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, reply); err != nil {
		return fmt.Errorf("%s: unexpected reply: %w", op, err)
	}
	return nil
}

func (s *Session) run(ctx context.Context, op string, args any) (json.RawMessage, error) {
	s.step.Lock()
	defer s.step.Unlock()
	p, err := s.current()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	select {
	case <-p.ready:
	default:
		return nil, fmt.Errorf("%s: %w", op, ErrNoPage)
	}
	if p.failure != "" {
		return nil, fmt.Errorf("%s: the editor did not start: %s", op, p.failure)
	}

	s.seq++
	step := struct {
		Seq  uint64 `json:"seq"`
		Op   string `json:"op"`
		Args any    `json:"args"`
	}{s.seq, op, args}
	if err := p.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if err := p.conn.WriteJSON(step); err != nil {
		return nil, fmt.Errorf("%s: %w: %w", op, ErrNoPage, err)
	}
	for {
		select {
		case m := <-p.results:
			if m.Seq != step.Seq {
				continue // The late answer to a step that was given up.
			}
			if !m.OK {
				return nil, fmt.Errorf("%s: %w: %s", op, ErrRefused, m.Error)
			}
			return m.Result, nil
		case <-p.gone:
			return nil, fmt.Errorf("%s: %w", op, p.lost())
		case <-ctx.Done():
			return nil, fmt.Errorf("%s: %w", op, ctx.Err())
		}
	}
}
