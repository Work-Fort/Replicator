package domain

import (
	"context"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"
	"time"
)

// TimelapseStatus is a history entry's time_lapse_video_status: what the
// printer has of the print's timelapse. Values from Elegoo's LAN web UI
// (NotCaptured, hasNoGenerated, hasGenerated, Failed).
type TimelapseStatus int

const (
	// TimelapseNone: no timelapse was taken.
	TimelapseNone TimelapseStatus = 0
	// TimelapseFrames: the frames were taken; the video is not built yet.
	TimelapseFrames TimelapseStatus = 1
	// TimelapseVideo: the video is built and can be downloaded.
	TimelapseVideo TimelapseStatus = 2
	// TimelapseFailed: building the video failed.
	TimelapseFailed TimelapseStatus = 3
)

func (s TimelapseStatus) String() string {
	switch s {
	case TimelapseNone:
		return "none"
	case TimelapseFrames:
		return "frames"
	case TimelapseVideo:
		return "video"
	case TimelapseFailed:
		return "failed"
	}
	return "status(" + strconv.Itoa(int(s)) + ")"
}

// The sub-statuses of building a timelapse video (main state
// StateVideoComposing), from Elegoo's LAN web UI.
const (
	SubVideoComposing       = 3020
	SubVideoComposed        = 3021
	SubVideoComposingFailed = 3022
)

var (
	// ErrTimelapseFailed: the printer could not build the timelapse video
	// (error_code 1019, or sub-status 3022).
	ErrTimelapseFailed = errors.New("timelapse video generation failed")
	// ErrTimelapseNotFound: the printer has no such timelapse (error_code
	// 1020), or the history has no such print.
	ErrTimelapseNotFound = errors.New("timelapse does not exist")
)

// HistoryReader reads the print history.
type HistoryReader interface {
	History(ctx context.Context) (*History, error)
}

// TimelapseGenerator has the printer build a print's timelapse video from
// its frames.
type TimelapseGenerator interface {
	// GenerateTimelapse starts building the video of the frames at url (a
	// history entry's TimeLapseVideoURL) and returns the path the video will
	// be downloaded from. The printer works on it after it answers: its
	// status shows StateVideoComposing, then SubVideoComposed or
	// SubVideoComposingFailed.
	GenerateTimelapse(ctx context.Context, url string) (string, error)
}

// FileDownloader streams a file of the printer.
type FileDownloader interface {
	Download(ctx context.Context, storage Storage, path string, w io.Writer) (int64, error)
}

// Timelapser is what the daemon needs of the printer for timelapses.
type Timelapser interface {
	StatusReader
	HistoryReader
	TimelapseGenerator
	FileDownloader
}

// HasTimelapse reports whether a history entry has a timelapse of any kind.
func (t HistoryTask) HasTimelapse() bool {
	return t.TimeLapseVideoURL != "" || TimelapseStatus(t.TimeLapseVideoStatus) != TimelapseNone
}

// defaultVideoExt is the extension of a video whose path has none that
// looks like one.
const defaultVideoExt = "mp4"

// VideoExt is the file extension of the video at path, without the dot:
// the path's own if it looks like one (1-5 letters and digits), else
// "mp4". A frames path such as "picture/a.gcode20261125064414" has none.
func VideoExt(p string) string {
	ext := strings.TrimPrefix(path.Ext(p), ".")
	if ext == "" || len(ext) > 5 {
		return defaultVideoExt
	}
	for _, r := range ext {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return defaultVideoExt
		}
	}
	return strings.ToLower(ext)
}

// TimelapseStem is the name a print's timelapse is saved under, without the
// extension: the G-code's name without ".gcode", then the start time in the
// time zone of begin, "<stem>-YYYY-MM-DD-HHMM".
func TimelapseStem(taskName string, begin time.Time) string {
	stem := path.Base(strings.ReplaceAll(taskName, "\\", "/"))
	for _, suf := range []string{".gcode.3mf", ".gcode", ".3mf"} {
		if s, ok := strings.CutSuffix(stem, suf); ok {
			stem = s
			break
		}
	}
	stem = strings.Map(func(r rune) rune {
		if r < 0x20 || r == '/' || r == 0x7f {
			return '_'
		}
		return r
	}, stem)
	if stem == "" || stem == "." || stem == ".." {
		stem = "timelapse"
	}
	return stem + "-" + begin.Format("2006-01-02-1504")
}

// TimelapseFileName is the file a print's timelapse is saved as:
// TimelapseStem and the video's extension (VideoExt of videoPath).
func TimelapseFileName(taskName string, begin time.Time, videoPath string) string {
	return TimelapseStem(taskName, begin) + "." + VideoExt(videoPath)
}

// SaveDir is a directory of this host that downloads are saved in.
type SaveDir interface {
	// Check fails with an ErrInvalidInput error unless dir is a directory.
	Check(dir string) error
	// Find returns the path of the file in dir that is named stem plus an
	// extension ("<stem>.<ext>"), or "" if there is none.
	Find(dir, stem string) (string, error)
	// Create starts the file name in dir. What is written goes to a hidden
	// partial file, which Commit renames to name and Abort removes.
	Create(dir, name string) (PartialFile, error)
}

// PartialFile is a file being saved.
type PartialFile interface {
	io.Writer
	// Commit closes the file and gives it its name; it returns its path.
	Commit() (string, error)
	// Abort closes and removes the file. It does nothing after Commit.
	Abort()
}
