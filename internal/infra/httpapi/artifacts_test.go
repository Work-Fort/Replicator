package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/service"
)

const vectorsFile = "replicator_artifact_v1.json"

// grants are the permissions of a caller in the tests.
type grants struct {
	create, totals, impact bool
	store, read, remove    domain.ArtifactScope
}

// callers are the callers by their token, which is also their name.
type callers map[string]*grants

func (c callers) Authenticate(_ context.Context, token string) (domain.Caller, error) {
	if c[token] == nil {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	return domain.Caller{Subject: token}, nil
}
func (c callers) MayCreateArtifacts(_ context.Context, w domain.Caller) bool {
	return c[w.Subject].create
}
func (c callers) ArtifactStoreScope(_ context.Context, w domain.Caller) domain.ArtifactScope {
	return c[w.Subject].store
}
func (c callers) ArtifactReadScope(_ context.Context, w domain.Caller) domain.ArtifactScope {
	return c[w.Subject].read
}
func (c callers) ArtifactDeleteScope(_ context.Context, w domain.Caller) domain.ArtifactScope {
	return c[w.Subject].remove
}
func (c callers) MayReadStorageTotals(_ context.Context, w domain.Caller) bool {
	return c[w.Subject].totals
}
func (c callers) MaySeeCleanupImpact(_ context.Context, w domain.Caller) bool {
	return c[w.Subject].impact
}

var everything = domain.ArtifactScope{All: true}

// unsafeStorage cannot guarantee the headers of inline.
type unsafeStorage struct{ *artifactfs.Storage }

func (unsafeStorage) SafeInline() bool { return false }

type artifactRig struct {
	t       *testing.T
	dir     string
	store   *sqlite.Store
	callers callers
	srv     *httptest.Server
}

// newArtifactRig serves the artifacts with the real store and storage, and
// the printers registered.
func newArtifactRig(t *testing.T, who callers, safeInline bool, mod func(*service.ArtifactConfig), printers ...string) *artifactRig {
	t.Helper()
	r := &artifactRig{t: t, dir: t.TempDir(), callers: who}
	dsn := filepath.Join(t.TempDir(), "replicator.db")
	var err error
	if r.store, err = sqlite.Open(dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.store.Close() })
	db, err := sql.Open("sqlite", dsn+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, id := range printers {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO printers (printer_id, display_name, created_at, updated_at) VALUES (?, ?, '', '')`, id, "Name of "+id); err != nil {
			t.Fatal(err)
		}
	}
	files, err := artifactfs.Open(artifactfs.Config{Dir: r.dir, Records: r.store, Path: ObjectsPath})
	if err != nil {
		t.Fatal(err)
	}
	var storage domain.ArtifactStoragePort = files
	if !safeInline {
		storage = unsafeStorage{files}
	}
	n := 0
	cfg := service.ArtifactConfig{Store: r.store, Storage: storage, Auth: who, NewID: func() string { n++; return fmt.Sprintf("art_new%d", n) }}
	if mod != nil {
		mod(&cfg)
	}
	mux := http.NewServeMux()
	Register(mux, Config{Version: "v-test", Feed: service.NewStatusFeed(), Artifacts: service.NewArtifactService(cfg)})
	r.srv = httptest.NewServer(WithMiddleware(WithObjects(files, WithAccess(who, mux))))
	t.Cleanup(r.srv.Close)
	return r
}

// record stores the record of a published artifact, without a file.
func (r *artifactRig) record(id, printer, contentType string, size int64, at time.Time) {
	r.t.Helper()
	a := &domain.Artifact{
		ID: id, PrinterID: printer, Kind: domain.ArtifactSnapshot, Filename: "view.jpg", ContentType: contentType, SizeBytes: size,
		SHA256: strings.Repeat("0", 64), Version: "ver_of_" + id, CreatedAt: at,
	}
	if err := r.store.AddArtifact(r.t.Context(), a); err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.PublishArtifact(r.t.Context(), id); err != nil {
		r.t.Fatal(err)
	}
}

// call sends a request as a caller, and decodes a 200 or 201 into out.
func (r *artifactRig) call(as, method, path, contentType string, body io.Reader, out proto.Message) (int, string) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.srv.URL+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+as)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("Location") != "" {
		r.t.Errorf("%s %s: headers %v", method, path, resp.Header)
	}
	if out != nil && resp.StatusCode < 300 {
		if err := protojson.Unmarshal(b, out); err != nil {
			r.t.Fatalf("%s %s: %v in %s", method, path, err, b)
		}
	}
	return resp.StatusCode, string(b)
}

type part struct {
	Name, Value, Filename string
	Size                  int64
}

func form(t *testing.T, parts []part, content func(part) string) (string, *bytes.Buffer) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, p := range parts {
		h, body := textproto.MIMEHeader{}, p.Value
		disposition := fmt.Sprintf(`form-data; name=%q`, p.Name)
		if p.Name == "file" {
			disposition += fmt.Sprintf(`; filename="%s"`, p.Filename)
			h.Set("Content-Type", "text/html") // is never believed
			body = content(p)
		}
		h.Set("Content-Disposition", disposition)
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(pw, body)
	}
	_ = w.Close()
	return w.FormDataContentType(), &b
}

func (r *artifactRig) files() int {
	r.t.Helper()
	n := 0
	for _, d := range append([]string{"staging"}, domain.ArtifactAreas...) {
		des, err := os.ReadDir(filepath.Join(r.dir, d))
		if err != nil {
			r.t.Fatal(err)
		}
		n += len(des)
	}
	return n
}

// TestUploadVectors: the parts of an upload, and who may upload for what. A
// refused upload leaves neither a file nor a record.
func TestUploadVectors(t *testing.T) {
	var v struct {
		Uploads []struct {
			ID     string
			Parts  []part
			Status int
		}
		UploadAccess struct {
			Printers []string
			Cases    []struct {
				ID          string
				MayCreate   bool     `json:"may_create"`
				MayStoreFor []string `json:"may_store_for"`
				PrinterID   *string  `json:"printer_id"`
				Status      int
			}
		} `json:"upload_access"`
	}
	linktest.Load(t, vectorsFile, &v)
	if len(v.Uploads) == 0 || len(v.UploadAccess.Cases) == 0 {
		t.Fatal("no vectors")
	}
	who := callers{"all": {create: true, store: everything, read: everything}}
	r := newArtifactRig(t, who, true, nil, v.UploadAccess.Printers...)
	stored := 0
	send := func(id, as string, parts []part, want int) string {
		t.Helper()
		ct, body := form(t, parts, func(p part) string { return strings.Repeat("x", int(min(p.Size, 1000))) })
		var out replicatorv1.ArtifactResponse
		status, text := r.call(as, http.MethodPost, "/v1/artifacts", ct, body, &out)
		if status != want {
			t.Errorf("%s: HTTP %d %s, want %d", id, status, text, want)
		}
		if status == http.StatusCreated {
			stored++
			a := out.GetArtifact()
			if a.GetSizeBytes() != 1000 || a.GetContentType() != "application/octet-stream" || a.GetCreatedBy() != as || a.GetVersion() == "" ||
				a.GetKind() == 0 || a.PrinterId != nil && a.GetPrinterId() == "" {
				t.Errorf("%s: %v", id, a)
			}
		}
		var list replicatorv1.ListArtifactsResponse
		r.call("all", http.MethodGet, "/v1/artifacts", "", nil, &list)
		if len(list.GetArtifacts()) != stored || r.files() != stored {
			t.Errorf("%s: %d artifacts and %d files, want %d", id, len(list.GetArtifacts()), r.files(), stored)
		}
		return text
	}
	for _, c := range v.Uploads {
		send(c.ID, "all", c.Parts, c.Status)
	}
	notFound := map[string]bool{}
	for _, c := range v.UploadAccess.Cases {
		who["uploader"] = &grants{create: c.MayCreate, store: domain.ArtifactScope{Printers: c.MayStoreFor}}
		parts := []part{{Name: "kind", Value: "ARTIFACT_KIND_GCODE"}}
		if c.PrinterID != nil {
			parts = append(parts, part{Name: "printer_id", Value: *c.PrinterID})
		}
		text := send("access, "+c.ID, "uploader", append(parts, part{Name: "file", Filename: "x.gcode", Size: 1000}), c.Status)
		if c.Status == http.StatusNotFound {
			notFound[text] = true
		}
	}
	if len(notFound) != 1 {
		t.Errorf("unknown and forbidden printers are told apart: %v", notFound)
	}

	// What the vectors do not have.
	who["none"] = &grants{}
	if status, _ := r.call("none", http.MethodPost, "/v1/artifacts", "text/plain", strings.NewReader("x"), nil); status != http.StatusForbidden {
		t.Errorf("no permission, no form: HTTP %d, want 403 before the body is looked at", status)
	}
	if status, _ := r.call("all", http.MethodPost, "/v1/artifacts", "application/json", strings.NewReader("{}"), nil); status != http.StatusBadRequest {
		t.Errorf("no form: HTTP %d", status)
	}
	kind := part{Name: "kind", Value: "ARTIFACT_KIND_GCODE"}
	for _, name := range []string{"..", ".", `a\\b`, "a\x7fb", "a\xffb", strings.Repeat("a", 256)} {
		send("filename "+name, "all", []part{kind, {Name: "file", Filename: name, Size: 5}}, http.StatusBadRequest)
	}
	send("long name", "all", []part{kind, {Name: "file", Filename: strings.Repeat("a", 255), Size: 1000}}, http.StatusCreated)
	ct, body := form(t, []part{kind, {Name: "file", Filename: "x", Size: 100}}, func(part) string { return strings.Repeat("x", 100) })
	body.Truncate(body.Len() - 60)
	if status, text := r.call("all", http.MethodPost, "/v1/artifacts", ct, body, nil); status != http.StatusBadRequest || r.files() != stored {
		t.Errorf("an upload that was cut off: HTTP %d %s, %d files", status, text, r.files())
	}
}

func TestUploadTooLarge(t *testing.T) {
	r := newArtifactRig(t, callers{"all": {create: true, read: everything}}, true, func(c *service.ArtifactConfig) {
		c.MaxBytes = 1000
		c.Limits = map[domain.ArtifactKind]domain.ArtifactLimit{domain.ArtifactSnapshot: {MaxBytes: 500}}
	})
	for _, tc := range []struct {
		kind string
		size int
		want int
	}{
		{"GCODE", 1000, http.StatusCreated}, {"GCODE", 1001, http.StatusRequestEntityTooLarge}, {"GCODE", 1 << 20, http.StatusRequestEntityTooLarge},
		{"SNAPSHOT", 500, http.StatusCreated}, {"SNAPSHOT", 501, http.StatusRequestEntityTooLarge},
	} {
		before := r.files()
		ct, body := form(t, []part{{Name: "kind", Value: "ARTIFACT_KIND_" + tc.kind}, {Name: "file", Filename: "x"}}, func(part) string { return strings.Repeat("x", tc.size) })
		status, text := r.call("all", http.MethodPost, "/v1/artifacts", ct, body, nil)
		if status != tc.want || tc.want != http.StatusCreated && r.files() != before {
			t.Errorf("%s of %d bytes: HTTP %d %s, want %d; %d files", tc.kind, tc.size, status, text, tc.want, r.files())
		}
	}
}

// TestLinkRequestVectors: which link may be asked for, of what file and
// storage.
func TestLinkRequestVectors(t *testing.T) {
	var v struct {
		LinkRequests []struct {
			ID             string
			PathArtifactID string `json:"path_artifact_id"`
			Stored         struct {
				ContentType string `json:"content_type"`
			}
			StorageSafeInline bool `json:"storage_safe_inline"`
			Body              json.RawMessage
			Disposition       *string
			Status            int
		} `json:"link_requests"`
	}
	linktest.Load(t, vectorsFile, &v)
	if len(v.LinkRequests) == 0 {
		t.Fatal("no vectors")
	}
	for _, c := range v.LinkRequests {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			r := newArtifactRig(t, callers{"reader": {read: everything}, "nobody": {}}, c.StorageSafeInline, nil)
			r.record(c.PathArtifactID, "", c.Stored.ContentType, 10, time.Now())
			path := "/v1/artifacts/" + c.PathArtifactID + "/download-link"
			var out replicatorv1.DownloadLinkResponse
			status, text := r.call("reader", http.MethodPost, path, "application/json", bytes.NewReader(c.Body), &out)
			if status != c.Status {
				t.Fatalf("HTTP %d %s, want %d", status, text, c.Status)
			}
			if status == http.StatusOK && !strings.Contains(out.GetUrl(), "/"+*c.Disposition+"?") {
				t.Errorf("not a link for %s", *c.Disposition)
			}
			if status != http.StatusOK && strings.Contains(text, "signature") {
				t.Errorf("a refusal with a link: %s", text)
			}
			// Whatever the request asks for, who may not read gets the same 404.
			status, text = r.call("nobody", http.MethodPost, path, "application/json", bytes.NewReader(c.Body), nil)
			_, unknown := r.call("reader", http.MethodPost, "/v1/artifacts/art_none/download-link", "application/json", strings.NewReader("no JSON"), nil)
			if status != http.StatusNotFound || text != unknown {
				t.Errorf("without permission: HTTP %d %s, and for an unknown one %s", status, text, unknown)
			}
		})
	}
	r := newArtifactRig(t, callers{"reader": {read: everything}}, true, nil)
	r.record("art_a", "", "image/png", 10, time.Now())
	for body, want := range map[string]int{"": 200, "null": 400, "[]": 400, `{"disposition":1}`: 400, `{"disposition":null}`: 200, `{"new_field":1}`: 200} {
		if status, text := r.call("reader", http.MethodPost, "/v1/artifacts/art_a/download-link", "application/json", strings.NewReader(body), nil); status != want {
			t.Errorf("body %q: HTTP %d %s, want %d", body, status, text, want)
		}
	}
}

// TestArtifactAccessVectors: who sees, links and deletes what.
func TestArtifactAccessVectors(t *testing.T) {
	var v struct {
		PageSizes []struct {
			PageSize int `json:"page_size"`
			Limit    *int
		} `json:"page_sizes"`
		Access struct {
			Artifacts []struct {
				ArtifactID string    `json:"artifact_id"`
				CreatedAt  time.Time `json:"created_at"`
			}
			Grants map[string]map[string][]string
			Lists  []struct {
				Caller   string
				PageSize int `json:"page_size"`
				Pages    [][]string
			}
			Calls []struct {
				Caller, Call string
				ArtifactID   string `json:"artifact_id"`
				Status       int
			}
		}
	}
	linktest.Load(t, vectorsFile, &v)
	if len(v.Access.Lists) == 0 || len(v.Access.Calls) == 0 || len(v.PageSizes) == 0 {
		t.Fatal("no vectors")
	}
	// Each artifact belongs to a printer of its own, so that the grants of the
	// vectors, which are by artifact, are grants by printer here.
	printerOf := func(id string) string { return "prt_" + strings.TrimPrefix(id, "art_") }
	who := callers{}
	for name, g := range v.Access.Grants {
		c := &grants{}
		for _, id := range g["read"] {
			c.read.Printers = append(c.read.Printers, printerOf(id))
		}
		for _, id := range g["delete"] {
			c.remove.Printers = append(c.remove.Printers, printerOf(id))
		}
		who[name] = c
	}
	start := func(t *testing.T) *artifactRig {
		var printers []string
		for _, a := range v.Access.Artifacts {
			printers = append(printers, printerOf(a.ArtifactID))
		}
		r := newArtifactRig(t, who, true, nil, printers...)
		for _, a := range v.Access.Artifacts {
			r.record(a.ArtifactID, printerOf(a.ArtifactID), "image/jpeg", 10, a.CreatedAt)
		}
		return r
	}
	r := start(t)
	list := func(as string, size int, token string) (int, *replicatorv1.ListArtifactsResponse) {
		out := &replicatorv1.ListArtifactsResponse{}
		status, _ := r.call(as, http.MethodGet, fmt.Sprintf("/v1/artifacts?page_size=%d&page_token=%s", size, url.QueryEscape(token)), "", nil, out)
		return status, out
	}
	for _, c := range v.Access.Lists {
		var pages [][]string
		for token, more := "", true; more; more = token != "" {
			status, out := list(c.Caller, c.PageSize, token)
			if status != http.StatusOK {
				t.Fatalf("%s: HTTP %d", c.Caller, status)
			}
			ids := []string{}
			for _, a := range out.GetArtifacts() {
				ids = append(ids, a.GetArtifactId())
			}
			pages, token = append(pages, ids), out.GetNextPageToken()
		}
		if !slices.EqualFunc(pages, c.Pages, slices.Equal[[]string]) {
			t.Errorf("%s: pages %v, want %v", c.Caller, pages, c.Pages)
		}
	}
	for _, c := range v.PageSizes {
		want := http.StatusOK
		if c.Limit == nil {
			want = http.StatusBadRequest
		}
		if status, _ := list("reader of all", c.PageSize, ""); status != want {
			t.Errorf("page_size %d: HTTP %d, want %d", c.PageSize, status, want)
		}
	}
	_, first := list("reader of all", 1, "")
	if status, _ := list("reader of all", 1, first.GetNextPageToken()); status != http.StatusOK {
		t.Errorf("own token: HTTP %d", status)
	}
	if status, _ := list("reader of one", 1, first.GetNextPageToken()); status != http.StatusBadRequest {
		t.Errorf("token of someone else: HTTP %d", status)
	}
	if status, _ := list("reader of all", 1, "bm9ib2R5"); status != http.StatusBadRequest {
		t.Errorf("token that nobody got: HTTP %d", status)
	}
	for _, c := range v.Access.Calls {
		method, path := http.MethodGet, "/v1/artifacts/"+c.ArtifactID
		switch c.Call {
		case "delete":
			method = http.MethodDelete
		case "download-link":
			method, path = http.MethodPost, path+"/download-link"
		}
		status, text := r.call(c.Caller, method, path, "", nil, nil)
		if status != c.Status {
			t.Errorf("%s, %s %s: HTTP %d %s, want %d", c.Caller, c.Call, c.ArtifactID, status, text, c.Status)
		}
		if status == http.StatusNotFound {
			if _, unknown := r.call(c.Caller, method, strings.Replace(path, c.ArtifactID, "art_none", 1), "", nil, nil); unknown != text {
				t.Errorf("%s, %s: %s, and for an unknown one %s", c.Caller, c.Call, text, unknown)
			}
		}
		if status == http.StatusNoContent {
			if status, _ := r.call("reader of all", http.MethodGet, path, "", nil, nil); status != http.StatusNotFound {
				t.Errorf("after the deletion: HTTP %d", status)
			}
			r = start(t) // it counts for this case only
		}
	}
}

// TestDownload: an upload comes back over its link, without a token, until it
// is deleted. Losing the permission stops new links, not a link that is out.
// The log has nothing of a link.
func TestDownload(t *testing.T) {
	logs := captureLogs(t)
	who := callers{"owner": {create: true, read: everything, remove: everything}}
	r := newArtifactRig(t, who, true, nil)
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"
	ct, body := form(t, []part{{Name: "kind", Value: "ARTIFACT_KIND_SNAPSHOT"}, {Name: "file", Filename: "view.html"}}, func(part) string { return png })
	var up replicatorv1.ArtifactResponse
	if status, text := r.call("owner", http.MethodPost, "/v1/artifacts", ct, body, &up); status != http.StatusCreated || up.GetArtifact().GetContentType() != "image/png" {
		t.Fatalf("HTTP %d %s", status, text)
	}
	link := "/v1/artifacts/" + up.GetArtifact().GetArtifactId() + "/download-link"
	var l, refreshed replicatorv1.DownloadLinkResponse
	r.call("owner", http.MethodPost, link, "", strings.NewReader(`{"disposition":"inline"}`), &l)
	if l.GetSha256() != up.GetArtifact().GetSha256() || l.GetVersion() != up.GetArtifact().GetVersion() || l.GetSizeBytes() != int64(len(png)) ||
		l.GetContentType() != "image/png" || !l.GetExpiresAt().AsTime().After(time.Now()) || strings.Contains(l.GetUrl(), "owner") {
		t.Errorf("link for %v", up.GetArtifact())
	}
	get := func(u string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		if resp.Header.Get("Location") != "" {
			t.Errorf("a redirect to %s", resp.Header.Get("Location"))
		}
		return resp, string(b)
	}
	for range 2 {
		if resp, got := get(l.GetUrl()); resp.StatusCode != http.StatusOK || got != png || !linktest.StorageHeadersOK(resp.Header, "inline", "image/png") {
			t.Errorf("HTTP %d, %d bytes, headers %v", resp.StatusCode, len(got), resp.Header)
		}
	}
	// A path that the mux would clean with a redirect is no way to the log or
	// into a Location either.
	if resp, _ := get(strings.Replace(l.GetUrl(), "/v1/", "//v1/", 1)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("unclean path: HTTP %d", resp.StatusCode)
	}
	if status, _ := r.call("owner", http.MethodPost, link, "", nil, &refreshed); status != http.StatusOK {
		t.Errorf("a new link: HTTP %d", status)
	}
	who["owner"].read = domain.ArtifactScope{}
	if status, _ := r.call("owner", http.MethodPost, link, "", nil, nil); status != http.StatusNotFound {
		t.Errorf("a new link after the permission was lost: HTTP %d", status)
	}
	if resp, _ := get(l.GetUrl()); resp.StatusCode != http.StatusOK {
		t.Errorf("the old link after the permission was lost: HTTP %d", resp.StatusCode)
	}
	who["owner"].read = everything
	if status, _ := r.call("owner", http.MethodDelete, strings.TrimSuffix(link, "/download-link"), "", nil, nil); status != http.StatusNoContent || r.files() != 0 {
		t.Errorf("delete: HTTP %d, %d files left", status, r.files())
	}
	for _, u := range []string{l.GetUrl(), refreshed.GetUrl()} {
		if resp, _ := get(u); resp.StatusCode != http.StatusForbidden {
			t.Errorf("a link after the deletion: HTTP %d", resp.StatusCode)
		}
	}
	all := fmt.Sprint(logs())
	for _, u := range []string{l.GetUrl(), refreshed.GetUrl()} {
		p, _ := url.Parse(u)
		if strings.Contains(all, p.Query().Get("signature")) || strings.Contains(all, p.Path) {
			t.Errorf("a link is in the log: %s", all)
		}
	}
	if !strings.Contains(all, ObjectsPath+"[redacted]") {
		t.Errorf("the downloads are not in the log: %s", all)
	}
}

// TestStorageUsage: what each caller learns of the same files.
func TestStorageUsage(t *testing.T) {
	two := domain.ArtifactScope{Unassigned: true, Printers: []string{"prt_a"}}
	who := callers{
		"admin":     {read: everything, remove: everything, totals: true, impact: true},
		"billing":   {totals: true},
		"cleaner":   {read: two, remove: domain.ArtifactScope{Printers: []string{"prt_a"}}},
		"informed":  {read: two, remove: domain.ArtifactScope{Printers: []string{"prt_a"}}, impact: true},
		"impact":    {read: two, impact: true},
		"nobody":    {},
		"one by it": {read: domain.ArtifactScope{Printers: []string{"prt_b"}}},
	}
	r := newArtifactRig(t, who, true, nil, "prt_a", "prt_b", "prt_empty")
	usage := func(as, query string) *commonv1.StorageUsage {
		t.Helper()
		out := &commonv1.StorageUsage{}
		if status, text := r.call(as, http.MethodGet, "/v1/storage/usage"+query, "", nil, out); status != http.StatusOK {
			t.Fatalf("%s: HTTP %d %s", as, status, text)
		}
		if out.GetService() != "replicator" || out.GetAsOf() == nil || out.GetIncomplete() || out.GetIncompleteReason() != 0 ||
			out.GetFortTotalsWithheld() != (out.GetFortTotals() == nil) || out.GetFortTotalsWithheld() == who[as].totals || out.VisibleLiveBytes == nil {
			t.Errorf("%s: %v", as, out)
		}
		return out
	}
	// text is an answer without its time.
	text := func(u *commonv1.StorageUsage) string {
		out := ""
		if t := u.GetFortTotals(); t != nil {
			out = fmt.Sprintf("live %d, reclaimable %d, pending %d, backup known %v; ", *t.LiveBytes, *t.EstimatedReclaimableBytes, *t.PendingGcBytes, t.LockedBackupBytes != nil)
		}
		out += fmt.Sprint("visible ", *u.VisibleLiveBytes)
		for _, b := range u.GetBuckets() {
			out += fmt.Sprintf("; %s %s %q %d", b.GetKind(), b.GetId(), b.GetName(), *b.LiveBytes)
			if b.EstimatedReclaimableBytes != nil {
				out += fmt.Sprintf(" (%d)", *b.EstimatedReclaimableBytes)
			}
		}
		return out
	}
	if got, want := text(usage("admin", "")), "live 0, reclaimable 0, pending 0, backup known false; visible 0"; got != want {
		t.Errorf("nothing stored: %s", got)
	}
	at := time.Now()
	r.record("art_1", "prt_a", "image/png", 100, at)
	r.record("art_2", "prt_a", "image/png", 40, at)
	r.record("art_3", "prt_b", "image/png", 500, at)
	r.record("art_4", "", "image/png", 140, at)
	r.record("art_5", "prt_b", "image/png", 7, at)
	if err := r.store.RetireArtifact(t.Context(), "art_5"); err != nil {
		t.Fatal(err)
	}
	const (
		totals = "live 780, reclaimable 780, pending 7, backup known false; "
		a      = `printer prt_a "Name of prt_a" 140`
		b      = `printer prt_b "Name of prt_b" 500`
		none   = `unassigned unassigned "" 140`
	)
	for as, want := range map[string]string{
		"admin":     totals + "visible 780; " + b + " (500); " + a + " (140); " + none + " (140)",
		"billing":   totals + "visible 0",
		"cleaner":   "visible 280; " + a + "; " + none,
		"informed":  "visible 280; " + a + " (140); " + none,
		"impact":    "visible 280; " + a + "; " + none,
		"nobody":    "visible 0",
		"one by it": "visible 500; " + b,
	} {
		if got := text(usage(as, "")); got != want {
			t.Errorf("%s:\n got %s\nwant %s", as, got, want)
		}
	}
	// Pages and kinds pick buckets only.
	if got, want := text(usage("admin", "?bucket_kind=unassigned")), totals+"visible 780; "+none+" (140)"; got != want {
		t.Errorf("one kind: %s", got)
	}
	var pages []string
	token := ""
	for {
		u := usage("cleaner", "?page_size=1&page_token="+url.QueryEscape(token))
		pages = append(pages, text(u))
		if token = u.GetNextPageToken(); token == "" {
			break
		}
		if len(pages) == 1 {
			for as, q := range map[string]string{"admin": "", "cleaner": "&bucket_kind=printer"} {
				if status, _ := r.call(as, http.MethodGet, "/v1/storage/usage?page_token="+url.QueryEscape(token)+q, "", nil, nil); status != http.StatusBadRequest {
					t.Errorf("the token as %s with %q: HTTP %d", as, q, status)
				}
			}
		}
	}
	if want := []string{"visible 280; " + a, "visible 280; " + none}; !slices.Equal(pages, want) {
		t.Errorf("pages %q, want %q", pages, want)
	}
	if usage("cleaner", "?page_size=100000").GetNextPageToken() != "" {
		t.Error("a large page size is not cut to the largest")
	}
	for _, q := range []string{"?page_size=-1", "?page_size=x", "?page_token=x"} {
		if status, _ := r.call("admin", http.MethodGet, "/v1/storage/usage"+q, "", nil, nil); status != http.StatusBadRequest {
			t.Errorf("%s: HTTP %d", q, status)
		}
	}
}

// TestArtifactClientReachesNothingElse: a caller of the artifacts has no way
// to the rest of the API, and one of the printers' status sees no artifact.
func TestArtifactClientReachesNothingElse(t *testing.T) {
	const clientToken = "client-token-0123456789-0123456789"
	access, err := service.NewAccessControl(operatorToken,
		[]service.StatusReader{{Name: "dashboard", Token: readerToken, Printers: []string{"prt_a"}}},
		service.ArtifactClient{Name: "web", Token: clientToken, Permissions: []string{domain.PermArtifactsRead}, Printers: []string{"prt_a"}})
	if err != nil {
		t.Fatal(err)
	}
	r := newArtifactRig(t, callers{}, true, func(c *service.ArtifactConfig) { c.Auth = access }, "prt_a", "prt_b")
	r.record("art_a", "prt_a", "image/png", 1, time.Now())
	r.record("art_b", "prt_b", "image/png", 1, time.Now())
	r.srv.Config.Handler = WithAccess(access, func() http.Handler {
		mux := http.NewServeMux()
		Register(mux, Config{Feed: service.NewStatusFeed(), Artifacts: service.NewArtifactService(service.ArtifactConfig{Store: r.store, Auth: access})})
		return mux
	}())
	for _, tc := range []struct {
		token, method, path string
		want                int
	}{
		{clientToken, http.MethodGet, "/v1/artifacts/art_a", 200},
		{clientToken, http.MethodGet, "/v1/artifacts/art_b", 404},
		{clientToken, http.MethodDelete, "/v1/artifacts/art_a", 403},
		{clientToken, http.MethodPost, "/v1/artifacts", 403},
		{clientToken, http.MethodPut, "/v1/artifacts/art_a", 403},
		{clientToken, http.MethodGet, "/v1/files", 403},
		{clientToken, http.MethodGet, "/v1/artifacts/../files", 403},
		{clientToken, http.MethodPost, "/v1/print/start", 403},
		{readerToken, http.MethodGet, "/v1/artifacts", 200},
		{readerToken, http.MethodGet, "/v1/artifacts/art_a", 404},
		{readerToken, http.MethodPost, "/v1/artifacts/art_a/download-link", 404},
		{readerToken, http.MethodDelete, "/v1/artifacts/art_a", 404},
		{readerToken, http.MethodPost, "/v1/artifacts", 403},
		{operatorToken, http.MethodGet, "/v1/artifacts/art_b", 200},
		{"", http.MethodGet, "/v1/artifacts", 401},
		{"", http.MethodGet, "/v1/storage/usage", 401},
	} {
		resp, body := ask(t, r.srv, tc.method, tc.path, tc.token)
		if resp.StatusCode != tc.want {
			t.Errorf("%.6s %s %s: HTTP %d %s, want %d", tc.token, tc.method, tc.path, resp.StatusCode, body, tc.want)
		}
		if tc.path == "/v1/artifacts" && tc.want == 200 && body != "{}" {
			t.Errorf("the status reader's list: %s", body)
		}
	}
}
