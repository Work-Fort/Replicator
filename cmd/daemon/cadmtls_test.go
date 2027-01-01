// SPDX-License-Identifier: Apache-2.0

package daemon

import (
	"bytes"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/mtls"
)

// certClient is an agent's process with a certificate of its own, which it has for the
// daemon and for Sharkfin. It is a caller of the daemon over REST and MCP, and has the CLI.
type certClient struct {
	*cadCaller
	ca, cert, key string
}

func (f *cadFort) certClient(ca *testCA, name string, dns ...string) *certClient {
	f.t.Helper()
	c := &certClient{ca: f.ca.file}
	c.cert, c.key = ca.issue(name, dns...)
	t, err := mtls.Client(c.ca, c.cert, c.key)
	if err != nil {
		f.t.Fatal(err)
	}
	transport := &http.Transport{TLSClientConfig: t}
	f.t.Cleanup(transport.CloseIdleConnections)
	c.cadCaller = &cadCaller{f: f, client: &http.Client{Transport: transport}}
	return c
}

// modeler is a new process of the agent of that name, with a new certificate.
func (f *cadFort) modeler(name string) *certClient {
	f.t.Helper()
	return f.certClient(f.ca, "host-of-"+name, name+"."+cadSuffix)
}

// chat sends a request to Sharkfin, as the agent itself.
func (c *certClient) chat(method, path string, in, out any) int {
	c.f.t.Helper()
	code, _ := sendCADBy(c.f.t, c.client, method, c.f.chat+"/api/v1/live-designs"+path, "", in, out)
	return code
}

// showInChat starts the live design in Chat that shows d.
func (c *certClient) showInChat(d *replicatorv1.CADDesign, channel string) *sharkfinv1.LiveDesignSession {
	c.f.t.Helper()
	s := &sharkfinv1.LiveDesignSession{}
	in := &sharkfinv1.StartLiveDesignRequest{Channel: channel, Title: d.GetTitle(), Kind: "cad_live", PreviewRef: d.GetPreviewRef()}
	if code := c.chat(http.MethodPost, "", in, s); code != http.StatusCreated {
		c.f.t.Fatalf("start in Chat: HTTP %d", code)
	}
	return s
}

// cli runs `replicator cad`, and returns what it says if it fails.
func (c *certClient) cli(out any, args ...string) string {
	c.f.t.Helper()
	cmd := admin.NewCADCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(append(args, "--url", c.f.agents, "--ca-cert", c.ca, "--client-cert", c.cert, "--client-key", c.key))
	if err := cmd.ExecuteContext(c.f.t.Context()); err != nil {
		return stderr.String() + err.Error()
	}
	if out != nil {
		if err := readAny(stdout.Bytes(), out); err != nil {
			c.f.t.Fatalf("%v: %v in %s", args, err, &stdout)
		}
	}
	return ""
}

func (f *cadFort) wait(what string, ok func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		unlock := f.lock()
		good := ok()
		unlock()
		if good {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%s\n%s", what, f.daemon.log)
		}
	}
}

// sweeps waits until Replicator asked some more times whether the designs stand.
func (f *cadFort) sweeps() {
	f.t.Helper()
	unlock := f.lock()
	from := f.checks
	unlock()
	f.wait("Sharkfin is not asked", func() bool { return f.checks >= from+4 })
}

// TestCADLiveMTLSAgentLifecycle: an agent that is known by its client certificate only
// runs a design from its start to its end, and does in Chat itself what is done there.
func TestCADLiveMTLSAgentLifecycle(t *testing.T) {
	for name, connected := range map[string]bool{"Embedded": false, "Connected": true} {
		t.Run(name, func(t *testing.T) { testCADLiveMTLSAgent(t, connected) })
		t.Run(name+"/abandoned", func(t *testing.T) { testCADLiveAbandoned(t, connected) })
	}
}

func testCADLiveMTLSAgent(t *testing.T, connected bool) {
	file := filepath.Join(t.TempDir(), "replicator.db")
	f := newCADFort(t, connected, func(cfg *ServerConfig) { cfg.DSN = file })
	f.allow("cad", []string{"usr_reader"}, []string{"mtls:modeler", "mtls:other", "usr_kim"})
	f.allow("elsewhere", nil, []string{"mtls:modeler"})
	agent, other := f.modeler("modeler"), f.modeler("other")
	refused := func(what, got string, want ...string) {
		t.Helper()
		if got == "" || !slices.ContainsFunc(want, func(w string) bool { return strings.Contains(got, w) }) {
			t.Errorf("%s: %q, want one of %q", what, got, want)
		}
	}

	// Started, with nothing in Chat yet.
	d := &replicatorv1.CADDesign{}
	refused("a start in a channel", agent.cli(nil, "start", "--title", "Bracket", "--channel", "cad"), "leave out the channel")
	if fail := agent.cli(d, "start", "--title", "Bracket"); fail != "" {
		t.Fatalf("start: %s\n%s", fail, f.daemon.log)
	}
	if d.GetPreviewRef() == "" || d.GetChannelId() != "" || d.GetLiveDesignId() != "" || !d.GetLive() || d.GetGeneration() != 1 {
		t.Errorf("started: %v", d)
	}
	path := httpapi.CADPath + "/" + d.GetId()
	refused("a step before the bind", agent.cli(nil, "step", d.GetId(), "view", `{"view":"top"}`, "--generation", "1", "--step", "1"), "not bound yet")
	// It waits for its agent over a restart, too.
	f.restart()
	if code, _ := agent.do(http.MethodGet, path, nil, nil); code != http.StatusOK {
		t.Fatalf("after a restart: HTTP %d", code)
	}

	// Who is no agent of this authority does not get that far.
	stranger := f.certClient(newTestCA(t), "host", "modeler."+cadSuffix)
	refused("the certificate of another authority", stranger.cli(nil, "status", d.GetId()), "not reachable")
	refused("no certificate", (&certClient{cadCaller: agent.cadCaller, ca: agent.ca}).cli(nil, "status", d.GetId()), "not reachable")
	for _, c := range []*certClient{f.certClient(f.ca, "replicator"), f.certClient(f.ca, "modeler", "modeler.hosts.example")} {
		if code, _ := c.do(http.MethodGet, path, nil, nil); code != http.StatusUnauthorized {
			t.Errorf("the certificate of no agent: HTTP %d, want 401", code)
		}
	}
	for route, want := range map[string]int{"GET /v1/health": 200, "GET /v1/printers": 404, "GET /v1/status": 404, "GET /cadlive/ticket": 404, "POST /v1/printers/prt_a/jobs": 403} {
		method, p, _ := strings.Cut(route, " ")
		if code, _ := agent.do(method, p, nil, nil); code != want {
			t.Errorf("%s at the listener for agents: HTTP %d, want %d", route, code, want)
		}
	}

	// The bind. Chat knows whose the live design is.
	bind := func(c *certClient, live, channel string) string {
		return c.cli(nil, "bind", d.GetId(), "--live-design", live, "--channel-id", channel)
	}
	theirs, elsewhere := other.showInChat(d, "cad"), agent.showInChat(d, "elsewhere")
	session := agent.showInChat(d, "cad")
	refused("a bind by another agent", bind(other, theirs.GetId(), "cad"), "no such live design")
	refused("a bind to what another agent started", bind(agent, theirs.GetId(), "cad"), "access denied")
	refused("a bind to another channel", bind(agent, session.GetId(), "elsewhere"), "access denied")
	refused("a bind to nothing that Chat has", bind(agent, "ld_none", "cad"), "access denied")
	f.allow("cad", []string{"usr_reader", "mtls:modeler"}, []string{"usr_kim", "mtls:other"})
	refused("a bind without write access", bind(agent, session.GetId(), "cad"), "access denied")
	f.allow("cad", []string{"usr_reader"}, []string{"usr_kim", "mtls:modeler", "mtls:other"})
	if fail := bind(agent, session.GetId(), "cad"); fail != "" {
		t.Fatalf("bind: %s\n%s", fail, f.daemon.log)
	}
	refused("a second bind", bind(agent, elsewhere.GetId(), "elsewhere"), "already_bound")

	// A viewer, and steps.
	address, _ := f.address(session.GetId())
	page, code := openCADPage(t, address, address)
	if page == nil {
		t.Fatalf("the page was refused: HTTP %d", code)
	}
	closed := make(chan int, 1)
	go func() { _, code := page.serve(); closed <- code }()
	viewers := func() int32 {
		got := &replicatorv1.CADDesign{}
		if fail := agent.cli(got, "status", d.GetId()); fail != "" {
			t.Fatalf("status: %s", fail)
		}
		return got.GetViewers()
	}
	for deadline := time.Now().Add(10 * time.Second); viewers() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the page does not get ready")
		}
	}
	step := func(c *certClient, generation, number int) string {
		return c.cli(nil, "step", d.GetId(), "view", `{"view":"top"}`, "--generation", strconv.Itoa(generation), "--step", strconv.Itoa(number))
	}
	revision := func() int64 {
		defer f.lock()()
		return f.sessions[session.GetId()].GetRevision()
	}
	if fail := step(agent, 1, 1); fail != "" {
		t.Fatalf("step: %s\n%s", fail, f.daemon.log)
	}
	if got := revision(); got != 1 {
		t.Errorf("Replicator published revision %d for the agent", got)
	}
	if code := agent.chat(http.MethodPatch, "/"+session.GetId(), &sharkfinv1.PublishLiveDesignRevisionRequest{}, nil); code != http.StatusOK || revision() != 2 {
		t.Errorf("the agent's own revision: HTTP %d, %d", code, revision())
	}

	// Without write access nothing changes any more, and who watches still does.
	f.allow("cad", []string{"usr_reader", "mtls:modeler"}, []string{"usr_kim"})
	refused("a claim without write access", agent.cli(nil, "claim", d.GetId()), "access denied")
	refused("a step without write access", step(agent, 1, 2), "access denied")
	f.sweeps()
	if viewers() != 1 {
		t.Error("the viewer was cut off with the agent's write access")
	}
	got := &replicatorv1.CADDesign{}
	if code, _ := f.person("usr_reader").do(http.MethodGet, path, nil, got); code != http.StatusOK || !got.GetLive() || got.GetStep() != 1 || got.GetGeneration() != 1 {
		t.Errorf("the reader sees HTTP %d, %v", code, got)
	}
	f.allow("cad", []string{"usr_reader"}, []string{"usr_kim", "mtls:modeler"})

	// Another process of the agent goes on, over MCP, and the first one is fenced.
	next := &cadWorker{cadCaller: f.modeler("modeler").cadCaller, mcp: true, design: d}
	next.claim()
	if next.design.GetPreviewRef() != d.GetPreviewRef() || next.design.GetStep() != 1 || next.design.GetGeneration() != 2 {
		t.Errorf("claimed: %v", next.design)
	}
	refused("a step of the earlier process", step(agent, 1, 2), "stale_writer")
	next.step("view", map[string]any{"view": "front"})

	// A person takes over with their token.
	kim, takeover := f.person("usr_kim"), &replicatorv1.CADTakeover{}
	if code, problem := kim.do(http.MethodPost, path+"/takeover", struct{}{}, takeover); code != http.StatusOK {
		t.Fatalf("takeover: HTTP %d %s", code, problem)
	}
	if code, _ := agent.do(http.MethodPost, path+"/takeover", struct{}{}, nil); code != http.StatusForbidden {
		t.Errorf("a takeover by the agent: HTTP %d, want 403", code)
	}
	if _, fail := next.try("view", map[string]any{"view": "top"}); !strings.HasPrefix(fail, "human_editing") {
		t.Errorf("a step during the takeover: %q", fail)
	}
	if code, problem := kim.do(http.MethodPost, path+"/release", &replicatorv1.CADGenerationRequest{Generation: takeover.GetGeneration()}, nil); code != http.StatusNoContent {
		t.Fatalf("release: HTTP %d %s", code, problem)
	}
	next.claim()
	next.step("view", map[string]any{"view": "top"})

	// The agent ends the live design in Chat, which cuts the viewers here.
	if code := agent.chat(http.MethodPost, "/"+session.GetId()+"/end", struct{}{}, nil); code != http.StatusOK {
		t.Fatalf("the end in Chat: HTTP %d", code)
	}
	if code := <-closed; code != 4410 {
		t.Errorf("the page was closed with %d", code)
	}
	f.wait("Pylon still has the design", func() bool { return len(f.targets)+len(f.endpoints) == 0 })
	if _, fail := next.try("view", map[string]any{"view": "top"}); !strings.HasPrefix(fail, "design_ended") {
		t.Errorf("a step after the end: %q", fail)
	}

	// The end here stops the preview, and leaves Chat to the agent.
	d = &replicatorv1.CADDesign{}
	if fail := agent.cli(d, "start", "--title", "Next"); fail != "" {
		t.Fatalf("start: %s", fail)
	}
	session = agent.showInChat(d, "cad")
	if fail := bind(agent, session.GetId(), "cad"); fail != "" {
		t.Fatalf("bind: %s", fail)
	}
	if fail := agent.cli(nil, "end", d.GetId()); fail != "" {
		t.Errorf("end: %s", fail)
	}
	f.wait("Pylon still has the design", func() bool { return len(f.targets)+len(f.endpoints) == 0 })
	defer f.lock()()
	if got := f.sessions[session.GetId()].GetStatus(); got != "live" {
		t.Errorf("Replicator ended the design in Chat for the agent: %s", got)
	}
	// Nothing was done in Chat in the name of an agent.
	for listener, requests := range f.requests {
		for _, r := range requests {
			own := r.path == "POST /api/v1/live-designs/owner-check" || r.path == "POST /api/v1/live-designs/access-check"
			if listener == "url" && !own && !r.token {
				t.Errorf("Replicator sent %+v", r)
			}
		}
	}
}

// testCADLiveAbandoned: what is never bound goes in time, and what is bound stays.
func testCADLiveAbandoned(t *testing.T, connected bool) {
	const within = 2 * time.Second
	f := newCADFort(t, connected, func(cfg *ServerConfig) { cfg.CADBindWithin = within })
	f.allow("cad", nil, []string{"mtls:modeler"})
	agent := f.modeler("modeler")
	began := time.Now()
	bound, unbound := &replicatorv1.CADDesign{}, &replicatorv1.CADDesign{}
	for _, d := range []*replicatorv1.CADDesign{bound, unbound} {
		if fail := agent.cli(d, "start", "--title", "Part"); fail != "" {
			t.Fatalf("start: %s", fail)
		}
	}
	session := agent.showInChat(bound, "cad")
	if fail := agent.cli(nil, "bind", bound.GetId(), "--live-design", session.GetId(), "--channel-id", "cad"); fail != "" {
		t.Fatalf("bind: %s", fail)
	}
	f.wait("the design that was never bound is still there", func() bool { return f.targets[unbound.GetPreviewRef()] == "" })
	if took := time.Since(began); took < within {
		t.Errorf("it was removed after %s", took)
	}
	if fail := agent.cli(nil, "bind", unbound.GetId(), "--live-design", session.GetId(), "--channel-id", "cad"); !strings.Contains(fail, "design_ended") {
		t.Errorf("a bind that comes too late: %q", fail)
	}
	f.sweeps()
	got := &replicatorv1.CADDesign{}
	if fail := agent.cli(got, "status", bound.GetId()); fail != "" || !got.GetLive() {
		t.Errorf("the design that is bound: %v, %s", got, fail)
	}
	if _, ok := f.address(session.GetId()); !ok {
		t.Error("Pylon no longer has the design that is bound")
	}
}

// TestCADSharkfinSplitListeners: Replicator's own questions go with its certificate to
// the listener that takes it, and what a person does goes with their token and nothing
// else to the other one. With one address, all goes there.
func TestCADSharkfinSplitListeners(t *testing.T) {
	for name, split := range map[string]bool{"split": true, "one URL": false} {
		t.Run(name, func(t *testing.T) {
			f := newCADFortWith(t, true, split, nil)
			f.allow("cad", nil, []string{"mtls:modeler", "agent-7", "usr_kim"})
			agent, kim := f.modeler("modeler"), f.person("usr_kim")
			d := &replicatorv1.CADDesign{}
			if fail := agent.cli(d, "start", "--title", "Part"); fail != "" {
				t.Fatalf("start: %s", fail)
			}
			session := agent.showInChat(d, "cad")
			if fail := agent.cli(nil, "bind", d.GetId(), "--live-design", session.GetId(), "--channel-id", "cad"); fail != "" {
				t.Fatalf("bind: %s", fail)
			}
			path := httpapi.CADPath + "/" + d.GetId()
			takeover := &replicatorv1.CADTakeover{}
			if code, problem := kim.do(http.MethodPost, path+"/takeover", struct{}{}, takeover); code != http.StatusOK {
				t.Fatalf("takeover: HTTP %d %s", code, problem)
			}
			// Chat lets them save, and then there is no page to save from.
			if code, problem := kim.do(http.MethodPost, path+"/save", &replicatorv1.CADGenerationRequest{Generation: takeover.GetGeneration()}, nil); problem != "no_editor" {
				t.Fatalf("save: HTTP %d %s", code, problem)
			}
			// The one request of an agent with a token is as it was.
			w := &cadWorker{cadCaller: f.agent("agent-7")}
			w.start("cad", "Other")
			w.claim()
			if code, problem := w.do(http.MethodPost, w.path("/end"), struct{}{}, nil); code != http.StatusNoContent {
				t.Errorf("end: HTTP %d %s", code, problem)
			}
			f.sweeps()

			defer f.lock()()
			const prefix = "/api/v1/live-designs"
			service, count := "url", map[string]int{}
			if split {
				service = "mtls_url"
			}
			for listener, requests := range f.requests {
				for _, r := range requests {
					switch {
					case r.cert == "replicator":
						if r.token || listener != service || r.path != "POST "+prefix+"/owner-check" && r.path != "POST "+prefix+"/access-check" {
							t.Errorf("%s got %+v from Replicator", listener, r)
						}
					case r.cert != "":
						continue // the agent's own
					case !r.token || listener != "url":
						t.Errorf("%s got %+v", listener, r)
					}
					count[r.path]++
				}
			}
			if count["GET "+prefix+"/"+session.GetId()] != 2 || count["POST "+prefix] != 1 || count["POST "+prefix+"/owner-check"] < 4 || count["POST "+prefix+"/access-check"] < 2 {
				t.Errorf("Sharkfin got %v", count)
			}
		})
	}
}
