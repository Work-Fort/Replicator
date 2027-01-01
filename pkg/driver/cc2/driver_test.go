package cc2

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

const (
	serial   = printertest.SerialNumber
	code     = printertest.AccessCode
	fileName = "attempt_01234567-89ab-4def-8123-456789abcdef.gcode"

	accepted  = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_ACCEPTED
	refused   = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_REFUSED
	unsentOut = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_NOT_SENT
	unknown   = replicatorv1.BridgeCommandOutcome_BRIDGE_COMMAND_OUTCOME_UNKNOWN

	readOnly     = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_READ_ONLY
	mismatch     = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_GENERATION_MISMATCH
	disconnected = replicatorv1.BridgeNotSentReason_BRIDGE_NOT_SENT_REASON_DISCONNECTED

	up   = replicatorv1.LinkPhase_LINK_PHASE_UP
	down = replicatorv1.LinkPhase_LINK_PHASE_DOWN
)

// The methods of the verbs.
const (
	mEmergencyStop = 1007
	mStart         = 1020
	mPause         = 1021
	mCancel        = 1022
	mResume        = 1023
	mAutoRefill    = 2004
)

// responder answers discovery at one address with a serial number ("": not at
// all).
type responder struct {
	serial atomic.Value
	port   int
}

func newResponder(t *testing.T, ip string, port int, sn string) *responder {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	r := &responder{port: pc.LocalAddr().(*net.UDPAddr).Port}
	r.serial.Store(sn)
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if bytes.Contains(buf[:n], []byte(code)) {
				t.Error("discovery carried the access code")
			}
			if sn := r.serial.Load().(string); sn != "" {
				_, _ = fmt.Fprintf(writerTo{pc, from}, `{"id":0,"result":{"host_name":"CC2","machine_model":"Centauri Carbon 2","sn":%q,"token_status":1,"lan_status":1}}`, sn)
			}
		}
	}()
	return r
}

type writerTo struct {
	net.PacketConn
	to net.Addr
}

func (w writerTo) Write(b []byte) (int, error) { return w.WriteTo(b, w.to) }

func listen(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// uploads is the printer's HTTP side.
type uploads struct {
	mu      sync.Mutex
	tokens  []string
	body    bytes.Buffer
	handler http.HandlerFunc // instead of accepting a part
	port    int
}

func newUploads(t *testing.T) *uploads {
	u := &uploads{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.tokens = append(u.tokens, r.Header.Get("X-Token"))
		u.body.Write(b)
		h := u.handler
		u.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"error_code":0}`)
	}))
	t.Cleanup(srv.Close)
	u.port = srv.Listener.Addr().(*net.TCPAddr).Port
	return u
}

func (u *uploads) answer(h http.HandlerFunc) { u.mu.Lock(); u.handler = h; u.mu.Unlock() }
func (u *uploads) count() int                { u.mu.Lock(); defer u.mu.Unlock(); return len(u.tokens) }

// rig is a driver with everything that it told.
type rig struct {
	*Driver
	fp    *printertest.Printer
	disc  *responder
	http  *uploads
	allow atomic.Bool

	mu        sync.Mutex
	links     []*replicatorv1.BridgeLinkUpdate
	causes    []error
	telemetry []*replicatorv1.BridgeTelemetry
}

func newRig(t *testing.T, mod func(*Config)) *rig {
	t.Helper()
	r := &rig{fp: printertest.New(t), disc: newResponder(t, "127.0.0.1", 0, serial), http: newUploads(t)}
	r.fp.SetResponder(func(method int, _ json.RawMessage) map[string]any {
		if method == 1002 {
			return map[string]any{
				"machine_status": map[string]any{"status": 1, "sub_status": 0},
				"heater_bed":     map[string]any{"temperature": 21.5, "target": 0},
			}
		}
		return nil
	})
	cfg := Config{
		Host: "127.0.0.1", PinnedSerial: serial, AccessCode: code, AllowControl: r.allow.Load,
		ReconnectInterval: 20 * time.Millisecond, ProbeTimeout: 200 * time.Millisecond,
		Discovery: DiscoverOptions{Port: r.disc.port, Targets: []string{"127.0.0.1"}},
		MQTTPort:  r.fp.Port, HTTPPort: r.http.port,
	}
	if mod != nil {
		mod(&cfg)
	}
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Driver = d
	return r
}

func (r *rig) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := r.Run(ctx, Handler{
			OnLink: func(u *replicatorv1.BridgeLinkUpdate, cause error) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.links, r.causes = append(r.links, u), append(r.causes, cause)
			},
			OnTelemetry: func(b *replicatorv1.BridgeTelemetry) {
				r.mu.Lock()
				defer r.mu.Unlock()
				r.telemetry = append(r.telemetry, b)
			},
		}); !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}

// connect starts the driver, and returns its generation once it has a status.
func (r *rig) connect(t *testing.T) uint64 {
	t.Helper()
	r.start(t)
	eventually(t, "a status", func() bool { return r.lastTelemetry() != nil })
	return r.Link().GetLocalLinkGen()
}

func (r *rig) lastTelemetry() *replicatorv1.BridgeTelemetry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.telemetry) == 0 {
		return nil
	}
	return r.telemetry[len(r.telemetry)-1]
}

// failure returns the first update with a cause like target.
func (r *rig) failure(target error) *replicatorv1.BridgeLinkUpdate {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, err := range r.causes {
		if errors.Is(err, target) {
			return r.links[i]
		}
	}
	return nil
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func startCommand() *replicatorv1.BridgeStartCommand {
	return &replicatorv1.BridgeStartCommand{Filename: fileName, Options: &replicatorv1.PrintOptions{BedType: "Textured PEI Plate"}}
}

// verbs are all seven, each run to its outcome.
func (r *rig) verbs(t *testing.T) map[string]func(gen uint64) error {
	wait := func(p *Pending, err error) error {
		if err != nil {
			return err
		}
		return p.Wait(t.Context())
	}
	return map[string]func(uint64) error{
		"upload": func(g uint64) error {
			return r.Upload(t.Context(), g, strings.NewReader("G28\n"), fileName, 4)
		},
		"set_auto_refill": func(g uint64) error { return wait(r.SetAutoRefill(g, true)) },
		"start":           func(g uint64) error { return wait(r.Start(g, startCommand())) },
		"pause":           func(g uint64) error { return wait(r.Pause(g)) },
		"resume":          func(g uint64) error { return wait(r.Resume(g)) },
		"cancel":          func(g uint64) error { return wait(r.Cancel(g)) },
		"emergency_stop":  func(g uint64) error { return wait(r.EmergencyStop(g)) },
	}
}

// commands counts what the printer was told to do.
func (r *rig) commands() int {
	n := r.http.count()
	for _, m := range []int{mEmergencyStop, mStart, mPause, mCancel, mResume, mAutoRefill} {
		n += len(r.fp.RequestsFor(m))
	}
	return n
}

func wantReply(t *testing.T, what string, err error, o replicatorv1.BridgeCommandOutcome, reason replicatorv1.BridgeNotSentReason, code string) {
	t.Helper()
	if got := Reply("c", err); got.Outcome != o || got.NotSentReason != reason || got.ErrorCode != code {
		t.Errorf("%s: %v, want %v, %v, %q (%v)", what, got, o, reason, code, err)
	}
	if errors.Is(err, ErrNotSent) != (o == unsentOut) {
		t.Errorf("%s: ErrNotSent does not go with %v: %v", what, o, err)
	}
}

// The cached address answers as another device: it gets no credential, the link
// is down with a new generation, and only an address with the right serial number
// is connected to.
func TestBridgeChangedEndpointNoSecret(t *testing.T) {
	// The other device, on the same ports as the printer.
	var mqttDials, httpDials atomic.Int32
	count := func(ln net.Listener, n *atomic.Int32) {
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				n.Add(1)
				_ = c.Close()
			}
		}()
	}
	mqttLn, httpLn := listen(t, "127.0.0.1:0"), listen(t, "127.0.0.1:0")
	mqttPort, httpPort := mqttLn.Addr().(*net.TCPAddr).Port, httpLn.Addr().(*net.TCPAddr).Port
	count(mqttLn, &mqttDials)
	count(httpLn, &httpDials)
	impostor := newResponder(t, "127.0.0.1", 0, "F01OTHERSERIAL9")
	moved := newResponder(t, "127.0.0.2", impostor.port, "") // not there yet
	fp := printertest.NewOnListener(t, listen(t, fmt.Sprintf("127.0.0.2:%d", mqttPort)))

	r := newRig(t, func(c *Config) {
		c.Discovery = DiscoverOptions{Port: impostor.port, Targets: []string{"127.0.0.1", "127.0.0.2"}}
		c.MQTTPort, c.HTTPPort = mqttPort, httpPort
	})
	r.allow.Store(true)
	before := r.Link().GetLocalLinkGen()
	r.start(t)
	eventually(t, "the mismatch", func() bool { return r.failure(ErrSerialMismatch) != nil })
	u := r.failure(ErrSerialMismatch)
	if u.GetLocalLinkGen() <= before || u.GetLink().GetPhase() != down || u.GetLink().GetReason() != "serial_mismatch" {
		t.Errorf("after the mismatch: %v, was generation %d", u, before)
	}
	for name, verb := range r.verbs(t) {
		if err := verb(r.Link().GetLocalLinkGen()); !errors.Is(err, ErrNotSent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(fp.Connects()); n != 0 {
		t.Errorf("connected %d times to an address that did not say who it is", n)
	}

	moved.serial.Store(serial)
	eventually(t, "the printer at its new address", func() bool { return r.Link().GetLink().GetPhase() == up })
	if r.Host() != "127.0.0.2" {
		t.Errorf("host %q", r.Host())
	}
	if g := r.Link().GetLocalLinkGen(); g <= u.GetLocalLinkGen() {
		t.Errorf("generation %d after %d", g, u.GetLocalLinkGen())
	}
	if c := fp.Connects(); len(c) != 1 || c[0].Password != code {
		t.Errorf("the printer got %d connections", len(c))
	}
	if m, h := mqttDials.Load(), httpDials.Load(); m != 0 || h != 0 {
		t.Errorf("the other device got %d MQTT and %d HTTP connections", m, h)
	}
}

// The address changes hands, or falls silent, while the link is up: an upload
// sends nothing there, and ends the link.
func TestUploadChangedEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name, sn, code string
		want           error
	}{
		{"another serial", "F01OTHERSERIAL9", "serial_mismatch", ErrSerialMismatch},
		{"silent", "", "endpoint_unverified", ErrEndpointUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			r.allow.Store(true)
			gen := r.connect(t)
			r.disc.serial.Store(tc.sn)
			err := r.verbs(t)["upload"](gen)
			wantReply(t, "upload", err, unsentOut, disconnected, tc.code)
			if !errors.Is(err, tc.want) {
				t.Errorf("upload: %v", err)
			}
			if g := r.Link().GetLocalLinkGen(); g <= gen {
				t.Errorf("generation %d, was %d", g, gen)
			}
			_, err = r.Pause(gen)
			wantReply(t, "pause", err, unsentOut, mismatch, "generation_mismatch")
			eventually(t, "the cause", func() bool { return r.failure(tc.want) != nil })
			if n := r.commands(); n != 0 {
				t.Errorf("%d commands or uploads were sent", n)
			}
			if n := len(r.fp.Connects()); n != 1 {
				t.Errorf("%d connections", n)
			}
		})
	}
}

// Without the user's permission the driver follows the printer and does nothing
// to it; with it, all verbs work.
func TestPrinterBridgeReadOnlyRefusesAllMutations(t *testing.T) {
	r := newRig(t, nil)
	gen := r.connect(t)
	b := r.lastTelemetry()
	if b.GetLocalLinkGen() != gen || b.GetObservedAt() == nil || b.GetTelemetry().GetState() != replicatorv1.PrinterState_PRINTER_STATE_IDLE ||
		b.GetTelemetry().GetBedTemp().GetCurrentC() != 21.5 || b.GetTelemetry().GetNozzleTemp() != nil ||
		b.GetObservation().GetCondition() != replicatorv1.BridgeDriverCondition_BRIDGE_DRIVER_CONDITION_IDLE {
		t.Errorf("telemetry: %v", b)
	}
	if r.Link().GetAllowControl() {
		t.Error("control is on")
	}
	verbs := r.verbs(t)
	if len(verbs) != 7 {
		t.Fatalf("%d verbs", len(verbs))
	}
	for name, verb := range verbs {
		wantReply(t, name, verb(gen), unsentOut, readOnly, "read_only")
	}
	if n := r.commands(); n != 0 {
		t.Fatalf("%d commands were sent", n)
	}

	r.allow.Store(true)
	for name, verb := range verbs {
		wantReply(t, name, verb(gen), accepted, 0, "")
	}
	if n := r.commands(); n != 7 {
		t.Errorf("%d commands were sent, want 7", n)
	}
	for name, verb := range verbs {
		wantReply(t, name, verb(gen+1), unsentOut, mismatch, "generation_mismatch")
	}

	// Nil is read-only too.
	r = newRig(t, func(c *Config) { c.AllowControl = nil })
	gen = r.connect(t)
	for name, verb := range r.verbs(t) {
		wantReply(t, name+" by default", verb(gen), unsentOut, readOnly, "read_only")
	}
}

// Each connection and each loss of one is a new generation.
func TestGenerations(t *testing.T) {
	r := newRig(t, nil)
	r.allow.Store(true)
	gen := r.connect(t)
	r.fp.Kick(r.cfg.ClientID)
	eventually(t, "a new connection", func() bool {
		l := r.Link()
		return l.GetLink().GetPhase() == up && l.GetLocalLinkGen() > gen
	})
	r.mu.Lock()
	var gens []uint64
	for _, u := range r.links {
		gens = append(gens, u.GetLocalLinkGen())
	}
	r.mu.Unlock()
	if want := []uint64{gen - 1, gen, gen + 1, gen + 2}; !slices.Equal(gens, want) {
		t.Errorf("generations %v, want %v", gens, want)
	}
	_, err := r.Pause(gen)
	wantReply(t, "a command for the old connection", err, unsentOut, mismatch, "generation_mismatch")
}

// A command that left is never ErrNotSent, whatever becomes of it.
func TestOutcomes(t *testing.T) {
	r := newRig(t, nil)
	r.allow.Store(true)
	gen := r.connect(t)
	answer := func(result map[string]any) {
		r.fp.SetResponder(func(int, json.RawMessage) map[string]any { return result })
	}
	answer(map[string]any{"error_code": 1009})
	wantReply(t, "busy", r.verbs(t)["start"](gen), refused, 0, "printer_error_1009")
	answer(map[string]any{"error_code": 9999})
	wantReply(t, "an unknown error", r.verbs(t)["start"](gen), unknown, 0, "outcome_unknown")
	bad := startCommand()
	bad.Options.BedType = "Glass"
	_, err := r.Start(gen, bad)
	wantReply(t, "an unknown plate", err, unsentOut, 0, "not_sent")

	answer(map[string]any{"_noreply": true})
	n := len(r.fp.RequestsFor(mStart))
	p, err := r.Start(gen, startCommand())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the start", func() bool { return len(r.fp.RequestsFor(mStart)) == n+1 })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	wantReply(t, "no answer in time", p.Wait(ctx), unknown, 0, "outcome_unknown")
	r.fp.Kick(r.cfg.ClientID)
	wantReply(t, "connection lost", p.Wait(t.Context()), unknown, 0, "outcome_unknown")
	eventually(t, "a new connection", func() bool { return r.Link().GetLocalLinkGen() == gen+2 })
	if got := len(r.fp.RequestsFor(mStart)); got != n+1 {
		t.Errorf("the start was repeated: %d", got-n)
	}
}

func TestUploadOutcomes(t *testing.T) {
	r := newRig(t, nil)
	r.allow.Store(true)
	gen := r.connect(t)
	big := bytes.Repeat([]byte("G1 X1\n"), 400_000) // three parts
	put := func() error { return r.Upload(t.Context(), gen, bytes.NewReader(big), fileName, int64(len(big))) }

	if err := put(); err != nil || !bytes.Equal(r.http.body.Bytes(), big) || r.http.count() != 3 {
		t.Fatalf("upload: %v, %d parts", err, r.http.count())
	}
	if r.http.tokens[0] != code {
		t.Error("the printer did not get its access code")
	}
	for name, f := range map[string]func() error{
		"short":  func() error { return r.Upload(t.Context(), gen, strings.NewReader("G28"), fileName, 4) },
		"long":   func() error { return r.Upload(t.Context(), gen, strings.NewReader("G28\n\n"), fileName, 4) },
		"path":   func() error { return r.Upload(t.Context(), gen, strings.NewReader("G28\n"), "../a.gcode", 4) },
		"header": func() error { return r.Upload(t.Context(), gen, strings.NewReader("G28\n"), "a\r\nb", 4) },
		"empty":  func() error { return r.Upload(t.Context(), gen, strings.NewReader(""), fileName, 0) },
		"cancelled": func() error {
			c, x := context.WithCancel(t.Context())
			x()
			return r.Upload(c, gen, strings.NewReader("G28\n"), fileName, 4)
		},
	} {
		if err := f(); !errors.Is(err, ErrNotSent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := r.http.count(); n != 3 {
		t.Errorf("%d parts were sent that should not have been", n-3)
	}

	r.http.answer(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"error_code":1009}`) })
	wantReply(t, "busy", put(), refused, 0, "printer_error_1009")
	r.http.answer(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	wantReply(t, "connection lost", put(), unknown, 0, "outcome_unknown")
	// Control is withdrawn half-way.
	n := r.http.count()
	r.http.answer(func(w http.ResponseWriter, _ *http.Request) {
		r.allow.Store(false)
		_, _ = io.WriteString(w, `{"error_code":0}`)
	})
	wantReply(t, "control withdrawn", put(), unknown, 0, "outcome_unknown")
	if got := r.http.count() - n; got != 1 {
		t.Errorf("%d parts after control was withdrawn", got-1)
	}
	r.allow.Store(true)

	// A redirect is not followed: the access code stays with the printer.
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	r.http.answer(func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, other.URL, http.StatusTemporaryRedirect)
	})
	wantReply(t, "redirected", put(), unknown, 0, "outcome_unknown")
	if elsewhere.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

// An emergency stop does not wait for an upload under way, and an upload that has
// not begun to write does not begin any more.
func TestEmergencyStopPreempts(t *testing.T) {
	r := newRig(t, nil)
	r.allow.Store(true)
	gen := r.connect(t)
	pr, pw := io.Pipe()
	waiting := make(chan error, 1)
	go func() { waiting <- r.Upload(t.Context(), gen, pr, fileName, 4) }()
	if _, err := pw.Write([]byte("G2")); err != nil { // it is being read
		t.Fatal(err)
	}
	wantReply(t, "the stop", r.verbs(t)["emergency_stop"](gen), accepted, 0, "")
	_, _ = pw.Write([]byte("8\n"))
	_ = pw.Close()
	wantReply(t, "the waiting upload", <-waiting, unsentOut, 0, "emergency_stop")
	if n := r.http.count(); n != 0 {
		t.Errorf("%d parts were sent", n)
	}
}

func TestProbeHost(t *testing.T) {
	d := newResponder(t, "127.0.0.1", 0, serial)
	p, err := ProbeHost(t.Context(), "127.0.0.1", DiscoverOptions{Port: d.port})
	want := DiscoveredPrinter{Host: "127.0.0.1", Name: "CC2", Model: "Centauri Carbon 2", SerialNumber: serial, AccessCodeRequired: true, LANOnly: true}
	if err != nil || p != want {
		t.Errorf("%+v, %v", p, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	found, err := Discover(ctx, DiscoverOptions{Port: d.port, Targets: []string{"127.0.0.1"}})
	if err != nil || len(found) != 1 || found[0] != want {
		t.Errorf("%+v, %v", found, err)
	}
	d.serial.Store("")
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := ProbeHost(ctx, "127.0.0.1", DiscoverOptions{Port: d.port}); !errors.Is(err, ErrEndpointUnverified) {
		t.Errorf("no answer: %v", err)
	}
}

func TestNewNeedsPinnedSerial(t *testing.T) {
	for _, sn := range []string{"", "a/b", "+", "#", "a b"} {
		if _, err := New(Config{Host: "127.0.0.1", PinnedSerial: sn}); err == nil {
			t.Errorf("%q was taken for a serial number", sn)
		}
	}
}

// The package can be imported by other programs: of Replicator it takes only the
// printer's protocol and the domain's types. And a Driver can do no more to a
// printer than the bridge's verbs.
func TestPackageImportBoundaries(t *testing.T) {
	const module = "github.com/Work-Fort/Replicator/"
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	allowed := []string{"pkg/driver/cc2", "pkg/driver", "internal/domain", "internal/infra/printer"}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, module+"pkg/driver/cc2") {
		t.Fatalf("go list does not list the package: %q", out)
	}
	for _, dep := range deps {
		if p, ok := strings.CutPrefix(dep, module); ok && !slices.Contains(allowed, p) {
			t.Errorf("imports %s", p)
		}
		if dep == "database/sql" {
			t.Errorf("imports %s", dep)
		}
	}

	var methods []string
	for m := range reflect.TypeFor[*Driver]().Methods() {
		methods = append(methods, m.Name)
	}
	want := []string{"Cancel", "EmergencyStop", "Host", "Link", "Pause", "Resume", "Run", "SetAutoRefill", "Start", "Upload"}
	if !slices.Equal(methods, want) {
		t.Errorf("a Driver has the methods %v, want %v", methods, want)
	}
}
