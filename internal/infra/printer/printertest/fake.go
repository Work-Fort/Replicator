// Package printertest provides an in-process fake Centauri Carbon 2 for tests:
// an MQTT broker plus a scripted printer that answers registration,
// heartbeats and JSON-RPC requests the way the real one does, and records
// everything it receives.
package printertest

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

// Defaults used by New.
const (
	SerialNumber = "F01TESTSERIAL01"
	AccessCode   = "Ab3dEf"
)

// Request is one JSON-RPC request the printer received.
type Request struct {
	ClientID string
	ID       int64
	Method   int
	Params   json.RawMessage
	Raw      []byte
}

// Connect is one MQTT CONNECT the broker received.
type Connect struct {
	ClientID, Username, Password string
	Clean                        bool
	Keepalive                    uint16
	ProtocolVersion              byte
}

// Responder returns the "result" object for a request. Return nil for
// {"error_code":0}; error_code 0 is added when missing. Return a map with
// the key "_noreply" to send no response at all: the request stays
// unanswered, as while the printer is busy with it (a filament load takes
// minutes), until the test answers it with Reply.
type Responder func(method int, params json.RawMessage) map[string]any

// Printer is the fake printer. It is safe for concurrent use.
type Printer struct {
	// Host and Port are where the broker listens.
	Host string
	Port int
	srv  *mochi.Server
	t    testing.TB

	mu        sync.Mutex
	code      string
	regReply  string
	noPong    bool
	registers []map[string]string
	requests  []Request
	pings     int
	connects  []Connect
	respond   Responder
	behind    map[int]behindPush // by method, see PushBehindResponse
	onReuse   func()             // test hook: a CONNECT waits for its ID's old session
}

// behindPush is a status push to send right behind a response.
type behindPush struct {
	payload []byte
	sent    chan struct{}
}

type auth struct {
	mochi.HookBase
	p *Printer
}

func (h *auth) ID() string { return "printertest-auth" }
func (h *auth) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck
}
func (h *auth) OnConnectAuthenticate(cl *mochi.Client, pk packets.Packet) bool {
	h.p.mu.Lock()
	h.p.connects = append(h.p.connects, Connect{
		ClientID: pk.Connect.ClientIdentifier, Username: string(pk.Connect.Username),
		Password: string(pk.Connect.Password), Clean: pk.Connect.Clean,
		Keepalive: pk.Connect.Keepalive, ProtocolVersion: pk.ProtocolVersion,
	})
	code := h.p.code
	h.p.mu.Unlock()
	if string(pk.Connect.Username) != "elegoo" || code != "" && string(pk.Connect.Password) != code {
		return false
	}
	h.p.endOldSession(cl.ID)
	return true
}

// endOldSession ends the session that id still has on the broker, if any, and
// waits until the broker has forgotten it. mochi-mqtt v2.7.9 cleans up after a
// closed connection by client ID: when a client reconnects with its old ID
// meanwhile, that cleanup can remove the new session instead, and the client
// never hears from the printer again.
func (p *Printer) endOldSession(id string) {
	old, ok := p.srv.Clients.Get(id)
	if !ok || !old.Properties.Clean {
		return // nothing to clean up, or a session the broker keeps
	}
	old.Stop(packets.ErrSessionTakenOver)
	p.mu.Lock()
	onReuse := p.onReuse
	p.mu.Unlock()
	if onReuse != nil {
		onReuse()
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if cl, ok := p.srv.Clients.Get(id); !ok || cl != old {
			return
		}
	}
}

func (h *auth) OnACLCheck(*mochi.Client, string, bool) bool { return true }

// New starts a fake printer on a free port of 127.0.0.1 and stops it when
// the test ends.
func New(t testing.TB) *Printer {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return NewOnListener(t, ln)
}

// NewOnListener starts a fake printer on ln, which it closes when the test
// ends. The commands always dial the printer's standard MQTT port, so a test
// that runs a real binary listens on that port of a loopback address of its
// own and hands the listener in.
func NewOnListener(t testing.TB, ln net.Listener) *Printer {
	t.Helper()
	p := &Printer{t: t, code: AccessCode, regReply: "ok"}
	p.srv = mochi.New(&mochi.Options{
		InlineClient: true,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := p.srv.AddHook(&auth{p: p}, nil); err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	p.Host, p.Port = addr.IP.String(), addr.Port
	if err := p.srv.AddListener(listeners.NewNet("t", ln)); err != nil {
		t.Fatal(err)
	}
	if err := p.srv.Serve(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.close)

	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.srv.Subscribe("elegoo/"+SerialNumber+"/api_register", 1, p.onRegister))
	must(p.srv.Subscribe("elegoo/"+SerialNumber+"/+/api_request", 2, p.onRequest))
	return p
}

func (p *Printer) onRegister(_ *mochi.Client, _ packets.Subscription, pk packets.Packet) {
	var m map[string]string
	_ = json.Unmarshal(pk.Payload, &m)
	p.mu.Lock()
	p.registers = append(p.registers, m)
	reply := p.regReply
	p.mu.Unlock()
	if reply == "" {
		return
	}
	b, _ := json.Marshal(map[string]string{"client_id": m["client_id"], "error": reply})
	go func() {
		_ = p.srv.Publish("elegoo/"+SerialNumber+"/"+m["request_id"]+"/register_response", b, false, 1)
	}()
}

func (p *Printer) onRequest(_ *mochi.Client, _ packets.Subscription, pk packets.Packet) {
	cid := strings.Split(pk.TopicName, "/")[2]
	respTopic := "elegoo/" + SerialNumber + "/" + cid + "/api_response"
	var env struct {
		Type   string          `json:"type"`
		ID     int64           `json:"id"`
		Method int             `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	_ = json.Unmarshal(pk.Payload, &env)
	if env.Type == "PING" {
		p.mu.Lock()
		p.pings++
		noPong := p.noPong
		p.mu.Unlock()
		if !noPong {
			go func() { _ = p.srv.Publish(respTopic, []byte(`{"type":"PONG"}`), false, 1) }()
		}
		return
	}
	p.mu.Lock()
	p.requests = append(p.requests, Request{cid, env.ID, env.Method, env.Params, append([]byte(nil), pk.Payload...)})
	respond := p.respond
	behind, pushBehind := p.behind[env.Method]
	delete(p.behind, env.Method)
	p.mu.Unlock()
	result := map[string]any{"error_code": 0}
	if respond != nil {
		if r := respond(env.Method, env.Params); r != nil {
			result = r
		}
	}
	if _, ok := result["_noreply"]; ok {
		return
	}
	if _, ok := result["error_code"]; !ok {
		result["error_code"] = 0
	}
	b, _ := json.Marshal(map[string]any{"id": env.ID, "method": env.Method, "result": result})
	go func() {
		_ = p.srv.Publish(respTopic, b, false, 1)
		if pushBehind {
			_ = p.srv.Publish(statusTopic, behind.payload, false, 1)
			close(behind.sent)
		}
	}()
}

// close stops the broker. mochi-mqtt v2.7.9 can deadlock when a client is
// removed while the server closes (Clients.GetByListener takes the read lock
// twice, and a pending Delete blocks the second RLock), so wait for test
// clients to go first, and do not hang the test if Close still sticks.
func (p *Printer) close() {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n := 0
		for _, cl := range p.srv.Clients.GetAll() {
			if !cl.Net.Inline && !cl.Closed() {
				n++
			}
		}
		if n == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // let disconnect handling finish
	done := make(chan struct{})
	go func() { _ = p.srv.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		p.t.Log("printertest: broker Close stuck (mochi-mqtt lock bug); abandoning it")
	}
}

// Reply answers a request that the responder left unanswered ("_noreply"):
// the printer has finished what it was asked. result is as for a Responder;
// nil is {"error_code":0}.
func (p *Printer) Reply(req Request, result map[string]any) {
	if result == nil {
		result = map[string]any{}
	}
	if _, ok := result["error_code"]; !ok {
		result["error_code"] = 0
	}
	b, _ := json.Marshal(map[string]any{"id": req.ID, "method": req.Method, "result": result})
	if err := p.srv.Publish("elegoo/"+SerialNumber+"/"+req.ClientID+"/api_response", b, false, 1); err != nil {
		p.t.Fatal(err)
	}
}

// SetAccessCode changes the access code; "" takes any. A connection that is open stays.
func (p *Printer) SetAccessCode(code string) { p.mu.Lock(); p.code = code; p.mu.Unlock() }

// SetRegisterReply sets the "error" string of register responses ("ok" by
// default). "" means no response.
func (p *Printer) SetRegisterReply(s string) { p.mu.Lock(); p.regReply = s; p.mu.Unlock() }

// SetNoPong stops (or resumes) answering heartbeats.
func (p *Printer) SetNoPong(b bool) { p.mu.Lock(); p.noPong = b; p.mu.Unlock() }

// SetResponder installs the function that builds request results.
func (p *Printer) SetResponder(r Responder) { p.mu.Lock(); p.respond = r; p.mu.Unlock() }

// Registers returns the registration messages received.
func (p *Printer) Registers() []map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]string(nil), p.registers...)
}

// Requests returns the JSON-RPC requests received (heartbeats excluded).
func (p *Printer) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

// RequestsFor returns the requests with the given method.
func (p *Printer) RequestsFor(method int) []Request {
	var out []Request
	for _, r := range p.Requests() {
		if r.Method == method {
			out = append(out, r)
		}
	}
	return out
}

// LastRequest returns the most recent request with the given method.
func (p *Printer) LastRequest(method int) (Request, bool) {
	rs := p.RequestsFor(method)
	if len(rs) == 0 {
		return Request{}, false
	}
	return rs[len(rs)-1], true
}

// Pings returns how many heartbeats were received.
func (p *Printer) Pings() int { p.mu.Lock(); defer p.mu.Unlock(); return p.pings }

// Connects returns the CONNECT packets received.
func (p *Printer) Connects() []Connect {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Connect(nil), p.connects...)
}

const statusTopic = "elegoo/" + SerialNumber + "/api_status"

func pushPayload(id int64, result string) []byte {
	return []byte(`{"id":` + strconv.FormatInt(id, 10) + `,"method":6000,"result":` + result + `}`)
}

// Push publishes a 6000 status delta on api_status.
func (p *Printer) Push(id int64, result string) {
	if err := p.srv.Publish(statusTopic, pushPayload(id, result), false, 1); err != nil {
		p.t.Fatal(err)
	}
}

// PushBehindResponse has the printer publish a 6000 status delta right
// behind its next response to method: the client that asked receives the
// response and then the push, with nothing in between. The returned channel
// is closed once both are published.
func (p *Printer) PushBehindResponse(method int, id int64, result string) <-chan struct{} {
	sent := make(chan struct{})
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.behind == nil {
		p.behind = map[int]behindPush{}
	}
	p.behind[method] = behindPush{payload: pushPayload(id, result), sent: sent}
	return sent
}

// Kick drops a client's connection, as a network failure would.
func (p *Printer) Kick(clientID string) {
	cl, ok := p.srv.Clients.Get(clientID)
	if !ok {
		p.t.Fatalf("client %s not on broker", clientID)
	}
	cl.Stop(io.EOF)
}

// Subscriptions returns a client's topic filters and their QoS.
func (p *Printer) Subscriptions(clientID string) (map[string]byte, bool) {
	cl, ok := p.srv.Clients.Get(clientID)
	if !ok {
		return nil, false
	}
	out := map[string]byte{}
	for f, s := range cl.State.Subscriptions.GetAll() {
		out[f] = s.Qos
	}
	return out, true
}

// Gone reports whether a client is no longer connected.
func (p *Printer) Gone(clientID string) bool {
	cl, ok := p.srv.Clients.Get(clientID)
	return !ok || cl.Closed()
}
