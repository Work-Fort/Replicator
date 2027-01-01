package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The client against the real routes, store and storage.
func TestClientArtifacts(t *testing.T) {
	who := callers{
		"all":    {create: true, store: everything, read: everything, remove: everything, totals: true, impact: true},
		"reader": {read: everything},
	}
	r := newArtifactRig(t, who, true, nil, "prt_a")
	c := NewClient(r.srv.URL).WithToken("all")
	ctx := t.Context()
	gcode := strings.Repeat("G1 X1\n", 100_000)
	up, err := c.UploadArtifact(ctx, replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE, "prt_a", `a "ü" part.gcode`, strings.NewReader(gcode))
	if err != nil {
		t.Fatal(err)
	}
	a := up.GetArtifact()
	if a.GetFilename() != `a "ü" part.gcode` || a.GetPrinterId() != "prt_a" || a.GetKind() != replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE || a.GetSizeBytes() != int64(len(gcode)) {
		t.Errorf("stored %v", a)
	}
	time.Sleep(time.Millisecond) // a later time of creation
	own, err := c.UploadArtifact(ctx, replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_STL, "", "b.stl", strings.NewReader("solid"))
	if err != nil || own.GetArtifact().PrinterId != nil {
		t.Fatalf("without a printer: %v, %v", own, err)
	}
	if got, err := c.GetArtifact(ctx, a.GetArtifactId()); err != nil || !proto.Equal(got, up) {
		t.Errorf("get: %v, %v", got, err)
	}
	first, err := c.ListArtifacts(ctx, &replicatorv1.ListArtifactsRequest{PageSize: 1})
	if err != nil || len(first.GetArtifacts()) != 1 || !proto.Equal(first.GetArtifacts()[0], own.GetArtifact()) || first.GetNextPageToken() == "" {
		t.Fatalf("the first page: %v, %v", first, err)
	}
	second, err := c.ListArtifacts(ctx, &replicatorv1.ListArtifactsRequest{PageSize: 1, PageToken: first.GetNextPageToken()})
	if err != nil || len(second.GetArtifacts()) != 1 || !proto.Equal(second.GetArtifacts()[0], a) || second.GetNextPageToken() != "" {
		t.Errorf("the second page: %v, %v", second, err)
	}

	link, err := c.CreateDownloadLink(ctx, &replicatorv1.CreateDownloadLinkRequest{ArtifactId: a.GetArtifactId()})
	if err != nil || link.GetSha256() != a.GetSha256() {
		t.Fatalf("link: %v", err)
	}
	var got bytes.Buffer
	if err := c.DownloadArtifact(ctx, link.GetUrl(), &got); err != nil || got.String() != gcode {
		t.Errorf("downloaded %d bytes, %v", got.Len(), err)
	}
	inline := "inline"
	if _, err := c.CreateDownloadLink(ctx, &replicatorv1.CreateDownloadLinkRequest{ArtifactId: a.GetArtifactId(), Disposition: &inline}); !errors.Is(err, domain.ErrBadRequest) {
		t.Errorf("inline G-code: %v", err)
	}

	u, err := c.StorageUsage(ctx, &commonv1.GetStorageUsageRequest{BucketKind: service.BucketUnassigned, PageSize: 5})
	if err != nil || len(u.GetBuckets()) != 1 || u.GetBuckets()[0].GetLiveBytes() != 5 || u.GetFortTotals().GetLiveBytes() != int64(len(gcode)+5) || u.GetFortTotals().LockedBackupBytes != nil {
		t.Errorf("usage: %v, %v", u, err)
	}

	reader := NewClient(r.srv.URL).WithToken("reader")
	if err := reader.DeleteArtifact(ctx, a.GetArtifactId()); !errors.Is(err, domain.ErrAccessDenied) {
		t.Errorf("deleting without the permission: %v", err)
	}
	// The whole file is not sent to a daemon that refuses it.
	sent := &countingReader{r: io.LimitReader(zeros{}, 64<<20)}
	if _, err := reader.UploadArtifact(ctx, replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE, "", "x", sent); !errors.Is(err, domain.ErrAccessDenied) || sent.n != 0 {
		t.Errorf("storing without the permission: %v after %d bytes", err, sent.n)
	}
	if err := c.DeleteArtifact(ctx, a.GetArtifactId()); err != nil {
		t.Error(err)
	}
	if _, err := c.GetArtifact(ctx, a.GetArtifactId()); !errors.Is(err, domain.ErrArtifactNotFound) {
		t.Errorf("after deleting it: %v", err)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// countingReader is read only by a request that has ended when n is looked at.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// What cannot be right is refused without asking the daemon, and a file that
// cannot be read is not taken for a daemon that is away.
func TestClientArtifactsBadInput(t *testing.T) {
	c := NewClient(unusedURL(t))
	ctx := t.Context()
	gcode := replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE
	for _, id := range []string{"", ".", ".."} {
		_, getErr := c.GetArtifact(ctx, id)
		_, linkErr := c.CreateDownloadLink(ctx, &replicatorv1.CreateDownloadLinkRequest{ArtifactId: id})
		for _, err := range []error{getErr, linkErr, c.DeleteArtifact(ctx, id)} {
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("artifact %q: %v", id, err)
			}
		}
	}
	if _, err := c.UploadArtifact(ctx, 0, "", "x", strings.NewReader("x")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("no kind: %v", err)
	}
	if _, err := c.UploadArtifact(ctx, gcode, "", "a/x", strings.NewReader("x")); !errors.Is(err, domain.ErrBadRequest) {
		t.Errorf("a path: %v", err)
	}
	if _, err := c.UploadArtifact(ctx, gcode, "", "x", strings.NewReader("x")); !errors.Is(err, ErrUnreachable) {
		t.Errorf("no daemon: %v", err)
	}
	r := newArtifactRig(t, callers{"all": {create: true, store: everything, read: everything}}, true, nil)
	broken := io.MultiReader(strings.NewReader("G28\n"), iotest.ErrReader(os.ErrPermission))
	_, err := NewClient(r.srv.URL).WithToken("all").UploadArtifact(ctx, gcode, "", "x", broken)
	if !errors.Is(err, os.ErrPermission) || errors.Is(err, ErrUnreachable) {
		t.Errorf("a broken file: %v", err)
	}
	// An ID is one segment of the path, whatever is in it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/artifacts/a%2F..%2Fb%3Fc" || r.URL.RawQuery != "" {
			t.Errorf("asked for %s", r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := NewClient(srv.URL).DeleteArtifact(ctx, "a/../b?c"); err != nil {
		t.Error(err)
	}
}

const linkSecret = "s3cret"

// wantRedacted checks that err is there and has nothing of a link.
func wantRedacted(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: no error", name)
		return
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if s := e.Error(); strings.Contains(s, linkSecret) || strings.Contains(s, "://") || strings.Contains(s, "signature") {
			t.Errorf("%s: the error has the link: %s", name, s)
		}
	}
}

// A link is followed without the daemon's token, also on the daemon's own
// host, never on to another address, and is in no error.
func TestDownloadArtifact(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the redirect was followed, with headers %v", r.Header)
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"Authorization", "Cookie", "Referer"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%s: the storage was sent %s", r.URL.Path, h)
			}
		}
		w.Header().Set("Set-Cookie", "session=1")
		switch r.URL.Path {
		case "/ok/" + linkSecret:
			_, _ = io.WriteString(w, "bytes")
		case "/redirect/" + linkSecret:
			http.Redirect(w, r, elsewhere.URL+"/"+linkSecret, http.StatusFound)
		case "/short/" + linkSecret:
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "bytes")
		case "/partial/" + linkSecret:
			w.WriteHeader(http.StatusPartialContent)
		case "/garbage/" + linkSecret:
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.WriteString(conn, "http://"+linkSecret+"\r\n\r\n")
			_ = conn.Close()
		default:
			http.Error(w, "no "+r.URL.String(), http.StatusForbidden)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL).WithToken("the-token")
	link := func(path string) string { return srv.URL + path + "/" + linkSecret + "?signature=" + linkSecret }

	for range 2 { // the second time with a cookie, if it were kept
		var got bytes.Buffer
		if err := c.DownloadArtifact(t.Context(), link("/ok"), &got); err != nil || got.String() != "bytes" {
			t.Errorf("got %q, %v", got.String(), err)
		}
	}
	for name, u := range map[string]string{
		"refused":       link("/gone"),
		"redirect":      link("/redirect"),
		"cut off":       link("/short"),
		"partial":       link("/partial"),
		"garbage":       link("/garbage"),
		"no storage":    unusedURL(t) + "/" + linkSecret,
		"no TLS":        strings.Replace(link("/ok"), "http:", "https:", 1),
		"user":          strings.Replace(link("/ok"), "http://", "http://me:"+linkSecret+"@", 1),
		"file":          "file:///" + linkSecret,
		"ftp":           "ftp://storage.example/" + linkSecret,
		"relative":      "/v1/" + linkSecret,
		"no URL":        "http://storage.example/\x7f" + linkSecret,
		"empty":         "",
		"unusable port": "http://127.0.0.1:99999/" + linkSecret,
	} {
		err := c.DownloadArtifact(t.Context(), u, io.Discard)
		wantRedacted(t, name, err)
		if !errors.Is(err, ErrDownload) {
			t.Errorf("%s: %v, want ErrDownload", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.DownloadArtifact(ctx, link("/ok"), io.Discard); err != context.Canceled { //nolint:errorlint // it must not wrap the request's error
		t.Errorf("cancelled: %v", err)
	}
	full := errors.New("disk full")
	if err := c.DownloadArtifact(t.Context(), link("/ok"), failingWriter{full}); !errors.Is(err, full) {
		t.Errorf("a full disk: %v", err)
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

// An answer that cannot be decoded can hold a link, so it is not quoted.
func TestCreateDownloadLinkBadAnswer(t *testing.T) {
	for _, body := range []string{
		`{"url": "http://storage.example/?signature=` + linkSecret + `", "expires_at": "http://` + linkSecret + `"}`,
		`{"url": http://` + linkSecret, `{}`, ``,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		out, err := NewClient(srv.URL).CreateDownloadLink(t.Context(), &replicatorv1.CreateDownloadLinkRequest{ArtifactId: "art_1"})
		srv.Close()
		wantRedacted(t, body, err)
		if out != nil {
			t.Errorf("%s: got an answer", body)
		}
	}
}

// An answer that breaks the contract is no answer; one with unknown counts is.
func TestClientStorageUsageContract(t *testing.T) {
	const head = `{"service":"replicator","as_of":"2026-01-02T03:04:05Z"`
	for body, ok := range map[string]bool{
		head + `}`: true,
		head + `,"fort_totals_withheld":true,"buckets":[{"kind":"printer","id":"prt_a"}]}`:                     true,
		head + `,"incomplete":true,"incomplete_reason":"STORAGE_INCOMPLETE_REASON_COUNTING","fort_totals":{}}`: true,
		`{}`:                               false,
		`{"as_of":"2026-01-02T03:04:05Z"}`: false,
		`{"service":"replicator"}`:         false,
		head + `,"incomplete_reason":"STORAGE_INCOMPLETE_REASON_COUNTING"}`:                                   false,
		head + `,"fort_totals_withheld":true,"fort_totals":{}}`:                                               false,
		head + `,"visible_live_bytes":"-1"}`:                                                                  false,
		head + `,"fort_totals":{"live_bytes":"1","estimated_reclaimable_bytes":"2"}}`:                         false,
		head + `,"buckets":[{"kind":"printer"}]}`:                                                             false,
		head + `,"buckets":[{"kind":"printer","id":"a","live_bytes":"1","estimated_reclaimable_bytes":"2"}]}`: false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		u, err := NewClient(srv.URL).StorageUsage(t.Context(), &commonv1.GetStorageUsageRequest{})
		srv.Close()
		if (err == nil) != ok || ok && u.VisibleLiveBytes != nil {
			t.Errorf("%s: %v, %v", body, u, err)
		}
	}
}
