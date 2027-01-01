package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

const tooManyClientsText = "the printer allows only a few registered clients and its limit is reached; close another client (a second slicer, pycentauri) and retry"

// privateText is the text of an error nobody wrote for a client; it must
// never leave the daemon.
const privateText = "dial tcp 192.0.2.10:1883: connect: connection refused"

// stubFeed is a StatusFeed that answers with a fixed reading and records
// what it was asked.
type stubFeed struct {
	update service.StatusUpdate

	mu    sync.Mutex
	calls []feedCall
}

type feedCall struct {
	After uint64
	Wait  time.Duration
}

func (f *stubFeed) Next(_ context.Context, after uint64, wait time.Duration) service.StatusUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, feedCall{after, wait})
	return f.update
}

func (f *stubFeed) asked() []feedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feedCall(nil), f.calls...)
}

// liveFeed is the real status feed, announcing every reader it holds.
type liveFeed struct {
	*service.StatusFeed
	held chan uint64
}

func newLiveFeed() *liveFeed {
	return &liveFeed{StatusFeed: service.NewStatusFeed(), held: make(chan uint64, 16)}
}

func (f *liveFeed) Next(ctx context.Context, after uint64, wait time.Duration) service.StatusUpdate {
	if after != 0 && wait > 0 {
		f.held <- after
	}
	return f.StatusFeed.Next(ctx, after, wait)
}

// stubFiles is the printer's files (the API's FileReader): it answers with a
// fixed list and a fixed detail, or an error, and records what it was asked.
type stubFiles struct {
	list *domain.FileList
	err  error

	detail    *domain.FileDetail
	detailErr error

	mu      sync.Mutex
	params  []domain.FileListParams
	details []detailCall
}

// detailCall is one FileDetail call.
type detailCall struct {
	Storage   domain.Storage
	Name, Dir string
}

func (s *stubFiles) ListFiles(_ context.Context, p domain.FileListParams) (*domain.FileList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.params = append(s.params, p)
	if s.err != nil {
		return nil, s.err
	}
	return s.list, nil
}

func (s *stubFiles) FileDetail(_ context.Context, storage domain.Storage, name, dir string) (*domain.FileDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.details = append(s.details, detailCall{storage, name, dir})
	if s.detailErr != nil {
		return nil, s.detailErr
	}
	return s.detail, nil
}

func (s *stubFiles) asked() []domain.FileListParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]domain.FileListParams(nil), s.params...)
}

func (s *stubFiles) askedDetails() []detailCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]detailCall(nil), s.details...)
}

// stubPrinter is the printer's ports behind the routes that read from it:
// the full status and the Canvas. Each answers with a fixed
// value or error and records its calls.
type stubPrinter struct {
	status    *domain.Status
	statusErr error
	canvas    *domain.CanvasInfo
	canvasErr error

	mu          sync.Mutex
	statusCalls int
	canvasCalls int
}

func (p *stubPrinter) Status(context.Context) (*domain.Status, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statusCalls++
	if p.statusErr != nil {
		return nil, p.statusErr
	}
	return p.status, nil
}

func (p *stubPrinter) LatestStatus(context.Context) *domain.Status { return nil }

func (p *stubPrinter) CanvasStatus(context.Context) (*domain.CanvasInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.canvasCalls++
	if p.canvasErr != nil {
		return nil, p.canvasErr
	}
	return p.canvas, nil
}

func (p *stubPrinter) fullStatusCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusCalls
}

// withPrinter sets every printer port of cfg that p implements.
func withPrinter(cfg Config, p *stubPrinter) Config {
	cfg.Status, cfg.Canvas = p, p
	return cfg
}

// newAPI serves the REST API for cfg the way the daemon mounts it: the
// routes and the health check behind the middleware.
func newAPI(t *testing.T, cfg Config, health domain.HealthChecker) *httptest.Server {
	t.Helper()
	if cfg.Version == "" {
		cfg.Version = "test"
	}
	if cfg.Feed == nil {
		cfg.Feed = &stubFeed{}
	}
	if cfg.Files == nil {
		cfg.Files = &stubFiles{list: &domain.FileList{}}
	}
	idle := &stubPrinter{status: &domain.Status{}, canvas: &domain.CanvasInfo{}}
	if cfg.Status == nil {
		cfg.Status = idle
	}
	if cfg.Canvas == nil {
		cfg.Canvas = idle
	}
	if health == nil {
		health = newHealthChecker(nil)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", HandleHealth(health))
	Register(mux, cfg)
	srv := httptest.NewServer(WithMiddleware(mux))
	t.Cleanup(srv.Close)
	return srv
}

// getJSON GETs url and decodes the JSON body into out (if not nil). It
// returns the response (its body already read) and the raw body.
func getJSON(t *testing.T, url string, out any) (*http.Response, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: reading the body: %v", url, err)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("GET %s: body %s: %v", url, body, err)
		}
	}
	return resp, string(body)
}

// problemBody is an RFC 7807 error body.
type problemBody struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
}

// sampleStatus is a status with every field the API carries set.
func sampleStatus() *domain.Status {
	st := &domain.Status{}
	st.MachineStatus = domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075, Progress: 42, ExceptionStatus: []int{803}}
	st.PrintStatus = domain.PrintStatus{Filename: "bracket.gcode", UUID: "job-1", CurrentLayer: 4, PrintDuration: 600, RemainingTimeSec: 1200}
	st.Extruder = domain.Heater{Temperature: 249.5, Target: 250}
	st.HeaterBed = domain.Heater{Temperature: 79.5, Target: 80}
	st.ZTemperatureSensor.Temperature = 38.5
	st.LED.Status = 1
	st.GCodeMove.SpeedMode = domain.SpeedSport
	st.ToolHead.HomedAxes = "xyz"
	st.ExternalDevice = domain.ExternalDevice{UDisk: true, CanvasType: "1"}
	return st
}

func TestInfoRoute(t *testing.T) {
	notConnected := func(cause error) error {
		return &domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: cause}
	}
	for _, tc := range []struct {
		name     string
		link     domain.LinkState
		notifier bool
		want     Info
	}{
		{
			"connecting, no notifier",
			domain.LinkState{Phase: domain.LinkConnecting}, false,
			Info{Version: "1.2.3", Printer: Link{State: "connecting"}},
		},
		{
			"up, with a notifier",
			domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1234"}, true,
			Info{Version: "1.2.3", Printer: Link{State: "up", Connected: true, Host: "printer.example"}, Features: Features{Notifier: true}},
		},
		{
			"up, no notifier",
			domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}, false,
			Info{Version: "1.2.3", Printer: Link{State: "up", Connected: true, Host: "printer.example"}},
		},
		{
			"down: too many clients",
			domain.LinkState{Phase: domain.LinkDown, Err: fmt.Errorf("%s: %w", privateText, domain.ErrTooManyClients)}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "too_many_clients", Message: tooManyClientsText}},
		},
		{
			"down: unauthorized",
			domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrUnauthorized}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "unauthorized", Message: "the printer rejected the access code"}},
		},
		{
			"down: no printer",
			domain.LinkState{Phase: domain.LinkDown, Err: &domain.Error{Kind: domain.ErrNoPrinter, Msg: "no printer host: set host in the config file", Cause: errors.New(privateText)}}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "no_printer", Message: "no printer host: set host in the config file"}},
		},
		{
			"down: unreachable, the cause stays private",
			domain.LinkState{Phase: domain.LinkDown, Err: errors.New(privateText)}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "unreachable", Message: "the printer cannot be reached"}},
		},
		{
			"down: connection lost",
			domain.LinkState{Phase: domain.LinkDown, Err: notConnected(domain.ErrConnectionLost)}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "unreachable", Message: "not connected to the printer: the printer connection was lost during the request"}},
		},
		{
			"down without an error",
			domain.LinkState{Phase: domain.LinkDown}, false,
			Info{Version: "1.2.3", Printer: Link{State: "down", Reason: "unreachable", Message: "the printer cannot be reached"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := &stubFeed{update: service.StatusUpdate{Seq: 7, Link: tc.link, Status: sampleStatus()}}
			srv := newAPI(t, Config{Version: "1.2.3", Feed: feed, Notifier: tc.notifier}, nil)

			var got Info
			resp, body := getJSON(t, srv.URL+"/v1/info", &got)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q, want application/json", ct)
			}
			if !strings.HasPrefix(resp.Header.Get("X-Request-ID"), "req_") {
				t.Errorf("X-Request-ID %q", resp.Header.Get("X-Request-ID"))
			}
			if got != tc.want {
				t.Errorf("info\n got %+v\nwant %+v", got, tc.want)
			}
			for _, private := range []string{privateText, "192.0.2.10", "1_PC_1234"} {
				if strings.Contains(body, private) {
					t.Errorf("the body carries %q: %s", private, body)
				}
			}
			// The info is read at once, never held.
			if calls := feed.asked(); len(calls) != 1 || calls[0] != (feedCall{}) {
				t.Errorf("feed asked %+v, want one Next(0, 0)", calls)
			}
		})
	}
}

// The keys of the info response are the documented ones.
func TestInfoRouteShape(t *testing.T) {
	feed := &stubFeed{update: service.StatusUpdate{Seq: 1, Link: domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrUnauthorized}}}
	srv := newAPI(t, Config{Version: "1.2.3", Feed: feed}, nil)

	var got map[string]any
	getJSON(t, srv.URL+"/v1/info", &got)
	delete(got, "$schema")
	want := map[string]any{
		"version": "1.2.3",
		"printer": map[string]any{
			"state": "down", "connected": false, "reason": "unauthorized",
			"message": "the printer rejected the access code",
		},
		"features": map[string]any{"notifier": false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("info\n got %v\nwant %v", got, want)
	}
}

func TestStatusRoute(t *testing.T) {
	up := domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1234"}

	t.Run("a reading with a status", func(t *testing.T) {
		feed := &stubFeed{update: service.StatusUpdate{Seq: 12, Link: up, Status: sampleStatus()}}
		srv := newAPI(t, Config{Feed: feed}, nil)

		var got map[string]any
		resp, body := getJSON(t, srv.URL+"/v1/status", &got)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		delete(got, "$schema")
		want := map[string]any{
			"seq":  float64(12),
			"link": map[string]any{"state": "up", "connected": true, "host": "printer.example"},
			"status": map[string]any{
				"state": "printing", "state_code": float64(2),
				"sub_state": "printing", "sub_state_code": float64(2075),
				"progress_pct": float64(42), "exception_codes": []any{float64(803)},
				"file": "bracket.gcode", "job_id": "job-1", "current_layer": float64(4),
				"elapsed_s": float64(600), "remaining_s": float64(1200),
				"nozzle":    map[string]any{"current": 249.5, "target": float64(250)},
				"bed":       map[string]any{"current": 79.5, "target": float64(80)},
				"chamber_c": 38.5, "light_on": true,
				"speed_mode": "sport", "speed_mode_code": float64(2),
				"homed_axes": "xyz", "usb_disk": true, "canvas_connected": true,
			},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("status\n got %v\nwant %v", got, want)
		}
	})

	t.Run("no status yet", func(t *testing.T) {
		feed := &stubFeed{update: service.StatusUpdate{Seq: 1, Link: domain.LinkState{Phase: domain.LinkConnecting}}}
		srv := newAPI(t, Config{Feed: feed}, nil)

		var got map[string]any
		getJSON(t, srv.URL+"/v1/status", &got)
		if _, ok := got["status"]; ok {
			t.Errorf("status present before the printer sent one: %v", got)
		}
		if got["seq"] != float64(1) || !reflect.DeepEqual(got["link"], map[string]any{"state": "connecting", "connected": false}) {
			t.Errorf("reading %v", got)
		}
	})

	t.Run("an idle status has an empty exception list", func(t *testing.T) {
		st := &domain.Status{}
		st.MachineStatus.Status = domain.StateIdle
		srv := newAPI(t, Config{Feed: &stubFeed{update: service.StatusUpdate{Seq: 2, Link: up, Status: st}}}, nil)

		var got StatusReading
		_, body := getJSON(t, srv.URL+"/v1/status", &got)
		if !strings.Contains(body, `"exception_codes":[]`) {
			t.Errorf("exception_codes is not an empty list: %s", body)
		}
		if got.Status == nil || got.Status.State != "idle" || got.Status.SubState != "" {
			t.Errorf("status %+v", got.Status)
		}
	})

	t.Run("a down link keeps the private cause out", func(t *testing.T) {
		down := domain.LinkState{Phase: domain.LinkDown, Err: errors.New(privateText)}
		srv := newAPI(t, Config{Feed: &stubFeed{update: service.StatusUpdate{Seq: 3, Link: down}}}, nil)

		var got StatusReading
		_, body := getJSON(t, srv.URL+"/v1/status", &got)
		if want := (Link{State: "down", Reason: "unreachable", Message: "the printer cannot be reached"}); got.Link != want {
			t.Errorf("link %+v, want %+v", got.Link, want)
		}
		if strings.Contains(body, "192.0.2.10") {
			t.Errorf("the body carries the cause: %s", body)
		}
	})
}

func TestStatusRouteQuery(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		wantStatus  int
		wantCall    feedCall
	}{
		{"no query answers at once", "", http.StatusOK, feedCall{0, 0}},
		{"after without wait", "?after=5", http.StatusOK, feedCall{5, 0}},
		{"after and wait", "?after=5&wait=3", http.StatusOK, feedCall{5, 3 * time.Second}},
		{"the longest wait", "?after=5&wait=10", http.StatusOK, feedCall{5, MaxLongPoll}},
		{"wait too long", "?after=5&wait=11", http.StatusUnprocessableEntity, feedCall{}},
		{"negative wait", "?after=5&wait=-1", http.StatusUnprocessableEntity, feedCall{}},
		{"after is not a number", "?after=x", http.StatusUnprocessableEntity, feedCall{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := &stubFeed{update: service.StatusUpdate{Seq: 6}}
			srv := newAPI(t, Config{Feed: feed}, nil)

			resp, body := getJSON(t, srv.URL+"/v1/status"+tc.query, nil)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.wantStatus, body)
			}
			calls := feed.asked()
			if tc.wantStatus != http.StatusOK {
				if len(calls) != 0 {
					t.Errorf("feed asked %+v for a refused request", calls)
				}
				if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
					t.Errorf("Content-Type %q, want application/problem+json", ct)
				}
				return
			}
			if len(calls) != 1 || calls[0] != tc.wantCall {
				t.Errorf("feed asked %+v, want %+v", calls, tc.wantCall)
			}
		})
	}
}

// A long poll is held until the feed changes, then answered with the new
// reading.
func TestStatusRouteLongPoll(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*liveFeed)
		check  func(*testing.T, StatusReading)
	}{
		{
			"a status arrives",
			func(f *liveFeed) { f.Observe(sampleStatus()) },
			func(t *testing.T, r StatusReading) {
				if r.Status == nil || r.Status.CurrentLayer != 4 || r.Status.File != "bracket.gcode" {
					t.Errorf("status %+v, want layer 4 of bracket.gcode", r.Status)
				}
			},
		},
		{
			"the link goes down",
			func(f *liveFeed) { f.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrTooManyClients}) },
			func(t *testing.T, r StatusReading) {
				if r.Link.State != "down" || r.Link.Reason != "too_many_clients" {
					t.Errorf("link %+v, want down for too many clients", r.Link)
				}
			},
		},
		{
			"the daemon shuts down",
			func(f *liveFeed) { f.Close() },
			func(t *testing.T, r StatusReading) {
				if r.Link.State != "up" {
					t.Errorf("link %+v, want the last reading (up)", r.Link)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := newLiveFeed()
			feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"})
			srv := newAPI(t, Config{Feed: feed}, nil)

			var first StatusReading
			getJSON(t, srv.URL+"/v1/status", &first)
			if first.Seq == 0 || first.Link.State != "up" {
				t.Fatalf("first reading %+v", first)
			}

			type answer struct {
				reading StatusReading
				code    int
			}
			done := make(chan answer, 1)
			go func() {
				var r StatusReading
				resp, _ := getJSON(t, fmt.Sprintf("%s/v1/status?after=%d&wait=10", srv.URL, first.Seq), &r)
				done <- answer{r, resp.StatusCode}
			}()

			// The request is with the feed, and has no answer yet.
			select {
			case after := <-feed.held:
				if after != first.Seq {
					t.Fatalf("held after seq %d, want %d", after, first.Seq)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the long poll never reached the feed")
			}
			select {
			case a := <-done:
				t.Fatalf("the long poll answered before anything changed: %+v", a)
			default:
			}

			tc.change(feed)
			select {
			case a := <-done:
				if a.code != http.StatusOK {
					t.Fatalf("status %d", a.code)
				}
				if a.reading.Seq == first.Seq {
					t.Errorf("seq still %d after the change", a.reading.Seq)
				}
				tc.check(t, a.reading)
			case <-time.After(9 * time.Second):
				// Below the 10 s the request would be held for anyway.
				t.Fatal("the long poll was not released by the change")
			}
		})
	}
}

func TestFilesRoute(t *testing.T) {
	list := &domain.FileList{
		Offset: 0, Total: 2,
		Files: []domain.FileInfo{
			{Filename: "bracket.gcode", Type: "file", Size: 123456, Layer: 50, PrintTime: 3600, CreateTime: 1700000000},
			{Filename: "old", Type: "folder"},
		},
	}
	for _, tc := range []struct {
		name, query string
		wantParams  domain.FileListParams
	}{
		{"defaults", "", domain.FileListParams{Storage: domain.StorageLocal, Limit: 50}},
		{"local", "?storage=local&offset=10&limit=5", domain.FileListParams{Storage: domain.StorageLocal, Offset: 10, Limit: 5}},
		{"usb", "?storage=usb&limit=100", domain.FileListParams{Storage: domain.StorageUDisk, Dir: "/", Limit: 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &stubFiles{list: list}
			srv := newAPI(t, Config{Files: files}, nil)

			var got map[string]any
			resp, body := getJSON(t, srv.URL+"/v1/files"+tc.query, &got)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %s", resp.StatusCode, body)
			}
			if asked := files.asked(); len(asked) != 1 || asked[0] != tc.wantParams {
				t.Errorf("lister asked %+v, want %+v", asked, tc.wantParams)
			}
			delete(got, "$schema")
			want := map[string]any{
				"offset": float64(0), "total": float64(2),
				"files": []any{
					map[string]any{"name": "bracket.gcode", "type": "file", "size_bytes": float64(123456), "layers": float64(50), "print_time_s": float64(3600), "created_at": float64(1700000000)},
					map[string]any{"name": "old", "type": "folder", "size_bytes": float64(0), "layers": float64(0), "print_time_s": float64(0), "created_at": float64(0)},
				},
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("files\n got %v\nwant %v", got, want)
			}
		})
	}

	t.Run("an empty list is a list", func(t *testing.T) {
		srv := newAPI(t, Config{Files: &stubFiles{list: &domain.FileList{}}}, nil)
		_, body := getJSON(t, srv.URL+"/v1/files", nil)
		if !strings.Contains(body, `"files":[]`) {
			t.Errorf("files is not an empty list: %s", body)
		}
	})
}

func TestFilesRouteErrors(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		err         error
		wantStatus  int
		wantDetail  string
		wantAsked   bool
	}{
		{
			"printer down", "",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: domain.ErrUnauthorized},
			http.StatusServiceUnavailable, "not connected to the printer: the printer rejected the access code", true,
		},
		{
			"printer down, private cause", "",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: errors.New(privateText)},
			http.StatusServiceUnavailable, "not connected to the printer", true,
		},
		{"too many clients", "", fmt.Errorf("%s: %w", privateText, domain.ErrTooManyClients), http.StatusServiceUnavailable, tooManyClientsText, true},
		{"refused by the printer", "", &refusal{public: "the printer refused GetFileList: unknown (error_code 9)"}, http.StatusBadGateway, "the printer refused GetFileList: unknown (error_code 9)", true},
		{"timed out", "", fmt.Errorf("%s: %w", privateText, context.DeadlineExceeded), http.StatusGatewayTimeout, "timed out", true},
		{"an unknown failure", "", errors.New(privateText), http.StatusInternalServerError, "internal error", true},
		{"unknown storage", "?storage=floppy", nil, http.StatusUnprocessableEntity, "", false},
		{"limit too large", "?limit=101", nil, http.StatusUnprocessableEntity, "", false},
		{"limit zero", "?limit=0", nil, http.StatusUnprocessableEntity, "", false},
		{"negative offset", "?offset=-1", nil, http.StatusUnprocessableEntity, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			files := &stubFiles{list: &domain.FileList{}, err: tc.err}
			srv := newAPI(t, Config{Files: files}, nil)

			var got problemBody
			resp, body := getJSON(t, srv.URL+"/v1/files"+tc.query, &got)
			if resp.StatusCode != tc.wantStatus || got.Status != tc.wantStatus {
				t.Fatalf("status %d (body says %d), want %d: %s", resp.StatusCode, got.Status, tc.wantStatus, body)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
				t.Errorf("Content-Type %q, want application/problem+json", ct)
			}
			if tc.wantDetail != "" && got.Detail != tc.wantDetail {
				t.Errorf("detail %q, want %q", got.Detail, tc.wantDetail)
			}
			for _, private := range []string{privateText, "192.0.2.10", "raw refusal"} {
				if strings.Contains(body, private) {
					t.Errorf("the body carries %q: %s", private, body)
				}
			}
			if asked := len(files.asked()) == 1; asked != tc.wantAsked {
				t.Errorf("lister asked: %v, want %v", asked, tc.wantAsked)
			}
			if tc.wantStatus != http.StatusInternalServerError {
				return
			}
			// What the client is not told is in the log.
			logged := false
			for _, r := range logs() {
				if r["msg"] == "unhandled domain error" && r["error"] == tc.err.Error() {
					logged = true
				}
			}
			if !logged {
				t.Errorf("the error %q was not logged", tc.err)
			}
		})
	}
}

func TestOpenAPIRoute(t *testing.T) {
	srv := newAPI(t, Config{Version: "1.2.3"}, nil)

	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	resp, body := getJSON(t, srv.URL+"/openapi.json", &doc)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") || doc.Info.Title != "replicator" || doc.Info.Version != "1.2.3" {
		t.Errorf("openapi %q title %q version %q", doc.OpenAPI, doc.Info.Title, doc.Info.Version)
	}
	for _, op := range []struct{ method, path, id string }{
		{"get", "/v1/info", "get-info"},
		{"get", "/v1/status", "get-status"},
		{"get", "/v1/files", "list-files"},
		{"get", "/v1/files/detail", "get-file-detail"},
		{"get", "/v1/canvas", "get-canvas"},
	} {
		if got := doc.Paths[op.path][op.method].OperationID; got != op.id {
			t.Errorf("%s %s: operation %q, want %q", op.method, op.path, got, op.id)
		}
	}

	for _, path := range []string{"/v1/canvas/auto-refill", "/v1/print/start"} {
		if _, ok := doc.Paths[path]; ok {
			t.Errorf("the description has the control route %s", path)
		}
	}

	t.Run("docs page", func(t *testing.T) {
		resp, _ := getJSON(t, srv.URL+"/docs", nil)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Errorf("status %d Content-Type %q, want an HTML page", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	})
}
