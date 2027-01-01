package localfs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestSaveDir(t *testing.T) {
	dir := t.TempDir()
	var d SaveDir
	if err := d.Check(dir); err != nil {
		t.Fatal(err)
	}
	if err := d.Check(filepath.Join(dir, "missing")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("missing dir: %v", err)
	}

	// Aborted: nothing is left.
	p, err := d.Create(dir, "a-2026-01-01-1200.mp4")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Write([]byte("half"))
	if got, _ := d.Find(dir, "a-2026-01-01-1200"); got != "" {
		t.Errorf("a partial file counts as saved: %s", got)
	}
	p.Abort()
	if des, _ := os.ReadDir(dir); len(des) != 0 {
		t.Errorf("left behind: %v", des)
	}

	// Committed: the file has its name and is found by its stem.
	p, _ = d.Create(dir, "a-2026-01-01-1200.mp4")
	_, _ = p.Write([]byte("whole"))
	path, err := p.Commit()
	if err != nil || path != filepath.Join(dir, "a-2026-01-01-1200.mp4") {
		t.Fatalf("Commit = %q, %v", path, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "whole" {
		t.Errorf("content %q", b)
	}
	if got, _ := d.Find(dir, "a-2026-01-01-1200"); got != path {
		t.Errorf("Find = %q", got)
	}
	// Another stem that starts the same is not it.
	if got, _ := d.Find(dir, "a-2026-01-01-12"); got != "" {
		t.Errorf("Find of a prefix = %q", got)
	}
	if _, err := d.Create(dir, "../x.mp4"); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("a name with a path: %v", err)
	}
}
