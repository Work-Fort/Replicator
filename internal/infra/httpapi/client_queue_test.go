package httpapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The client against the real routes, service and store, with a fake printer.
func TestClientQueue(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	r.connect()
	r.observe(reports["idle"])
	r.settle()
	c := NewClient(r.srv.URL).WithToken("kim")
	ctx := t.Context()
	source := qModel
	add := func(refill *bool) *replicatorv1.PrintJob {
		t.Helper()
		in := &replicatorv1.EnqueueJobRequest{
			PrinterId: qPrinter, PrintableArtifactId: qGCode, SourceArtifactId: &source,
			Options: &replicatorv1.PrintOptions{
				BedType: "Smooth Plate", BedLeveling: true, BedLevelForce: true, Timelapse: true, AutoRefill: refill,
				SlotMap: []*replicatorv1.SlotMapping{{Tool: 0, UnitId: 1, SlotId: 2}},
			},
		}
		out, err := c.EnqueueJob(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if j := out.GetJob(); !proto.Equal(j.GetOptions(), in.GetOptions()) || j.GetSourceArtifactId() != qModel || j.GetPrintableSha256() != qSHA {
			t.Errorf("added %v", j)
		}
		return out.GetJob()
	}
	a, b := add(nil), add(new(bool))
	if a.GetOptionsHash() == b.GetOptionsHash() {
		t.Error("an absent auto_refill is the same as false")
	}
	if got, err := c.GetJob(ctx, b.GetJobId()); err != nil || !proto.Equal(got.GetJob(), b) {
		t.Errorf("get: %v, %v", got, err)
	}
	first, err := c.ListJobs(ctx, &replicatorv1.ListJobsRequest{PrinterId: qPrinter, PageSize: 1})
	if err != nil || len(first.GetJobs()) != 1 || first.GetJobs()[0].GetJobId() != a.GetJobId() || first.GetNextPageToken() == "" {
		t.Fatalf("the first page: %v, %v", first, err)
	}
	second, err := c.ListJobs(ctx, &replicatorv1.ListJobsRequest{PrinterId: qPrinter, PageSize: 1, PageToken: first.GetNextPageToken()})
	if err != nil || len(second.GetJobs()) != 1 || second.GetJobs()[0].GetJobId() != b.GetJobId() {
		t.Errorf("the second page: %v, %v", second, err)
	}
	order := &replicatorv1.ReorderQueueRequest{PrinterId: qPrinter, ExpectedQueueVersion: b.GetQueueVersion(), JobIds: []string{b.GetJobId(), a.GetJobId()}}
	if got, err := c.ReorderQueue(ctx, order); err != nil || len(got.GetJobs()) != 2 || got.GetJobs()[0].GetJobId() != b.GetJobId() {
		t.Errorf("reorder: %v, %v", got, err)
	}
	if _, err := c.ReorderQueue(ctx, order); !errors.Is(err, domain.ErrQueueChanged) || errors.Is(err, domain.ErrJobState) {
		t.Errorf("reorder of an old version: %v", err)
	}
	if _, err := c.PauseJob(ctx, a.GetJobId()); !errors.Is(err, domain.ErrJobState) {
		t.Errorf("pause of a job that waits: %v", err)
	}
	if got, err := c.CancelJob(ctx, a.GetJobId()); err != nil || got.GetJob().GetStatus() != replicatorv1.JobStatus_JOB_STATUS_CANCELLED {
		t.Errorf("cancel: %v, %v", got, err)
	}
	if _, err := c.GetJob(ctx, "pjob_none"); !errors.Is(err, domain.ErrJobNotFound) {
		t.Errorf("no such job: %v", err)
	}
	if err := c.EmergencyStop(ctx, qPrinter); err != nil || r.machine.Count("emergency_stop") != 1 {
		t.Errorf("stop: %v, %v sent", err, r.machine.Sent())
	}
	r.drop()
	if err := c.EmergencyStop(ctx, qPrinter); !errors.Is(err, domain.ErrStopNotSent) || r.machine.Count("emergency_stop") != 1 {
		t.Errorf("stop without a link: %v, %v sent", err, r.machine.Sent())
	}
}

func TestClientQueuePause(t *testing.T) {
	t.Parallel()
	r := running(t)
	c := NewClient(r.srv.URL).WithToken("kim")
	if got, err := c.PauseJob(t.Context(), qJob); err != nil || got.GetJob().GetJobId() != qJob || r.machine.Count("pause") != 1 {
		t.Errorf("pause: %v, %v, sent %v", got, err, r.machine.Sent())
	}
}

// Every code of the contract is its sentinel, and no other one.
func TestClientQueueConflicts(t *testing.T) {
	t.Parallel()
	all := []*domain.QueueConflict{
		domain.ErrQueueChanged, domain.ErrJobState, domain.ErrPrinterNotReady, domain.ErrDispatchUnknown,
		domain.ErrConfirmationInvalid, domain.ErrConfirmationStale, domain.ErrResumeStale, domain.ErrAttemptMismatch,
	}
	for _, want := range all {
		for name, body := range map[string]string{
			"code and type": `{"type":"urn:replicator:error:` + want.Code + `","code":"` + want.Code + `","detail":"why"}`,
			"code":          `{"type":"about:blank","code":"` + want.Code + `","detail":"why"}`,
			"type":          `{"type":"urn:replicator:error:` + want.Code + `","detail":"why"}`,
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, body)
			}))
			_, err := NewClient(srv.URL).PauseJob(t.Context(), "pjob_1")
			srv.Close()
			var ae *APIError
			if !errors.As(err, &ae) || ae.Kind != want.Code || ae.Public() != "why" {
				t.Errorf("%s of %s: %v", name, want.Code, err)
			}
			for _, other := range all {
				if errors.Is(err, other) != (other == want) {
					t.Errorf("%s of %s: matches %s: %v", name, want.Code, other.Code, other != want)
				}
			}
		}
	}
	if errors.Is(&APIError{Status: http.StatusBadGateway, Kind: "job_state"}, domain.ErrJobState) {
		t.Error("a 502 is a conflict of the queue")
	}
}

// A stop is asked for once, whatever comes back, and only 204 is a stop.
func TestClientEmergencyStopOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer http.HandlerFunc
		ok     bool
		is     error
	}{
		"204": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }, true, nil},
		"200": {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "{}") }, false, nil},
		"503": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"type":"urn:replicator:error:stop_not_sent"}`)
		}, false, domain.ErrStopNotSent},
		"lost": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, false, ErrUnreachable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var n atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/info" {
					_, _ = io.WriteString(w, "{}")
					return
				}
				n.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/printers/prt_a/emergency-stop" {
					t.Errorf("%s %s", r.Method, r.URL)
				}
				tc.answer(w, r)
			}))
			defer srv.Close()
			c := NewClient(srv.URL)
			// The stop goes over a connection that was used before: those are
			// the ones a transport would try again on.
			if _, err := c.Info(t.Context()); err != nil {
				t.Fatal(err)
			}
			err := c.EmergencyStop(t.Context(), "prt_a")
			if (err == nil) != tc.ok || tc.is != nil && !errors.Is(err, tc.is) || n.Load() != 1 {
				t.Errorf("%v after %d requests", err, n.Load())
			}
		})
	}
}

func TestClientQueueBadInput(t *testing.T) {
	t.Parallel()
	c := NewClient(unusedURL(t))
	ctx := t.Context()
	calls := func(c *Client, id string) map[string]error {
		out := map[string]error{"stop": c.EmergencyStop(ctx, id)}
		_, out["list"] = c.ListJobs(ctx, &replicatorv1.ListJobsRequest{PrinterId: id})
		_, out["get"] = c.GetJob(ctx, id)
		_, out["enqueue"] = c.EnqueueJob(ctx, &replicatorv1.EnqueueJobRequest{PrinterId: id})
		_, out["reorder"] = c.ReorderQueue(ctx, &replicatorv1.ReorderQueueRequest{PrinterId: id})
		_, out["pause"] = c.PauseJob(ctx, id)
		_, out["cancel"] = c.CancelJob(ctx, id)
		return out
	}
	for _, id := range []string{"", ".", ".."} {
		for name, err := range calls(c, id) {
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("%s of %q: %v", name, id, err)
			}
		}
	}
	for name, err := range calls(c, "x") {
		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("%s without a daemon: %v", name, err)
		}
	}
	// An ID is one segment of the path, whatever is in it, and an answer
	// without the job is none.
	paths := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths[r.Method+" "+r.URL.EscapedPath()] = true
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	for name, err := range calls(NewClient(srv.URL), "a/../b?c") {
		if (err == nil) != (name == "list" || name == "reorder") {
			t.Errorf("%s with an empty answer: %v", name, err)
		}
	}
	const id = "a%2F..%2Fb%3Fc"
	for _, p := range []string{
		"GET /v1/printers/" + id + "/jobs", "POST /v1/printers/" + id + "/jobs", "POST /v1/printers/" + id + "/queue/reorder",
		"POST /v1/printers/" + id + "/emergency-stop", "GET /v1/jobs/" + id, "POST /v1/jobs/" + id + "/pause", "POST /v1/jobs/" + id + "/cancel",
	} {
		if !paths[p] {
			t.Errorf("no %s in %v", p, paths)
		}
	}
}
