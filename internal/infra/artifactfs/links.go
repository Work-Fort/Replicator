package artifactfs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// A link is <base><path><version>/<disposition>?expires=<unix>&signature=<MAC>.
// The MAC covers the method, everything the answer is made of and the expiry.
// What the URL does not show (the digest, the content type, the filename)
// comes from the artifact's record when the link is used, so a link is no
// good for a record that says something else.
//
// A link for one start ends in &attempt=<attempt ID>, which the MAC covers too, and
// with it the name that the file has on the printer.

func (s *Storage) sign(a *domain.Artifact, d domain.Disposition, expires, attemptID string) []byte {
	m := hmac.New(sha256.New, s.key)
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
func (s *Storage) SignDownload(_ context.Context, g domain.DownloadGrant) (string, time.Time, error) {
	base := s.cfg.BaseURL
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
	sig := base64.RawURLEncoding.EncodeToString(s.sign(&g.Artifact, g.Disposition, expires, g.AttemptID))
	return base + s.cfg.Path + g.Artifact.Version + "/" + string(g.Disposition) + "?expires=" + expires + "&signature=" + sig + attempt,
		time.Unix(g.ExpiresAt.Unix(), 0).UTC(), nil
}

// verify returns the artifact that a request has a valid link for, or nil.
func (s *Storage) verify(r *http.Request) (*domain.Artifact, domain.Disposition, error) {
	version, disposition, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, s.cfg.Path), "/")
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
	a, err := s.cfg.Records.GetArtifactVersion(r.Context(), version)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if !hmac.Equal(sig, s.sign(a, d, q.Get("expires"), attempt)) {
		return nil, "", nil
	}
	// It is signed, so it is a number.
	expires, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || !s.cfg.Now().Before(time.Unix(expires, 0)) {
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
func (s *Storage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	a, d, err := s.verify(r)
	var f *os.File
	if err == nil && a != nil {
		f, err = s.open(a)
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

// open opens an artifact's file, which must be as long as its record says.
func (s *Storage) open(a *domain.Artifact) (*os.File, error) {
	path, err := s.path(a.Kind.Area(), a.Version)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && fi.Size() != a.SizeBytes {
		err = fmt.Errorf("the file of artifact %s has %d bytes instead of %d", a.ID, fi.Size(), a.SizeBytes)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
