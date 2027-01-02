// SPDX-License-Identifier: Apache-2.0

package cadpage

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// The upstream release this package runs, as published. It is fetched when it
// is needed and never committed: SolidCraft's name, logo and icons are under
// their own licence (LICENSE-BRAND in its repository), which allows passing on
// the unmodified build but not a changed one.
const (
	BundleVersion = "0.80.0"
	bundleRoot    = "solidcraft-web-" + BundleVersion
	bundleFile    = bundleRoot + ".zip"
	bundleURL     = "https://github.com/tangency-labs/solidcraft/releases/download/v" + BundleVersion + "/" + bundleFile
	bundleSHA256  = "9bd8fc9ad4ae25ae430c7a0963d482872bd76d6ef725406c2aa81fb12a5ba731"
	bundleSize    = 126395997
)

// FetchBundle returns the path of the upstream release archive in dir, and
// downloads it first if it isn't there. Either way its checksum is verified.
// Without a dir there is no place for it, and it fails.
func FetchBundle(ctx context.Context, dir string) (string, error) {
	if dir == "" {
		return "", errors.New("there is no directory to download the editor to")
	}
	return fetch(ctx, bundleURL, bundleSHA256, bundleSize, filepath.Join(dir, bundleFile))
}

func fetch(ctx context.Context, url, sum string, size int64, file string) (string, error) {
	if f, err := os.Open(file); err == nil {
		defer func() { _ = f.Close() }()
		if err := verify(f, sum); err != nil {
			return "", fmt.Errorf("%s: %w", file, err)
		}
		return file, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".download-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // Fails after the rename, as it should.
	err = verify(io.TeeReader(io.LimitReader(resp.Body, size+1), tmp), sum)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	return file, os.Rename(tmp.Name(), file)
}

// VerifyBundle checks that the file is the upstream release archive.
func VerifyBundle(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := verify(f, bundleSHA256); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

func verify(r io.Reader, sum string) error {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("checksum is %s, not %s", got, sum)
	}
	return nil
}

// Bundle serves the files of the upstream archive as they are in it, straight
// from the archive.
type Bundle struct {
	archive *zip.ReadCloser
	files   map[string]*zip.File
}

// OpenBundle opens an archive that FetchBundle returned.
func OpenBundle(file string) (*Bundle, error) {
	archive, err := zip.OpenReader(file)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", file, err)
	}
	b := &Bundle{archive: archive, files: map[string]*zip.File{}}
	for _, f := range archive.File {
		if name, ok := strings.CutPrefix(f.Name, bundleRoot+"/"); ok && f.Mode().IsRegular() {
			b.files["/"+name] = f
		}
	}
	if b.files["/build.json"] == nil {
		return nil, errors.Join(fmt.Errorf("%s is not a SolidCraft web build", file), archive.Close())
	}
	return b, nil
}

// Close closes the archive.
func (b *Bundle) Close() error { return b.archive.Close() }

func (b *Bundle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f := b.files[r.URL.Path]
	if f == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType(f.Name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Accept-Encoding")

	// The archive holds the files deflated, and gzip is deflate with a header
	// and a trailer. So the wasm (292 MB, 105 MB deflated) is sent compressed
	// without compressing it here.
	if f.Method == zip.Deflate && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		raw, err := f.OpenRaw()
		if err != nil {
			http.Error(w, "cannot read the file", http.StatusInternalServerError)
			return
		}
		h.Set("Content-Encoding", "gzip")
		header := []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255}
		h.Set("Content-Length", strconv.FormatUint(f.CompressedSize64+uint64(len(header))+8, 10))
		if r.Method == http.MethodHead {
			return
		}
		trailer := binary.LittleEndian.AppendUint32(nil, f.CRC32)
		trailer = binary.LittleEndian.AppendUint32(trailer, uint32(f.UncompressedSize64))
		// An error here means the browser went away.
		_, _ = io.Copy(w, io.MultiReader(strings.NewReader(string(header)), raw, strings.NewReader(string(trailer))))
		return
	}

	content, err := f.Open()
	if err != nil {
		http.Error(w, "cannot read the file", http.StatusInternalServerError)
		return
	}
	defer func() { _ = content.Close() }()
	h.Set("Content-Length", strconv.FormatUint(f.UncompressedSize64, 10))
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, content)
	}
}

func contentType(name string) string {
	switch ext := path.Ext(name); ext {
	case ".wasm":
		return "application/wasm" // WebAssembly.instantiateStreaming insists on it.
	case ".webmanifest":
		return "application/manifest+json"
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
		return "application/octet-stream"
	}
}
