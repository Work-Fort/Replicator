// SPDX-License-Identifier: Apache-2.0

package cadpage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

var empty = domain.CADState{Document: domain.EmptyCADDocument("Part")}

// open opens a design and returns its address.
func open(t *testing.T, s *Stage, id string) string {
	t.Helper()
	at, err := s.Open(t.Context(), id, empty, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(id) })
	return net.JoinHostPort(at.Host, strconv.Itoa(at.Port))
}

func newStage() *Stage { return New(Config{Editor: http.NotFoundHandler(), Bind: "127.0.0.1"}) }

func request(t *testing.T, method, url, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func ticket(t *testing.T, address string) string {
	t.Helper()
	var got struct{ Ticket string }
	if _, body := request(t, http.MethodGet, "http://"+address+"/cadlive/ticket", ""); json.Unmarshal([]byte(body), &got) != nil || got.Ticket == "" {
		t.Fatalf("no ticket: %s", body)
	}
	return got.Ticket
}

// fakePage is a page that does what it is told, as the host page would.
type fakePage struct {
	t    *testing.T
	conn *websocket.Conn
}

func dial(t *testing.T, address, ticket string) (*fakePage, int) {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws://"+address+"/cadlive/session?ticket="+ticket,
		http.Header{"Origin": {"https://preview.example"}})
	if resp == nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err != nil {
		return nil, resp.StatusCode
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &fakePage{t, conn}, resp.StatusCode
}

func (p *fakePage) send(message any) {
	p.t.Helper()
	if err := p.conn.WriteJSON(message); err != nil {
		p.t.Fatal(err)
	}
}

type step struct {
	Seq  int
	Op   string
	Args struct{ Text string }
}

func (p *fakePage) next() step {
	p.t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var s step
	if err := p.conn.ReadJSON(&s); err != nil {
		p.t.Fatal(err)
	}
	return s
}

func (p *fakePage) want(op string) step {
	p.t.Helper()
	s := p.next()
	if s.Op != op {
		p.t.Fatalf("the page was told to %s, want %s", s.Op, op)
	}
	return s
}

func (p *fakePage) done(s step, doc domain.CADDocument) {
	p.t.Helper()
	p.send(map[string]any{"type": "result", "seq": s.Seq, "ok": true, "result": "done", "document": doc})
}

// closed returns the code that the connection is closed with.
func (p *fakePage) closed() int {
	p.t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := p.conn.ReadMessage()
		var c *websocket.CloseError
		var late net.Error
		switch {
		case err == nil:
			continue
		case errors.As(err, &c):
			return c.Code
		case errors.As(err, &late) && late.Timeout():
			p.t.Fatal("the page is still connected")
		}
		return 0
	}
}

// join is a page that shows the empty design.
func join(t *testing.T, s *Stage, id, address string) *fakePage {
	t.Helper()
	p, status := dial(t, address, ticket(t, address))
	if p == nil {
		t.Fatalf("the page was refused: %d", status)
	}
	p.send(map[string]any{"type": "ready"})
	p.done(p.want("restore"), empty.Document)
	return p
}

type answer struct {
	doc    domain.CADDocument
	result json.RawMessage
	err    error
}

func run(ctx context.Context, s *Stage, id string, c domain.CADCommand, accept func(domain.CADDocument) error) chan answer {
	out := make(chan answer, 1)
	go func() {
		doc, result, err := s.Run(ctx, id, c, accept)
		out <- answer{doc, result, err}
	}()
	return out
}

func anything(domain.CADDocument) error { return nil }

func TestStageRunsAStepInEveryPage(t *testing.T) {
	s, ctx := newStage(), testContext(t)
	address := open(t, s, "a")
	if _, _, err := s.Run(ctx, "a", domain.CADFinishSketch{}, anything); !errors.Is(err, domain.ErrCADNoViewer) {
		t.Fatalf("a step without a page: %v, want ErrCADNoViewer", err)
	}
	one, two := join(t, s, "a", address), join(t, s, "a", address)
	if n := s.Viewers("a"); n != 2 {
		t.Errorf("%d viewers, want 2", n)
	}

	next := domain.EmptyCADDocument("Next")
	got := run(ctx, s, "a", domain.CADCircle{Center: [2]float64{1, 2}, Radius: 3}, func(d domain.CADDocument) error {
		if d.Name != "Next" {
			return errors.New("not what the command does")
		}
		return nil
	})
	first, second := one.want("circle"), two.want("circle")
	// The first page answers with a design of its own: it is sent away, and the
	// other one's counts. An answer to another step is passed over.
	one.done(first, domain.EmptyCADDocument("Mine"))
	if code := one.closed(); code != websocket.ClosePolicyViolation {
		t.Errorf("the page with a design of its own: closed with %d", code)
	}
	two.send(map[string]any{"type": "result", "seq": 99, "ok": true, "document": domain.EmptyCADDocument("Mine")})
	two.done(second, next)
	if a := <-got; a.err != nil || a.doc != next || string(a.result) != `"done"` {
		t.Fatalf("Run = %+v", a)
	}

	// A page that already has the new state gets nothing more, one that comes later
	// opens it, and neither does the step again.
	s.Settle("a", empty.After(domain.CADCircle{}, next))
	late, _ := dial(t, address, ticket(t, address))
	late.send(map[string]any{"type": "ready"})
	restore := late.want("restore")
	if restore.Args.Text != next.Text {
		t.Errorf("the late page opens %s", restore.Args.Text)
	}
	late.done(restore, next)
	got = run(ctx, s, "a", domain.CADFinishSketch{}, anything)
	for _, p := range []*fakePage{two, late} {
		p.send(map[string]any{"type": "result", "seq": p.want("finish_sketch").Seq, "ok": false, "error": "no sketch\nis open"})
	}
	if a := <-got; !errors.Is(a.err, domain.ErrCADRefused) {
		t.Errorf("a refused step: %v", a.err)
	}
	// After a refusal nobody knows what the page shows.
	s.Settle("a", empty.After(domain.CADCircle{}, next))
	two.want("restore")
}

// A step that waits for its turn in a page ends with the page.
func TestStageAnswersWaitingStepsWhenThePageLeaves(t *testing.T) {
	s, ctx := newStage(), testContext(t)
	address := open(t, s, "a")
	// Whether the page's worker sees the waiting step or the end first is up to chance.
	for range 20 {
		p := join(t, s, "a", address)
		pages := s.get("a").list(watching)
		if len(pages) != 1 {
			t.Fatalf("%d pages, want 1", len(pages))
		}
		first := run(ctx, s, "a", domain.CADFinishSketch{}, anything)
		p.want("finish_sketch")
		second := run(ctx, s, "a", domain.CADFinishSketch{}, anything)
		for len(pages[0].jobs) == 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		_ = p.conn.Close()
		for _, got := range []chan answer{first, second} {
			if a := <-got; !errors.Is(a.err, domain.ErrCADNoViewer) {
				t.Fatalf("a step of a page that left: %v, want ErrCADNoViewer", a.err)
			}
		}
		for s.Viewers("a") != 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
	}
}

func TestStageLeavesHiddenPagesOut(t *testing.T) {
	s, ctx := newStage(), testContext(t)
	p := join(t, s, "a", open(t, s, "a"))
	p.send(map[string]any{"type": "visible", "visible": false})
	d := s.get("a")
	for len(d.list(func(p *page) bool { return p.visible })) != 0 {
		time.Sleep(time.Millisecond)
	}
	if _, _, err := s.Run(ctx, "a", domain.CADFinishSketch{}, anything); !errors.Is(err, domain.ErrCADNoViewer) {
		t.Errorf("a step with a hidden page only: %v, want ErrCADNoViewer", err)
	}
	// It gets what it missed when it is seen again, and never the step.
	next := domain.EmptyCADDocument("Next")
	s.Settle("a", domain.CADState{Document: next})
	p.send(map[string]any{"type": "visible", "visible": true})
	if got := p.want("restore"); got.Args.Text != next.Text {
		t.Errorf("the page that was hidden opens %s", got.Args.Text)
	}
}

func TestStageLetsOnePageBeEdited(t *testing.T) {
	s, ctx := newStage(), testContext(t)
	address := open(t, s, "a")
	p, other := join(t, s, "a", address), join(t, s, "a", address)
	if _, err := s.Edited(ctx, "a"); !errors.Is(err, domain.ErrCADNoEditor) {
		t.Errorf("Edited = %v, want ErrCADNoEditor", err)
	}
	s.Invite("a", "token")
	p.send(map[string]any{"type": "claim", "token": "token"})
	p.done(p.want("unlock"), empty.Document)
	if !s.Editing("a") {
		t.Error("nobody is editing")
	}
	// The token works once.
	other.send(map[string]any{"type": "claim", "token": "token"})
	if code := other.closed(); code != websocket.ClosePolicyViolation {
		t.Errorf("a used token: closed with %d", code)
	}
	// The edited page does not follow the design.
	s.Settle("a", domain.CADState{Document: domain.EmptyCADDocument("Other")})
	mine := domain.EmptyCADDocument("Mine")
	got := make(chan answer, 1)
	go func() {
		doc, err := s.Edited(ctx, "a")
		got <- answer{doc: doc, err: err}
	}()
	p.done(p.want("export"), mine)
	if a := <-got; a.err != nil || a.doc != mine {
		t.Errorf("Edited = %+v", a)
	}
	s.Lock("a")
	if code := p.closed(); code != websocket.CloseServiceRestart {
		t.Errorf("the locked page: closed with %d", code)
	}
}

func TestStageKeepsDesignsApart(t *testing.T) {
	s := newStage()
	a, b := open(t, s, "a"), open(t, s, "b")
	if _, status := dial(t, b, ticket(t, a)); status != http.StatusForbidden {
		t.Errorf("a ticket of another design: %d, want 403", status)
	}
	used := ticket(t, a)
	pa, _ := dial(t, a, used)
	if _, status := dial(t, a, used); status != http.StatusForbidden {
		t.Errorf("a used ticket: %d, want 403", status)
	}
	pb := join(t, s, "b", b)
	if status, _ := request(t, http.MethodGet, "http://"+a+"/", "rebound.example"); status != http.StatusForbidden {
		t.Errorf("another host name: %d, want 403", status)
	}

	s.Close("a")
	if code := pa.closed(); code != closeEnded {
		t.Errorf("the page of an ended design: closed with %d", code)
	}
	if conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", a); err == nil {
		_ = conn.Close()
		t.Error("an ended design still listens")
	}
	s.Settle("b", domain.CADState{Document: domain.EmptyCADDocument("B")})
	pb.want("restore")
}

// A viewer may open the socket, so what it sends must not act as a command.
func TestStageDropsAPageThatSendsAnythingElse(t *testing.T) {
	s := newStage()
	address := open(t, s, "a")
	for _, message := range []any{
		map[string]any{"type": "step", "seq": 1, "op": "extrude", "args": struct{}{}},
		map[string]any{"seq": 1, "op": "extrude"},
		map[string]any{"type": "claim", "token": ""},
		"text",
	} {
		p, _ := dial(t, address, ticket(t, address))
		p.send(message)
		p.closed()
	}
}

func TestStageHasNoCommandRoute(t *testing.T) {
	address := open(t, newStage(), "a")
	for _, path := range []string{"/", "/cadlive/session", "/cadlive/ticket", "/cadlive/step", "/cadlive/adapter.js", "/v1/cad/mcp", "/v1/cad-designs"} {
		if status, _ := request(t, http.MethodPost, "http://"+address+path, ""); status != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: %d, want 405", path, status)
		}
	}
	for path, want := range map[string]string{"/": "solidcraft_canvas", "/cadlive/adapter.js": "OPERATIONS", "/cadlive/host.css": "solidcraft_canvas"} {
		if status, body := request(t, http.MethodGet, "http://"+address+path, ""); status != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET %s: %d", path, status)
		}
	}
}
