package printer

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

// daemonLink is every port the daemon uses a Link as.
type daemonLink interface {
	domain.Printer
	domain.StatusStream
	domain.StatusFollower
	domain.HealthChecker
}

const linkClientID = "1_PC_1234567890"

// newLink returns a link to the fake printer, as the ports it implements.
// mod, if set, changes the dial options.
func newLink(t *testing.T, fp *printertest.Printer, mod func(*Options)) daemonLink {
	t.Helper()
	return newLinkResolving(t, func(context.Context) (Options, error) {
		o := fakeOptions(fp)
		o.ClientID = linkClientID
		if mod != nil {
			mod(&o)
		}
		return o, nil
	})
}

// newLinkResolving returns a link that gets its dial options from resolve.
func newLinkResolving(t *testing.T, resolve func(context.Context) (Options, error)) daemonLink {
	t.Helper()
	return NewLink(resolve, 5*time.Second)
}

// stream is one running Stream call.
type stream struct {
	cancel    context.CancelFunc
	connected chan domain.Connection
	statuses  chan *domain.Status
	done      chan error
}

// startStream runs one Stream call of l on its own goroutine. It is
// cancelled, and waited for, when the test ends.
func startStream(t *testing.T, l domain.StatusStream) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &stream{
		cancel:    cancel,
		connected: make(chan domain.Connection, 1),
		statuses:  make(chan *domain.Status, 64),
		done:      make(chan error, 1),
	}
	go func() {
		s.done <- l.Stream(ctx, domain.StreamHandler{
			OnConnected: func(c domain.Connection) { s.connected <- c },
			OnStatus: func(st *domain.Status) {
				select {
				case s.statuses <- st:
				default:
				}
			},
		})
		close(s.done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-s.done:
			_ = err // a test that cares has read it with waitDone
		case <-time.After(10 * time.Second):
			t.Error("Stream did not return after cancel")
		}
	})
	return s
}

// waitConnected waits for the stream's connection.
func (s *stream) waitConnected(t *testing.T) domain.Connection {
	t.Helper()
	select {
	case c := <-s.connected:
		return c
	case err := <-s.done:
		t.Fatalf("Stream ended before it connected: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Stream did not connect")
	}
	return domain.Connection{}
}

// waitDone waits for the Stream call to return and gives its error.
func (s *stream) waitDone(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Stream did not return")
	}
	return nil
}

// linkCommands are commands of each port a Link forwards, for tests that
// only care whether a command gets through.
var linkCommands = []struct {
	name string
	run  func(ctx context.Context, p domain.Printer) error
}{
	{"Connect", func(ctx context.Context, p domain.Printer) error { return p.Connect(ctx) }},
	{"Status", func(ctx context.Context, p domain.Printer) error { _, err := p.Status(ctx); return err }},
	{"Attributes", func(ctx context.Context, p domain.Printer) error { _, err := p.Attributes(ctx); return err }},
	{"DiskInfo", func(ctx context.Context, p domain.Printer) error { _, err := p.DiskInfo(ctx); return err }},
	{"History", func(ctx context.Context, p domain.Printer) error { _, err := p.History(ctx); return err }},
	{"CanvasStatus", func(ctx context.Context, p domain.Printer) error { _, err := p.CanvasStatus(ctx); return err }},
	{"ListFiles", func(ctx context.Context, p domain.Printer) error {
		_, err := p.ListFiles(ctx, domain.FileListParams{})
		return err
	}},
	{"FileDetail", func(ctx context.Context, p domain.Printer) error {
		_, err := p.FileDetail(ctx, domain.StorageLocal, "part.gcode", "")
		return err
	}},
	{"FileThumbnail", func(ctx context.Context, p domain.Printer) error {
		_, err := p.FileThumbnail(ctx, domain.StorageLocal, "part.gcode")
		return err
	}},
	{"UploadFile", func(ctx context.Context, p domain.Printer) error {
		return p.UploadFile(ctx, "/work/part.gcode", "part.gcode", nil)
	}},
	{"DeleteFiles", func(ctx context.Context, p domain.Printer) error {
		return p.DeleteFiles(ctx, domain.StorageLocal, []string{"part.gcode"})
	}},
	{"StartPrint", func(ctx context.Context, p domain.Printer) error {
		return p.StartPrint(ctx, domain.StartPrintParams{Filename: "part.gcode"})
	}},
	{"PausePrint", func(ctx context.Context, p domain.Printer) error { return p.PausePrint(ctx) }},
	{"ResumePrint", func(ctx context.Context, p domain.Printer) error { return p.ResumePrint(ctx) }},
	{"StopPrint", func(ctx context.Context, p domain.Printer) error { return p.StopPrint(ctx) }},
	{"EmergencyStop", func(ctx context.Context, p domain.Printer) error { return p.EmergencyStop(ctx) }},
	{"SetTemperature", func(ctx context.Context, p domain.Printer) error {
		return p.SetTemperature(ctx, domain.TemperatureParams{})
	}},
	{"SetFans", func(ctx context.Context, p domain.Printer) error { return p.SetFans(ctx, domain.FanParams{}) }},
	{"SetLight", func(ctx context.Context, p domain.Printer) error { return p.SetLight(ctx, true) }},
	{"SetSpeedMode", func(ctx context.Context, p domain.Printer) error { return p.SetSpeedMode(ctx, 1) }},
	{"HomeAxes", func(ctx context.Context, p domain.Printer) error { return p.HomeAxes(ctx, "xyz") }},
	{"MoveAxis", func(ctx context.Context, p domain.Printer) error { return p.MoveAxis(ctx, "z", 1) }},
	{"SetAutoRefill", func(ctx context.Context, p domain.Printer) error { return p.SetAutoRefill(ctx, true) }},
	{"LoadFilament", func(ctx context.Context, p domain.Printer) error { return p.LoadFilament(ctx, 0, 0) }},
	{"UnloadFilament", func(ctx context.Context, p domain.Printer) error { return p.UnloadFilament(ctx, 0, 0) }},
	{"Snapshot", func(ctx context.Context, p domain.Printer) error { _, err := p.Snapshot(ctx); return err }},
}

// checkNotConnected checks that every command, and the health check, fail
// as "not connected" because of cause, and say publicly only wantPublic.
func checkNotConnected(t *testing.T, l daemonLink, cause error, wantPublic string) {
	t.Helper()
	ctx := context.Background()
	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, domain.ErrNotConnected) {
			t.Errorf("%s: err %v, want domain.ErrNotConnected", name, err)
			return
		}
		if cause != nil && !errors.Is(err, cause) {
			t.Errorf("%s: err %v does not wrap %v", name, err, cause)
		}
		if got := domain.PublicMessage(err); got != wantPublic {
			t.Errorf("%s: public message %q, want %q", name, got, wantPublic)
		}
	}
	for _, c := range linkCommands {
		check(c.name, c.run(ctx, l))
	}
	check("Ping", l.Ping(ctx))
	if l.Connected(ctx) {
		t.Error("Connected = true")
	}
	if st := l.LatestStatus(ctx); st != nil {
		t.Errorf("LatestStatus = %+v, want nil", st)
	}
}

// After a failed dial every command fails with domain.ErrNotConnected, which
// wraps why the dial failed.
func TestLinkNotConnectedAfterFailedDial(t *testing.T) {
	noPrinter := &domain.Error{Kind: domain.ErrNoPrinter, Msg: "no printer host: set host"}
	for _, tc := range []struct {
		name       string
		setup      func(fp *printertest.Printer)
		mod        func(*Options)
		resolveErr error
		cause      error
		wantPublic string
	}{
		{name: "access code rejected",
			mod:        func(o *Options) { o.AccessCode = "wrong1" },
			cause:      domain.ErrUnauthorized,
			wantPublic: "not connected to the printer: the printer rejected the access code"},
		{name: "too many clients",
			setup: func(fp *printertest.Printer) { fp.SetRegisterReply("too many clients") },
			cause: domain.ErrTooManyClients,
			wantPublic: "not connected to the printer: the printer allows only a few registered clients and its limit is reached; " +
				"close another client (a second slicer, pycentauri) and retry"},
		{name: "registration refused",
			setup:      func(fp *printertest.Printer) { fp.SetRegisterReply("not today") },
			wantPublic: "not connected to the printer: the printer rejected the client registration: not today"},
		{name: "no printer resolved",
			resolveErr: noPrinter,
			cause:      domain.ErrNoPrinter,
			wantPublic: "not connected to the printer: no printer host: set host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := newFakePrinter(t)
			if tc.setup != nil {
				tc.setup(fp)
			}
			l := newLink(t, fp, tc.mod)
			if tc.resolveErr != nil {
				l = newLinkResolving(t, func(context.Context) (Options, error) { return Options{}, tc.resolveErr })
			}
			called := false
			err := l.Stream(context.Background(), domain.StreamHandler{OnConnected: func(domain.Connection) { called = true }})
			if err == nil || called {
				t.Fatalf("Stream: err %v, OnConnected called %v; want the dial error", err, called)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Errorf("Stream: err %v, want %v", err, tc.cause)
			}
			if errors.Is(err, domain.ErrNotConnected) {
				t.Errorf("Stream: the dial error %v is itself ErrNotConnected", err)
			}
			checkNotConnected(t, l, tc.cause, tc.wantPublic)
			if tc.resolveErr != nil && len(fp.Connects()) != 0 {
				t.Errorf("dialed %d times without a printer", len(fp.Connects()))
			}
		})
	}
}

// While Stream runs, every command goes out over its connection: the
// printer sees one client.
func TestLinkCommandsUseTheStreamConnection(t *testing.T) {
	fp := newFakePrinter(t)
	l := newLink(t, fp, nil)
	s := startStream(t, l)
	conn := s.waitConnected(t)
	if conn.Host != "127.0.0.1" || conn.ClientID != linkClientID {
		t.Errorf("connected as %+v, want 127.0.0.1 as %s", conn, linkClientID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name   string
		run    func() error
		method Method // 0: no request to the printer
	}{
		{"Connect", func() error { return l.Connect(ctx) }, 0},
		{"Ping", func() error { return l.Ping(ctx) }, 0},
		{"Status", func() error { _, err := l.Status(ctx); return err }, MethodGetBasicInfo},
		{"ListFiles", func() error { _, err := l.ListFiles(ctx, domain.FileListParams{}); return err }, MethodGetFileList},
		{"SetLight", func() error { return l.SetLight(ctx, true) }, MethodLightSwitch},
		{"PausePrint", func() error { return l.PausePrint(ctx) }, MethodPausePrint},
		{"SetAutoRefill", func() error { return l.SetAutoRefill(ctx, true) }, MethodSetAutoRefill},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err != nil {
				t.Fatal(err)
			}
			if tc.method == 0 {
				return
			}
			reqs := fp.RequestsFor(int(tc.method))
			if len(reqs) == 0 {
				t.Fatalf("no %s request reached the printer", tc.method)
			}
			for _, r := range reqs {
				if r.ClientID != linkClientID {
					t.Errorf("%s sent as %s, want the stream's client %s", tc.method, r.ClientID, linkClientID)
				}
			}
		})
	}
	if !l.Connected(ctx) {
		t.Error("Connected = false")
	}
	if c := fp.Connects(); len(c) != 1 || c[0].ClientID != linkClientID {
		t.Errorf("the printer saw %d connections (%+v), want 1 as %s", len(c), c, linkClientID)
	}
	if err := l.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := l.Ping(ctx); err != nil {
		t.Errorf("Ping after Close: %v (Close must leave the stream's connection alone)", err)
	}
}

// The stream's handler gets the pushed status, and LatestStatus has it too.
func TestLinkStreamDeliversStatus(t *testing.T) {
	fp := newFakePrinter(t)
	l := newLink(t, fp, nil)
	s := startStream(t, l)
	s.waitConnected(t)
	ctx := context.Background()
	deadline := time.After(10 * time.Second)
	// The push needs the full status the connection fetches by itself to
	// merge into. No other fetch may be under way: the fake printer answers
	// each with the same fixed status, so an answer that arrives behind the
	// push rightly replaces it.
	select {
	case <-s.statuses:
	case <-deadline:
		t.Fatal("the connection's first status did not reach OnStatus")
	}
	fp.Push(1, `{"print_status":{"current_layer":7}}`)
	for {
		select {
		case st := <-s.statuses:
			if st.PrintStatus.CurrentLayer != 7 {
				continue
			}
		case <-deadline:
			t.Fatal("the pushed status did not reach OnStatus")
		}
		break
	}
	if st := l.LatestStatus(ctx); st == nil || st.PrintStatus.CurrentLayer != 7 {
		t.Errorf("LatestStatus = %+v, want layer 7", st)
	}
}

// A command given while the very first dial is under way waits for it
// instead of failing.
func TestLinkCommandWaitsForFirstDial(t *testing.T) {
	for _, tc := range []struct {
		name string
		// dialFails: the dial the command waits for fails.
		dialFails bool
		// cancelCommand: the command's context ends while it waits.
		cancelCommand bool
		wantErr       []error // nil: the command succeeds
	}{
		{name: "dial succeeds"},
		{name: "dial fails", dialFails: true, wantErr: []error{domain.ErrNotConnected, domain.ErrTooManyClients}},
		{name: "command cancelled while waiting", cancelCommand: true,
			wantErr: []error{domain.ErrNotConnected, context.Canceled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := newFakePrinter(t)
			if tc.dialFails {
				fp.SetRegisterReply("too many clients")
			}
			resolving, release := make(chan struct{}), make(chan struct{})
			l := newLinkResolving(t, func(ctx context.Context) (Options, error) {
				close(resolving)
				select {
				case <-release:
				case <-ctx.Done():
					return Options{}, ctx.Err()
				}
				o := fakeOptions(fp)
				o.ClientID = linkClientID
				return o, nil
			})
			s := startStream(t, l)
			<-resolving // the first dial is under way and held

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() { _, err := l.Status(ctx); result <- err }()
			select {
			case err := <-result:
				t.Fatalf("Status returned %v while the first dial was under way", err)
			default:
			}

			if tc.cancelCommand {
				cancel()
			} else {
				close(release)
			}
			var err error
			select {
			case err = <-result:
			case <-time.After(10 * time.Second):
				t.Fatal("Status did not return")
			}
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("Status after the dial: %v", err)
				}
				s.waitConnected(t)
			}
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Errorf("err %v, want %v", err, want)
				}
			}
			if tc.cancelCommand {
				close(release)
			}
		})
	}
}

// When its context ends, Stream returns, the connection is closed, and the
// commands fail again.
func TestLinkStreamEndsOnCancel(t *testing.T) {
	fp := newFakePrinter(t)
	l := newLink(t, fp, nil)
	s := startStream(t, l)
	conn := s.waitConnected(t)
	if err := l.Ping(context.Background()); err != nil {
		t.Fatalf("Ping while connected: %v", err)
	}

	s.cancel()
	if err := s.waitDone(t); !errors.Is(err, context.Canceled) {
		t.Errorf("Stream returned %v, want context.Canceled", err)
	}
	eventually(t, "the connection to close", func() bool { return fp.Gone(conn.ClientID) })
	checkNotConnected(t, l, domain.ErrClosed, "not connected to the printer: the printer connection is closed")
	if c := fp.Connects(); len(c) != 1 {
		t.Errorf("the printer saw %d connections, want 1", len(c))
	}
}

// A lost connection ends the Stream call with the reason; commands fail
// until the next Stream call has dialed again, with freshly resolved
// options.
func TestLinkConnectionLostThenRestored(t *testing.T) {
	fp := newFakePrinter(t)
	var resolved atomic.Int32
	l := newLinkResolving(t, func(context.Context) (Options, error) {
		resolved.Add(1)
		o := fakeOptions(fp)
		o.ClientID = linkClientID
		return o, nil
	})
	first := startStream(t, l)
	first.waitConnected(t)

	fp.Kick(linkClientID)
	lost := first.waitDone(t)
	if lost == nil || errors.Is(lost, context.Canceled) {
		t.Fatalf("Stream returned %v after the connection dropped, want the reason", lost)
	}
	ctx := context.Background()
	if _, err := l.Status(ctx); !errors.Is(err, domain.ErrNotConnected) || !errors.Is(err, lost) {
		t.Errorf("Status between connections: %v, want ErrNotConnected wrapping %v", err, lost)
	}
	if err := l.Ping(ctx); !errors.Is(err, domain.ErrNotConnected) {
		t.Errorf("Ping between connections: %v, want ErrNotConnected", err)
	}
	if got := len(fp.Connects()); got != 1 {
		t.Errorf("%d connections after the drop, want 1: the link must not reconnect by itself", got)
	}

	second := startStream(t, l)
	second.waitConnected(t)
	if _, err := l.Status(ctx); err != nil {
		t.Errorf("Status on the new connection: %v", err)
	}
	if err := l.Ping(ctx); err != nil {
		t.Errorf("Ping on the new connection: %v", err)
	}
	if c := fp.Connects(); len(c) != 2 || c[1].ClientID != linkClientID {
		t.Errorf("connections %+v, want 2 as %s", c, linkClientID)
	}
	if got := resolved.Load(); got != 2 {
		t.Errorf("options resolved %d times, want once per dial (2)", got)
	}
}

// The daemon's client ID is fixed per host name, so a restart reuses the
// printer's registration, and differs between machines.
func TestDaemonClientID(t *testing.T) {
	seen := map[string]string{}
	for _, host := range []string{"workstation", "workstation.example", "printhost", "", "Workstation"} {
		t.Run("host "+host, func(t *testing.T) {
			id := DaemonClientID(host)
			if id != DaemonClientID(host) {
				t.Errorf("%q: not stable", host)
			}
			digits, ok := strings.CutPrefix(id, "1_PC_")
			if !ok || len(digits) != 10 || strings.Trim(digits, "0123456789") != "" || digits[0] == '0' {
				t.Errorf("%q: ID %q, want 1_PC_ and 10 digits", host, id)
			}
			if other, dup := seen[id]; dup {
				t.Errorf("%q and %q share the ID %s", host, other, id)
			}
			seen[id] = host
		})
	}
}

func TestOptionsFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		ep   domain.PrinterEndpoint
		want Options
	}{
		{"host only", domain.PrinterEndpoint{Host: "printer.example"}, Options{Host: "printer.example"}},
		{"with the broker's port", domain.PrinterEndpoint{Host: "192.0.2.10", Port: 11883, AccessCode: fakeCode, SerialNumber: fakeSN},
			Options{Host: "192.0.2.10", MQTTPort: 11883, AccessCode: fakeCode, SerialNumber: fakeSN}},
		{"standard port", domain.PrinterEndpoint{Host: "192.0.2.10", AccessCode: fakeCode},
			Options{Host: "192.0.2.10", AccessCode: fakeCode}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := OptionsFor(tc.ep)
			if got.Host != tc.want.Host || got.MQTTPort != tc.want.MQTTPort ||
				got.AccessCode != tc.want.AccessCode || got.SerialNumber != tc.want.SerialNumber {
				t.Errorf("got host %q port %d sn %q, want host %q port %d sn %q",
					got.Host, got.MQTTPort, got.SerialNumber, tc.want.Host, tc.want.MQTTPort, tc.want.SerialNumber)
			}
			if got.ClientID != "" || got.DisableReconnect || got.OnStatus != nil || got.OnConnectionChange != nil {
				t.Error("OptionsFor set more than the endpoint")
			}
		})
	}
}

// A status reaches the handler only once the Link's commands use the
// connection it came over, on the first connection and on every later one:
// a command given from the handler of a connection's first status (the
// daemon's read of the Canvas) is answered, not refused as "not connected".
func TestLinkFirstStatusFindsTheConnection(t *testing.T) {
	fp := newFakePrinter(t)
	fp.SetResponder(func(method int, _ json.RawMessage) map[string]any {
		if Method(method) == MethodGetCanvasInfo {
			return map[string]any{"canvas_info": map[string]any{"active_tray_id": 2}}
		}
		return nil
	})
	l := newLink(t, fp, nil)
	for i := range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		type read struct {
			active int
			err    error
		}
		first := make(chan read, 1)
		done := make(chan error, 1)
		go func() {
			done <- l.Stream(ctx, domain.StreamHandler{OnStatus: func(*domain.Status) {
				cv, err := l.CanvasStatus(ctx)
				r := read{err: err}
				if cv != nil {
					r.active = cv.ActiveTrayID
				}
				select {
				case first <- r:
				default:
				}
			}})
		}()
		select {
		case r := <-first:
			if r.err != nil || r.active != 2 {
				t.Errorf("connection %d: the Canvas read from the first status's handler: tray %d, %v", i+1, r.active, r.err)
			}
		case err := <-done:
			t.Fatalf("connection %d: Stream ended before a status: %v", i+1, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("connection %d: no status", i+1)
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("connection %d: Stream returned %v, want context.Canceled", i+1, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Stream did not return after cancel")
		}
	}
}
