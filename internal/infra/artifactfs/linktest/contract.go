// SPDX-License-Identifier: Apache-2.0

package linktest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Path is what the storages of the contract are served under.
const Path = "/o/"

// Storage is a storage that serves its links itself.
type Storage interface {
	domain.ArtifactStoragePort
	http.Handler
	// Damage makes an object another length than its record has.
	Damage(t *testing.T, area, version string)
}

// Open opens the storage of a test under Path. Again with the same t is a restart: what
// it had is still there.
type Open func(t *testing.T, records Records, now func() time.Time) Storage

// Run runs the contract of the links against a storage that serves them itself. Each
// subtest opens one of its own.
func Run(t *testing.T, open Open) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, Open){
		"Use": testLinkUse, "Responses": testStorageResponses, "Refusals": testLinkRefusals, "Attempt": testAttemptLink, "Host": testLinkHost,
	} {
		t.Run(name, func(t *testing.T) { test(t, open) }) // not at once: one takes the default logger
	}
}

// Records are the artifacts by version.
type Records map[string]*domain.Artifact

// GetArtifactVersion is the lookup of the links.
func (r Records) GetArtifactVersion(_ context.Context, version string) (*domain.Artifact, error) {
	if a := r[version]; a != nil {
		return a, nil
	}
	return nil, domain.ErrNotFound
}

type rig struct {
	t    *testing.T
	open Open
	recs Records
	now  time.Time
	s    Storage
	srv  *httptest.Server
}

func newRig(t *testing.T, open Open) *rig {
	t.Helper()
	r := &rig{t: t, open: open, recs: Records{}, now: time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)}
	r.restart()
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { r.s.ServeHTTP(w, q) }))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *rig) restart() {
	r.t.Helper()
	r.s = r.open(r.t, r.recs, func() time.Time { return r.now })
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

func (r *rig) link(a *domain.Artifact, d domain.Disposition, expires time.Time) string {
	r.t.Helper()
	link, until, err := r.s.SignDownload(r.t.Context(), domain.DownloadGrant{
		Artifact: *a, Disposition: d, ExpiresAt: expires, Host: strings.TrimPrefix(r.srv.URL, "http://"),
	})
	if err != nil || !until.Equal(expires) {
		r.t.Fatalf("SignDownload: until %v, %v", until, err)
	}
	return link
}

func (r *rig) do(method, link string, header ...string) (*http.Response, string) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, link, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req) // follows no redirect
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return resp, string(b)
}

// wantOpenHeaders checks what every answer of the storage has: a page of any
// origin may read it, nobody keeps it, and it runs nothing.
func wantOpenHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	for k, want := range map[string]string{
		"Access-Control-Allow-Origin":      "*",
		"Access-Control-Allow-Credentials": "",
		"Cross-Origin-Resource-Policy":     "cross-origin",
		"Cache-Control":                    "private, no-store",
		"X-Content-Type-Options":           "nosniff",
		"Content-Security-Policy":          "sandbox",
		"Referrer-Policy":                  "no-referrer",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s: %s is %q, want %q", what, k, got, want)
		}
	}
}

// testLinkUse runs the shared vectors of the use of a link against the real
// HTTP answers.
func testLinkUse(t *testing.T, open Open) {
	type download struct{ Version, SHA256, Method, Disposition string }
	var v struct {
		LinkUse struct {
			Signed struct {
				download
				ExpiresAt time.Time `json:"expires_at"`
			} `json:"signed"`
			Uses []struct {
				ID      string
				At      time.Time
				Request download
				OK      bool
			}
		} `json:"link_use"`
	}
	Load(t, "replicator_artifact_v1.json", &v)
	signed := v.LinkUse.Signed
	if len(v.LinkUse.Uses) == 0 {
		t.Fatal("no vectors")
	}
	r := newRig(t, open)
	a := r.put(domain.ArtifactModelSTL, "bracket.stl", "model/stl", "the bytes")
	other := r.put(domain.ArtifactModelSTL, "bracket.stl", "model/stl", "other bytes")
	link := r.link(a, domain.Disposition(signed.Disposition), signed.ExpiresAt)
	for _, c := range v.LinkUse.Uses {
		t.Run(c.ID, func(t *testing.T) {
			r.now = c.At
			use := link
			if c.Request.Version != signed.Version {
				use = strings.Replace(use, a.Version, other.Version, 1)
			}
			if c.Request.Disposition != signed.Disposition {
				use = strings.Replace(use, "/"+signed.Disposition+"?", "/"+c.Request.Disposition+"?", 1)
			}
			if c.Request.SHA256 != signed.SHA256 {
				changed := *a
				changed.SHA256 = c.Request.SHA256
				r.recs[a.Version] = &changed
				defer func() { r.recs[a.Version] = a }()
			}
			resp, body := r.do(c.Request.Method, use)
			if got := resp.StatusCode == http.StatusOK; got != c.OK || got != (body == "the bytes") {
				t.Errorf("HTTP %d %q, want ok %v", resp.StatusCode, body, c.OK)
			}
			if resp.Header.Get("Location") != "" || resp.Header.Get("Cache-Control") != "private, no-store" {
				t.Errorf("headers %v", resp.Header)
			}
		})
	}
}

// testStorageResponses runs the vectors through the check, and then the
// check on what the storage really answers.
func testStorageResponses(t *testing.T, open Open) {
	var v struct {
		StorageResponses []struct {
			ID, Disposition string
			ContentType     string `json:"content_type"`
			Headers         map[string]string
			OK              bool
		} `json:"storage_responses"`
	}
	Load(t, "replicator_artifact_v1.json", &v)
	if len(v.StorageResponses) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.StorageResponses {
		h := http.Header{}
		for k, val := range c.Headers {
			h.Set(k, val)
		}
		if got := StorageHeadersOK(h, c.Disposition, c.ContentType); got != c.OK {
			t.Errorf("%s: %v, want %v", c.ID, got, c.OK)
		}
	}
	r := newRig(t, open)
	for _, tc := range []struct {
		name, contentType string
		d                 domain.Disposition
		disposition       string
	}{
		{"bracket.stl", "model/stl", domain.Attachment, `attachment; filename=bracket.stl`},
		{"view.jpg", "image/jpeg", domain.Inline, `inline; filename=view.jpg`},
		{`a"; x=y.html`, "application/octet-stream", domain.Attachment, `attachment; filename="a\"; x=y.html"`},
		{"größe.stl", "model/stl", domain.Attachment, `attachment; filename*=utf-8''gr%C3%B6%C3%9Fe.stl`},
	} {
		a := r.put(domain.ArtifactSnapshot, tc.name, tc.contentType, "<script>0123456789")
		link := r.link(a, tc.d, r.now.Add(time.Minute))
		for _, rng := range []string{"", "bytes=8-9", "bytes=0-1,4-5"} {
			resp, body := r.do(http.MethodGet, link, "Range", rng, "Origin", "https://scope.example")
			wantOpenHeaders(t, tc.name, resp.Header)
			if !StorageHeadersOK(resp.Header, string(tc.d), tc.contentType) || resp.Header.Get("Content-Disposition") != tc.disposition ||
				resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") != "sandbox" {
				t.Errorf("%s, range %q: headers %v", tc.name, rng, resp.Header)
			}
			want, status := "<script>0123456789", http.StatusOK
			if rng == "bytes=8-9" {
				want, status = "01", http.StatusPartialContent
			}
			if body != want || resp.StatusCode != status {
				t.Errorf("%s, range %q: HTTP %d %q", tc.name, rng, resp.StatusCode, body)
			}
		}
	}
}

// testLinkRefusals: whatever is changed or added, the answer is the same
// refusal, and nothing of the link is in the log.
func testLinkRefusals(t *testing.T, open Open) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	r := newRig(t, open)
	a := r.put(domain.ArtifactGCode, "part.gcode", "text/x.gcode", "G28\n")
	link := r.link(a, domain.Attachment, r.now.Add(time.Minute))
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	sig, expires := q.Get("signature"), q.Get("expires")
	base := r.srv.URL + u.Path
	flipped := "A" + sig[1:]
	if flipped == sig {
		flipped = "B" + sig[1:]
	}
	var bodies []string
	for name, l := range map[string]string{
		"no signature":       base + "?expires=" + expires,
		"no expiry":          base + "?signature=" + sig,
		"nothing":            base,
		"changed signature":  base + "?expires=" + expires + "&signature=" + flipped,
		"short signature":    base + "?expires=" + expires + "&signature=" + sig[:20],
		"later expiry":       base + "?expires=9999999999&signature=" + sig,
		"expiry with a sign": base + "?expires=%2B" + expires + "&signature=" + sig,
		"two signatures":     link + "&signature=" + sig,
		"two expiries":       link + "&expires=" + expires,
		"security token":     link + "&X-Amz-Security-Token=abc",
		"bearer":             link + "&access_token=abc",
		"forwarded":          link + "&utm=1",
		"unknown version":    strings.Replace(link, a.Version, "ver_00000000-0000-4000-8000-000000000000", 1),
		"path in version":    r.srv.URL + "/o/..%2f..%2flink.key/attachment?" + u.RawQuery,
		"more path":          base + "/x?" + u.RawQuery,
		"no disposition":     r.srv.URL + "/o/" + a.Version + "?" + u.RawQuery,
	} {
		resp, body := r.do(http.MethodGet, l)
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Location") != "" {
			t.Errorf("%s: HTTP %d %s", name, resp.StatusCode, body)
		}
		wantOpenHeaders(t, name, resp.Header)
		bodies = append(bodies, body)
	}
	for _, b := range bodies {
		if b != bodies[0] {
			t.Errorf("the refusals differ: %q and %q", b, bodies[0])
		}
	}
	for _, m := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		if resp, _ := r.do(m, link, "Origin", "https://scope.example"); resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet {
			t.Errorf("%s: HTTP %d, headers %v", m, resp.StatusCode, resp.Header)
		}
	}
	for range 3 {
		if resp, body := r.do(http.MethodGet, link); resp.StatusCode != http.StatusOK || body != "G28\n" {
			t.Errorf("the link itself: HTTP %d %q", resp.StatusCode, body)
		}
	}
	// It outlives a restart, but not the artifact.
	r.restart()
	if resp, _ := r.do(http.MethodGet, link); resp.StatusCode != http.StatusOK {
		t.Errorf("after a restart: HTTP %d", resp.StatusCode)
	}
	// A file that is not what its record says is not handed out.
	r.s.Damage(t, domain.ArtifactGCode.Area(), a.Version)
	if resp, body := r.do(http.MethodGet, link); resp.StatusCode != http.StatusInternalServerError || body != domain.InternalMessage+"\n" {
		t.Errorf("a changed file: HTTP %d %q", resp.StatusCode, body)
	}
	delete(r.recs, a.Version)
	if resp, _ := r.do(http.MethodGet, link); resp.StatusCode != http.StatusForbidden {
		t.Errorf("after the deletion: HTTP %d", resp.StatusCode)
	}
	if strings.Contains(log.String(), sig) || !strings.Contains(log.String(), "serving an artifact failed") {
		t.Errorf("the log: %s", log.String())
	}
}

// A link for one start is for its attempt alone, and the file has the name that it
// gets on the printer.
func testAttemptLink(t *testing.T, open Open) {
	const attempt, other = "attempt_01234567-89ab-4def-8123-456789abcdef", "attempt_00000000-0000-4000-8000-000000000000"
	r := newRig(t, open)
	a := r.put(domain.ArtifactGCode, "part.gcode", "text/x.gcode", "G28\n")
	sign := func(id string) (string, error) {
		l, _, err := r.s.SignDownload(t.Context(), domain.DownloadGrant{
			Artifact: *a, Disposition: domain.Attachment, ExpiresAt: r.now.Add(time.Minute), Host: strings.TrimPrefix(r.srv.URL, "http://"), AttemptID: id,
		})
		return l, err
	}
	link, err := sign(attempt)
	if err != nil {
		t.Fatal(err)
	}
	resp, body := r.do(http.MethodGet, link)
	if resp.StatusCode != http.StatusOK || body != "G28\n" || resp.Header.Get("Content-Disposition") != "attachment; filename="+attempt+".gcode" {
		t.Errorf("HTTP %d %q, headers %v", resp.StatusCode, body, resp.Header)
	}
	plain := r.link(a, domain.Attachment, r.now.Add(time.Minute))
	for name, l := range map[string]string{
		"another attempt":              strings.Replace(link, attempt, other, 1),
		"without the attempt":          strings.Replace(link, "&attempt="+attempt, "", 1),
		"two attempts":                 link + "&attempt=" + attempt,
		"an attempt that is none":      strings.Replace(link, attempt, "attempt_1", 1),
		"more":                         link + "&a=1",
		"an attempt on a plain link":   plain + "&attempt=" + attempt,
		"an empty one on a plain link": plain + "&attempt=",
	} {
		if resp, _ := r.do(http.MethodGet, l); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: HTTP %d", name, resp.StatusCode)
		}
	}
	r.now = r.now.Add(time.Minute)
	if resp, _ := r.do(http.MethodGet, link); resp.StatusCode != http.StatusForbidden {
		t.Errorf("after its time: HTTP %d", resp.StatusCode)
	}
	if l, err := sign("attempt_1&x=y"); err == nil {
		t.Errorf("a link for an attempt that is none: %s", l)
	}
}

func testLinkHost(t *testing.T, open Open) {
	r := newRig(t, open)
	for _, host := range []string{"", "evil/path", "u@host", "a b"} {
		if _, _, err := r.s.SignDownload(t.Context(), domain.DownloadGrant{Host: host, ExpiresAt: r.now}); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("host %q: %v", host, err)
		}
	}
}
