package printer

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/printer/printertest"
)

const adapterStatus = `{"machine_status":{"status":2,"sub_status":2077,"progress":100,"exception_status":[103]},
"print_status":{"filename":"/usb/bracket.gcode","uuid":"job-1","current_layer":0,"total_layer":50},
"extruder":{"temperature":0,"target":0},"heater_bed":{"temperature":48.5}}`

// TestStatusAdapterOnlyReads: over a whole connection, with the refresh of a
// quiet printer, the adapter sends the status read and nothing else.
func TestStatusAdapterOnlyReads(t *testing.T) {
	fp := printertest.New(t)
	fp.SetResponder(func(int, json.RawMessage) map[string]any {
		var m map[string]any
		_ = json.Unmarshal([]byte(adapterStatus), &m)
		return m
	})
	link := NewLink(func(context.Context) (Options, error) { return fakeOptions(fp), nil }, 5*time.Second)
	a := NewStatusAdapter(link, 20*time.Millisecond)
	if a.Driver() != domain.DriverElegooCC2 {
		t.Errorf("driver %v", a.Driver())
	}
	s := startStream(t, a)
	s.waitConnected(t)
	var st *domain.Status
	for range 4 { // the first, and refreshes: nothing is pushed
		select {
		case st = <-s.statuses:
		case <-time.After(10 * time.Second):
			t.Fatal("no status")
		}
	}
	s.cancel()
	_ = s.waitDone(t)
	for _, r := range fp.Requests() {
		if Method(r.Method) != MethodGetBasicInfo {
			t.Errorf("the adapter sent method %d: %s", r.Method, r.Raw)
		}
	}

	// 2077 is a completed print. What was not reported is absent, and a
	// reported 0 is 0.
	tm := domain.TelemetryOf(st)
	if tm.State != domain.PrinterCompleted || *tm.SubStatus != 2077 || !slices.Equal(tm.ExceptionCodes, []int32{103}) {
		t.Errorf("telemetry %+v", tm)
	}
	if tm.Chamber != nil || tm.Nozzle == nil || *tm.Nozzle.CurrentC != 0 || *tm.Nozzle.TargetC != 0 || *tm.Bed.CurrentC != 48.5 || tm.Bed.TargetC != nil {
		t.Errorf("temperatures: bed %+v nozzle %+v chamber %+v", tm.Bed, tm.Nozzle, tm.Chamber)
	}
	if p := tm.Progress; p == nil || p.JobName != "bracket.gcode" || *p.Percent != 100 || *p.CurrentLayer != 0 || *p.TotalLayer != 50 || p.ElapsedS != nil || p.RemainingS != nil {
		t.Errorf("progress %+v", tm.Progress)
	}
}

// TestStatusAdapterHasNoCommands: the port and what the adapter holds of the
// Link have the reading methods alone.
func TestStatusAdapterHasNoCommands(t *testing.T) {
	methods := func(typ reflect.Type) []string {
		var out []string
		for i := range typ.NumMethod() {
			out = append(out, typ.Method(i).Name)
		}
		return out
	}
	if got := methods(reflect.TypeFor[*StatusAdapter]()); !slices.Equal(got, []string{"Driver", "Stream"}) {
		t.Errorf("StatusAdapter has the methods %q", got)
	}
	if got := methods(reflect.TypeFor[statusLink]()); !slices.Equal(got, []string{"Status", "Stream"}) {
		t.Errorf("statusLink has the methods %q", got)
	}
}

// TestStatusAdapterReasons: the errors of real connections map to the safe
// codes, which hold nothing of the address in the error.
func TestStatusAdapterReasons(t *testing.T) {
	refused := func() int {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		return ln.Addr().(*net.TCPAddr).Port
	}()
	for _, tc := range []struct {
		name string
		mod  func(fp *printertest.Printer, o *Options)
		kick bool
		want domain.LinkReason
	}{
		{"wrong access code", func(_ *printertest.Printer, o *Options) { o.AccessCode = "wrong1" }, false, domain.ReasonUnauthorized},
		{"too many clients", func(fp *printertest.Printer, _ *Options) { fp.SetRegisterReply("too many clients") }, false, domain.ReasonTooManyClients},
		{"nothing listens", func(_ *printertest.Printer, o *Options) { o.MQTTPort = refused }, false, domain.ReasonUnreachable},
		{"kicked", func(*printertest.Printer, *Options) {}, true, domain.ReasonDisconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := printertest.New(t)
			o := fakeOptions(fp)
			o.ClientID = linkClientID
			tc.mod(fp, &o)
			s := startStream(t, NewStatusAdapter(NewLink(func(context.Context) (Options, error) { return o, nil }, 5*time.Second), time.Second))
			if tc.kick {
				s.waitConnected(t)
				fp.Kick(linkClientID)
			}
			err := s.waitDone(t)
			got := domain.LinkReasonOf(err)
			if got != tc.want || strings.Contains(string(got), "127.0.0.1") {
				t.Errorf("reason %q of %v, want %q", got, err, tc.want)
			}
		})
	}
}
