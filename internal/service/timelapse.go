package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The daemon's side of timelapses: list them, have the printer build a
// video from a print's frames, and stream the video. Elegoo's LAN web UI is
// the reference: it exports only while the printer is idle, builds one
// video at a time, sends 1051 with the entry's url, waits for sub-status
// 3021 (or 3022), and downloads the url 1051 answered with; an entry whose
// video is built already is downloaded at once.

// TimelapseConfig configures a TimelapseService. Printer is required.
type TimelapseConfig struct {
	Printer domain.Timelapser
	// Poll is how often the status is looked at while the printer builds a
	// video. Default 1 s.
	Poll time.Duration
	// HistoryPoll is how often the history is read meanwhile, for a printer
	// whose status does not show the end. Default 5 s.
	HistoryPoll time.Duration
	// Timeout bounds the wait for one video after the printer took the
	// request. Default 10 min.
	Timeout time.Duration
	Logger  *slog.Logger
}

// TimelapseVideo is a print's timelapse video on the printer.
type TimelapseVideo struct {
	TaskID string
	// Path is where the video is downloaded from (relative, local storage).
	Path string
	// Generated says the printer built the video just now.
	Generated bool
}

// TimelapseService is the daemon's timelapse export. One export (a
// generation or a download) runs at a time.
type TimelapseService struct {
	cfg  TimelapseConfig
	busy sync.Mutex

	mu     sync.Mutex
	videos map[string]string // task ID → the path 1051 answered with
}

// NewTimelapseService returns a TimelapseService over cfg.
func NewTimelapseService(cfg TimelapseConfig) *TimelapseService {
	if cfg.Poll == 0 {
		cfg.Poll = time.Second
	}
	if cfg.HistoryPoll == 0 {
		cfg.HistoryPoll = 5 * time.Second
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &TimelapseService{cfg: cfg, videos: map[string]string{}}
}

// List returns the history entries that have a timelapse, newest first.
func (s *TimelapseService) List(ctx context.Context) ([]domain.HistoryTask, error) {
	h, err := s.cfg.Printer.History(ctx)
	if err != nil {
		return nil, err
	}
	out := []domain.HistoryTask{}
	for _, t := range h.Tasks {
		if t.HasTimelapse() {
			out = append(out, t)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].BeginTime > out[j].BeginTime })
	return out, nil
}

// task finds a history entry by its task ID.
func (s *TimelapseService) task(ctx context.Context, id string) (domain.HistoryTask, error) {
	h, err := s.cfg.Printer.History(ctx)
	if err != nil {
		return domain.HistoryTask{}, err
	}
	for _, t := range h.Tasks {
		if t.TaskID == id {
			if !t.HasTimelapse() {
				return t, &domain.Error{Kind: domain.ErrTimelapseNotFound, Msg: fmt.Sprintf("print %s (%s) has no timelapse", id, t.TaskName)}
			}
			return t, nil
		}
	}
	return domain.HistoryTask{}, &domain.Error{Kind: domain.ErrTimelapseNotFound, Msg: fmt.Sprintf("the print history has no print %q", id)}
}

// requireIdle fails unless the printer is idle, as Elegoo's web UI allows
// an export only then. It returns the status it read.
func (s *TimelapseService) requireIdle(ctx context.Context) (*domain.Status, error) {
	st, err := s.cfg.Printer.Status(ctx)
	if err != nil {
		return nil, err
	}
	if st.MachineStatus.Status != domain.StateIdle {
		return nil, domain.Busyf("the printer is %s; timelapses are exported only while it is idle", stateWords(st.MachineStatus))
	}
	return st, nil
}

// stateWords is the printer's state and sub-state in words.
func stateWords(ms domain.MachineStatus) string {
	if n := domain.SubStateName(ms.Status, ms.SubStatus); n != "" && n != ms.Status.String() {
		return ms.Status.String() + " (" + n + ")"
	}
	return ms.Status.String()
}

// lock takes the one export slot, or fails at once if another export has it.
func (s *TimelapseService) lock() error {
	if !s.busy.TryLock() {
		return domain.Busyf("another timelapse is being exported; one at a time")
	}
	return nil
}

// Generate makes sure the video of a print's timelapse is built: one the
// printer has built already is returned as it is; for one with frames only
// it has the printer build the video and waits until it is done. progress,
// if not nil, is told the printer's state in words whenever it changes. It
// refuses unless the printer is idle.
func (s *TimelapseService) Generate(ctx context.Context, taskID string, progress func(string)) (*TimelapseVideo, error) {
	if err := s.lock(); err != nil {
		return nil, err
	}
	defer s.busy.Unlock()
	t, err := s.task(ctx, taskID)
	if err != nil {
		return nil, err
	}
	switch domain.TimelapseStatus(t.TimeLapseVideoStatus) {
	case domain.TimelapseVideo:
		if _, err := s.requireIdle(ctx); err != nil {
			return nil, err
		}
		return &TimelapseVideo{TaskID: taskID, Path: s.videoPath(t)}, nil
	case domain.TimelapseFailed:
		return nil, &domain.Error{Kind: domain.ErrTimelapseFailed, Msg: fmt.Sprintf("the printer failed to build the timelapse video of %s before", t.TaskName)}
	case domain.TimelapseFrames:
	default:
		return nil, &domain.Error{Kind: domain.ErrTimelapseNotFound, Msg: fmt.Sprintf("print %s (%s) has no timelapse frames", taskID, t.TaskName)}
	}
	st, err := s.requireIdle(ctx)
	if err != nil {
		return nil, err
	}
	s.cfg.Logger.Info("timelapse: generating", "task", taskID, "file", t.TaskName)
	path, err := s.cfg.Printer.GenerateTimelapse(ctx, t.TimeLapseVideoURL)
	if err != nil {
		return nil, domain.Explain(err, "the printer did not start building the timelapse video of %s", t.TaskName)
	}
	if err := s.awaitVideo(ctx, taskID, st.MachineStatus.SubStatus, progress); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.videos[taskID] = path
	s.mu.Unlock()
	s.cfg.Logger.Info("timelapse: generated", "task", taskID, "file", t.TaskName)
	return &TimelapseVideo{TaskID: taskID, Path: path, Generated: true}, nil
}

// videoPath is where a built video is downloaded from: the path the printer
// answered the generation with, if this daemon had it built, else the
// history's url.
func (s *TimelapseService) videoPath(t domain.HistoryTask) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.videos[t.TaskID]; ok {
		return p
	}
	return t.TimeLapseVideoURL
}

// errComposeFailed is a video the printer reported as failed.
func errComposeFailed() error {
	return &domain.Error{Kind: domain.ErrTimelapseFailed, Msg: "the printer could not build the timelapse video"}
}

// awaitVideo waits until the printer has built the video of taskID: its
// status shows sub-status 3021 (3022: failed), or, once it is no longer
// composing, the history shows the video built (or failed). A 3021 or 3022
// that was already showing before the request (baseline) counts only after
// the printer was seen composing.
func (s *TimelapseService) awaitVideo(ctx context.Context, taskID string, baseline int, progress func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	stale := baseline == domain.SubVideoComposed || baseline == domain.SubVideoComposingFailed
	seen := false
	lastWords := ""
	lastHistory := time.Now()
	tick := time.NewTicker(s.cfg.Poll)
	defer tick.Stop()
	for {
		st := s.cfg.Printer.LatestStatus(ctx)
		if st == nil {
			var err error
			if st, err = s.cfg.Printer.Status(ctx); err != nil {
				return err
			}
		}
		ms := st.MachineStatus
		composing := ms.Status == domain.StateVideoComposing || ms.SubStatus == domain.SubVideoComposing
		seen = seen || composing
		if w := stateWords(ms); w != lastWords && progress != nil {
			lastWords = w
			progress(w)
		}
		if seen || !stale {
			switch ms.SubStatus {
			case domain.SubVideoComposed:
				return nil
			case domain.SubVideoComposingFailed:
				return errComposeFailed()
			}
		}
		if !composing && time.Since(lastHistory) >= s.cfg.HistoryPoll {
			lastHistory = time.Now()
			if t, err := s.task(ctx, taskID); err == nil {
				switch domain.TimelapseStatus(t.TimeLapseVideoStatus) {
				case domain.TimelapseVideo:
					return nil
				case domain.TimelapseFailed:
					return errComposeFailed()
				}
			} else if ctx.Err() == nil {
				s.cfg.Logger.Warn("timelapse: reading the history while waiting", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return domain.Explain(ctx.Err(), "the printer did not finish the timelapse video within %s", s.cfg.Timeout)
			}
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// Download streams the built video of a print's timelapse to w. start, if
// not nil, is called with the video's path before the first byte. It
// refuses unless the printer is idle, and a timelapse whose video is not
// built (Generate builds it).
func (s *TimelapseService) Download(ctx context.Context, taskID string, w io.Writer, start func(path string)) (int64, error) {
	if err := s.lock(); err != nil {
		return 0, err
	}
	defer s.busy.Unlock()
	t, err := s.task(ctx, taskID)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	path, generated := s.videos[taskID]
	s.mu.Unlock()
	if !generated {
		if domain.TimelapseStatus(t.TimeLapseVideoStatus) != domain.TimelapseVideo {
			return 0, domain.Invalidf("the timelapse video of %s is not built (it is %s); generate it first",
				t.TaskName, domain.TimelapseStatus(t.TimeLapseVideoStatus))
		}
		path = t.TimeLapseVideoURL
	}
	if _, err := s.requireIdle(ctx); err != nil {
		return 0, err
	}
	if start != nil {
		start(path)
	}
	n, err := s.cfg.Printer.Download(ctx, domain.StorageLocal, path, w)
	if err != nil {
		return n, domain.Explain(err, "downloading the timelapse video of %s", t.TaskName)
	}
	return n, nil
}
