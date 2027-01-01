// SPDX-License-Identifier: Apache-2.0

// Package cadpage shows live CAD designs in browsers. It serves the unmodified
// SolidCraft web editor with the small host page in host/, in one document without
// an inner frame, and sends the pages typed commands over a WebSocket. It implements
// domain.CADPages.
//
// Every design has a listener of its own, which Pylon is told of as the preview
// target of that design and no other. So nothing in a request says which design is
// meant, and nothing that a viewer writes there can lead to another one.
//
// This is the viewers' side only. There is no route here that takes a command, and no
// way to one: commands come from Go, through Run. Whatever a page sends is untrusted,
// because Pylon removes the credentials of a request and anyone who may see the
// preview can open the socket.
package cadpage

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Work-Fort/Replicator/internal/domain"
)

//go:embed host
var hostFiles embed.FS

const (
	// maxMessage allows for a design's text escaped as a JSON string.
	maxMessage   = 2*domain.MaxCADDocument + 1<<20
	writeTimeout = 10 * time.Second
	// pageTimeout bounds how long a page may take for one thing. An orbit takes up
	// to 30 s.
	pageTimeout = time.Minute
	pingEvery   = 20 * time.Second
	idleTimeout = 60 * time.Second
	// backlog is how many steps a page may be behind. One that is further behind is
	// sent away, and comes back with the newest design.
	backlog = 64
	// maxTickets bounds the tickets that were asked for and not used.
	maxTickets = 256
)

// The close codes of a page's socket, as in host/adapter.js. A page that gets
// closeEnded stays closed, and one that gets closeReload loads again. After any other
// it connects again, and gets the design as it is then.
const (
	closeEnded  = 4410
	closeReload = 4411
)

// Config is what a Stage works with.
type Config struct {
	// Editor serves the files of the upstream build. It is a *Bundle outside tests.
	Editor http.Handler
	// Bind is the address the designs' listeners are bound to, and Host the one Pylon
	// reaches them at ("": Bind).
	Bind, Host string
	// FirstPort and LastPort are the ports to use. 0: any that is free.
	FirstPort, LastPort int
	// Logger defaults to discard.
	Logger *slog.Logger
}

// Stage implements domain.CADPages.
type Stage struct {
	cfg  Config
	host fs.FS

	mu      sync.Mutex
	designs map[string]*design
}

var _ domain.CADPages = (*Stage)(nil)

// New returns a stage without designs.
func New(cfg Config) *Stage {
	if cfg.Host == "" {
		cfg.Host = cfg.Bind
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	host, err := fs.Sub(hostFiles, "host")
	if err != nil {
		panic(err) // The name is a constant of this package.
	}
	return &Stage{cfg: cfg, host: host, designs: map[string]*design{}}
}

// design is the viewers' side of one design.
type design struct {
	id     string
	log    *slog.Logger
	server *http.Server
	// ctx ends when the design is closed.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	state   domain.CADState
	pages   []*page // by age
	tickets map[string]bool
	invite  string // the token of the page that a person may edit, "" for none
}

// job is one thing for a page to do, after those before it.
type job struct {
	// base is the state the page has to be in first.
	base domain.CADState
	// command is nil to do no more than that.
	command domain.CADCommand
	// answer gets the outcome, if it is not nil. It has room for it.
	answer chan<- outcome
}

type outcome struct {
	page     *page
	document domain.CADDocument
	result   json.RawMessage
	err      error
}

// message is anything a page sends.
type message struct {
	Type     string              `json:"type"`
	Visible  bool                `json:"visible"`
	Token    string              `json:"token"`
	Seq      uint64              `json:"seq"`
	OK       bool                `json:"ok"`
	Result   json.RawMessage     `json:"result"`
	Document *domain.CADDocument `json:"document"`
	Error    string              `json:"error"`
	// The policy that blocked something, for the log.
	Directive string `json:"directive"`
}

// page is one connected browser page.
type page struct {
	conn    *websocket.Conn
	jobs    chan job
	results chan message
	gone    chan struct{} // closed once the page is no longer served
	end     sync.Once
	seq     uint64 // of the worker

	// at is the state the page is in, if known is set. Both are the worker's.
	at    domain.CADState
	known bool

	// The rest is guarded by design.mu.
	ready, visible, editing bool
	// left is set once the page takes no more jobs.
	left bool
}

// leave ends the connection. Only the first reason counts.
func (p *page) leave(code int, reason string) {
	p.end.Do(func() {
		_ = p.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
		_ = p.conn.Close()
		close(p.gone)
	})
}

// Open implements domain.CADPages.
func (s *Stage) Open(ctx context.Context, id string, state domain.CADState, port int, taken []int) (domain.CADAddress, error) {
	if err := state.Document.Check(); err != nil {
		return domain.CADAddress{}, err
	}
	ln, err := s.listen(ctx, port, taken)
	if err != nil {
		return domain.CADAddress{}, err
	}
	at := domain.CADAddress{Host: s.cfg.Host}
	if tcp, ok := ln.Addr().(*net.TCPAddr); ok {
		at.Port = tcp.Port
	}
	d := &design{id: id, log: s.cfg.Logger.With("design", id), state: state, tickets: map[string]bool{}}
	d.ctx, d.cancel = context.WithCancel(context.WithoutCancel(ctx))
	d.server = &http.Server{Handler: s.handler(d, at), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.designs[id] != nil {
		d.cancel()
		return domain.CADAddress{}, errors.Join(fmt.Errorf("design %s is already open", id), ln.Close())
	}
	s.designs[id] = d
	go func() {
		if err := d.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.log.Error("the listener of a live design failed", "error", err)
		}
	}()
	return at, nil
}

func (s *Stage) listen(ctx context.Context, want int, taken []int) (net.Listener, error) {
	var lc net.ListenConfig
	at := func(port int) (net.Listener, error) {
		return lc.Listen(ctx, "tcp", net.JoinHostPort(s.cfg.Bind, strconv.Itoa(port)))
	}
	if inRange := s.cfg.FirstPort == 0 || want >= s.cfg.FirstPort && want <= s.cfg.LastPort; want != 0 && inRange {
		if ln, err := at(want); err == nil {
			return ln, nil
		}
	}
	err := errors.New("all are taken")
	if s.cfg.FirstPort != 0 {
		for port := s.cfg.FirstPort; port <= s.cfg.LastPort; port++ {
			if slices.Contains(taken, port) {
				continue
			}
			var ln net.Listener
			if ln, err = at(port); err == nil {
				return ln, nil
			}
		}
		return nil, fmt.Errorf("no port is free for the live design: %w", err)
	}
	// Each one that is taken is held until another is found.
	var held []net.Listener
	defer func() {
		for _, ln := range held {
			_ = ln.Close()
		}
	}()
	for range len(taken) + 1 {
		ln, err := at(0)
		if err != nil {
			return nil, err
		}
		if tcp, ok := ln.Addr().(*net.TCPAddr); !ok || !slices.Contains(taken, tcp.Port) {
			return ln, nil
		}
		held = append(held, ln)
	}
	return nil, err
}

// Close implements domain.CADPages.
func (s *Stage) Close(id string) {
	s.mu.Lock()
	d := s.designs[id]
	delete(s.designs, id)
	s.mu.Unlock()
	if d == nil {
		return
	}
	d.cancel()
	_ = d.server.Close() // not the pages' connections, which are no longer the server's
	d.mu.Lock()
	pages := d.pages
	d.pages = nil
	d.mu.Unlock()
	for _, p := range pages {
		p.leave(closeEnded, "ended")
	}
}

// CloseAll ends the connections, for a shutdown. The pages try to connect again.
func (s *Stage) CloseAll() {
	s.mu.Lock()
	designs := s.designs
	s.designs = map[string]*design{}
	s.mu.Unlock()
	for _, d := range designs {
		d.cancel()
		_ = d.server.Close()
		for _, p := range d.list(func(*page) bool { return true }) {
			p.leave(websocket.CloseGoingAway, "shutdown")
		}
	}
}

func (s *Stage) get(id string) *design {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.designs[id]
}

func (d *design) list(which func(*page) bool) []*page {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*page
	for _, p := range d.pages {
		if which(p) {
			out = append(out, p)
		}
	}
	return out
}

// watching are the pages that follow the design.
func watching(p *page) bool { return p.ready && !p.editing }

// Viewers implements domain.CADPages.
func (s *Stage) Viewers(id string) int {
	if d := s.get(id); d != nil {
		return len(d.list(func(p *page) bool { return p.ready }))
	}
	return 0
}

// Run implements domain.CADPages.
func (s *Stage) Run(ctx context.Context, id string, c domain.CADCommand, accept func(domain.CADDocument) error) (domain.CADDocument, json.RawMessage, error) {
	d := s.get(id)
	if d == nil {
		return domain.CADDocument{}, nil, domain.ErrCADNoViewer
	}
	// Every visible page shows the step. A hidden one would only hold it up, and gets the
	// design when it is seen again.
	pages := d.list(func(p *page) bool { return watching(p) && p.visible })
	d.mu.Lock()
	base := d.state
	d.mu.Unlock()
	answers, waiting := make(chan outcome, len(pages)), 0
	for _, p := range pages {
		if d.give(p, job{base: base, command: c, answer: answers}) {
			waiting++
		}
	}
	// One refusal counts only if no page can do it: a page's editor can have failed.
	err := error(domain.ErrCADNoViewer)
	for ; waiting > 0; waiting-- {
		select {
		case <-ctx.Done():
			return domain.CADDocument{}, nil, ctx.Err()
		case <-d.ctx.Done():
			return domain.CADDocument{}, nil, domain.ErrCADNoViewer
		case o := <-answers:
			if o.err != nil {
				if !errors.Is(o.err, errPageGone) && !errors.Is(o.err, errHidden) {
					err = o.err
				}
				continue
			}
			if bad := accept(o.document); bad != nil {
				d.log.Warn("a page of a live design answered a step with another design, and is sent away", "op", c.Op(), "error", bad)
				o.page.leave(websocket.ClosePolicyViolation, "bad_design")
				continue
			}
			return o.document, o.result, nil
		}
	}
	return domain.CADDocument{}, nil, err
}

// give queues a job, and reports whether it will be answered. A page that is too far
// behind is sent away.
func (d *design) give(p *page, j job) bool {
	d.mu.Lock()
	given, left := false, p.left
	if !left {
		select {
		case p.jobs <- j:
			given = true
		default:
		}
	}
	d.mu.Unlock()
	if !given && !left {
		p.leave(websocket.CloseTryAgainLater, "behind")
	}
	return given
}

// Settle implements domain.CADPages.
func (s *Stage) Settle(id string, state domain.CADState) {
	d := s.get(id)
	if d == nil {
		return
	}
	d.mu.Lock()
	d.state = state
	d.mu.Unlock()
	for _, p := range d.list(watching) {
		d.give(p, job{base: state})
	}
}

// Invite implements domain.CADPages.
func (s *Stage) Invite(id, token string) {
	d := s.get(id)
	if d == nil {
		return
	}
	s.Lock(id)
	d.mu.Lock()
	d.invite = token
	d.mu.Unlock()
}

// Lock implements domain.CADPages. The page that was edited connects again and gets
// the design: what was not saved is gone.
func (s *Stage) Lock(id string) {
	d := s.get(id)
	if d == nil {
		return
	}
	d.mu.Lock()
	d.invite = ""
	d.mu.Unlock()
	for _, p := range d.list(func(p *page) bool { return p.editing }) {
		p.leave(websocket.CloseServiceRestart, "locked")
	}
}

// Editing implements domain.CADPages.
func (s *Stage) Editing(id string) bool {
	d := s.get(id)
	return d != nil && len(d.list(func(p *page) bool { return p.editing })) > 0
}

// Edited implements domain.CADPages.
func (s *Stage) Edited(ctx context.Context, id string) (domain.CADDocument, error) {
	d := s.get(id)
	if d == nil {
		return domain.CADDocument{}, domain.ErrCADEnded
	}
	pages := d.list(func(p *page) bool { return p.editing })
	if len(pages) == 0 {
		return domain.CADDocument{}, domain.ErrCADNoEditor
	}
	answer := make(chan outcome, 1)
	if !d.give(pages[0], job{answer: answer}) {
		return domain.CADDocument{}, domain.ErrCADNoEditor
	}
	select {
	case <-ctx.Done():
		return domain.CADDocument{}, ctx.Err()
	case <-d.ctx.Done():
		return domain.CADDocument{}, domain.ErrCADEnded
	case o := <-answer:
		if errors.Is(o.err, errPageGone) || errors.Is(o.err, errHidden) {
			return domain.CADDocument{}, domain.ErrCADNoEditor
		}
		return o.document, o.err
	}
}

// handler is all that Pylon can reach of a design.
func (s *Stage) handler(d *design, at domain.CADAddress) http.Handler {
	files := http.StripPrefix("/cadlive/", http.FileServerFS(s.host))
	mux := http.NewServeMux()
	mux.Handle("GET /cadlive/adapter.js", files)
	mux.Handle("GET /cadlive/host.css", files)
	mux.HandleFunc("GET /cadlive/ticket", d.serveTicket)
	mux.HandleFunc("GET /cadlive/session", d.servePage)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, s.host, "index.html")
	})
	mux.Handle("GET /", s.cfg.Editor)
	own := net.JoinHostPort(at.Host, strconv.Itoa(at.Port))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Pylon asks for the address it was given. A page that had its own name point
		// here (DNS rebinding) would ask for that name.
		if !strings.EqualFold(r.Host, own) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// serveTicket gives a page what it needs to open its socket. The origin of a socket
// is that of the preview, which is not known here. But a page of another origin cannot
// read this answer, and so cannot open one.
func (d *design) serveTicket(w http.ResponseWriter, _ *http.Request) {
	ticket := rand.Text()
	d.mu.Lock()
	if len(d.tickets) >= maxTickets {
		clear(d.tickets)
	}
	d.tickets[ticket] = true
	d.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(map[string]string{"ticket": ticket})
}

var upgrader = websocket.Upgrader{
	HandshakeTimeout: writeTimeout,
	CheckOrigin:      func(*http.Request) bool { return true }, // the ticket does
}

func (d *design) servePage(w http.ResponseWriter, r *http.Request) {
	ticket := r.URL.Query().Get("ticket")
	d.mu.Lock()
	known := d.tickets[ticket]
	delete(d.tickets, ticket)
	d.mu.Unlock()
	if !known {
		http.Error(w, "the ticket is not valid", http.StatusForbidden)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade has answered.
	}
	p := &page{conn: conn, jobs: make(chan job, backlog), results: make(chan message, 4), gone: make(chan struct{}), visible: true}
	d.mu.Lock()
	ended := d.ctx.Err() != nil
	if !ended {
		d.pages = append(d.pages, p)
	}
	d.mu.Unlock()
	if ended {
		p.leave(closeEnded, "ended")
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.work(p)
	}()
	conn.SetReadLimit(maxMessage)
	alive := func(string) error { return conn.SetReadDeadline(time.Now().Add(idleTimeout)) }
	conn.SetPongHandler(alive)
	for {
		_ = alive("")
		var m message
		if err := conn.ReadJSON(&m); err != nil {
			break
		}
		if !d.receive(p, m) {
			p.leave(websocket.ClosePolicyViolation, "bad_message")
			break
		}
	}
	p.leave(websocket.CloseNormalClosure, "")
	d.mu.Lock()
	p.left = true
	for i, other := range d.pages {
		if other == p {
			d.pages = append(d.pages[:i:i], d.pages[i+1:]...)
			break
		}
	}
	d.mu.Unlock()
	<-done
	// Somebody can still wait for the jobs that the worker did not come to.
	for len(p.jobs) > 0 {
		if j := <-p.jobs; j.answer != nil {
			j.answer <- outcome{page: p, err: errPageGone}
		}
	}
}

// receive takes one message and reports whether the page may go on.
func (d *design) receive(p *page, m message) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch m.Type {
	case "ready":
		if p.ready {
			return false
		}
		p.ready = true
		p.jobs <- job{base: d.state} // the first one: there is room
	case "failed":
		d.log.Warn("the editor did not start in a page of a live design", "reason", clip(m.Error))
		return false
	case "csp":
		d.log.Warn("the content security policy of a preview blocked something", "directive", clip(m.Directive))
	case "visible":
		if back := m.Visible && !p.visible; back && p.ready && !p.editing {
			select {
			case p.jobs <- job{base: d.state}: // what it missed
			default:
				return false
			}
		}
		p.visible = m.Visible
	case "claim":
		if !p.ready || p.editing || d.invite == "" || subtle.ConstantTimeCompare([]byte(m.Token), []byte(d.invite)) != 1 {
			return false
		}
		d.invite, p.editing = "", true
		select {
		case p.jobs <- job{base: d.state, command: unlock{}}:
		default:
			return false
		}
	case "result":
		// Only the waiting step takes a result, and it checks the number.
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

func clip(s string) string { return fmt.Sprintf("%.200q", s) }

// unlock lets the viewer of a page edit the design there.
type unlock struct{ domain.CADFinishSketch }

// work does the jobs of a page, one after the other.
func (d *design) work(p *page) {
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-p.gone:
			return
		case <-ping.C:
			_ = p.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
		case j := <-p.jobs:
			o := d.do(p, j)
			if j.answer != nil {
				j.answer <- o
			}
			if o.err != nil && !errors.Is(o.err, domain.ErrCADRefused) && !errors.Is(o.err, errHidden) {
				p.leave(closeReload, "failed")
			}
		}
	}
}

func (d *design) do(p *page, j job) outcome {
	out := outcome{page: p}
	if !d.canDraw(p) {
		p.known, out.err = false, errHidden
		return out
	}
	if j.base.Document.Text != "" && !(p.known && p.at.Same(j.base)) {
		p.known = false
		_, _, err := d.ask(p, "restore", struct {
			domain.CADDocument
			domain.CADResume
		}{j.base.Document, j.base.Resume})
		if errors.Is(err, errHidden) {
			out.err = err
			return out
		}
		if err != nil {
			// A refusal here is a page that cannot show the design at all.
			d.log.Warn("a page of a live design could not open the design", "error", err)
			out.err = errPageGone
			return out
		}
		// Whether it really did shows in the next step, whose outcome is checked.
		p.at, p.known = j.base, true
	}
	switch c := j.command.(type) {
	case nil:
		if j.answer == nil {
			return out
		}
		out.document, _, out.err = d.ask(p, "export", struct{}{})
	case unlock:
		p.known = false
		_, _, out.err = d.ask(p, "unlock", struct{}{})
	default:
		p.known = false // until the step is done
		if out.document, out.result, out.err = d.ask(p, c.Op(), c); out.err == nil {
			p.at, p.known = j.base.After(c, out.document), true
		}
	}
	return out
}

var (
	errPageGone = errors.New("the page is gone")
	// errHidden: a hidden page draws nothing, and the editor works only as it draws.
	// Such a page gets the design when it is seen again.
	errHidden = errors.New("the page is hidden")
)

func (d *design) canDraw(p *page) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return p.visible
}

// ask has the page run one operation, and waits for its answer. Every answer comes
// with the design as it is then.
func (d *design) ask(p *page, op string, args any) (domain.CADDocument, json.RawMessage, error) {
	p.seq++
	step := struct {
		Seq  uint64 `json:"seq"`
		Op   string `json:"op"`
		Args any    `json:"args"`
	}{p.seq, op, args}
	_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := p.conn.WriteJSON(step); err != nil {
		return domain.CADDocument{}, nil, errPageGone
	}
	timeout := time.NewTimer(pageTimeout)
	defer timeout.Stop()
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	look := time.NewTicker(time.Second)
	defer look.Stop()
	for {
		select {
		case m := <-p.results:
			switch {
			case m.Seq != step.Seq:
				continue
			case !m.OK:
				return domain.CADDocument{}, nil, domain.CADRefusal(m.Error)
			case m.Document == nil:
				return domain.CADDocument{}, nil, errPageGone
			}
			return *m.Document, m.Result, nil
		case <-ping.C:
			_ = p.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
		case <-look.C:
			if !d.canDraw(p) {
				return domain.CADDocument{}, nil, errHidden
			}
		case <-p.gone:
			return domain.CADDocument{}, nil, errPageGone
		case <-timeout.C:
			return domain.CADDocument{}, nil, errPageGone
		}
	}
}
