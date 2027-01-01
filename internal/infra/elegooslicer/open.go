package elegooslicer

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// OpenExtensions are the file types Open accepts.
var OpenExtensions = []string{".3mf", ".stl", ".step", ".stp", ".gcode"}

// CheckOpenPath validates a file for Open: absolute, an existing regular
// file, with one of OpenExtensions (".gcode.3mf" counts as ".3mf").
func CheckOpenPath(path string) error {
	if path == "" {
		return domain.Invalidf("path is required")
	}
	if !filepath.IsAbs(path) {
		return domain.Invalidf("path %q must be absolute", path)
	}
	ext := strings.ToLower(filepath.Ext(path))
	ok := false
	for _, e := range OpenExtensions {
		if ext == e {
			ok = true
		}
	}
	if !ok {
		return domain.Invalidf("%q: unsupported extension %q; want one of %s", path, ext, strings.Join(OpenExtensions, ", "))
	}
	fi, err := os.Stat(path)
	if err != nil {
		return &domain.Error{Kind: domain.ErrInvalidInput, Msg: "file does not exist or is unreadable", Cause: err}
	}
	if !fi.Mode().IsRegular() {
		return domain.Invalidf("%q is not a regular file", path)
	}
	return nil
}

// Open starts the ElegooSlicer GUI on path, fully detached, and returns its
// PID at once. The process gets its own session, /dev/null for stdin and a
// log file (Options.LogDir, else /dev/null) for stdout and stderr, and the
// caller's environment. It is reaped in a goroutine, and it keeps running if
// the caller exits. Open never waits for the GUI, and ctx does not bound the
// GUI: cancelling it after Open returned leaves the window open.
func (s *Slicer) Open(ctx context.Context, path string) (int, error) {
	if err := CheckOpenPath(path); err != nil {
		return 0, err
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return 0, domain.Unavailablef("no display: neither DISPLAY nor WAYLAND_DISPLAY is set in this process's environment, so the GUI cannot open")
	}
	bin, err := exec.LookPath(s.binary)
	if err != nil {
		return 0, s.Available(ctx)
	}
	in, err := os.Open(os.DevNull)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	out := openLog(s.logDir)
	defer func() { _ = out.Close() }()

	// The GUI outlives the request that opened it.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), bin, path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, out
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("starting %s: %w", bin, err)
	}
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}

// openLog returns the GUI's log file in dir, or /dev/null if there is no
// dir or the file can't be made.
func openLog(dir string) *os.File {
	if dir != "" && os.MkdirAll(dir, 0o700) == nil {
		if f, err := os.OpenFile(filepath.Join(dir, "elegoo-slicer.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			return f
		}
	}
	f, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	return f
}
