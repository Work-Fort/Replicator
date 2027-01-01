package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/pkg/driver/cc2"
)

const bridged = "prt_bridged"

const (
	accepted = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED
	refused  = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED
	notSent  = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT
	unknown  = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN
)

// What a printer's owner has on their network, and nobody else may see.
var deviceSecrets = []string{"192.0.2.77", "AA:BB:CC:DD:EE:0F", "CC2SN0123456789", "hunter2code"}

// startBridged is a daemon with the queue, a person with every permission
// (usr_kim), another one who may bridge (usr_eve), and a worker that is none and
// may fill the queue.
func startBridged(t *testing.T, mod func(*ServerConfig)) *cc2Rig {
	t.Helper()
	return startBridgedAt(t, oidctest.New(t), mod)
}

func startBridgedAt(t *testing.T, iss *oidctest.Issuer, mod func(*ServerConfig)) *cc2Rig {
	t.Helper()
	return startCC2At(t, iss, func(cfg *ServerConfig) {
		cfg.Actuation, cfg.SpoolDir = true, t.TempDir()
		all := []string{"*"}
		cfg.OIDC.Grants = append(cfg.OIDC.Grants,
			config.OIDCGrant{Subject: "usr_eve", Printers: all, Permissions: []string{domain.PermPrinterBridge}},
			config.OIDCGrant{Subject: "usr_ann", Printers: all, Permissions: []string{domain.PermStatusRead}},
			config.OIDCGrant{Subject: "agent-7", Printers: []string{"*", "unassigned"}, Permissions: all},
		)
		if mod != nil {
			mod(cfg)
		}
	})
}

func (r *cc2Rig) token(sub, kind string) string {
	return r.iss.Sign("ed", oidctest.Claims{"sub": sub, "type": kind})
}

// as runs f with the requests sent by somebody else.
func (r *cc2Rig) as(token string, f func()) {
	was := r.person
	defer func() { r.person = was }()
	r.person = token
	f()
}

// fakeBridge is Scope Desktop with a fake printer.
type fakeBridge struct {
	r       *cc2Rig
	ws      *websocket.Conn
	welcome *replicatorv1.BridgeWelcome
	// commands are those received. It is closed with the connection, and closed
	// has the close code from then on.
	commands chan *replicatorv1.BridgeCommand
	closed   int

	mu   sync.Mutex // also for writing
	gen  uint64
	last *replicatorv1.BridgeTelemetry // sent again and again
	raw  strings.Builder               // what was received
}

func (r *cc2Rig) dial(header http.Header) (*websocket.Conn, int, error) {
	ws, resp, err := websocket.DefaultDialer.DialContext(r.t.Context(), "ws"+strings.TrimPrefix(r.url, "http")+httpapi.BridgePath, header)
	status := 0
	if resp != nil {
		status = resp.StatusCode
		_ = resp.Body.Close()
	}
	return ws, status, err
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

func hello(allow bool) *replicatorv1.BridgeHello {
	return &replicatorv1.BridgeHello{
		PrinterId: bridged, DisplayName: "Workshop", Driver: replicatorv1.PrinterDriver_PRINTER_DRIVER_ELEGOO_CC2, AllowControl: allow, LocalLinkGen: 1,
	}
}

// bridge connects with a hello and reads until the connection ends. Without a
// welcome the result's is nil.
func (r *cc2Rig) bridge(token string, h *replicatorv1.BridgeHello) *fakeBridge {
	r.t.Helper()
	ws, status, err := r.dial(bearer(token))
	if err != nil {
		r.t.Fatalf("connecting: HTTP %d, %v\n%s", status, err, r.log)
	}
	b := &fakeBridge{r: r, ws: ws, gen: h.GetLocalLinkGen(), commands: make(chan *replicatorv1.BridgeCommand, 20)}
	r.t.Cleanup(func() { _ = ws.Close() })
	b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_Hello{Hello: h}})
	f := b.read()
	if b.welcome = f.GetWelcome(); b.welcome == nil {
		if f != nil {
			r.t.Fatalf("the first frame is %v", f)
		}
		close(b.commands)
		return b
	}
	go func() {
		defer close(b.commands)
		for f := b.read(); f != nil; f = b.read() {
			if c := f.GetCommand(); c != nil {
				b.commands <- c
			}
		}
	}()
	go func() {
		for {
			select {
			case <-r.t.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
				if !b.again() {
					return
				}
			}
		}
	}()
	return b
}

// read returns nil at the end of the connection.
func (b *fakeBridge) read() *replicatorv1.BridgeServerFrame {
	_, raw, err := b.ws.ReadMessage()
	if err != nil {
		var ce *websocket.CloseError
		if errors.As(err, &ce) {
			b.closed = ce.Code
		}
		return nil
	}
	b.mu.Lock()
	b.raw.Write(raw)
	b.mu.Unlock()
	f := &replicatorv1.BridgeServerFrame{}
	if err := protojson.Unmarshal(raw, f); err != nil {
		b.r.t.Errorf("a frame that breaks the contract: %v", err)
		return nil
	}
	return f
}

func (b *fakeBridge) send(f *replicatorv1.BridgeClientFrame) {
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(f)
	if err != nil {
		b.r.t.Error(err)
	}
	b.write(string(raw))
}

func (b *fakeBridge) write(raw string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.ws.WriteMessage(websocket.TextMessage, []byte(raw))
}

// again repeats the last observation, as a driver does that asks its printer.
func (b *fakeBridge) again() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last == nil {
		return true
	}
	raw, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_Telemetry{Telemetry: b.last}})
	return b.ws.WriteMessage(websocket.TextMessage, raw) == nil
}

func (b *fakeBridge) link(gen uint64, phase replicatorv1.LinkPhase, reason string, allow bool) {
	control := replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_WATCH_ONLY
	if allow {
		control = replicatorv1.PrinterControlAvailability_PRINTER_CONTROL_AVAILABILITY_AVAILABLE
	}
	b.linkWith(gen, phase, reason, allow, control)
}

func (b *fakeBridge) linkWith(gen uint64, phase replicatorv1.LinkPhase, reason string, allow bool, control replicatorv1.PrinterControlAvailability) {
	b.mu.Lock()
	b.gen, b.last = gen, nil
	b.mu.Unlock()
	b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_LinkUpdate{LinkUpdate: &replicatorv1.BridgeLinkUpdate{
		LocalLinkGen: gen, Link: &replicatorv1.LinkState{Phase: phase, Reason: reason}, AllowControl: allow, ControlAvailability: control,
	}}})
}

func (b *fakeBridge) observe(state replicatorv1.PrinterState, o *replicatorv1.BridgeDriverObservation) {
	b.mu.Lock()
	b.last = &replicatorv1.BridgeTelemetry{LocalLinkGen: b.gen, Telemetry: &replicatorv1.Telemetry{State: state}, Observation: o}
	b.mu.Unlock()
	b.again()
}

// idle brings the link up with an idle printer.
func (b *fakeBridge) idle(gen uint64) {
	b.link(gen, replicatorv1.LinkPhase_LINK_PHASE_UP, "", true)
	b.observe(replicatorv1.PrinterState_PRINTER_STATE_IDLE, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE})
}

func (b *fakeBridge) reply(c *replicatorv1.BridgeCommand, outcome replicatorv1.BridgeCommandOutcome, code string) {
	b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_CommandReply{CommandReply: &replicatorv1.BridgeCommandReply{
		CommandId: c.GetCommandId(), Outcome: outcome, ErrorCode: code,
	}}})
}

// next is the next command, which must be for this connection and local_link_gen.
func (b *fakeBridge) next() *replicatorv1.BridgeCommand {
	b.r.t.Helper()
	select {
	case c, ok := <-b.commands:
		if !ok {
			b.r.t.Fatalf("the connection ended\n%s", b.r.log)
		}
		if c.GetWsSessionId() != b.welcome.GetWsSessionId() || c.GetLocalLinkGen() != b.gen || c.GetCommandId() == "" || c.GetConnectionGeneration() < b.welcome.GetConnectionGeneration() {
			b.r.t.Errorf("the command is for %v", c)
		}
		return c
	case <-time.After(testTimeout):
		b.r.t.Fatalf("no command\n%s", b.r.log)
		return nil
	}
}

// quiet checks that no command comes.
func (b *fakeBridge) quiet() {
	b.r.t.Helper()
	select {
	case c, ok := <-b.commands:
		if ok {
			b.r.t.Errorf("the printer was sent %v", c)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

// wantClosed waits for the end of the connection.
func (b *fakeBridge) wantClosed(codes ...int) {
	b.r.t.Helper()
	deadline := time.After(testTimeout)
	for {
		select {
		case _, ok := <-b.commands:
			if ok {
				continue
			}
			if !slices.Contains(codes, b.closed) {
				b.r.t.Errorf("closed with %d, want %v", b.closed, codes)
			}
			return
		case <-deadline:
			b.r.t.Fatal("the connection stays open")
		}
	}
}

// start confirms a job and lets everything through to the start, which is not
// answered yet.
func (b *fakeBridge) start(id string) *replicatorv1.BridgeCommand {
	b.r.t.Helper()
	b.r.want(b.r.post(id, "confirm-start", b.r.confirmBody(id)), 200)
	up := b.next()
	if up.GetUpload() == nil {
		b.r.t.Fatalf("%v, want the upload", up)
	}
	b.reply(up, accepted, "")
	start := b.next()
	if start.GetStart().GetAttemptId() != up.GetUpload().GetAttemptId() || start.GetStart().GetFilename() != up.GetUpload().GetFilename() {
		b.r.t.Fatalf("%v, want the start of %v", start, up)
	}
	return start
}

func (r *cc2Rig) bridgedStatus() *replicatorv1.PrinterStatus {
	r.t.Helper()
	out := &replicatorv1.PrinterStatusResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers/"+bridged+"/status", nil, out), 200)
	return out.GetStatus()
}

// A bridge can only say what the contract has, and is only ever asked for one of
// its seven verbs. A file is fetched with a link for exactly one attempt.
func TestPrinterBridgeTypedCommandsNoArbitraryLAN(t *testing.T) {
	t.Parallel()
	r := startBridged(t, nil)
	first := `{"hello":{"printer_id":"prt_bridged","display_name":"Workshop","driver":"PRINTER_DRIVER_ELEGOO_CC2","local_link_gen":"1"}}`
	for name, tc := range map[string]struct {
		frames []string
		code   int
	}{
		"no hello":                {[]string{`{"heartbeat":{}}`}, 1008},
		"no JSON":                 {[]string{`hunter2code`}, 1008},
		"nothing":                 {[]string{`{}`}, 1008},
		"no printer":              {[]string{`{"hello":{"driver":"PRINTER_DRIVER_ELEGOO_CC2"}}`}, 1008},
		"no driver":               {[]string{`{"hello":{"printer_id":"prt_bridged"}}`}, 1008},
		"address in the hello":    {[]string{`{"hello":{"printer_id":"prt_bridged","driver":"PRINTER_DRIVER_ELEGOO_CC2","host":"192.0.2.77"}}`}, 1008},
		"address as the name":     {[]string{`{"hello":{"printer_id":"prt_bridged","driver":"PRINTER_DRIVER_ELEGOO_CC2","display_name":"CC2 at 192.0.2.77"}}`}, 1008},
		"serial as the name":      {[]string{`{"hello":{"printer_id":"prt_bridged","driver":"PRINTER_DRIVER_ELEGOO_CC2","display_name":"CC2SN0123456789"}}`}, 1008},
		"MAC as the ID":           {[]string{`{"hello":{"printer_id":"prt_AA-BB-CC-DD-EE-0F","driver":"PRINTER_DRIVER_ELEGOO_CC2"}}`}, 1008},
		"two hellos":              {[]string{first, first}, 1008},
		"HTTP request":            {[]string{first, `{"http_request":{"url":"http://192.0.2.77/"}}`}, 1008},
		"MQTT":                    {[]string{first, `{"mqtt":{"topic":"elegoo/CC2SN0123456789","payload":"hunter2code"}}`}, 1008},
		"two payloads":            {[]string{first, `{"heartbeat":{},"telemetry":{}}`}, 1008},
		"unknown field":           {[]string{first, `{"heartbeat":{"sn":"CC2SN0123456789"}}`}, 1008},
		"a frame of the server":   {[]string{first, `{"command":{"emergency_stop":{}}}`}, 1008},
		"offline as telemetry":    {[]string{first, `{"telemetry":{"telemetry":{"state":"PRINTER_STATE_OFFLINE"}}}`}, 1008},
		"address as the UUID":     {[]string{first, `{"telemetry":{"observation":{"printer_job_uuid":"192.0.2.77"}}}`}, 1008},
		"attempt that is none":    {[]string{first, `{"telemetry":{"observation":{"attempt_id":"CC2SN0123456789"}}}`}, 1008},
		"text as the error code":  {[]string{first, `{"command_reply":{"command_id":"x","error_code":"dial tcp 192.0.2.77:1883"}}`}, 1008},
		"link without a phase":    {[]string{first, `{"link_update":{"local_link_gen":"1"}}`}, 1008},
		"earlier link generation": {[]string{first, `{"link_update":{"local_link_gen":"0","link":{"phase":"LINK_PHASE_UP"}}}`}, 1008},
		"too large":               {[]string{first, `{"heartbeat":{` + strings.Repeat(" ", 70<<10) + `}}`}, 1009},
	} {
		ws, status, err := r.dial(bearer(r.person))
		if err != nil {
			t.Fatalf("%s: HTTP %d, %v", name, status, err)
		}
		for _, f := range tc.frames {
			_ = ws.WriteMessage(websocket.TextMessage, []byte(f))
		}
		_ = ws.SetReadDeadline(time.Now().Add(testTimeout))
		for err == nil {
			_, _, err = ws.ReadMessage()
		}
		if !websocket.IsCloseError(err, tc.code) {
			t.Errorf("%s: %v, want the close code %d", name, err, tc.code)
		}
		_ = ws.Close()
	}
	ws, _, err := r.dial(bearer(r.person))
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.WriteMessage(websocket.BinaryMessage, []byte(first))
	if _, _, err := ws.ReadMessage(); !websocket.IsCloseError(err, 1008) {
		t.Errorf("a binary message: %v", err)
	}
	_ = ws.Close()
	for _, s := range deviceSecrets {
		if strings.Contains(r.log.String(), s) {
			t.Errorf("the log has %q", s)
		}
	}

	// There is no verb for anything else, whatever the contract may get later.
	verbs := (&replicatorv1.BridgeCommand{}).ProtoReflect().Descriptor().Oneofs().ByName("verb").Fields()
	var names []string
	for i := range verbs.Len() {
		names = append(names, string(verbs.Get(i).Name()))
	}
	if want := []string{"upload", "set_auto_refill", "start", "pause", "resume", "cancel", "emergency_stop"}; !slices.Equal(names, want) {
		t.Errorf("the verbs are %q, want %q", names, want)
	}

	b := r.bridge(r.person, hello(true))
	b.idle(2)
	id := r.enqueueOn(bridged)
	r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
	up := b.next().GetUpload()
	digest := sha256.Sum256([]byte(gcode))
	if up.GetPrintableSha256() != hex.EncodeToString(digest[:]) || up.GetSizeBytes() != int64(len(gcode)) ||
		!domain.CheckAttemptID(up.GetAttemptId()) || up.GetFilename() != domain.AttemptFilename(up.GetAttemptId()) {
		t.Errorf("the upload is %v", up)
	}
	u, err := url.Parse(up.GetDownloadUrl())
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if !strings.HasPrefix(u.Path, httpapi.ObjectsPath) || q.Get("attempt") != up.GetAttemptId() || q.Get("signature") == "" || q.Get("expires") == "" || len(q) != 3 {
		t.Errorf("the link has the path %q and the parameters %v", u.Path, q)
	}
	for _, part := range strings.Split(r.person, ".") {
		if b.mu.Lock(); strings.Contains(b.raw.String(), part) {
			t.Error("a frame has a part of the bearer token")
		}
		b.mu.Unlock()
	}
	if b.raw.Len() > 4<<10 || strings.Contains(b.raw.String(), "G28") {
		t.Error("the file went over the WebSocket")
	}
	get := func(link string) (int, string, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header.Get("Content-Disposition")
	}
	if code, body, name := get(up.GetDownloadUrl()); code != 200 || body != gcode || !strings.Contains(name, up.GetFilename()) {
		t.Errorf("the link gives HTTP %d, %q as %q", code, body, name)
	}
	other := "attempt_00000000-0000-4000-8000-000000000000"
	for name, link := range map[string]string{
		"another attempt": strings.Replace(up.GetDownloadUrl(), up.GetAttemptId(), other, 1),
		"no attempt":      strings.Replace(up.GetDownloadUrl(), "&attempt="+up.GetAttemptId(), "", 1),
	} {
		if code, _, _ := get(link); code != http.StatusForbidden {
			t.Errorf("a link for %s: HTTP %d", name, code)
		}
	}
	if strings.Contains(r.log.String(), q.Get("signature")) {
		t.Error("the log has the link")
	}
}

// The helper that a bridge fetches files with trusts a storage that is not public
// only on the user's word, and gives out only the file of the command.
func TestBridgePrivateStoreOptInAndArtifactBinding(t *testing.T) {
	t.Parallel()
	r := startBridged(t, nil)
	b := r.bridge(r.person, hello(true))
	b.idle(2)
	id := r.enqueueOn(bridged)
	r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
	c := b.next()
	dir := t.TempDir()
	trusted := cc2.FetchOptions{Dir: dir, TrustedStorage: []string{strings.TrimPrefix(r.url, "http://")}}

	const reasons = "BRIDGE_NOT_SENT_REASON_"
	for name, tc := range map[string]struct {
		change func(*replicatorv1.BridgeUploadCommand)
		opts   cc2.FetchOptions
		reason string
	}{
		"storage that is not trusted": {nil, cc2.FetchOptions{Dir: dir}, "UNTRUSTED_STORAGE"},
		"another one is trusted":      {nil, cc2.FetchOptions{Dir: dir, TrustedStorage: []string{"127.0.0.1:1"}}, "UNTRUSTED_STORAGE"},
		"another digest": {func(u *replicatorv1.BridgeUploadCommand) {
			u.PrintableSha256 = strings.Repeat("0", 64)
		}, trusted, "SHA256_MISMATCH"},
		"another size": {func(u *replicatorv1.BridgeUploadCommand) { u.SizeBytes-- }, trusted, "SHA256_MISMATCH"},
		"another attempt's file": {func(u *replicatorv1.BridgeUploadCommand) {
			u.Filename = "attempt_00000000-0000-4000-8000-000000000000.gcode"
		}, trusted, "UNSPECIFIED"},
		"another attempt with its own name": {func(u *replicatorv1.BridgeUploadCommand) {
			was := u.AttemptId
			u.AttemptId = "attempt_00000000-0000-4000-8000-000000000000"
			u.Filename = u.AttemptId + ".gcode"
			u.DownloadUrl = strings.Replace(u.DownloadUrl, was, u.AttemptId, 1)
		}, trusted, "DOWNLOAD_FAILED"},
	} {
		up := proto.CloneOf(c.GetUpload())
		if tc.change != nil {
			tc.change(up)
		}
		f, err := cc2.Fetch(t.Context(), up, tc.opts)
		reply := cc2.Reply(c.GetCommandId(), err)
		if f != nil || reply.GetOutcome() != notSent || reply.GetNotSentReason().String() != reasons+tc.reason {
			t.Errorf("%s: %v, want %s", name, reply, tc.reason)
		}
		if err != nil && (strings.Contains(err.Error(), "signature") || strings.Contains(err.Error(), "127.0.0.1")) {
			t.Errorf("%s: the error has the link: %v", name, err)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("files are left: %v", left)
	}
	f, err := cc2.Fetch(t.Context(), c.GetUpload(), trusted)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(f)
	if string(body) != gcode || f.AttemptID != c.GetUpload().GetAttemptId() || f.Filename != c.GetUpload().GetFilename() || f.SHA256 != c.GetUpload().GetPrintableSha256() {
		t.Errorf("the file is %q for %+v", body, f)
	}
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("files are left: %v", left)
	}
	// The reason gets to the queue: the job waits again, and nothing was started.
	b.send(&replicatorv1.BridgeClientFrame{Payload: &replicatorv1.BridgeClientFrame_CommandReply{CommandReply: &replicatorv1.BridgeCommandReply{
		CommandId: c.GetCommandId(), Outcome: notSent, NotSentReason: replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_UNTRUSTED_STORAGE,
	}}})
	r.awaitJob(id, "QUEUED")
	r.within("the reason in the log", func() bool { return strings.Contains(r.log.String(), "untrusted_storage") })
	b.quiet()
}

// Whatever happens to either connection ends a confirmation, and a start that may
// have been sent is never taken for one that was not.
func TestPrinterBridgeGenerationAndDispatchUnknownFence(t *testing.T) {
	t.Parallel()

	t.Run("a confirmation is for one connection", func(t *testing.T) {
		t.Parallel()
		r := startBridged(t, nil)
		b := r.bridge(r.person, hello(true))
		b.idle(1) // the generation of the hello is the first link
		id := r.enqueueOn(bridged)
		for name, change := range map[string]func(){
			"new WebSocket connection": func() {
				old := b
				_ = old.ws.Close()
				b = r.bridge(r.person, hello(true))
				if b.welcome.GetConnectionGeneration() <= old.welcome.GetConnectionGeneration() || b.welcome.GetWsSessionId() == old.welcome.GetWsSessionId() {
					t.Errorf("welcome %v after %v", b.welcome, old.welcome)
				}
				b.idle(7)
			},
			"replaced WebSocket connection": func() {
				old := b
				b = r.bridge(r.person, hello(true))
				old.wantClosed(4409)
				b.idle(7)
			},
			"new link generation": func() { b.idle(b.gen + 1) },
			"link down and up": func() {
				b.link(b.gen+1, replicatorv1.LinkPhase_LINK_PHASE_DOWN, "timeout", true)
				b.idle(b.gen + 1)
			},
		} {
			body := r.confirmBody(id)
			change()
			// The queue knows of the new connection once it gives out another one.
			var fresh map[string]any
			r.within("another generation after a "+name, func() bool {
				fresh = r.confirmBody(id)
				return fresh["expected_connection_generation"] != body["expected_connection_generation"]
			})
			if code := r.post(id, "confirm-start", body); code != http.StatusConflict {
				t.Errorf("a confirmation from before a %s: HTTP %d", name, code)
			}
			// The generation alone is refused, too.
			fresh["expected_connection_generation"] = body["expected_connection_generation"]
			if code := r.post(id, "confirm-start", fresh); code != http.StatusConflict {
				t.Errorf("the generation from before a %s: HTTP %d", name, code)
			}
		}
		b.quiet()
		r.confirmBody(id) // it still waits
	})

	fence := func(t *testing.T, lose func(r *cc2Rig, b *fakeBridge, start *replicatorv1.BridgeCommand) *fakeBridge) {
		t.Parallel()
		r := startBridged(t, nil)
		b := r.bridge(r.person, hello(true))
		b.idle(2)
		id, next := r.enqueueOn(bridged), r.enqueueOn(bridged)
		b = lose(r, b, b.start(id))
		r.awaitJob(id, "DISPATCH_UNKNOWN")
		time.Sleep(time.Second) // more of the idle status comes in here
		r.awaitJob(id, "DISPATCH_UNKNOWN")
		r.want(r.post(next, "confirmation-challenge", nil), 409)
		r.want(r.post(id, "cancel", nil), 409)
		b.quiet() // it is never sent again
		r.as(r.token("agent-7", "agent"), func() {
			r.want(r.post(id, "reconcile-dispatch", map[string]any{"printer_id": bridged, "outcome": notRunning}), 403)
		})
		r.want(r.post(id, "reconcile-dispatch", map[string]any{"printer_id": bridged, "outcome": notRunning}), 200)
		r.awaitJob(id, "FAILED")
		r.confirmBody(next)
		b.quiet()
	}
	t.Run("the WebSocket drops", func(t *testing.T) {
		fence(t, func(r *cc2Rig, b *fakeBridge, _ *replicatorv1.BridgeCommand) *fakeBridge {
			_ = b.ws.Close()
			r.awaitJob(r.firstJob(), "DISPATCH_UNKNOWN")
			b = r.bridge(r.person, hello(true))
			b.idle(3)
			return b
		})
	})
	t.Run("the link drops", func(t *testing.T) {
		fence(t, func(_ *cc2Rig, b *fakeBridge, _ *replicatorv1.BridgeCommand) *fakeBridge {
			b.idle(3)
			return b
		})
	})
	t.Run("unknown", func(t *testing.T) {
		fence(t, func(_ *cc2Rig, b *fakeBridge, c *replicatorv1.BridgeCommand) *fakeBridge {
			b.reply(c, unknown, "outcome_unknown")
			return b
		})
	})
	t.Run("an outcome of a later contract", func(t *testing.T) {
		fence(t, func(_ *cc2Rig, b *fakeBridge, c *replicatorv1.BridgeCommand) *fakeBridge {
			b.reply(c, 99, "")
			return b
		})
	})
	t.Run("a restart", func(t *testing.T) {
		t.Parallel()
		db, files := filepath.Join(t.TempDir(), "replicator.db"), t.TempDir()
		keep := func(cfg *ServerConfig) { cfg.DSN, cfg.Artifacts.Dir = db, files }
		r := startBridged(t, keep)
		b := r.bridge(r.person, hello(true))
		b.idle(2)
		id := r.enqueueOn(bridged)
		b.start(id)
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		b.wantClosed(1001)
		r = startBridgedAt(t, r.iss, keep)
		// The printer is there before its bridge is.
		if p := r.bridgedStatus().GetState(); p != replicatorv1.PrinterState_PRINTER_STATE_OFFLINE {
			t.Errorf("without a bridge the printer is %v", p)
		}
		r.awaitJob(id, "DISPATCH_UNKNOWN")
		last := b.welcome.GetConnectionGeneration()
		if b = r.bridge(r.person, hello(true)); b.welcome.GetConnectionGeneration() <= last {
			t.Errorf("generation %d after %d", b.welcome.GetConnectionGeneration(), last)
		}
		b.idle(2)
		b.quiet()
		r.awaitJob(id, "DISPATCH_UNKNOWN")
	})

	// What was certainly not sent, or refused, blocks nothing.
	for name, tc := range map[string]struct {
		outcome replicatorv1.BridgeCommandOutcome
		status  string
	}{"not sent": {notSent, "QUEUED"}, "refused": {refused, "FAILED"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startBridged(t, nil)
			b := r.bridge(r.person, hello(true))
			b.idle(2)
			id, next := r.enqueueOn(bridged), r.enqueueOn(bridged)
			b.reply(b.start(id), tc.outcome, "")
			r.awaitJob(id, tc.status)
			b.quiet()
			if tc.status == "FAILED" {
				r.confirmBody(next)
			} else {
				r.confirmBody(id)
			}
		})
	}
	t.Run("read-only", func(t *testing.T) {
		t.Parallel()
		r := startBridged(t, nil)
		b := r.bridge(r.person, hello(false))
		b.link(2, replicatorv1.LinkPhase_LINK_PHASE_UP, "", false)
		b.observe(replicatorv1.PrinterState_PRINTER_STATE_IDLE, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE})
		id := r.enqueueOn(bridged)
		r.within("the status", func() bool {
			return r.bridgedStatus().GetState() == replicatorv1.PrinterState_PRINTER_STATE_IDLE
		})
		r.want(r.post(id, "confirmation-challenge", nil), 409)
		r.want(r.do(http.MethodPost, "/v1/printers/"+bridged+"/emergency-stop", nil, nil), 503)
		b.quiet()
		// Once the owner allows it, all is as usual, and until they take it back.
		b.idle(2)
		body := r.confirmBody(id)
		b.link(2, replicatorv1.LinkPhase_LINK_PHASE_UP, "", false)
		r.within("read-only again", func() bool { return r.post(id, "confirmation-challenge", nil) == 409 })
		r.want(r.post(id, "confirm-start", body), 409)
		b.quiet()
		r.awaitJob(id, "QUEUED")
	})
	t.Run("without actuation.enable", func(t *testing.T) {
		t.Parallel()
		r := startBridged(t, func(cfg *ServerConfig) { cfg.Actuation = false })
		b := r.bridge(r.person, hello(true))
		b.idle(2)
		id := r.enqueueOn(bridged)
		r.within("the status", func() bool {
			return r.bridgedStatus().GetState() == replicatorv1.PrinterState_PRINTER_STATE_IDLE
		})
		r.want(r.post(id, "confirmation-challenge", nil), 409)
		r.want(r.do(http.MethodPost, "/v1/printers/"+bridged+"/emergency-stop", nil, nil), 503)
		b.quiet()
	})
}

// firstJob is the first job of the bridged printer.
func (r *cc2Rig) firstJob() string {
	r.t.Helper()
	out := &replicatorv1.ListJobsResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers/"+bridged+"/jobs", nil, out), 200)
	if len(out.GetJobs()) == 0 {
		r.t.Fatal("no jobs")
	}
	return out.GetJobs()[0].GetJobId()
}

// A bridged printer belongs to who bridged it first, and nothing of the owner's
// network gets anywhere.
func TestPrinterBridgeOwnerBindingAndNoSecretLeak(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "replicator.db")
	operator := "operator-0123456789-0123456789-01234"
	r := startBridged(t, func(cfg *ServerConfig) {
		cfg.DSN, cfg.OperatorToken, cfg.FakePrinters = db, config.NewSecret(operator), []string{"prt_sim"}
	})
	manifest := &commonv1.ServiceManifest{}
	r.want(r.do(http.MethodGet, "/ui/health", nil, nil)/100, 2)
	_ = r.do(http.MethodGet, "/ui/health", nil, manifest)
	if !slices.Equal(manifest.GetWsPaths(), []string{httpapi.BridgePath}) {
		t.Errorf("the service list has the WebSockets %q", manifest.GetWsPaths())
	}

	// Who may connect at all.
	for name, tc := range map[string]struct {
		header http.Header
		status int
	}{
		"nobody":                       {nil, 401},
		"a cookie":                     {http.Header{"Cookie": {"token=" + r.person + "; Authorization=Bearer " + r.person}}, 401},
		"a token that is none":         {bearer("x.y.z"), 401},
		"a person without it":          {bearer(r.token("usr_ann", "user")), 403},
		"an agent without it":          {bearer(r.token("agent-8", "agent")), 403},
		"the operator's token":         {bearer(operator), 403},
		"the token in the wrong place": {http.Header{"Sec-Websocket-Protocol": {r.person}}, 401},
	} {
		if ws, status, err := r.dial(tc.header); err == nil || status != tc.status {
			t.Errorf("%s: HTTP %d, want %d", name, status, tc.status)
			if ws != nil {
				_ = ws.Close()
			}
		}
	}
	r.want(r.do(http.MethodGet, httpapi.BridgePath, nil, nil), 400) // no WebSocket

	b := r.bridge(r.person, hello(true))
	b.idle(2)
	r.within("the status", func() bool {
		return r.bridgedStatus().GetState() == replicatorv1.PrinterState_PRINTER_STATE_IDLE
	})
	eve := r.token("usr_eve", "user")
	for _, id := range []string{bridged, "prt_real", "prt_sim"} {
		h := hello(true)
		h.PrinterId, h.DisplayName = id, "Mine now"
		r.bridge(eve, h).wantClosed(1008)
	}
	for _, id := range []string{"prt_real", "prt_sim"} { // nor anybody else
		h := hello(true)
		h.PrinterId = id
		r.bridge(r.person, h).wantClosed(1008)
	}
	// It is as it was, and the owner's connection too.
	list := &replicatorv1.ListPrintersResponse{}
	r.want(r.do(http.MethodGet, "/v1/printers", nil, list), 200)
	names := map[string]string{}
	for _, p := range list.GetPrinters() {
		names[p.GetPrinterId()] = p.GetDisplayName()
	}
	if len(names) != 3 || names[bridged] != "Workshop" {
		t.Errorf("the printers are %v", names)
	}
	id := r.enqueueOn(bridged)
	r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
	b.reply(b.next(), notSent, "read_only")
	r.awaitJob(id, "QUEUED")

	// Every text of a frame that is not refused for it is dropped.
	b.observe(replicatorv1.PrinterState_PRINTER_STATE_PRINTING, &replicatorv1.BridgeDriverObservation{Condition: replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING})
	for _, s := range deviceSecrets[:3] {
		b.mu.Lock()
		b.last.Telemetry.Progress = &replicatorv1.PrintProgress{JobName: "/" + s + "/part " + s + ".gcode"}
		b.mu.Unlock()
		b.again()
	}
	r.within("the print", func() bool {
		return r.bridgedStatus().GetState() == replicatorv1.PrinterState_PRINTER_STATE_PRINTING
	})
	answers := func() string {
		var out strings.Builder
		for _, path := range []string{"/v1/printers", "/v1/printers/" + bridged + "/status", "/v1/printers/" + bridged + "/jobs", "/v1/jobs/" + id} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, r.url+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = bearer(r.person)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(&out, resp.Body)
			_ = resp.Body.Close()
		}
		return out.String()
	}
	seen := answers()
	b.link(3, replicatorv1.LinkPhase_LINK_PHASE_DOWN, "dial tcp 192.0.2.77: hunter2code", true)
	r.within("the link down", func() bool {
		return r.bridgedStatus().GetState() == replicatorv1.PrinterState_PRINTER_STATE_OFFLINE
	})
	seen += answers()
	_ = b.ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(1000, "bye from 192.0.2.77"), time.Now().Add(time.Second))
	r.within("the end of the connection", func() bool { return strings.Count(r.log.String(), "a bridge is gone") == 1 })
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	places := map[string]string{"an answer": seen, "the log": r.log.String(), "a frame": b.raw.String()}
	stored, err := filepath.Glob(db + "*")
	if err != nil || len(stored) == 0 {
		t.Fatalf("the database: %v, %v", stored, err)
	}
	for _, f := range stored {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		places["the database"] += string(raw)
	}
	if !strings.Contains(places["the database"], "usr_kim") {
		t.Error("the database has no owner")
	}
	for where, text := range places {
		for _, s := range append(slices.Clone(deviceSecrets), r.person, "Mine now") {
			if strings.Contains(text, s) {
				t.Errorf("%s has %.20q", where, s)
			}
		}
	}
}

// A worker that is no person fills the queue of a user's printer, a person confirms
// that the bed is clear, and the printer gets exactly one start.
func TestBridgeQueueEndToEnd(t *testing.T) {
	t.Parallel()
	r := startBridged(t, nil)
	b := r.bridge(r.person, hello(true))
	b.idle(2)
	worker := r.token("agent-7", "agent")
	var id string
	r.as(worker, func() { id = r.enqueueOn(bridged) })
	var body map[string]any
	r.within("a ready printer", func() bool { body = r.confirmBody(id); return body != nil })
	r.as(worker, func() {
		r.want(r.post(id, "confirmation-challenge", nil), 403)
		r.want(r.post(id, "confirm-start", body), 403)
	})
	b.quiet() // neither the connection nor the job starts anything
	body = r.confirmBody(id)
	body["bed_clear_confirmed"] = false
	r.want(r.post(id, "confirm-start", body), 400)
	b.quiet()

	start := b.start(id)
	o := start.GetStart().GetOptions()
	if o.GetBedType() != "Smooth Plate" || !o.GetBedLeveling() || !o.GetTimelapse() || len(o.GetSlotMap()) != 1 || o.GetSlotMap()[0].GetSlotId() != 2 {
		t.Errorf("the options are %v", o)
	}
	b.reply(start, accepted, "")
	r.awaitJob(id, "PRINTING")
	attempt := start.GetStart().GetAttemptId()
	show := func(state replicatorv1.PrinterState, c replicatorv1.BridgeDriverCondition) {
		cause := replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_UNSPECIFIED
		if c == replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSED {
			cause = replicatorv1.BridgePauseCause_BRIDGE_PAUSE_CAUSE_REQUESTED
		}
		b.observe(state, &replicatorv1.BridgeDriverObservation{Condition: c, PauseCause: cause, AttemptId: attempt})
	}
	show(replicatorv1.PrinterState_PRINTER_STATE_PRINTING, replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING)
	r.within("the pause", func() bool { return r.post(id, "pause", nil) == 200 })
	if c := b.next(); c.GetPause() == nil {
		t.Fatalf("%v, want the pause", c)
	} else {
		b.reply(c, accepted, "")
	}
	show(replicatorv1.PrinterState_PRINTER_STATE_PAUSED, replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PAUSED)
	r.awaitJob(id, "PAUSED")
	var p *replicatorv1.JobPause
	r.within("a pause that can be resumed", func() bool { p = r.job(id).GetPause(); return p != nil })
	r.want(r.post(id, "resume", map[string]any{
		"expected_pause_generation":      fmt.Sprint(p.GetPauseGeneration()),
		"expected_connection_generation": fmt.Sprint(p.GetConnectionGeneration()),
	}), 200)
	if c := b.next(); c.GetResume() == nil {
		t.Fatalf("%v, want the resume", c)
	} else {
		b.reply(c, accepted, "")
	}
	show(replicatorv1.PrinterState_PRINTER_STATE_PRINTING, replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_PRINTING)
	r.awaitJob(id, "PRINTING")
	show(replicatorv1.PrinterState_PRINTER_STATE_IDLE, replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_COMPLETED)
	r.awaitJob(id, "COMPLETED")
	b.quiet()
	r.wantOnlyReads() // the daemon's own printer had no part in it
}

// An emergency stop overtakes an upload and counts only once the printer has
// accepted it.
func TestBridgeEmergencyStop(t *testing.T) {
	t.Parallel()
	for name, outcome := range map[string]replicatorv1.BridgeCommandOutcome{"accepted": accepted, "unknown": unknown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startBridged(t, nil)
			b := r.bridge(r.person, hello(true))
			b.idle(2)
			id := r.enqueueOn(bridged)
			r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
			if up := b.next(); up.GetUpload() == nil { // it is not answered
				t.Fatalf("%v, want the upload", up)
			}
			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			defer cancel()
			done := make(chan int, 1)
			go func() {
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/v1/printers/"+bridged+"/emergency-stop", nil)
				req.Header = bearer(r.person)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					done <- 0
					return
				}
				_ = resp.Body.Close()
				done <- resp.StatusCode
			}()
			stop := b.next()
			if stop.GetEmergencyStop() == nil {
				t.Fatalf("%v, want the stop", stop)
			}
			b.reply(stop, outcome, "")
			want := http.StatusNoContent
			if outcome != accepted {
				want = http.StatusServiceUnavailable
			}
			if code := <-done; code != want {
				t.Errorf("HTTP %d, want %d", code, want)
			}
			r.awaitJob(id, "DISPATCH_UNKNOWN")
			b.quiet()
		})
	}
}
