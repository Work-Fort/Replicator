package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The client's side of timelapses: pick the prints, have the daemon build
// each video that is not built yet, and save the videos in a directory of
// this machine. The daemon talks to the printer; this side never does.

// TimelapseSource is the daemon's timelapse export, as a client reaches it.
type TimelapseSource interface {
	// Timelapses lists the history entries that have a timelapse.
	Timelapses(ctx context.Context) ([]domain.HistoryTask, error)
	// GenerateTimelapse has the video of a print built, if it is not, and
	// returns where it is.
	GenerateTimelapse(ctx context.Context, taskID string, progress func(string)) (*TimelapseVideo, error)
	// DownloadTimelapse streams the built video of a print to w.
	DownloadTimelapse(ctx context.Context, taskID string, w io.Writer) (int64, error)
}

// TimelapseStatusSource reads the daemon's status feed.
type TimelapseStatusSource interface {
	Status(ctx context.Context, after uint64, wait time.Duration) (StatusUpdate, error)
}

// TimelapseFetchConfig configures a TimelapseFetcher. Source, Status and
// Dir are required.
type TimelapseFetchConfig struct {
	Source TimelapseSource
	Status TimelapseStatusSource
	// Dir is where the videos are saved.
	Dir domain.SaveDir
	// Location is the time zone of the file names. Default time.Local.
	Location *time.Location
	// IdleWait is how long one status request is held while waiting for
	// idle. Default 10 s.
	IdleWait time.Duration
}

// TimelapseFetcher saves timelapse videos through the daemon.
type TimelapseFetcher struct {
	cfg TimelapseFetchConfig
}

// NewTimelapseFetcher returns a TimelapseFetcher over cfg.
func NewTimelapseFetcher(cfg TimelapseFetchConfig) *TimelapseFetcher {
	if cfg.Location == nil {
		cfg.Location = time.Local
	}
	if cfg.IdleWait == 0 {
		cfg.IdleWait = 10 * time.Second
	}
	return &TimelapseFetcher{cfg: cfg}
}

// TimelapseEntry is one print's timelapse, with the name it is saved as.
type TimelapseEntry struct {
	Task   domain.HistoryTask
	Status domain.TimelapseStatus
	Begin  time.Time
	End    time.Time
	// FileName is the file the video is saved as. Before the video is built
	// its extension is a guess ("mp4"); the built video's path decides it.
	FileName string
}

// entry describes a history entry in the fetcher's time zone.
func (f *TimelapseFetcher) entry(t domain.HistoryTask) TimelapseEntry {
	e := TimelapseEntry{
		Task: t, Status: domain.TimelapseStatus(t.TimeLapseVideoStatus),
		Begin: time.Unix(t.BeginTime, 0).In(f.cfg.Location),
		End:   time.Unix(t.EndTime, 0).In(f.cfg.Location),
	}
	videoPath := ""
	if e.Status == domain.TimelapseVideo {
		videoPath = t.TimeLapseVideoURL
	}
	e.FileName = domain.TimelapseFileName(t.TaskName, e.Begin, videoPath)
	return e
}

// List returns the prints that have a timelapse, newest first.
func (f *TimelapseFetcher) List(ctx context.Context) ([]TimelapseEntry, error) {
	ts, err := f.cfg.Source.Timelapses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TimelapseEntry, 0, len(ts))
	for _, t := range ts {
		out = append(out, f.entry(t))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Task.BeginTime > out[j].Task.BeginTime })
	return out, nil
}

// FetchOptions says which timelapses to save and where.
type FetchOptions struct {
	// All takes every timelapse; otherwise Select names them, each by task
	// ID, by file name (with or without ".gcode") or by the name it is saved
	// under (without the extension).
	All    bool
	Select []string
	// Dir is the directory the videos are saved in. It must exist.
	Dir string
	// WaitIdle waits for the printer to be idle instead of refusing.
	WaitIdle bool
}

// FetchOutcome is what became of one timelapse.
type FetchOutcome string

const (
	FetchSaved   FetchOutcome = "saved"
	FetchSkipped FetchOutcome = "skipped"
	FetchFailed  FetchOutcome = "failed"
)

// FetchResult is one timelapse's outcome.
type FetchResult struct {
	Entry   TimelapseEntry
	Outcome FetchOutcome
	// Path is the saved file (saved), or the one already there (skipped).
	Path   string
	Bytes  int64
	Reason string
	// Err is why it failed.
	Err error
}

// FetchEvent is progress: Entry is being worked on, and Message says how.
type FetchEvent struct {
	Entry   TimelapseEntry
	Message string
}

// ErrNotIdle: the printer is not idle, and the fetch was not told to wait.
var ErrNotIdle = errors.New("printer not idle")

// Select picks the timelapses opts names, oldest first. A name that matches
// none is an error.
func (f *TimelapseFetcher) Select(entries []TimelapseEntry, opts FetchOptions) ([]TimelapseEntry, error) {
	var out []TimelapseEntry
	if opts.All {
		for _, e := range entries {
			if e.Status != domain.TimelapseNone {
				out = append(out, e)
			}
		}
	} else {
		taken := map[string]bool{}
		for _, want := range opts.Select {
			n := 0
			for _, e := range entries {
				if !matches(e, want) {
					continue
				}
				n++
				if !taken[e.Task.TaskID] {
					taken[e.Task.TaskID] = true
					out = append(out, e)
				}
			}
			if n == 0 {
				return nil, domain.Invalidf("no timelapse matches %q (see `replicator timelapse list`)", want)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Task.BeginTime < out[j].Task.BeginTime })
	return out, nil
}

func matches(e TimelapseEntry, want string) bool {
	stem := stemOf(e.FileName)
	return want == e.Task.TaskID || want == e.Task.TaskName ||
		want == strings.TrimSuffix(e.Task.TaskName, ".gcode") || want == stem || want == e.FileName
}

// Fetch saves the timelapses opts names in opts.Dir, one at a time, oldest
// first: a timelapse whose file is there already is skipped; one with frames
// only has its video built first. A timelapse that fails is reported and the
// next one is tried. The printer must be idle: Fetch stops with ErrNotIdle
// (and the results so far) when it is not, unless opts.WaitIdle, which waits
// for it, also between timelapses. event, if not nil, is told the progress.
func (f *TimelapseFetcher) Fetch(ctx context.Context, opts FetchOptions, event func(FetchEvent)) ([]FetchResult, error) {
	if event == nil {
		event = func(FetchEvent) {}
	}
	if err := f.cfg.Dir.Check(opts.Dir); err != nil {
		return nil, err
	}
	entries, err := f.List(ctx)
	if err != nil {
		return nil, err
	}
	picked, err := f.Select(entries, opts)
	if err != nil {
		return nil, err
	}
	var results []FetchResult
	for _, e := range picked {
		r, err := f.fetchOne(ctx, e, opts, event)
		if err != nil {
			return results, err
		}
		results = append(results, r)
	}
	return results, nil
}

func (f *TimelapseFetcher) fetchOne(ctx context.Context, e TimelapseEntry, opts FetchOptions, event func(FetchEvent)) (FetchResult, error) {
	r := FetchResult{Entry: e}
	if p, err := f.cfg.Dir.Find(opts.Dir, stemOf(e.FileName)); err != nil {
		return r, err
	} else if p != "" {
		r.Outcome, r.Path, r.Reason = FetchSkipped, p, "already saved"
		return r, nil
	}
	if e.Status == domain.TimelapseFailed {
		r.Outcome, r.Reason = FetchFailed, "the printer failed to build this video before"
		return r, nil
	}
	for {
		if err := f.ensureIdle(ctx, e, opts.WaitIdle, event); err != nil {
			return r, err
		}
		err := f.save(ctx, &r, opts.Dir, event)
		switch {
		case err == nil:
			return r, nil
		case errors.Is(err, domain.ErrBusy) && opts.WaitIdle && ctx.Err() == nil:
			// The printer left idle between the check and the request (or
			// another export runs): wait again.
			event(FetchEvent{Entry: e, Message: domain.PublicMessage(err)})
			if err := sleepCtx(ctx, f.cfg.IdleWait/10); err != nil {
				return r, err
			}
			continue
		case errors.Is(err, domain.ErrBusy):
			return r, fmt.Errorf("%w: %w", ErrNotIdle, err)
		case errors.Is(err, domain.ErrTimelapseFailed), errors.Is(err, domain.ErrTimelapseNotFound), errors.Is(err, domain.ErrInvalidInput),
			errors.Is(err, domain.ErrControlDenied):
			r.Outcome, r.Reason, r.Err = FetchFailed, domain.PublicMessage(err), err
			return r, nil
		default:
			return r, err
		}
	}
}

// stemOf is a file name without its extension.
func stemOf(name string) string { return strings.TrimSuffix(name, path.Ext(name)) }

// save builds the video if need be and downloads it into dir; the file gets
// its name only once the download is complete.
func (f *TimelapseFetcher) save(ctx context.Context, r *FetchResult, dir string, event func(FetchEvent)) error {
	e := r.Entry
	// A video that is built already is downloaded as it is: only building
	// one takes a command to the printer.
	video := e.Task.TimeLapseVideoURL
	if e.Status != domain.TimelapseVideo {
		event(FetchEvent{Entry: e, Message: "generating the video"})
		v, err := f.cfg.Source.GenerateTimelapse(ctx, e.Task.TaskID, func(state string) {
			event(FetchEvent{Entry: e, Message: "printer " + state})
		})
		if err != nil {
			return err
		}
		video = v.Path
	}
	name := domain.TimelapseFileName(e.Task.TaskName, e.Begin, video)
	event(FetchEvent{Entry: e, Message: "downloading " + name})
	out, err := f.cfg.Dir.Create(dir, name)
	if err != nil {
		return err
	}
	n, err := f.cfg.Source.DownloadTimelapse(ctx, e.Task.TaskID, out)
	if err == nil && n == 0 {
		err = &domain.Error{Kind: domain.ErrTimelapseNotFound, Msg: "the printer sent an empty video"}
	}
	if err != nil {
		out.Abort()
		return err
	}
	saved, err := out.Commit()
	if err != nil {
		return err
	}
	r.Entry.FileName = name
	r.Outcome, r.Path, r.Bytes = FetchSaved, saved, n
	return nil
}

// ensureIdle returns once the printer is idle. Without wait it fails with
// ErrNotIdle at once if it is not.
func (f *TimelapseFetcher) ensureIdle(ctx context.Context, e TimelapseEntry, wait bool, event func(FetchEvent)) error {
	u, err := f.cfg.Status.Status(ctx, 0, 0)
	if err != nil {
		return err
	}
	told := false
	for {
		if !u.Link.Up() || u.Status == nil {
			msg := "the daemon is not connected to the printer"
			if !wait {
				return &domain.Error{Kind: domain.ErrNotConnected, Msg: msg}
			}
			if !told {
				event(FetchEvent{Entry: e, Message: "waiting: " + msg})
				told = true
			}
		} else {
			ms := u.Status.MachineStatus
			if ms.Status == domain.StateIdle {
				return nil
			}
			msg := fmt.Sprintf("the printer is %s; timelapses are exported only while it is idle", stateWords(ms))
			if !wait {
				return fmt.Errorf("%w: %w", ErrNotIdle, domain.Busyf("%s", msg))
			}
			if !told {
				event(FetchEvent{Entry: e, Message: "waiting for the printer to be idle (it is " + stateWords(ms) + ")"})
				told = true
			}
		}
		if u, err = f.cfg.Status.Status(ctx, max(u.Seq, 1), f.cfg.IdleWait); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := sleepCtx(ctx, time.Second); err != nil {
				return err
			}
			if u, err = f.cfg.Status.Status(ctx, 0, 0); err != nil {
				return err
			}
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
