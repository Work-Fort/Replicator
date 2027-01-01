package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
)

// UI is the web UI, a module that Scope loads. The zero value is a daemon
// without one.
type UI struct {
	files fs.FS
	hash  string
}

// NewUI takes the files of a build of the UI, or nil when there is none.
func NewUI(files fs.FS) UI {
	hash := uiHash(files)
	if hash == "" {
		return UI{}
	}
	return UI{files: files, hash: hash}
}

// Serve answers the reads below /ui/, except /ui/health, and leaves every
// other request to next. The files are the same for everybody and hold no
// data, so they need no token.
func (ui UI) Serve(next http.Handler) http.Handler {
	if ui.hash == "" {
		return next
	}
	files := http.StripPrefix("/ui/", http.FileServerFS(ui.files))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, below := strings.CutPrefix(r.URL.Path, "/ui/")
		if !below || name == "health" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// "" is index.html. No folder is listed.
		if info, err := fs.Stat(ui.files, name); name != "" && (err != nil || info.IsDir()) {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasPrefix(name, "assets/"):
			// Their names change with their content.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case name == "remoteEntry.js":
			// It names the assets of its own build.
			w.Header().Set("Cache-Control", "no-store")
		default:
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// uiHash is a short hash of every file, by which Scope notices a new build. It
// is "" when there is no UI.
func uiHash(files fs.FS) string {
	if files == nil {
		return ""
	}
	if _, err := fs.Stat(files, "remoteEntry.js"); err != nil {
		return ""
	}
	sum := sha256.New()
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		one := sha256.Sum256(content)
		sum.Write([]byte(name + "\x00"))
		sum.Write(one[:])
		return nil
	})
	if err != nil {
		slog.Error("the web UI cannot be read", "error", err)
		return ""
	}
	return hex.EncodeToString(sum.Sum(nil))[:16]
}
