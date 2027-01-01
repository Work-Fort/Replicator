package domain

import (
	"testing"
	"time"
)

// A timelapse is saved as <gcode stem>-<YYYY-MM-DD-HHMM of the start, in the
// time zone given>.<ext of the video's path>.
func TestTimelapseFileName(t *testing.T) {
	zone := time.FixedZone("test", -8*3600)
	begin := time.Date(2026, 11, 24, 16, 44, 59, 0, zone)
	cases := []struct {
		task, video, want string
	}{
		{"shelf-a-silver-solid.gcode", "video/shelf-a-silver-solid.mp4", "shelf-a-silver-solid-2026-11-24-1644.mp4"},
		{"shelf-a-silver-solid.gcode", "", "shelf-a-silver-solid-2026-11-24-1644.mp4"},
		// A frames path has no video extension: mp4 is the guess.
		{"part.gcode", "picture/part.gcode20261125064414", "part-2026-11-24-1644.mp4"},
		{"part.gcode", "video/part.AVI", "part-2026-11-24-1644.avi"},
		{"part.gcode.3mf", "v/part.mkv", "part-2026-11-24-1644.mkv"},
		{"dir/sub/part.gcode", "v.mp4", "part-2026-11-24-1644.mp4"},
		{"no-suffix", "v.mp4", "no-suffix-2026-11-24-1644.mp4"},
		{"", "v.mp4", "timelapse-2026-11-24-1644.mp4"},
	}
	for _, tc := range cases {
		if got := TimelapseFileName(tc.task, begin, tc.video); got != tc.want {
			t.Errorf("TimelapseFileName(%q, %q) = %q, want %q", tc.task, tc.video, got, tc.want)
		}
	}
	// The time is the zone's: the same instant in UTC is another name.
	if got := TimelapseStem("a.gcode", begin.UTC()); got != "a-2026-11-25-0044" {
		t.Errorf("in UTC: %q", got)
	}
}

func TestVideoExt(t *testing.T) {
	for in, want := range map[string]string{
		"a.mp4": "mp4", "a.MOV": "mov", "a": "mp4", "a.gcode20261125064414": "mp4", "a.mp-4": "mp4", "dir.x/a": "mp4",
	} {
		if got := VideoExt(in); got != want {
			t.Errorf("VideoExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTimelapseStatus(t *testing.T) {
	for s, want := range map[TimelapseStatus]string{0: "none", 1: "frames", 2: "video", 3: "failed", 9: "status(9)"} {
		if s.String() != want {
			t.Errorf("%d: %q, want %q", int(s), s, want)
		}
	}
	if (HistoryTask{}).HasTimelapse() || !(HistoryTask{TimeLapseVideoStatus: 1}).HasTimelapse() ||
		!(HistoryTask{TimeLapseVideoURL: "picture/x"}).HasTimelapse() {
		t.Error("HasTimelapse")
	}
}
