// Package linktest reads the shared contract vectors of the Proto module, for
// the tests of the artifacts.
package linktest

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Load decodes the vectors file name into out.
func Load(t *testing.T, name string, out any) {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("finding the Proto module: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

// StorageHeadersOK reports whether the headers of a storage's answer to a
// link are those of the contract ("Answer of the storage"), for the
// disposition and content type the link was given out for.
func StorageHeadersOK(h http.Header, disposition, contentType string) bool {
	d, _, _ := strings.Cut(h.Get("Content-Disposition"), ";")
	ok := h.Get("Content-Type") == contentType && d == disposition && h.Get("Cache-Control") == "private, no-store"
	if disposition == "inline" {
		ok = ok && slices.Contains([]string{"image/jpeg", "image/png", "video/mp4"}, contentType) && h.Get("X-Content-Type-Options") == "nosniff"
	}
	return ok
}
