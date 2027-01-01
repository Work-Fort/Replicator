package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// unusedURL is the base URL of a loopback port nothing listens on.
func unusedURL(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// newFileLister returns the client for the daemon at url as the port it
// implements.
func newFileLister(url string) domain.FileLister { return NewClient(url) }

// carried is st as it comes back through the API: the fields the API
// carries, the rest zero.
func carried(st *domain.Status) *domain.Status {
	out := &domain.Status{}
	out.MachineStatus = domain.MachineStatus{
		Status: st.MachineStatus.Status, SubStatus: st.MachineStatus.SubStatus,
		Progress: st.MachineStatus.Progress, ExceptionStatus: st.MachineStatus.ExceptionStatus,
	}
	out.PrintStatus = domain.PrintStatus{
		Filename: st.PrintStatus.Filename, UUID: st.PrintStatus.UUID, CurrentLayer: st.PrintStatus.CurrentLayer,
		PrintDuration: st.PrintStatus.PrintDuration, RemainingTimeSec: st.PrintStatus.RemainingTimeSec,
	}
	out.Extruder = domain.Heater{Temperature: st.Extruder.Temperature, Target: st.Extruder.Target}
	out.HeaterBed = domain.Heater{Temperature: st.HeaterBed.Temperature, Target: st.HeaterBed.Target}
	out.ZTemperatureSensor.Temperature = st.ZTemperatureSensor.Temperature
	out.LED.Status = st.LED.Status
	out.GCodeMove.SpeedMode = st.GCodeMove.SpeedMode
	out.ToolHead.HomedAxes = st.ToolHead.HomedAxes
	out.ExternalDevice.UDisk = st.ExternalDevice.UDisk
	if st.ExternalDevice.CanvasConnected() {
		out.ExternalDevice.CanvasType = "1"
	}
	return out
}

// A status goes through the API and comes back as the domain status it was.
func TestClientStatusRoundTrip(t *testing.T) {
	feed := newLiveFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example", ClientID: "1_PC_1234"})
	st := sampleStatus()
	feed.Observe(st)
	c := NewClient(newAPI(t, Config{Feed: feed}, nil).URL)

	got, err := c.Status(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := feed.Latest().Seq; got.Seq != want {
		t.Errorf("seq %d, want %d", got.Seq, want)
	}
	if want := (domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}); got.Link != want || !got.Link.Up() {
		t.Errorf("link %+v, want %+v", got.Link, want)
	}
	if want := carried(st); !reflect.DeepEqual(got.Status, want) {
		t.Errorf("status\n got %+v\nwant %+v", got.Status, want)
	}
	// What the wait logic reads survives the trip.
	if got.Status.MachineStatus.Status != domain.StatePrinting || got.Status.PrintStatus.CurrentLayer != 4 ||
		got.Status.PrintStatus.Filename != "bracket.gcode" || got.Status.HeaterBed.Temperature != 79.5 {
		t.Errorf("status %+v", got.Status)
	}
	if codes := got.Status.ExceptionCodes(); !reflect.DeepEqual(codes, []int{803}) {
		t.Errorf("exception codes %v, want [803]", codes)
	}
}

func TestClientStatusBeforeFirstStatus(t *testing.T) {
	feed := newLiveFeed()
	c := NewClient(newAPI(t, Config{Feed: feed}, nil).URL)

	got, err := c.Status(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != nil || got.Link.Phase != domain.LinkConnecting || got.Link.Err != nil || got.Seq == 0 {
		t.Errorf("reading %+v, want connecting with no status", got)
	}
}

// The reasons a link is down come back as the errors they stand for.
func TestClientStatusLinkDownReasons(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		want    error
		wantNot []error
		wantMsg string
	}{
		{"too many clients", errors.Join(errors.New(privateText), domain.ErrTooManyClients), domain.ErrTooManyClients, []error{domain.ErrUnauthorized, domain.ErrNoPrinter}, tooManyClientsText},
		{"unauthorized", domain.ErrUnauthorized, domain.ErrUnauthorized, []error{domain.ErrTooManyClients, domain.ErrNoPrinter}, "the printer rejected the access code"},
		{
			"no printer",
			&domain.Error{Kind: domain.ErrNoPrinter, Msg: "no printer host: set host in the config file", Cause: errors.New(privateText)},
			domain.ErrNoPrinter, []error{domain.ErrTooManyClients, domain.ErrUnauthorized}, "no printer host: set host in the config file",
		},
		{"unreachable", errors.New(privateText), domain.ErrNotConnected, []error{domain.ErrTooManyClients, domain.ErrUnauthorized, domain.ErrNoPrinter}, "the printer cannot be reached"},
		{"connection lost", domain.ErrConnectionLost, domain.ErrNotConnected, []error{domain.ErrTooManyClients, domain.ErrUnauthorized, domain.ErrNoPrinter}, "the printer connection was lost during the request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := newLiveFeed()
			feed.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: tc.err})
			c := NewClient(newAPI(t, Config{Feed: feed}, nil).URL)

			got, err := c.Status(t.Context(), 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got.Link.Phase != domain.LinkDown || got.Link.Up() {
				t.Fatalf("link %+v, want down", got.Link)
			}
			if !errors.Is(got.Link.Err, tc.want) {
				t.Errorf("link error %v, want %v", got.Link.Err, tc.want)
			}
			for _, other := range tc.wantNot {
				if errors.Is(got.Link.Err, other) {
					t.Errorf("link error %v also is %v", got.Link.Err, other)
				}
			}
			// The daemon's words lead the message (a reason without an
			// error of its own is an explained ErrNotConnected).
			if msg := domain.PublicMessage(got.Link.Err); !strings.HasPrefix(msg, tc.wantMsg) {
				t.Errorf("public message %q, want it to start with %q", msg, tc.wantMsg)
			}
			if msg := domain.PublicMessage(got.Link.Err); strings.Contains(msg, "192.0.2.10") {
				t.Errorf("public message %q carries the private cause", msg)
			}
		})
	}
}

func TestClientUnreachable(t *testing.T) {
	url := unusedURL(t)
	c := NewClient(url)
	if c.BaseURL() != url {
		t.Errorf("BaseURL %q, want %q", c.BaseURL(), url)
	}
	for _, tc := range []struct {
		name string
		call func(context.Context) error
	}{
		{"Info", func(ctx context.Context) error { _, err := c.Info(ctx); return err }},
		{"Health", func(ctx context.Context) error { _, err := c.Health(ctx); return err }},
		{"Status", func(ctx context.Context) error { _, err := c.Status(ctx, 0, 0); return err }},
		{"Status long poll", func(ctx context.Context) error { _, err := c.Status(ctx, 3, time.Second); return err }},
		{"ListFiles", func(ctx context.Context) error {
			_, err := newFileLister(url).ListFiles(ctx, domain.FileListParams{})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(t.Context()); !errors.Is(err, ErrUnreachable) {
				t.Errorf("error %v, want ErrUnreachable", err)
			}
		})
	}

	t.Run("a bad URL", func(t *testing.T) {
		if _, err := NewClient("http://127.0.0.1:port").Info(t.Context()); !errors.Is(err, ErrUnreachable) {
			t.Errorf("error %v, want ErrUnreachable", err)
		}
	})
}

// A request given up by its caller ends with the context's error, not as an
// unreachable daemon.
func TestClientStatusCancelled(t *testing.T) {
	feed := newLiveFeed()
	c := NewClient(newAPI(t, Config{Feed: feed}, nil).URL)
	first, err := c.Status(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := c.Status(ctx, first.Seq, MaxLongPoll)
		done <- err
	}()
	select {
	case <-feed.held:
	case <-time.After(20 * time.Second):
		t.Fatal("the long poll never reached the feed")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnreachable) {
			t.Errorf("error %v, want context.Canceled", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Status did not return after its context was cancelled")
	}
}

func TestClientInfoAndHealth(t *testing.T) {
	for _, tc := range []struct {
		name        string
		link        domain.LinkState
		health      error
		wantHealthy bool
		wantPrinter Link
	}{
		{"up", domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"}, nil, true, Link{State: "up", Connected: true, Host: "printer.example"}},
		{
			"down", domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrUnauthorized}, domain.ErrNotConnected, false,
			Link{State: "down", Reason: "unauthorized", Message: "the printer rejected the access code"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := newLiveFeed()
			feed.SetLink(tc.link)
			srv := newAPI(t, Config{Version: "1.2.3", Feed: feed, Notifier: true}, newHealthChecker(tc.health))
			c := NewClient(srv.URL)

			info, err := c.Info(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if want := (Info{Version: "1.2.3", Printer: tc.wantPrinter, Features: Features{Notifier: true}}); *info != want {
				t.Errorf("info %+v, want %+v", *info, want)
			}
			healthy, err := c.Health(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if healthy != tc.wantHealthy {
				t.Errorf("healthy %v, want %v", healthy, tc.wantHealthy)
			}
		})
	}
}

func TestClientListFiles(t *testing.T) {
	list := &domain.FileList{
		Offset: 10, Total: 12,
		Files: []domain.FileInfo{
			{Filename: "bracket.gcode", Type: "file", Size: 123456, Layer: 50, PrintTime: 3600, CreateTime: 1700000000},
			{Filename: "old", Type: "folder"},
		},
	}
	for _, tc := range []struct {
		name       string
		params     domain.FileListParams
		wantParams domain.FileListParams
	}{
		{"defaults", domain.FileListParams{}, domain.FileListParams{Storage: domain.StorageLocal, Limit: 50}},
		{"a page of local storage", domain.FileListParams{Storage: domain.StorageLocal, Offset: 10, Limit: 100}, domain.FileListParams{Storage: domain.StorageLocal, Offset: 10, Limit: 100}},
		{"the USB disk", domain.FileListParams{Storage: domain.StorageUDisk, Dir: "/", Limit: 20}, domain.FileListParams{Storage: domain.StorageUDisk, Dir: "/", Limit: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &stubFiles{list: list}
			lister := newFileLister(newAPI(t, Config{Files: files}, nil).URL)

			got, err := lister.ListFiles(t.Context(), tc.params)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, list) {
				t.Errorf("list\n got %+v\nwant %+v", got, list)
			}
			if asked := files.asked(); len(asked) != 1 || asked[0] != tc.wantParams {
				t.Errorf("the daemon's lister was asked %+v, want %+v", asked, tc.wantParams)
			}
		})
	}
}

func TestClientListFilesErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantDetail string
	}{
		{
			"printer down",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: domain.ErrTooManyClients},
			http.StatusServiceUnavailable, "not connected to the printer: " + tooManyClientsText,
		},
		{"an unknown failure", errors.New(privateText), http.StatusInternalServerError, "internal error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captureLogs(t)
			lister := newFileLister(newAPI(t, Config{Files: &stubFiles{err: tc.err}}, nil).URL)

			_, err := lister.ListFiles(t.Context(), domain.FileListParams{})
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error %v (%T), want an *APIError", err, err)
			}
			if apiErr.Status != tc.wantStatus || apiErr.Detail != tc.wantDetail {
				t.Errorf("APIError %+v, want %d %q", *apiErr, tc.wantStatus, tc.wantDetail)
			}
			if errors.Is(err, ErrUnreachable) {
				t.Errorf("an answer of the daemon counts as unreachable: %v", err)
			}
		})
	}
}

// awaitFollower waits, nudge by nudge, until cond holds.
func awaitFollower(t *testing.T, f *Follower, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for !cond() {
		select {
		case <-f.Nudge():
		case <-deadline:
			t.Fatalf("timed out waiting for %s; reading %+v", what, f.Reading())
		}
	}
}

func TestFollower(t *testing.T) {
	feed := newLiveFeed()
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"})
	st := sampleStatus()
	feed.Observe(st)

	// The daemon can be made to stop answering.
	var broken atomic.Bool
	mux := http.NewServeMux()
	Register(mux, Config{Version: "test", Feed: feed, Files: &stubFiles{list: &domain.FileList{}}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			http.Error(w, "gone", http.StatusBadGateway)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL)

	first, err := c.Status(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	f := c.Follow(ctx, first)
	t.Cleanup(func() {
		cancel()
		select {
		case <-f.done:
		case <-time.After(20 * time.Second):
			t.Error("the follower did not stop when its context was cancelled")
		}
	})
	var follower domain.StatusFollower = f

	// The first reading counts before any request of the follower's own.
	if !follower.Connected(ctx) {
		t.Fatal("not connected on an up link")
	}
	if got := follower.LatestStatus(ctx); got == nil || got.PrintStatus.CurrentLayer != 4 {
		t.Fatalf("latest status %+v, want layer 4", got)
	}

	// A new status reaches the follower, with a nudge.
	next := sampleStatus()
	next.PrintStatus.CurrentLayer = 5
	feed.Observe(next)
	awaitFollower(t, f, "layer 5", func() bool {
		s := follower.LatestStatus(ctx)
		return s != nil && s.PrintStatus.CurrentLayer == 5
	})
	if got, want := f.Reading().Seq, feed.Latest().Seq; got != want {
		t.Errorf("reading seq %d, want the feed's %d", got, want)
	}

	// The link goes down: not connected, and the old status decides nothing.
	feed.SetLink(domain.LinkState{Phase: domain.LinkDown, Err: domain.ErrTooManyClients})
	awaitFollower(t, f, "link down", func() bool { return !follower.Connected(ctx) })
	if got := follower.LatestStatus(ctx); got != nil {
		t.Errorf("latest status %+v on a down link, want none", got)
	}
	r := f.Reading()
	if !errors.Is(r.Link.Err, domain.ErrTooManyClients) {
		t.Errorf("link error %v, want ErrTooManyClients", r.Link.Err)
	}
	if r.Status == nil || r.Status.PrintStatus.CurrentLayer != 5 {
		t.Errorf("reading status %+v, want the last one (layer 5) kept", r.Status)
	}

	// It comes back up.
	feed.SetLink(domain.LinkState{Phase: domain.LinkUp, Host: "printer.example"})
	awaitFollower(t, f, "link up", func() bool { return follower.Connected(ctx) })
	if got := follower.LatestStatus(ctx); got == nil || got.PrintStatus.CurrentLayer != 5 {
		t.Errorf("latest status %+v, want layer 5", got)
	}

	// The daemon stops answering: not connected, although the last reading
	// said up. The change of the feed releases the held request.
	broken.Store(true)
	feed.Observe(next)
	awaitFollower(t, f, "daemon gone", func() bool { return !follower.Connected(ctx) })
	if got := follower.LatestStatus(ctx); got != nil {
		t.Errorf("latest status %+v without the daemon, want none", got)
	}
	if !f.Reading().Link.Up() {
		t.Errorf("reading %+v, want the last one (up) kept", f.Reading())
	}

	// And answers again: the follower asks again by itself.
	broken.Store(false)
	awaitFollower(t, f, "daemon back", func() bool { return follower.Connected(ctx) })
	if got := follower.LatestStatus(ctx); got == nil || got.PrintStatus.CurrentLayer != 5 {
		t.Errorf("latest status %+v, want layer 5", got)
	}
}

// A follower of a daemon that is not there is not connected, and stops with
// its context.
func TestFollowerDaemonUnreachable(t *testing.T) {
	c := NewClient(unusedURL(t))
	first := service.StatusUpdate{Seq: 3, Link: domain.LinkState{Phase: domain.LinkUp}, Status: sampleStatus()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := c.Follow(ctx, first)

	awaitFollower(t, f, "the failed request", func() bool { return !f.Connected(ctx) })
	if got := f.LatestStatus(ctx); got != nil {
		t.Errorf("latest status %+v, want none", got)
	}
	if got := f.Reading(); got.Seq != 3 {
		t.Errorf("reading %+v, want the first one kept", got)
	}

	cancel()
	select {
	case <-f.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the follower did not stop when its context was cancelled")
	}
}
