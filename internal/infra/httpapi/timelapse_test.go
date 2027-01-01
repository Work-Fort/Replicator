package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// stubTimelapses is the daemon's timelapse export, scripted.
type stubTimelapses struct {
	tasks []domain.HistoryTask
	path  string
	body  string
	// downErr fails the download, after body was written.
	downErr error
}

func (s *stubTimelapses) List(context.Context) ([]domain.HistoryTask, error) { return s.tasks, nil }

func (s *stubTimelapses) Download(_ context.Context, _ string, w io.Writer, start func(string)) (int64, error) {
	if s.downErr != nil && s.body == "" {
		return 0, s.downErr
	}
	start(s.path)
	n, _ := io.WriteString(w, s.body)
	return int64(n), s.downErr
}

// timelapseServer serves the timelapse routes as the daemon does, with the
// middleware.
func timelapseServer(t *testing.T, tl Timelapses) *Client {
	t.Helper()
	mux := http.NewServeMux()
	Register(mux, Config{Feed: &stubFeed{}, Timelapses: tl})
	mux.Handle("GET /v1/timelapses/{task_id}/video", Unbounded(HandleTimelapseVideo(tl)))
	srv := httptest.NewServer(WithMiddleware(mux))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL)
}

func TestTimelapseRoutes(t *testing.T) {
	ctx := context.Background()
	tl := &stubTimelapses{
		tasks: []domain.HistoryTask{{TaskID: "t1", TaskName: "part.gcode", BeginTime: 10, EndTime: 20, TaskStatus: 1,
			TimeLapseVideoStatus: 1, TimeLapseVideoURL: "picture/part.gcode20260101120000", TimeLapseVideoSize: 5, TimeLapseVideoDuration: 6}},
		path: "video/part.mp4", body: "MP4DATA",
	}
	c := timelapseServer(t, tl)

	ts, err := c.Timelapses(ctx)
	if err != nil || len(ts) != 1 || ts[0] != tl.tasks[0] {
		t.Fatalf("Timelapses = %+v, %v", ts, err)
	}

	// Building a video is a command to the printer: denied, its kind kept.
	if _, err := c.GenerateTimelapse(ctx, "t1", nil); !errors.Is(err, domain.ErrControlDenied) {
		t.Errorf("GenerateTimelapse = %v, want it denied", err)
	}

	var b bytes.Buffer
	if n, err := c.DownloadTimelapse(ctx, "t1", &b); err != nil || n != 7 || b.String() != "MP4DATA" {
		t.Errorf("DownloadTimelapse = %d %q, %v", n, b.String(), err)
	}
}

func TestTimelapseRouteErrors(t *testing.T) {
	ctx := context.Background()

	// Refused before anything: an error response, its kind kept.
	c := timelapseServer(t, &stubTimelapses{downErr: domain.Busyf("the printer is printing; timelapses are exported only while it is idle")})
	_, err := c.DownloadTimelapse(ctx, "t1", io.Discard)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || !errors.Is(err, domain.ErrBusy) || !strings.Contains(ae.Detail, "idle") {
		t.Errorf("download while printing: %v", err)
	}

	// A download that breaks off halfway is an error, never a short video.
	c = timelapseServer(t, &stubTimelapses{path: "video/a.mp4", body: "HALF", downErr: errors.New("printer went away")})
	var b bytes.Buffer
	if _, err := c.DownloadTimelapse(ctx, "t1", &b); err == nil {
		t.Errorf("a broken download succeeded with %q", b.String())
	}
}
