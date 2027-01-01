package elegooslicer

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCheckOpenPath(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, n := range []string{"a.gcode.3mf", "a.3mf", "a.STL", "a.step", "a.gcode"} {
		if err := CheckOpenPath(mk(n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	bad := map[string]string{
		"":                           "required",
		"rel/a.stl":                  "absolute",
		mk("a.txt"):                  "unsupported",
		filepath.Join(dir, "no.stl"): "does not exist",
		dir + "/d.stl":               "does not exist",
	}
	if err := os.Mkdir(filepath.Join(dir, "d.stl"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad[filepath.Join(dir, "d.stl")] = "regular"
	for p, want := range bad {
		err := CheckOpenPath(p)
		if err == nil {
			t.Errorf("%q: no error", p)
		} else if !strings.Contains(err.Error(), want) && p != dir+"/d.stl" {
			t.Errorf("%q: %v, want %q", p, err, want)
		}
	}
}

func TestOpenDetached(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "m.stl")
	if err := os.WriteFile(model, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	argFile := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "fake-slicer")
	script := "#!/bin/sh\necho \"$1\" > " + argFile + "\necho window-output\necho window-error >&2\nsleep 30\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The user's cache directory is not written to: point it somewhere that
	// must stay empty.
	cache := filepath.Join(dir, "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	logDir := filepath.Join(dir, "state")
	s := New(Options{Binary: fake, LogDir: logDir})

	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if _, err := s.Open(context.Background(), model); err == nil || !strings.Contains(err.Error(), "no display") {
		t.Fatalf("no display: err = %v", err)
	}

	t.Setenv("WAYLAND_DISPLAY", "wayland-test")
	start := time.Now()
	pid, err := s.Open(context.Background(), model)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Open took %v, want an immediate return", d)
	}
	defer func() { syscallKill(pid) }()

	// The fake got the path, and runs in its own session (sid == pid).
	deadline := time.Now().Add(3 * time.Second)
	for {
		if b, _ := os.ReadFile(argFile); strings.TrimSpace(string(b)) == model {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake slicer did not receive the path")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The window's output goes to the log in Options.LogDir, which only
	// the user can read.
	logPath := filepath.Join(logDir, "elegoo-slicer.log")
	deadline = time.Now().Add(3 * time.Second)
	for {
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), "window-output") && strings.Contains(string(b), "window-error") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds %q, want the window's stdout and stderr", logPath, b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for path, want := range map[string]os.FileMode{logDir: 0o700, logPath: 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", path, got, want)
		}
	}
	if _, err := os.Stat(cache); err == nil {
		t.Errorf("Open wrote to the user's cache directory %s", cache)
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))
	// after ")": state ppid pgrp session ...
	if f[3] != strconv.Itoa(pid) || f[2] != strconv.Itoa(pid) {
		t.Errorf("pgrp/session = %s/%s, want %d (own session)", f[2], f[3], pid)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/fd/0"); err == nil {
		if l, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/0"); l != os.DevNull {
			t.Errorf("stdin = %s, want %s", l, os.DevNull)
		}
	}
}

// Without Options.LogDir the window's output is discarded: Open still
// starts the GUI and writes no log anywhere.
func TestOpenWithoutLogDir(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "m.stl")
	if err := os.WriteFile(model, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	started := filepath.Join(dir, "started")
	fake := filepath.Join(dir, "fake-slicer")
	script := "#!/bin/sh\necho window-output\n: > " + started + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("WAYLAND_DISPLAY", "wayland-test")
	pid, err := New(Options{Binary: fake}).Open(context.Background(), model)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { syscallKill(pid) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake slicer did not run")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(cache); err == nil {
		t.Errorf("Open wrote to the user's cache directory %s", cache)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.log")); len(m) != 0 {
		t.Errorf("log files %v without a log directory", m)
	}
}

func TestOpenMissingBinary(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "m.stl")
	if err := os.WriteFile(model, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAY", ":0")
	binary := filepath.Join(dir, "nope")
	_, err := New(Options{Binary: binary}).Open(context.Background(), model)
	checkNotInstalled(t, err, binary)
}
