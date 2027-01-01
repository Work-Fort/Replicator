package domain

import (
	"errors"
	"testing"
)

func TestFormatLifetime(t *testing.T) {
	for sec, want := range map[int64]string{
		0: "0 h 00 min", 59: "0 h 00 min", 60: "0 h 01 min", (134*60+25)*60 + 59: "134 h 25 min", 1000 * 3600: "1000 h 00 min", -5: "0 h 00 min",
	} {
		if got := FormatLifetime(sec); got != want {
			t.Errorf("FormatLifetime(%d) = %q, want %q", sec, got, want)
		}
	}
}

func TestParseLifetime(t *testing.T) {
	for in, want := range map[string]int64{
		"120h40m": (120*60 + 40) * 60, "120:40": (120*60 + 40) * 60, " 7:05 ": (7*60 + 5) * 60, "90m": 5400, "0": 0, "1h30m15s": 5415,
	} {
		if got, err := ParseLifetime(in); err != nil || got != want {
			t.Errorf("ParseLifetime(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "lots", "-5h", "10:75", "10:-1", "a:10", "-1:00"} {
		if _, err := ParseLifetime(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ParseLifetime(%q): %v, want ErrInvalidInput", in, err)
		}
	}
}

func TestLifetimeJobOf(t *testing.T) {
	if _, ok := LifetimeJobOf(HistoryTask{TaskID: "running", BeginTime: 100}); ok {
		t.Error("a job without an end is a record")
	}
	if _, ok := LifetimeJobOf(HistoryTask{TaskID: "odd", BeginTime: 100, EndTime: 50}); ok {
		t.Error("a job that ended before it began is a record")
	}
	j, ok := LifetimeJobOf(HistoryTask{TaskName: "a.gcode", BeginTime: 100, EndTime: 700, TaskStatus: 3})
	if !ok || j.TaskID != "a.gcode@100" || j.DurationS != 600 || j.Status != 3 {
		t.Errorf("a job without a task ID: %+v, %v", j, ok)
	}
}
