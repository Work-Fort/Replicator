package elegooslicer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// notInstalled is what a client is told on a host without the slicer.
const notInstalled = "ElegooSlicer is not installed on this machine (no elegoo-slicer on PATH; set slicer or ELEGOO_SLICER), so slicing, presets and the slicer window are not available"

// fakeBinary writes an executable that stands in for ElegooSlicer, so that
// a test's slicer counts as installed whatever this machine has. It returns
// its path.
func fakeBinary(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-slicer")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// missingBinary returns the path of an executable that does not exist.
func missingBinary(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "no-such-slicer")
}

// checkNotInstalled fails the test unless err is the "not installed" error:
// a domain.ErrUnavailable whose public message names no path.
func checkNotInstalled(t *testing.T, err error, binary string) {
	t.Helper()
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("err = %v, want a domain.ErrUnavailable", err)
	}
	if got := domain.PublicMessage(err); got != notInstalled {
		t.Errorf("public message %q, want %q", got, notInstalled)
	}
	if strings.Contains(domain.PublicMessage(err), binary) {
		t.Errorf("the public message names the binary's path: %q", domain.PublicMessage(err))
	}
}

func TestAvailable(t *testing.T) {
	notExecutable := filepath.Join(t.TempDir(), "slicer.txt")
	if err := os.WriteFile(notExecutable, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, binary string
		installed    bool
	}{
		{"a fake executable", fakeBinary(t), true},
		{"no such file", missingBinary(t), false},
		{"a file that is not executable", notExecutable, false},
		{"a name that is not on PATH", "no-such-slicer-on-path", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var probe domain.SlicerProbe = New(Options{Binary: tc.binary})
			err := probe.Available(context.Background())
			if tc.installed {
				if err != nil {
					t.Errorf("Available: %v", err)
				}
				return
			}
			checkNotInstalled(t, err, tc.binary)
		})
	}
}

// Without the binary every operation that needs it fails the same way,
// before it looks at anything else.
func TestMissingBinary(t *testing.T) {
	dir := t.TempDir()
	model := filepath.Join(dir, "m.stl")
	if err := os.WriteFile(model, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPLAY", ":0")
	binary := missingBinary(t)
	s := New(Options{Binary: binary, Catalog: CatalogOptions{DataDir: writeFixture(t)}, LogDir: filepath.Join(dir, "state")})
	for _, tc := range []struct {
		name string
		call func(ctx context.Context) error
	}{
		{"Slice", func(ctx context.Context) error {
			var sl domain.Slicer = s
			_, err := sl.Slice(ctx, domain.SliceRequest{Models: []string{model}, OutputDir: filepath.Join(dir, "out")})
			return err
		}},
		{"ListPresets", func(ctx context.Context) error {
			var pl domain.PresetLister = s
			_, err := pl.ListPresets(ctx, domain.KindFilament, "Acme X1 0.4 nozzle")
			return err
		}},
		{"Open", func(ctx context.Context) error {
			var op domain.SlicerOpener = s
			_, err := op.Open(ctx, model)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkNotInstalled(t, tc.call(context.Background()), binary)
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "out")); err == nil {
		t.Error("Slice made its output directory without a slicer")
	}
}

// With a binary in place the presets are listed from the catalog: the test
// does not depend on a slicer installed on this machine.
func TestListPresetsInstalled(t *testing.T) {
	var pl domain.PresetLister = New(Options{Binary: fakeBinary(t), Catalog: CatalogOptions{DataDir: writeFixture(t)}})
	list, err := pl.ListPresets(context.Background(), domain.KindProcess, "Acme X1 0.4 nozzle")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list {
		names = append(names, p.Name)
	}
	if !strings.Contains(strings.Join(names, "|"), "0.20mm Standard @X1") {
		t.Errorf("processes %q lack 0.20mm Standard @X1", names)
	}
}

func TestSliceErrorPublic(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *SliceError
		want string
	}{
		{"message only", &SliceError{Code: -1, Message: "boom"}, "slicer failed (code -1): boom"},
		{"with a hint", &SliceError{Code: -17, Message: "incompatible"},
			"slicer failed (code -17): incompatible (the process preset does not list the printer in compatible_printers)"},
		{"with the log tail", &SliceError{Code: -1, Message: "boom", Log: []string{"line 1", "line 2"}},
			"slicer failed (code -1): boom\nline 1\nline 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Public(); got != tc.want {
				t.Errorf("Public() = %q, want %q", got, tc.want)
			}
			var pe domain.PublicError = tc.err
			if pe.Public() != tc.err.Error() {
				t.Errorf("Public() %q differs from Error() %q", pe.Public(), tc.err.Error())
			}
			wrapped := fmt.Errorf("slicing /some/dir/a.stl: %w", tc.err)
			if !errors.Is(wrapped, domain.ErrRejected) {
				t.Error("a slicer failure is not a domain.ErrRejected")
			}
			if errors.Is(wrapped, domain.ErrUnavailable) {
				t.Error("a slicer failure counts as domain.ErrUnavailable")
			}
			if got := domain.PublicMessage(wrapped); got != tc.want {
				t.Errorf("PublicMessage = %q, want %q", got, tc.want)
			}
		})
	}
}
