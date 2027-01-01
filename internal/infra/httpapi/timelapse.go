package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// Timelapses is the daemon's timelapse export as the API serves it.
type Timelapses interface {
	List(ctx context.Context) ([]domain.HistoryTask, error)
	Download(ctx context.Context, taskID string, w io.Writer, start func(path string)) (int64, error)
}

// Timelapse is one print's timelapse, as the printer's history has it.
type Timelapse struct {
	TaskID     string `json:"task_id"`
	File       string `json:"file" doc:"the G-code that was printed"`
	BeginTime  int64  `json:"begin_time" doc:"when the print started, unix seconds"`
	EndTime    int64  `json:"end_time" doc:"when it ended, unix seconds"`
	TaskStatus int    `json:"task_status" doc:"the print's own status in the history (1: finished)"`
	Status     string `json:"status" enum:"none,frames,video,failed" doc:"what the printer has: no timelapse, the frames only, the built video, or a video that failed to build"`
	StatusCode int    `json:"status_code" doc:"time_lapse_video_status as the printer reports it"`
	URL        string `json:"url,omitempty" doc:"the printer's path of the frames, or of the video once it is built"`
	SizeBytes  int64  `json:"size_bytes" doc:"time_lapse_video_size as the printer reports it"`
	DurationS  int64  `json:"duration_s" doc:"time_lapse_video_duration as the printer reports it"`
}

func timelapseOf(t domain.HistoryTask) Timelapse {
	return Timelapse{
		TaskID: t.TaskID, File: t.TaskName, BeginTime: t.BeginTime, EndTime: t.EndTime, TaskStatus: t.TaskStatus,
		Status: domain.TimelapseStatus(t.TimeLapseVideoStatus).String(), StatusCode: t.TimeLapseVideoStatus,
		URL: t.TimeLapseVideoURL, SizeBytes: t.TimeLapseVideoSize, DurationS: t.TimeLapseVideoDuration,
	}
}

func (t Timelapse) toDomain() domain.HistoryTask {
	return domain.HistoryTask{
		TaskID: t.TaskID, TaskName: t.File, BeginTime: t.BeginTime, EndTime: t.EndTime, TaskStatus: t.TaskStatus,
		TimeLapseVideoStatus: t.StatusCode, TimeLapseVideoURL: t.URL, TimeLapseVideoSize: t.SizeBytes,
		TimeLapseVideoDuration: t.DurationS,
	}
}

// TimelapseList is the response body of GET /v1/timelapses.
type TimelapseList struct {
	Timelapses []Timelapse `json:"timelapses" doc:"newest first"`
}

// TimelapsesOutput is the response of GET /v1/timelapses.
type TimelapsesOutput struct {
	Body TimelapseList
}

func registerTimelapseRoutes(api huma.API, tl Timelapses) {
	huma.Register(api, huma.Operation{
		Method:      http.MethodGet,
		Path:        "/v1/timelapses",
		OperationID: "list-timelapses",
		Summary:     "The prints in the printer's history that have a timelapse",
		Description: "Downloading a built video (GET /v1/timelapses/{task_id}/video) streams, and is not in this description. Building one is a command to the printer, which this API denies.",
	}, func(ctx context.Context, _ *struct{}) (*TimelapsesOutput, error) {
		ts, err := tl.List(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := TimelapseList{Timelapses: make([]Timelapse, 0, len(ts))}
		for _, t := range ts {
			out.Timelapses = append(out.Timelapses, timelapseOf(t))
		}
		return &TimelapsesOutput{Body: out}, nil
	})
}

// eventsType is the content type of a streamed answer: one JSON object per
// line.
const eventsType = "application/x-ndjson"

// StreamError is how a streamed request failed, as an error response would
// say it.
type StreamError struct {
	Status int    `json:"status"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// TimelapseEvent is one line of the answer to a generation: the printer's
// state while it builds the video, then done (with where the video is) or
// an error.
type TimelapseEvent struct {
	Progress  string       `json:"progress,omitempty"`
	Done      bool         `json:"done,omitempty"`
	TaskID    string       `json:"task_id,omitempty"`
	Video     string       `json:"video,omitempty"`
	Generated bool         `json:"generated,omitempty"`
	Error     *StreamError `json:"error,omitempty"`
}

// writeProblem answers with an error response.
func writeProblem(w http.ResponseWriter, err error) {
	p := problem(err)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	//nolint:errcheck // response write errors are unactionable after WriteHeader
	json.NewEncoder(w).Encode(p)
}

// VideoPathHeader carries the printer's path of a downloaded video.
const VideoPathHeader = "X-Replicator-Video-Path"

// lazyWriter sends the response's header with the first byte of the body.
type lazyWriter struct {
	w      http.ResponseWriter
	header func()
	begun  bool
}

func (l *lazyWriter) Write(b []byte) (int, error) {
	if !l.begun {
		l.begun = true
		l.header()
	}
	return l.w.Write(b)
}

// HandleTimelapseVideo returns the handler of
// GET /v1/timelapses/{task_id}/video: the print's built video, streamed
// from the printer. A failure before the first byte is an ordinary error
// response; one after it breaks the connection, so the client never takes
// a cut-off video for a whole one.
func HandleTimelapseVideo(tl Timelapses) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("task_id")
		lw := &lazyWriter{w: w}
		_, err := tl.Download(r.Context(), id, lw, func(p string) {
			lw.header = func() {
				ct := mime.TypeByExtension("." + domain.VideoExt(p))
				if ct == "" {
					ct = "application/octet-stream"
				}
				w.Header().Set("Content-Type", ct)
				w.Header().Set(VideoPathHeader, p)
				w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
				w.WriteHeader(http.StatusOK)
			}
		})
		switch {
		case err == nil && !lw.begun:
			// An empty video: still an answer.
			if lw.header != nil {
				lw.header()
			}
		case err != nil && !lw.begun:
			writeProblem(w, err)
		case err != nil:
			panic(http.ErrAbortHandler)
		}
	}
}

// ---- the client's side ----

var _ service.TimelapseSource = (*Client)(nil)

// Timelapses lists the prints that have a timelapse.
func (c *Client) Timelapses(ctx context.Context) ([]domain.HistoryTask, error) {
	var out TimelapseList
	if err := c.get(ctx, "/v1/timelapses", nil, &out); err != nil {
		return nil, err
	}
	ts := make([]domain.HistoryTask, 0, len(out.Timelapses))
	for _, t := range out.Timelapses {
		ts = append(ts, t.toDomain())
	}
	return ts, nil
}

// GenerateTimelapse has the daemon get the print's video built, and waits
// for it. progress, if not nil, is told the printer's state meanwhile.
func (c *Client) GenerateTimelapse(ctx context.Context, taskID string, progress func(string)) (*service.TimelapseVideo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/timelapses/"+url.PathEscape(taskID)+"/generate", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	req.Header.Set("Accept", eventsType)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, apiError(resp.StatusCode, body)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var ev TimelapseEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("daemon: decoding a timelapse event: %w", err)
		}
		switch {
		case ev.Error != nil:
			return nil, &APIError{Status: ev.Error.Status, Kind: ev.Error.Kind, Detail: ev.Error.Detail}
		case ev.Done:
			return &service.TimelapseVideo{TaskID: ev.TaskID, Path: ev.Video, Generated: ev.Generated}, nil
		case ev.Progress != "" && progress != nil:
			progress(ev.Progress)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, domain.Explain(domain.ErrConnectionLost, "the daemon ended the timelapse generation without saying how it went")
}

// DownloadTimelapse streams the print's built video to w.
func (c *Client) DownloadTimelapse(ctx context.Context, taskID string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/timelapses/"+url.PathEscape(taskID)+"/video", nil)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return 0, apiError(resp.StatusCode, body)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		return n, domain.Explain(domain.ErrConnectionLost, "the download of the timelapse video broke off after %d bytes", n)
	}
	return n, nil
}
