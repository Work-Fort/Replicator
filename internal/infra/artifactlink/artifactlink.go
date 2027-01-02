// SPDX-License-Identifier: Apache-2.0

// Package artifactlink signs and serves the download links of the storages that hand
// out their files through the daemon itself: artifactfs and artifactdb. A storage
// embeds a Links, and gives it its key and a way to open a file.
package artifactlink

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// KeySize is the length of a key.
const KeySize = 32

// NewKey returns a new random key. The storage keeps it, so that a link outlives a
// restart.
func NewKey() []byte {
	key := make([]byte, KeySize)
	_, _ = rand.Read(key) // it never fails
	return key
}

// Records is where the links' artifacts are looked up.
type Records interface {
	// GetArtifactVersion fails with domain.ErrNotFound, also for an artifact
	// that was deleted.
	GetArtifactVersion(ctx context.Context, version string) (*domain.Artifact, error)
}

// Config is what a Links works with. All but BaseURL and Now is required.
type Config struct {
	// Key is what the links are signed with.
	Key     []byte
	Records Records
	// Path is the path the links are served under, with a "/" at its end.
	Path string
	// BaseURL is the address clients reach the listener at, such as
	// "https://files.example". Empty: http and the host of the request that
	// asked for the link.
	BaseURL string
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Open opens an artifact's file. It fails where the file is not as long as the
	// record says.
	Open func(ctx context.Context, a *domain.Artifact) (io.ReadSeekCloser, error)
}

// Links is the links of a storage. It is an http.Handler, which answers them.
type Links struct{ cfg Config }

// New checks the configuration.
func New(cfg Config) (*Links, error) {
	if len(cfg.Key) != KeySize {
		return nil, fmt.Errorf("the key of the download links has %d bytes instead of %d", len(cfg.Key), KeySize)
	}
	if cfg.BaseURL != "" {
		if err := CheckBaseURL(cfg.BaseURL); err != nil {
			return nil, err
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Links{cfg: cfg}, nil
}

// CheckBaseURL fails with domain.ErrInvalidInput unless raw is the http or
// https address of a host, and nothing more.
func CheckBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.Scheme+"://"+u.Host != raw {
		return domain.Invalidf("the address for download links must be http:// or https:// and a host, without a path")
	}
	return nil
}

// versionPattern is what a version looks like.
var versionPattern = regexp.MustCompile(`^ver_[0-9a-f-]{36}$`)

// CheckPlace fails unless there can be an object of that version in the area. A
// version can become a file's name, so nothing else gets near the storage.
func CheckPlace(area, version string) error {
	if !slices.Contains(domain.ArtifactAreas, area) || !versionPattern.MatchString(version) {
		return fmt.Errorf("artifact storage: no such place: %q, %q", area, version)
	}
	return nil
}

// SafeInline: ServeHTTP sends every header that inline needs.
func (l *Links) SafeInline() bool { return true }

// A link is <base><path><version>/<disposition>?expires=<unix>&signature=<MAC>.
// The MAC covers the method, everything the answer is made of and the expiry.
// What the URL does not show (the digest, the content type, the filename)
// comes from the artifact's record when the link is used, so a link is no
// good for a record that says something else.
//
// A link for one start ends in &attempt=<attempt ID>, which the MAC covers too, and
// with it the name that the file has on the printer.

func (l *Links) sign(a *domain.Artifact, d domain.Disposition, expires, attemptID string) []byte {
	m := hmac.New(sha256.New, l.cfg.Key)
	tag, filename := "replicator-artifact-link-v1", a.Filename
	if attemptID != "" {
		tag, filename = "replicator-attempt-link-v1:"+attemptID, domain.AttemptFilename(attemptID)
	}
	for _, f := range []string{
		tag, http.MethodGet, a.Version, a.SHA256, strconv.FormatInt(a.SizeBytes, 10),
		string(a.Kind), a.ContentType, filename, string(d), expires,
	} {
		// With its length, so that no two rows of fields read the same.
		_, _ = fmt.Fprintf(m, "%d:%s\n", len(f), f)
	}
	return m.Sum(nil)
}

// SignDownload returns the link for g.
func (l *Links) SignDownload(_ context.Context, g domain.DownloadGrant) (string, time.Time, error) {
	base := l.cfg.BaseURL
	if base == "" {
		base = "http://" + g.Host
		if CheckBaseURL(base) != nil {
			return "", time.Time{}, domain.BadRequestf("the request's Host header is no address for a link")
		}
	}
	attempt := ""
	if g.AttemptID != "" {
		if !domain.CheckAttemptID(g.AttemptID) {
			return "", time.Time{}, domain.Invalidf("not the ID of an attempt")
		}
		attempt = "&attempt=" + g.AttemptID
	}
	expires := strconv.FormatInt(g.ExpiresAt.Unix(), 10)
	sig := base64.RawURLEncoding.EncodeToString(l.sign(&g.Artifact, g.Disposition, expires, g.AttemptID))
	return base + l.cfg.Path + g.Artifact.Version + "/" + string(g.Disposition) + "?expires=" + expires + "&signature=" + sig + attempt,
		time.Unix(g.ExpiresAt.Unix(), 0).UTC(), nil
}

// verify returns the artifact that a request has a valid link for, or nil.
func (l *Links) verify(r *http.Request) (*domain.Artifact, domain.Disposition, error) {
	version, disposition, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, l.cfg.Path), "/")
	d := domain.Disposition(disposition)
	if !ok || !versionPattern.MatchString(version) || d != domain.Attachment && d != domain.Inline {
		return nil, "", nil
	}
	// Exactly the two parameters, or the three of a link for one start, once each:
	// nothing can come along.
	q, err := url.ParseQuery(r.URL.RawQuery)
	want, attempt := 2, ""
	if len(q["attempt"]) == 1 && domain.CheckAttemptID(q.Get("attempt")) {
		want, attempt = 3, q.Get("attempt")
	}
	if err != nil || len(q) != want || len(q["expires"]) != 1 || len(q["signature"]) != 1 {
		return nil, "", nil
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(q.Get("signature"))
	if err != nil {
		return nil, "", nil
	}
	a, err := l.cfg.Records.GetArtifactVersion(r.Context(), version)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if !hmac.Equal(sig, l.sign(a, d, q.Get("expires"), attempt)) {
		return nil, "", nil
	}
	// It is signed, so it is a number.
	expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || !l.cfg.Now().Before(time.Unix(expires, 0)) {
		return nil, "", nil
	}
	if attempt != "" {
		named := *a
		named.Filename = domain.AttemptFilename(attempt)
		a = &named
	}
	return a, d, nil
}

// ServeHTTP answers a link with the file. The link is all it takes: a token
// or cookie of the request is not looked at. Every link that is no good gets
// the same answer, whatever is wrong with it, and nothing of a link is logged.
//
// A page of any origin may read the answer (Scope's 3D preview does): it needs
// the link for that, and a browser's cookies would get it nothing more.
func (l *Links) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if r.Method != http.MethodGet {
		h.Set("Allow", http.MethodGet)
		http.Error(w, "a download link is for GET only", http.StatusMethodNotAllowed)
		return
	}
	a, d, err := l.verify(r)
	var f io.ReadSeekCloser
	if err == nil && a != nil {
		f, err = l.cfg.Open(r.Context(), a)
	}
	switch {
	case err != nil:
		slog.ErrorContext(r.Context(), "serving an artifact failed", "error", err)
		http.Error(w, domain.InternalMessage, http.StatusInternalServerError)
		return
	case a == nil:
		http.Error(w, "this download link is not valid, or no longer", http.StatusForbidden)
		return
	}
	defer func() { _ = f.Close() }()
	h.Set("Content-Type", a.ContentType)
	h.Set("Content-Disposition", mime.FormatMediaType(string(d), map[string]string{"filename": a.Filename}))
	// Several ranges would be answered as multipart, which is another
	// Content-Type: the whole file is sent instead.
	if strings.Contains(r.Header.Get("Range"), ",") {
		r.Header.Del("Range")
	}
	// A large file takes longer than the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	http.ServeContent(w, r, "", time.Time{}, f)
}
