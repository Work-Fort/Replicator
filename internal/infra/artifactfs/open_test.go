package artifactfs

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestOpenObject(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(Config{Dir: dir, Path: "/objects/"})
	if err != nil {
		t.Fatal(err)
	}
	const version, other = "ver_00000000-0000-4000-8000-000000000001", "ver_00000000-0000-4000-8000-000000000002"
	area := domain.ArtifactGCode.Area()
	if err := os.WriteFile(filepath.Join(dir, area, version), []byte("G28"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := s.OpenObject(t.Context(), area, version)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if b, err := io.ReadAll(f); err != nil || string(b) != "G28" {
		t.Errorf("%q, %v", b, err)
	}
	if _, err := s.OpenObject(t.Context(), area, other); !errors.Is(err, domain.ErrArtifactNotFound) {
		t.Errorf("no such file: %v", err)
	}
	if _, err := s.OpenObject(t.Context(), area, "../"+area+"/"+version); err == nil {
		t.Error("opened a path")
	}
}
