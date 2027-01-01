// SPDX-License-Identifier: Apache-2.0

package cadpage

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBundleServesTheArchivesFilesUnchanged(t *testing.T) {
	wasm := strings.Repeat("\x00asm", 5000)
	file := filepath.Join(t.TempDir(), "web.zip")
	archive := testArchive(t, map[string]string{
		bundleRoot + "/build.json": "{}", bundleRoot + "/app_bg.wasm": wasm, "outside.txt": "no",
	})
	if err := os.WriteFile(file, archive, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBundle(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()

	get := func(path, encoding string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		b.ServeHTTP(w, r)
		return w
	}
	if w := get("/app_bg.wasm", ""); w.Body.String() != wasm || w.Header().Get("Content-Type") != "application/wasm" {
		t.Errorf("plain: %d bytes, %v", w.Body.Len(), w.Header())
	}
	w := get("/app_bg.wasm", "gzip, br")
	if w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() >= len(wasm) {
		t.Fatalf("gzip: %d bytes, %v", w.Body.Len(), w.Header())
	}
	z, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || string(got) != wasm { // Checks the trailer too.
		t.Errorf("gzip: %d bytes, %v", len(got), err)
	}
	for _, path := range []string{"/outside.txt", "/../outside.txt", "/"} {
		if w := get(path, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, w.Code)
		}
	}
}

func TestFetchVerifiesTheDownload(t *testing.T) {
	content := []byte("the archive")
	hash := sha256.Sum256(content)
	sum := hex.EncodeToString(hash[:])
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		_, _ = w.Write(content)
	}))
	defer server.Close()

	file := filepath.Join(t.TempDir(), "cache", "web.zip")
	if _, err := fetch(t.Context(), server.URL, strings.Repeat("0", 64), 100, file); err == nil {
		t.Error("a wrong checksum was accepted")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "*")); len(left) != 0 {
		t.Errorf("a refused download left %v", left)
	}
	for range 2 {
		if _, err := fetch(t.Context(), server.URL, sum, 100, file); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 2 {
		t.Errorf("downloaded %d times, want 2: the kept file is used again", asked)
	}
	if err := os.WriteFile(file, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fetch(t.Context(), server.URL, sum, 100, file); err == nil {
		t.Error("a changed file in the cache was accepted")
	}
}
