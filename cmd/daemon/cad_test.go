// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/cadpage/browsertest"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// TestCADLiveVisibleBuildAndResume has a worker build a part in the real editor, which
// a person watches in a pane of another origin, as Chat shows it: with the agent's
// pointer, through a renewal of the preview and a reload, into a takeover and a save.
func TestCADLiveVisibleBuildAndResume(t *testing.T) {
	browsertest.Require(t)
	bundle := browsertest.Upstream(t)
	t.Run("Embedded", func(t *testing.T) { testCADLiveBuild(t, false, bundle) })
	t.Run("Connected", func(t *testing.T) { testCADLiveBuild(t, true, bundle) })
}

func testCADLiveBuild(t *testing.T, connected bool, bundle string) {
	f := newCADFort(t, connected, func(cfg *ServerConfig) {
		cfg.CAD.Bundle, cfg.DSN = bundle, filepath.Join(t.TempDir(), "replicator.db")
	})
	f.allow("cad", nil, []string{"agent-7", "usr_kim"})
	w := &cadWorker{cadCaller: f.agent("agent-7"), mcp: connected}
	kim := f.person("usr_kim")
	w.start("cad", "Bracket")

	// Every preview has an origin of its own.
	var src string
	pane := browsertest.NewPane(t, &src)
	target := func() (string, bool) { return f.address(w.design.LiveDesignID) }
	var previews []*browsertest.Preview
	renew := func() {
		previews = append(previews, browsertest.NewPreview(t, target, pane))
		src = previews[len(previews)-1].URL + "/"
	}
	renew()
	b := browsertest.Start(t)
	state := func() (d httpapi.CADDesign) {
		t.Helper()
		if code, problem := kim.do(http.MethodGet, w.path(""), nil, &d); code != http.StatusOK {
			t.Fatalf("status: HTTP %d %s", code, problem)
		}
		return d
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(40 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("after 40 s: %s\n%s", what, f.daemon.log)
			}
		}
	}
	watch := func() {
		t.Helper()
		b.Open("about:blank")
		wait("the page is still connected", func() bool { return state().Viewers == 0 })
		b.Open(pane)
		wait("nobody watches", func() bool { return state().Viewers == 1 })
	}
	stored := func() (d domain.CADDocument) {
		t.Helper()
		if code, problem := kim.do(http.MethodGet, w.path("/document"), nil, &d); code != http.StatusOK {
			t.Fatalf("document: HTTP %d %s", code, problem)
		}
		return d
	}
	shown := func() (d domain.CADDocument) {
		t.Helper()
		b.InFrame(`window.solidcraft.request("document.export", {}).then(({name, text}) => ({name, text}))`, &d)
		return d
	}
	if _, fail := w.try("finish_sketch", nil); !strings.Contains(fail, "no_viewer") {
		t.Errorf("a step that nobody would see: %q, want no_viewer", fail)
	}

	watch()
	w.step("cursor", map[string]any{"show": true, "speed": 5, "follow_camera": true})
	w.step("sketch_on_plane", map[string]any{"plane": "XY", "name": "Base"})
	w.step("rectangle", map[string]any{"center": []int{0, 0}, "corner": []int{30, 20}})
	w.step("finish_sketch", nil)
	w.step("extrude", map[string]any{"distance": 12, "reverse": false, "operation": "new", "inside": []int{0, 0}, "name": "Block"})
	w.step("select_face", map[string]any{"body": "Body1", "point": []int{0, 0, 12}})

	// The preview is renewed: another origin, which has nothing of the first. The
	// selection is there again, and no step is done twice.
	before := stored()
	renew()
	watch()
	// The page counts as a viewer from the moment the design is sent to it.
	wait("the renewed preview does not show the design", func() bool { return shown().Same(before) })
	w.step("sketch_on_selection", map[string]any{"name": "Boss sketch"})
	// A new worker of the same agent goes on with it, and the page is loaded again.
	old := *w
	w = &cadWorker{cadCaller: f.agent("agent-7"), mcp: connected, design: w.design}
	w.claim()
	watch()
	if w.design.Step != 7 {
		t.Errorf("the new worker is told step %d, want 7", w.design.Step)
	}
	if _, fail := old.try("circle", map[string]any{"center": []int{0, 0}, "radius": 5}); !strings.Contains(fail, "stale_writer") {
		t.Errorf("a step of the old worker: %q, want stale_writer", fail)
	}
	wait("the agent's pointer is not shown after the page was loaded again", func() bool {
		var pointer struct{ Show bool }
		b.InFrame(`window.solidcraft.request("ui.agent_cursor", {})`, &pointer)
		return pointer.Show
	})
	w.step("circle", map[string]any{"center": []int{0, 0}, "radius": 12})
	w.step("finish_sketch", nil)
	w.step("extrude", map[string]any{"distance": 15, "reverse": false, "operation": "join", "inside": []int{0, 0}, "name": "Boss"})
	w.step("orbit", map[string]any{"yaw": 90, "pitch": 0, "seconds": 1})
	var inspected struct {
		Bodies   []struct{ Closed bool }
		Timeline []struct{ Name string }
	}
	b.InFrame(`window.solidcraft.inspect({measure: true})`, &inspected)
	if len(inspected.Bodies) != 1 || !inspected.Bodies[0].Closed || len(inspected.Timeline) != 4 {
		t.Errorf("the viewer sees %+v, want one closed body of 4 features", inspected)
	}

	kept := stored()

	// The person takes over, changes the design in their page and saves it.
	var takeover httpapi.CADTakeover
	if code, problem := kim.do(http.MethodPost, w.path("/takeover"), struct{}{}, &takeover); code != http.StatusOK {
		t.Fatalf("takeover: HTTP %d %s", code, problem)
	}
	if _, fail := w.try("view", map[string]any{"view": "top"}); !strings.Contains(fail, "human_editing") {
		t.Errorf("a step during the takeover: %q, want human_editing", fail)
	}
	token, _ := json.Marshal(takeover.PageToken)
	b.Call("Runtime.evaluate", map[string]any{"expression": `frames[0].postMessage({type: "workfort.cad.takeover", token: ` + string(token) + `}, "*")`})
	wait("the page is not unlocked", func() bool { return state().Editing })
	b.InFrame(`window.solidcraft.execute("solid.fillet", {edges: [[30, -20, 6]], radius: 8, name: "By hand"}).then(() => true)`, nil)
	if got := stored(); !got.Same(kept) {
		t.Error("an edit that was not saved is stored")
	}
	var saved httpapi.CADCheckpoint
	if code, problem := kim.do(http.MethodPost, w.path("/save"), httpapi.CADGeneration{Generation: takeover.Generation}, &saved); code != http.StatusOK {
		t.Fatalf("save: HTTP %d %s", code, problem)
	}
	byHand := stored()
	if !strings.Contains(byHand.Text, `"By hand"`) || saved.Step != w.design.Step+1 {
		t.Errorf("saved %+v, and the design is\n%s", saved, byHand.Text)
	}
	if code, problem := kim.do(http.MethodPost, w.path("/release"), httpapi.CADGeneration{Generation: takeover.Generation}, nil); code != http.StatusNoContent {
		t.Fatalf("release: HTTP %d %s", code, problem)
	}
	w.claim()
	wait("the released page does not show the design again", func() bool { s := state(); return s.Viewers == 1 && !s.Editing })
	w.step("view", map[string]any{"view": "home"})
	if got := shown(); !got.Same(byHand) {
		t.Errorf("after the release the viewer sees\n%s", got.Text)
	}

	// The preview refuses service workers, which the page can do without.
	for _, p := range previews {
		if n := p.ServiceWorkers.Load(); n != 0 {
			t.Errorf("the page tried to register %d service workers", n)
		}
	}
	var refused bool
	b.InFrame(`navigator.serviceWorker.register("sw.js").then(() => false, () => true)`, &refused)
	if !refused || previews[len(previews)-1].ServiceWorkers.Load() == 0 {
		t.Error("the preview takes a service worker")
	}
	w.step("view", map[string]any{"view": "top"})
	if log := f.daemon.log.String(); strings.Contains(log, w.token) || strings.Contains(log, kim.token) || strings.Contains(log, takeover.PageToken) {
		t.Error("the log has a token")
	}
}

// cadPage is a browser page that does what it is told, without an editor.
type cadPage struct {
	t    *testing.T
	conn *websocket.Conn
	doc  domain.CADDocument
}

func openCADPage(t *testing.T, address, ticketFrom string) (*cadPage, int) {
	t.Helper()
	var ticket struct{ Ticket string }
	if code, _ := sendCAD(t, http.MethodGet, "http://"+ticketFrom+"/cadlive/ticket", "", nil, &ticket); code != http.StatusOK {
		t.Fatalf("no ticket: HTTP %d", code)
	}
	conn, resp, err := websocket.DefaultDialer.DialContext(t.Context(), "ws://"+address+"/cadlive/session?ticket="+ticket.Ticket, http.Header{"Origin": {"https://preview.example"}})
	if resp == nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err != nil {
		return nil, resp.StatusCode
	}
	t.Cleanup(func() { _ = conn.Close() })
	p := &cadPage{t: t, conn: conn}
	p.send(map[string]any{"type": "ready"})
	return p, resp.StatusCode
}

func (p *cadPage) send(v any) {
	p.t.Helper()
	if err := p.conn.WriteJSON(v); err != nil {
		p.t.Error(err)
	}
}

// serve answers the steps until the connection ends. It returns the operations it was
// given and how the connection was closed.
func (p *cadPage) serve() (ops []string, code int) {
	for {
		var step struct {
			Seq  int
			Op   string
			Args domain.CADDocument
		}
		_ = p.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
		if err := p.conn.ReadJSON(&step); err != nil {
			var closed *websocket.CloseError
			var late net.Error
			switch {
			case errors.As(err, &late) && late.Timeout():
				p.t.Error("the page is still connected")
			case errors.As(err, &closed):
				code = closed.Code
			}
			return ops, code
		}
		ops = append(ops, step.Op)
		if step.Op == "restore" {
			p.doc = step.Args
		}
		p.send(map[string]any{"type": "result", "seq": step.Seq, "ok": true, "result": nil, "document": p.doc})
	}
}

// TestCADLiveBindingAndRevocation runs two designs in two channels at once. It needs no
// browser: what counts here is what anybody who reaches a preview can do.
func TestCADLiveBindingAndRevocation(t *testing.T) {
	f := newCADFort(t, true, nil)
	f.allow("a", []string{"usr_reader", "agent-b"}, []string{"agent-a", "usr_kim"})
	f.allow("b", []string{"usr_kim"}, []string{"agent-b"})
	a, b := &cadWorker{cadCaller: f.agent("agent-a")}, &cadWorker{cadCaller: f.agent("agent-b"), mcp: true}
	a.start("a", "Part A")
	b.start("b", "Part B")
	addressA, _ := f.address(a.design.LiveDesignID)
	addressB, _ := f.address(b.design.LiveDesignID)
	if addressA == addressB || addressA == strings.TrimPrefix(f.daemon.url, "http://") {
		t.Fatalf("the designs are at %s and %s, the daemon at %s", addressA, addressB, f.daemon.url)
	}
	type session struct {
		ops  []string
		code int
		at   time.Time
	}
	serve := func(address string) chan session {
		p, code := openCADPage(t, address, address)
		if p == nil {
			t.Fatalf("the page was refused: HTTP %d", code)
		}
		out := make(chan session, 1)
		go func() { ops, code := p.serve(); out <- session{ops, code, time.Now()} }()
		return out
	}
	pageA, pageB := serve(addressA), serve(addressB)
	view := map[string]any{"view": "top"}
	status := func(w *cadWorker) (d httpapi.CADDesign) {
		t.Helper()
		if code, _ := w.do(http.MethodGet, w.path(""), nil, &d); code != http.StatusOK {
			t.Fatalf("status: HTTP %d", code)
		}
		return d
	}
	for _, w := range []*cadWorker{a, b} {
		for deadline := time.Now().Add(10 * time.Second); status(w).Viewers == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the page does not get ready")
			}
		}
		w.step("view", view)
	}

	// The IDs of one with the callers and the address of the other.
	swapped := func(what string, code int, problem string, want int) {
		t.Helper()
		if code != want {
			t.Errorf("%s: HTTP %d %s, want %d", what, code, problem, want)
		}
	}
	step := httpapi.CADStep{Generation: 1, Step: 2, Op: "view", Args: json.RawMessage(`{"view":"top"}`)}
	code, problem := a.do(http.MethodPost, b.path("/steps"), step, nil)
	swapped("a step in a design of a channel that the agent cannot read", code, problem, http.StatusNotFound)
	code, problem = b.do(http.MethodPost, a.path("/steps"), step, nil)
	swapped("a step in a design that the agent can only see", code, problem, http.StatusForbidden)
	code, problem = b.do(http.MethodPost, a.path("/claim"), struct{}{}, nil)
	swapped("a claim of such a design", code, problem, http.StatusForbidden)
	code, problem = b.do(http.MethodPost, a.path("/end"), struct{}{}, nil)
	swapped("the end of such a design", code, problem, http.StatusForbidden)
	code, problem = f.person("usr_stranger").do(http.MethodGet, a.path("/document"), nil, nil)
	swapped("a stranger", code, problem, http.StatusNotFound)
	if _, code := openCADPage(t, addressB, addressA); code != http.StatusForbidden {
		t.Errorf("a ticket of the other design: HTTP %d, want 403", code)
	}
	if code, _ := sendCAD(t, http.MethodGet, "http://"+addressB+"/cadlive/ticket?design="+a.design.ID, "", nil, nil); code != http.StatusOK {
		t.Errorf("the ticket of B: HTTP %d", code)
	}

	// The preview has nothing of the control side, whatever token one has.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, path := range []string{httpapi.CADMCPPath, httpapi.CADPath, a.path(""), a.path("/steps"), a.path("/end"), "/v1/printers", "/v1/health"} {
			if code, _ := sendCAD(t, method, "http://"+addressA+path, a.token, step, nil); code != http.StatusNotFound && code != http.StatusMethodNotAllowed && code != http.StatusServiceUnavailable {
				t.Errorf("%s %s at the preview: HTTP %d", method, path, code)
			}
		}
	}

	// Who may only read the channel changes nothing, and nobody sends code.
	reader := f.person("usr_reader")
	for _, path := range []string{"/steps", "/claim", "/takeover", "/save", "/end"} {
		var in any = struct{}{}
		switch path {
		case "/steps":
			in = step
		case "/save":
			in = httpapi.CADGeneration{Generation: 1}
		}
		code, problem = reader.do(http.MethodPost, a.path(path), in, nil)
		swapped("the reader's "+path, code, problem, http.StatusForbidden)
	}
	code, problem = f.person("usr_kim").do(http.MethodPost, b.path("/takeover"), struct{}{}, nil)
	swapped("a takeover by somebody who writes in the other channel only", code, problem, http.StatusForbidden)
	if fail := reader.tool("cad_view", map[string]any{"design_id": a.design.ID, "generation": 1, "step": 2, "view": "top"}, nil); fail != "access denied" {
		t.Errorf("a tool for the reader: %q", fail)
	}
	for _, bad := range []struct{ op, args string }{
		{"eval", `{"code":"1"}`}, {"restore", `{}`}, {"unlock", `{}`}, {"view", `{"view":"top","code":"1"}`}, {"view", `{"view":"window.close()"}`},
	} {
		code, problem = a.do(http.MethodPost, a.path("/steps"), httpapi.CADStep{Generation: 1, Step: 2, Op: bad.op, Args: json.RawMessage(bad.args)}, nil)
		swapped(bad.op+" "+bad.args, code, problem, http.StatusUnprocessableEntity)
	}
	if fail := a.tool("cad_eval", map[string]any{"code": "1"}, nil); fail != "no such tool" {
		t.Errorf("a tool for code: %q", fail)
	}
	if code, _ := sendCAD(t, http.MethodPost, f.daemon.url+httpapi.CADMCPPath, "", map[string]any{}, nil); code != http.StatusUnauthorized {
		t.Errorf("the MCP server without a token: HTTP %d, want 401", code)
	}

	// An earlier writer is fenced, and its step reaches no page.
	old := *a
	a.claim()
	if _, fail := old.try("orbit", map[string]any{"yaw": 1, "pitch": 0, "seconds": 1}); fail != "HTTP 409 stale_writer" {
		t.Errorf("the step of an earlier writer: %q", fail)
	}
	a.step("view", view)

	// The end cuts the viewers at once, and only those of that design.
	began := time.Now()
	if fail := b.tool("cad_end", map[string]any{"design_id": b.design.ID}, nil); fail != "" {
		t.Fatalf("end: %s", fail)
	}
	got := <-pageB
	if got.code != 4410 || got.at.Sub(began) > time.Second {
		t.Errorf("the page of the ended design was closed with %d after %s", got.code, got.at.Sub(began))
	}
	if want := "restore view"; strings.Join(got.ops, " ") != want {
		t.Errorf("the page of B was told %v, want %s", got.ops, want)
	}
	gone := func(address, session string) {
		t.Helper()
		if conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address); err == nil {
			_ = conn.Close()
			t.Error("the design still listens")
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, ok := f.address(session); !ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("Pylon still has the design")
			}
		}
	}
	gone(addressB, b.design.LiveDesignID)
	if _, fail := b.try("view", view); !strings.HasPrefix(fail, "design_ended") {
		t.Errorf("a step after the end: %q", fail)
	}
	a.step("view", view)

	// The owner loses the channel: that design goes, too.
	f.allow("a", []string{"usr_reader"}, nil)
	began = time.Now()
	got = <-pageA
	if got.code != 4410 || got.at.Sub(began) > 2*time.Second {
		t.Errorf("the page of the revoked design was closed with %d after %s", got.code, got.at.Sub(began))
	}
	if strings.Contains(strings.Join(got.ops, " "), "orbit") {
		t.Errorf("the page of A was told %v: the step of an earlier writer, too", got.ops)
	}
	gone(addressA, a.design.LiveDesignID)
	// The endpoint goes after the target, which is what cuts the viewers.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		f.mu.Lock()
		left := len(f.targets) + len(f.endpoints)
		f.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pylon still has %d targets and endpoints", left)
		}
	}
}
