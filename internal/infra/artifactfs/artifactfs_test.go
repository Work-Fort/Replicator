package artifactfs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
)

type rig struct {
	t    *testing.T
	dir  string
	recs linktest.Records
	now  time.Time
	s    *Storage
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), recs: linktest.Records{}, now: time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)}
	r.open()
	return r
}

func (r *rig) open() {
	r.t.Helper()
	s, err := Open(Config{Dir: r.dir, Records: r.recs, Path: "/o/", Now: func() time.Time { return r.now }})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

// put stores a file as the service does.
func (r *rig) put(kind domain.ArtifactKind, name, contentType, body string) *domain.Artifact {
	r.t.Helper()
	o, err := r.s.Stage(r.t.Context(), kind.Area(), strings.NewReader(body), 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer o.Discard()
	if err := o.Commit(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	a := &domain.Artifact{ID: "art_1", Kind: kind, Filename: name, ContentType: contentType, SizeBytes: o.Size(), SHA256: o.SHA256(), Version: o.Version()}
	r.recs[a.Version] = a
	return a
}

// damaged is the storage with what the contract needs besides.
type damaged struct {
	*Storage
	dir string
}

func (d damaged) Damage(t *testing.T, area, version string) {
	t.Helper()
	file := filepath.Join(d.dir, area, version)
	if err := errors.Join(os.Chmod(file, 0o600), os.WriteFile(file, []byte("G28 ; more\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func TestLinks(t *testing.T) {
	dirs := map[*testing.T]string{}
	linktest.Run(t, func(t *testing.T, records linktest.Records, now func() time.Time) linktest.Storage {
		t.Helper()
		if dirs[t] == "" {
			dirs[t] = t.TempDir()
		}
		s, err := Open(Config{Dir: dirs[t], Records: records, Path: linktest.Path, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		return damaged{s, dirs[t]}
	})
}

func TestStage(t *testing.T) {
	r := newRig(t)
	entries := func(dir string) int {
		t.Helper()
		des, err := os.ReadDir(filepath.Join(r.dir, dir))
		if err != nil {
			t.Fatal(err)
		}
		return len(des)
	}
	ctx := t.Context()
	if _, err := r.s.Stage(ctx, "models", strings.NewReader("12345"), 4); !errors.Is(err, domain.ErrTooLarge) {
		t.Errorf("a byte too many: %v", err)
	}
	broken := io.MultiReader(strings.NewReader("123"), &failing{})
	if _, err := r.s.Stage(ctx, "models", broken, 0); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a broken upload: %v", err)
	}
	if _, err := r.s.Stage(ctx, "../models", strings.NewReader("1"), 0); err == nil {
		t.Error("a place outside was taken")
	}
	o, err := r.s.Stage(ctx, "models", strings.NewReader("1234"), 4)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("1234"))
	if o.Size() != 4 || o.SHA256() != hex.EncodeToString(sum[:]) {
		t.Errorf("size %d, digest %s", o.Size(), o.SHA256())
	}
	if entries("models") != 0 || entries("staging") != 1 {
		t.Error("the file is in place before it is committed")
	}
	o.Discard()
	if entries("staging") != 0 {
		t.Error("a discarded upload was left")
	}

	// An earlier run ended during an upload.
	if _, err := r.s.Stage(ctx, "models", strings.NewReader("1"), 0); err != nil {
		t.Fatal(err)
	}
	r.open()
	if entries("staging") != 0 {
		t.Error("an unfinished upload was left")
	}

	a := r.put(domain.ArtifactTimelapse, "x.mp4", "video/mp4", "1")
	if entries("timelapses") != 1 || entries("models") != 0 {
		t.Error("the timelapse is not in its own directory")
	}
	for range 2 {
		if err := r.s.Remove(ctx, "timelapses", a.Version); err != nil {
			t.Error(err)
		}
	}
	if entries("timelapses") != 0 {
		t.Error("the file was not removed")
	}
	if err := r.s.Remove(ctx, "timelapses", "../link.key"); err == nil {
		t.Error("a path was taken for a version")
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestOpenSettings(t *testing.T) {
	for _, bad := range []string{"files.example", "ftp://files.example", "https://files.example/x", "https://u:p@files.example", "https://files.example?x=1", "https://"} {
		if _, err := Open(Config{Dir: t.TempDir(), BaseURL: bad}); err == nil || strings.Contains(err.Error(), "u:p") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	dir := t.TempDir()
	if _, err := Open(Config{Dir: dir, BaseURL: "https://files.example:8443"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, keyFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(Config{Dir: dir}); err == nil {
		t.Error("a key that others can read was taken")
	}
}
