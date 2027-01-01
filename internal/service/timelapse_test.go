package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// stubTimelapser is a printer with a history and a scripted generation.
type stubTimelapser struct {
	mu     sync.Mutex
	state  domain.MachineStatus
	tasks  []domain.HistoryTask
	videos map[string][]byte // download path → bytes
	genErr error
	gens   []string // the urls 1051 was sent
	downs  []string // the paths downloaded
	// onGenerate is what the printer does after it answered 1051 (from a
	// goroutine of its own): e.g. compose, then show 3021.
	onGenerate func(s *stubTimelapser, url string)
	answer     string // what 1051 answers with
}

func (s *stubTimelapser) Status(context.Context) (*domain.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &domain.Status{MachineStatus: s.state}, nil
}

func (s *stubTimelapser) LatestStatus(ctx context.Context) *domain.Status {
	st, _ := s.Status(ctx)
	return st
}

func (s *stubTimelapser) History(context.Context) (*domain.History, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &domain.History{Tasks: append([]domain.HistoryTask(nil), s.tasks...)}, nil
}

func (s *stubTimelapser) GenerateTimelapse(_ context.Context, url string) (string, error) {
	s.mu.Lock()
	s.gens = append(s.gens, url)
	err, answer, on := s.genErr, s.answer, s.onGenerate
	s.mu.Unlock()
	if err != nil {
		return "", err
	}
	if on != nil {
		go on(s, url)
	}
	return answer, nil
}

func (s *stubTimelapser) Download(_ context.Context, _ domain.Storage, path string, w io.Writer) (int64, error) {
	s.mu.Lock()
	s.downs = append(s.downs, path)
	b, ok := s.videos[path]
	s.mu.Unlock()
	if !ok {
		return 0, errors.New("HTTP 404")
	}
	n, err := w.Write(b)
	return int64(n), err
}

func (s *stubTimelapser) set(ms domain.MachineStatus) {
	s.mu.Lock()
	s.state = ms
	s.mu.Unlock()
}

func (s *stubTimelapser) setTask(id string, status domain.TimelapseStatus, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.tasks {
		if s.tasks[i].TaskID == id {
			s.tasks[i].TimeLapseVideoStatus, s.tasks[i].TimeLapseVideoURL = int(status), url
		}
	}
}

var tlIdle = domain.MachineStatus{Status: domain.StateIdle}

// composes plays the printer building a video: state 12 with 3020, then
// end (3021 or 3022) back in idle; on success the history shows the video.
func composes(end int) func(s *stubTimelapser, url string) {
	return func(s *stubTimelapser, _ string) {
		time.Sleep(5 * time.Millisecond)
		s.set(domain.MachineStatus{Status: domain.StateVideoComposing, SubStatus: domain.SubVideoComposing})
		time.Sleep(20 * time.Millisecond)
		if end == domain.SubVideoComposed {
			s.setTask("t1", domain.TimelapseVideo, "video/part.mp4")
		} else {
			s.setTask("t1", domain.TimelapseFailed, "picture/part.gcode20260101120000")
		}
		s.set(domain.MachineStatus{Status: domain.StateIdle, SubStatus: end})
	}
}

func newStubTimelapser() *stubTimelapser {
	return &stubTimelapser{
		state: tlIdle,
		tasks: []domain.HistoryTask{
			{TaskID: "t0", TaskName: "plain.gcode", BeginTime: 100, EndTime: 200},
			{TaskID: "t1", TaskName: "part.gcode", BeginTime: 1000, EndTime: 2000,
				TimeLapseVideoStatus: 1, TimeLapseVideoURL: "picture/part.gcode20260101120000"},
			{TaskID: "t2", TaskName: "done.gcode", BeginTime: 3000, EndTime: 4000,
				TimeLapseVideoStatus: 2, TimeLapseVideoURL: "video/done.mp4"},
		},
		videos: map[string][]byte{"video/part.mp4": []byte("PART"), "video/done.mp4": []byte("DONE")},
		answer: "video/part.mp4",
	}
}

func newTimelapses(p domain.Timelapser) *TimelapseService {
	return NewTimelapseService(TimelapseConfig{Printer: p, Poll: 2 * time.Millisecond, HistoryPoll: 10 * time.Millisecond, Timeout: 2 * time.Second})
}

func TestTimelapseList(t *testing.T) {
	ts, err := newTimelapses(newStubTimelapser()).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 || ts[0].TaskID != "t2" || ts[1].TaskID != "t1" {
		t.Errorf("List = %+v, want t2 and t1, newest first, without the print that has none", ts)
	}
}

// Frames only: 1051 with the entry's url, the printer composes and shows
// 3021, then the video the printer named is downloaded.
func TestTimelapseGenerateThenDownload(t *testing.T) {
	p := newStubTimelapser()
	p.onGenerate = composes(domain.SubVideoComposed)
	s := newTimelapses(p)
	ctx := context.Background()
	var states []string
	v, err := s.Generate(ctx, "t1", func(st string) { states = append(states, st) })
	if err != nil {
		t.Fatal(err)
	}
	if v.Path != "video/part.mp4" || !v.Generated || len(p.gens) != 1 || p.gens[0] != "picture/part.gcode20260101120000" {
		t.Errorf("Generate = %+v, 1051 sent %q", v, p.gens)
	}
	if !strings.Contains(strings.Join(states, "|"), "video composing") {
		t.Errorf("progress %q, want the composing state", states)
	}
	var b bytes.Buffer
	var started string
	n, err := s.Download(ctx, "t1", &b, func(p string) { started = p })
	if err != nil || n != 4 || b.String() != "PART" || started != "video/part.mp4" {
		t.Errorf("Download = %d %q, %v (start %q)", n, b.String(), err, started)
	}
}

// A 3021 left over from an earlier video does not end the wait: only one
// after the printer was seen composing.
func TestTimelapseStaleComposed(t *testing.T) {
	p := newStubTimelapser()
	p.state = domain.MachineStatus{Status: domain.StateIdle, SubStatus: domain.SubVideoComposed}
	p.onGenerate = func(s *stubTimelapser, _ string) {
		time.Sleep(30 * time.Millisecond)
		s.set(domain.MachineStatus{Status: domain.StateVideoComposing, SubStatus: domain.SubVideoComposing})
		time.Sleep(30 * time.Millisecond)
		s.set(domain.MachineStatus{Status: domain.StateIdle, SubStatus: domain.SubVideoComposingFailed})
	}
	_, err := newTimelapses(p).Generate(context.Background(), "t1", nil)
	if !errors.Is(err, domain.ErrTimelapseFailed) {
		t.Errorf("Generate = %v, want the failure that came after the stale 3021", err)
	}
}

// A printer whose status never shows the end: the history says it.
func TestTimelapseHistoryShowsVideo(t *testing.T) {
	p := newStubTimelapser()
	p.onGenerate = func(s *stubTimelapser, _ string) { s.setTask("t1", domain.TimelapseVideo, "video/part.mp4") }
	if _, err := newTimelapses(p).Generate(context.Background(), "t1", nil); err != nil {
		t.Fatal(err)
	}
}

// Status 2: no generation, the history's url is downloaded.
func TestTimelapseBuiltDownloadsDirectly(t *testing.T) {
	p := newStubTimelapser()
	s := newTimelapses(p)
	v, err := s.Generate(context.Background(), "t2", nil)
	if err != nil || v.Path != "video/done.mp4" || v.Generated {
		t.Fatalf("Generate = %+v, %v", v, err)
	}
	var b bytes.Buffer
	if _, err := s.Download(context.Background(), "t2", &b, nil); err != nil || b.String() != "DONE" {
		t.Errorf("Download = %q, %v", b.String(), err)
	}
	if len(p.gens) != 0 {
		t.Errorf("1051 was sent for a built video: %q", p.gens)
	}
}

func TestTimelapseFailures(t *testing.T) {
	cases := []struct {
		name string
		prep func(*stubTimelapser)
		want error
	}{
		{"3022", func(p *stubTimelapser) { p.onGenerate = composes(domain.SubVideoComposingFailed) }, domain.ErrTimelapseFailed},
		{"1019", func(p *stubTimelapser) { p.genErr = &domain.Error{Kind: domain.ErrTimelapseFailed, Msg: "1019"} }, domain.ErrTimelapseFailed},
		{"1020", func(p *stubTimelapser) { p.genErr = &domain.Error{Kind: domain.ErrTimelapseNotFound, Msg: "1020"} }, domain.ErrTimelapseNotFound},
		{"not idle", func(p *stubTimelapser) {
			p.state = domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075}
		}, domain.ErrBusy},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newStubTimelapser()
			tc.prep(p)
			_, err := newTimelapses(p).Generate(context.Background(), "t1", nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Generate = %v, want %v", err, tc.want)
			}
			if errors.Is(tc.want, domain.ErrBusy) {
				if len(p.gens) != 0 {
					t.Errorf("1051 was sent while printing")
				}
				if m := domain.PublicMessage(err); !strings.Contains(m, "printing") || !strings.Contains(m, "idle") {
					t.Errorf("message %q", m)
				}
			}
		})
	}

	s := newTimelapses(newStubTimelapser())
	if _, err := s.Generate(context.Background(), "nope", nil); !errors.Is(err, domain.ErrTimelapseNotFound) {
		t.Errorf("unknown task: %v", err)
	}
	if _, err := s.Generate(context.Background(), "t0", nil); !errors.Is(err, domain.ErrTimelapseNotFound) {
		t.Errorf("a print without a timelapse: %v", err)
	}
	if _, err := s.Download(context.Background(), "t1", io.Discard, nil); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("downloading frames: %v", err)
	}

	// Not idle: the download is refused too, before anything is fetched.
	p := newStubTimelapser()
	p.state = domain.MachineStatus{Status: domain.StatePrinting}
	if _, err := newTimelapses(p).Download(context.Background(), "t2", io.Discard, nil); !errors.Is(err, domain.ErrBusy) || len(p.downs) != 0 {
		t.Errorf("download while printing: %v, %d downloads", err, len(p.downs))
	}
}

// One export at a time.
func TestTimelapseOneAtATime(t *testing.T) {
	p := newStubTimelapser()
	release := make(chan struct{})
	p.onGenerate = func(s *stubTimelapser, u string) {
		<-release
		composes(domain.SubVideoComposed)(s, u)
	}
	s := newTimelapses(p)
	done := make(chan error)
	go func() { _, err := s.Generate(context.Background(), "t1", nil); done <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.mu.Lock()
		n := len(p.gens)
		p.mu.Unlock()
		if n == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := s.Generate(context.Background(), "t2", nil); !errors.Is(err, domain.ErrBusy) {
		t.Errorf("a second export: %v, want busy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}
