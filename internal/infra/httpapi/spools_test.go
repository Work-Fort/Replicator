package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// stubSpools is the spool tracking and the automatic change as the API sees
// them: fixed answers, and a record of what was set.
type stubSpools struct {
	report    *service.SpoolReport
	outlook   *service.FallbackOutlook
	reportErr error
	setErr    error

	mu   sync.Mutex
	sets []setCall
}

type setCall struct {
	Spool int
	Upd   service.SpoolUpdate
}

func (s *stubSpools) Report(context.Context) (*service.SpoolReport, error) {
	return s.report, s.reportErr
}

func (s *stubSpools) Outlook(context.Context) (*service.FallbackOutlook, error) {
	return s.outlook, nil
}

func (s *stubSpools) Set(_ context.Context, spool int, upd service.SpoolUpdate) (*service.SpoolTally, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sets = append(s.sets, setCall{spool, upd})
	if s.setErr != nil {
		return nil, s.setErr
	}
	t := service.SpoolTally{Spool: spool, TrayID: spool - 1, CapacityG: 1000}
	if upd.UsedG != nil {
		t.UsedG, t.RemainingG = *upd.UsedG, 1000-*upd.UsedG
	}
	return &t, nil
}

func newSpoolsAPI(t *testing.T, s *stubSpools) *Client {
	t.Helper()
	return NewClient(newAPI(t, Config{Spools: s, JamFallback: s}, nil).URL)
}

func TestSpoolUsageRoute(t *testing.T) {
	stub := &stubSpools{
		report: &service.SpoolReport{
			ActiveSpool: 2,
			Spools: []service.SpoolTally{
				{Spool: 1, TrayID: 0, State: "ready", Material: "PLA", Color: "#FF0000", CapacityG: 1000, RemainingG: 1000},
				{Spool: 2, TrayID: 1, State: "loaded", Active: true, Material: "PETG", Color: "#000000", Name: "PETG Basic", Brand: "ACME",
					CapacityG: 750, CapacitySet: true, UsedG: 700, RemainingG: 50, EstimatedG: 60},
				{Spool: 3, TrayID: 2, State: "ready", Material: "PETG", Color: "#000000", CapacityG: 1000, UsedG: 120, RemainingG: 880},
				{Spool: 4, TrayID: 3, State: "empty", CapacityG: 1000, UsedG: 990, RemainingG: 10, EstimatedG: 990, Finished: true},
			},
			Print: &service.PrintUsage{File: "bracket.gcode", TotalG: 200, Tracked: true, Progress: 40, RemainingG: 120},
		},
		outlook: &service.FallbackOutlook{
			Enabled: true, MarginPct: 10, Exceptions: []int{1263}, Armed: true, FromSpool: 2, ToSpool: 3, Backups: []int{3},
			Last: &domain.JamFallback{ID: "chg_1", Job: "job-0", Exception: 1263, FromTray: 3, ToTray: 1, State: domain.FallbackFailed,
				Reason: "why", UsedG: 990, CapacityG: 1000, UpdatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		},
	}
	got, err := newSpoolsAPI(t, stub).SpoolUsage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spools) != 4 || got.ActiveSpool != 2 {
		t.Fatalf("usage: %+v", got)
	}
	want := SpoolTally{Spool: 2, TrayID: 1, State: "loaded", Active: true, Material: "PETG", Color: "#000000", Name: "PETG Basic", Brand: "ACME",
		CapacityG: 750, CapacitySet: true, UsedG: 700, RemainingG: 50, EstimatedG: 60, Basis: "estimated"}
	if got.Spools[1] != want {
		t.Errorf("Spool 2:\n got %+v\nwant %+v", got.Spools[1], want)
	}
	// Where the figure comes from: nothing counted, set by hand, estimated.
	for i, basis := range []string{"none", "estimated", "set", "estimated"} {
		if got.Spools[i].Basis != basis {
			t.Errorf("Spool %d: basis %q, want %q", i+1, got.Spools[i].Basis, basis)
		}
	}
	if !got.Spools[3].Finished {
		t.Error("Spool 4 is not finished")
	}
	if p := got.Print; p == nil || *p != (PrintUsage{File: "bracket.gcode", Tracked: true, TotalG: 200, Progress: 40, RemainingG: 120}) {
		t.Errorf("print: %+v", p)
	}
	c := got.JamFallback
	if !c.Enabled || !c.Armed || c.FromSpool != 2 || c.ToSpool != 3 || c.MarginPct != 10 || len(c.Exceptions) != 1 || c.Exceptions[0] != 1263 || len(c.Backups) != 1 || c.Backups[0] != 3 {
		t.Errorf("change: %+v", c)
	}
	wantLast := JamFallback{ID: "chg_1", State: "failed", Reason: "why", Job: "job-0", Exception: 1263, FromSpool: 4, ToSpool: 2,
		UsedG: 990, CapacityG: 1000, At: "2026-01-02T03:04:05Z"}
	if c.Last == nil || *c.Last != wantLast {
		t.Errorf("last change:\n got %+v\nwant %+v", c.Last, wantLast)
	}
}

// Nothing tracked yet, the automation off: still a whole answer.
func TestSpoolUsageRouteEmpty(t *testing.T) {
	stub := &stubSpools{report: &service.SpoolReport{}, outlook: &service.FallbackOutlook{Reason: "off"}}
	srv := newAPI(t, Config{Spools: stub, JamFallback: stub}, nil)
	_, body := getJSON(t, srv.URL+"/v1/spools", nil)
	for _, part := range []string{`"spools":[]`, `"exceptions":[]`, `"backups":[]`, `"active_spool":0`, `"enabled":false`, `"armed":false`, `"reason":"off"`} {
		if !strings.Contains(body, part) {
			t.Errorf("body %s lacks %s", body, part)
		}
	}
	if strings.Contains(body, `"print"`) || strings.Contains(body, `"last"`) {
		t.Errorf("body %s has a print or a last change", body)
	}
}

func TestSpoolSetRoute(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	stub := &stubSpools{}
	c := newSpoolsAPI(t, stub)
	ctx := t.Context()

	got, err := c.SetSpool(ctx, 2, SpoolSet{UsedG: f(640), CapacityG: f(750)})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spool != 2 || got.UsedG != 640 || got.Basis != "set" {
		t.Errorf("answer: %+v", got)
	}
	if _, err := c.SetSpool(ctx, 3, SpoolSet{Reset: true}); err != nil {
		t.Fatal(err)
	}
	if len(stub.sets) != 2 {
		t.Fatalf("sets: %+v", stub.sets)
	}
	if s := stub.sets[0]; s.Spool != 2 || s.Upd.Reset || *s.Upd.UsedG != 640 || *s.Upd.CapacityG != 750 {
		t.Errorf("first set: %+v", s)
	}
	if s := stub.sets[1]; s.Spool != 3 || !s.Upd.Reset || s.Upd.UsedG != nil || s.Upd.CapacityG != nil {
		t.Errorf("second set: %+v", s)
	}

	// The API's own checks: the spool and the weights.
	for name, call := range map[string]func() error{
		"spool 0":           func() error { _, err := c.SetSpool(ctx, 0, SpoolSet{Reset: true}); return err },
		"spool 5":           func() error { _, err := c.SetSpool(ctx, 5, SpoolSet{Reset: true}); return err },
		"negative use":      func() error { _, err := c.SetSpool(ctx, 2, SpoolSet{UsedG: f(-1)}); return err },
		"negative capacity": func() error { _, err := c.SetSpool(ctx, 2, SpoolSet{CapacityG: f(-1)}); return err },
	} {
		var ae *APIError
		if err := call(); !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %v, want HTTP 422", name, err)
		}
	}
	if len(stub.sets) != 2 {
		t.Errorf("a refused request reached the service: %+v", stub.sets)
	}

	// The service's refusal reaches the client with its message; an error
	// nobody wrote for a client does not.
	stub.setErr = domain.Invalidf("nothing to set: give used_g, capacity_g or reset")
	_, err = c.SetSpool(ctx, 2, SpoolSet{})
	var ae *APIError
	if !errors.As(err, &ae) || !errors.Is(err, domain.ErrInvalidInput) || ae.Detail != "nothing to set: give used_g, capacity_g or reset" {
		t.Errorf("refusal: %v", err)
	}
	stub.setErr = errors.New(privateText)
	if _, err = c.SetSpool(ctx, 2, SpoolSet{Reset: true}); !errors.As(err, &ae) || ae.Status != http.StatusInternalServerError || strings.Contains(ae.Detail, "192.0.2.10") {
		t.Errorf("internal error: %v", err)
	}
	stub.reportErr = errors.New(privateText)
	if _, err = c.SpoolUsage(ctx); !errors.As(err, &ae) || ae.Status != http.StatusInternalServerError || ae.Detail != domain.InternalMessage {
		t.Errorf("internal error: %v", err)
	}
}

// A daemon without the tracking (as built before it) has no such routes,
// and the description lists them where there is one.
func TestSpoolRoutesOptional(t *testing.T) {
	without := NewClient(newAPI(t, Config{}, nil).URL)
	var ae *APIError
	if _, err := without.SpoolUsage(t.Context()); !errors.As(err, &ae) || ae.Status != http.StatusNotFound {
		t.Errorf("without the tracking: %v, want HTTP 404", err)
	}
	stub := &stubSpools{report: &service.SpoolReport{}, outlook: &service.FallbackOutlook{}}
	srv := newAPI(t, Config{Spools: stub, JamFallback: stub}, nil)
	_, body := getJSON(t, srv.URL+"/openapi.json", nil)
	for _, part := range []string{`"/v1/spools"`, `"/v1/spools/{spool}"`, `"get-spool-usage"`, `"set-spool-usage"`} {
		if !strings.Contains(body, part) {
			t.Errorf("the OpenAPI description lacks %s", part)
		}
	}
}
