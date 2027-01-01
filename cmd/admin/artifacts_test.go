package admin_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

const (
	clientToken   = "client-token-0123456789-0123456789"
	linkSignature = "s3cret-signature"
	fileBytes     = "solid bracket\n"
	artifactJSON  = `{"artifact_id":"art_1","printer_id":"prt_a","kind":"ARTIFACT_KIND_MODEL_STL","filename":"bracket.stl",` +
		`"content_type":"model/stl","size_bytes":"14","sha256":"ab","version":"v1","created_by":"client:me","created_at":"2026-01-02T03:04:05Z"}`
)

// artifactDaemon answers the requests of the artifact commands as told, and
// has a storage on another address.
type artifactDaemon struct {
	url string
	// answers are the bodies by "METHOD path"; a request without one is an error.
	answers map[string]string
	status  int    // of every answer
	digest  string // of the link; the size is that of fileBytes
	stored  http.HandlerFunc
	form    map[string]string // the last upload, and its "filename"
	query   string            // of the last request
}

func newArtifactDaemon(t *testing.T) *artifactDaemon {
	t.Helper()
	isolate(t)
	t.Setenv("REPLICATOR_TOKEN", clientToken)
	loadConfig(t)
	sum := sha256.Sum256([]byte(fileBytes))
	d := &artifactDaemon{answers: map[string]string{}, status: http.StatusOK, digest: hex.EncodeToString(sum[:])}
	d.stored = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, fileBytes) }
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("the storage was sent credentials: %v", r.Header)
		}
		d.stored(w, r)
	}))
	t.Cleanup(storage.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+clientToken {
			t.Errorf("%s %s without the token", r.Method, r.URL)
		}
		d.query = r.URL.RawQuery
		if r.Method == http.MethodPost && r.URL.Path == "/v1/artifacts" {
			d.form = map[string]string{}
			parts, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			for p, err := parts.NextPart(); err == nil; p, err = parts.NextPart() {
				b, _ := io.ReadAll(p)
				d.form[p.FormName()] = string(b)
				if p.FileName() != "" {
					d.form["filename"] = p.FileName()
				}
			}
		}
		body, ok := d.answers[r.Method+" "+r.URL.Path]
		if r.URL.Path == "/v1/artifacts/art_1/download-link" && !ok {
			body, ok = fmt.Sprintf(`{"url":"%s/o/1?a=1&signature=%s","expires_at":"2026-01-02T03:04:05Z","sha256":"%s","version":"v1","size_bytes":"%d"}`,
				storage.URL, linkSignature, d.digest, len(fileBytes)), true
		}
		if !ok {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		w.WriteHeader(d.status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

func (d *artifactDaemon) run(t *testing.T, args ...string) result {
	t.Helper()
	return run(t, admin.NewArtifactsCmd(), append(args, "--url", d.url)...)
}

func TestArtifactsListAndGet(t *testing.T) {
	d := newArtifactDaemon(t)
	d.answers["GET /v1/artifacts"] = `{"artifacts":[` + artifactJSON + `,{"artifact_id":"art_2","kind":99,"filename":"new","size_bytes":"2048","created_at":"2026-01-02T03:04:05Z"}],"next_page_token":"more"}`
	r := d.run(t, "list", "--page-size", "2", "--page-token", "t&1")
	if d.query != "page_size=2&page_token=t%261" {
		t.Errorf("query %q", d.query)
	}
	l := strings.Split(r.stdout, "\n")
	if r.code() != exit.OK || len(l) != 5 || strings.Join(strings.Fields(l[0]), " ") != "ID KIND SIZE PRINTER CREATED FILE" ||
		!strings.HasPrefix(l[1], "art_1  stl      14 B    prt_a") || !strings.HasSuffix(l[1], "bracket.stl") ||
		!strings.HasPrefix(l[2], "art_2  unknown  2.0 kB  -") || l[3] != "next page: --page-token more" {
		t.Errorf("%v\n%s", r.err, r.stdout)
	}

	d.answers["GET /v1/artifacts"] = `{}`
	d.run(t, "list").check(t, exit.OK, "no stored files\n", "")
	d.run(t, "list", "--json").check(t, exit.OK, "{\n  \"artifacts\": [],\n  \"next_page_token\": \"\"\n}\n", "")

	d.answers["GET /v1/artifacts/art_1"] = `{"artifact":` + artifactJSON + `}`
	r = d.run(t, "get", "art_1")
	for _, line := range []string{"id       art_1\n", "file     bracket.stl\n", "kind     stl\n", "size     14 B (14 bytes)\n", "sha256   ab\n", "printer  prt_a\n", "by       client:me\n"} {
		if !strings.Contains(r.stdout, line) {
			t.Errorf("get lacks %q:\n%s", line, r.stdout)
		}
	}
	var got, want any
	r = d.run(t, "get", "art_1", "--json")
	if json.Unmarshal([]byte(r.stdout), &got) != nil || json.Unmarshal([]byte(`{"artifact":`+artifactJSON+`}`), &want) != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("get --json: %s", r.stdout)
	}
}

func TestArtifactsUploadAndDelete(t *testing.T) {
	d := newArtifactDaemon(t)
	file := filepath.Join(t.TempDir(), "local.stl")
	if err := os.WriteFile(file, []byte(fileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	d.answers["POST /v1/artifacts"] = `{"artifact":` + artifactJSON + `}`
	d.status = http.StatusCreated
	for kind, want := range map[string]string{"stl": "MODEL_STL", "3mf": "MODEL_3MF", "step": "MODEL_STEP", "gcode": "GCODE", "timelapse": "TIMELAPSE", "snapshot": "SNAPSHOT"} {
		r := d.run(t, "upload", file, "--kind", kind)
		if r.code() != exit.OK || !strings.Contains(r.stdout, "id       art_1\n") || fmt.Sprint(d.form) != fmt.Sprint(map[string]string{"kind": "ARTIFACT_KIND_" + want, "file": fileBytes, "filename": "local.stl"}) {
			t.Errorf("%s: %v %q, sent %v", kind, r.err, r.stderr, d.form)
		}
	}
	r := d.run(t, "upload", file, "--kind", "stl", "--printer", "prt_a", "--name", "bracket.stl", "--json")
	if !json.Valid([]byte(r.stdout)) || d.form["printer_id"] != "prt_a" || d.form["filename"] != "bracket.stl" {
		t.Errorf("%v %s, sent %v", r.err, r.stdout, d.form)
	}
	d.status = http.StatusNoContent
	d.answers["DELETE /v1/artifacts/art_1"] = ""
	d.run(t, "delete", "art_1").check(t, exit.OK, "deleted  art_1\n", "")
}

func TestArtifactsUsage(t *testing.T) {
	d := newArtifactDaemon(t) // which fails the test when it is asked
	file := filepath.Join(t.TempDir(), "a.stl")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"list", "x"}, {"list", "--page-size", "-1"}, {"get"}, {"get", ""}, {"delete"}, {"delete", "a", "b"}, {"link"}, {"download"},
		{"upload"}, {"upload", file}, {"upload", file, "--kind", "obj"}, {"upload", file, "--kind", "stl", "--printer", ""},
		{"upload", file + ".gone", "--kind", "stl"}, {"upload", t.TempDir(), "--kind", "stl"},
		{"link", "art_1", "--disposition", "other"}, {"download", "art_1", "-o", ""}, {"download", "art_1", "-o", t.TempDir()},
	} {
		if r := d.run(t, args...); r.err == nil || r.code() != -1 || r.stdout != "" {
			t.Errorf("%q: %v, want a usage error", args, r.err)
		}
	}
	for _, args := range [][]string{{"upload", file, "--kind", "stl", "--name", "a/b"}, {"upload", file, "--kind", "stl", "--name", ""}, {"get", ".."}} {
		if r := d.run(t, args...); r.code() != exit.Usage || r.stderr == "" {
			t.Errorf("%q: %v %q", args, r.err, r.stderr)
		}
	}
}

func TestArtifactsFailures(t *testing.T) {
	d := newArtifactDaemon(t)
	d.status = http.StatusNotFound
	d.answers["GET /v1/artifacts/art_1"] = `{"type":"urn:replicator:error:artifact_not_found","detail":"artifact not found"}`
	d.run(t, "get", "art_1").check(t, exit.Failure, "", "replicator artifacts get: artifact not found\n")
	d.answers["GET /v1/artifacts/art_1"] = "404 page not found"
	d.run(t, "get", "art_1").check(t, exit.Usage, "", "replicator artifacts get: the replicator daemon at "+d.url+" has no stored files (an older build?)\n")
	d.url = unusedURL(t)
	d.run(t, "get", "art_1").check(t, exit.Usage, "", "replicator artifacts get: the replicator daemon is not reachable at "+d.url+unreachableHint)
}

func TestArtifactsLink(t *testing.T) {
	d := newArtifactDaemon(t)
	r := d.run(t, "link", "art_1")
	if r.code() != exit.OK || !strings.HasSuffix(r.stdout, "/o/1?a=1&signature="+linkSignature+"\n") || strings.Count(r.stdout, "\n") != 1 || r.stderr != "" {
		t.Errorf("%v %q %q", r.err, r.stdout, r.stderr)
	}
	r = d.run(t, "link", "art_1", "--json", "--disposition", "inline")
	var got struct{ URL, ExpiresAt string }
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || !strings.Contains(got.URL, linkSignature) || !strings.Contains(r.stdout, `"expires_at": "2026-01-02T03:04:05Z"`) {
		t.Errorf("--json: %v %s", err, r.stdout)
	}
}

// TestArtifactsDownload: a file is in its place only when its digest is right,
// a bad download leaves what was there, and none of it shows the link.
func TestArtifactsDownload(t *testing.T) {
	d := newArtifactDaemon(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "bracket.stl")
	// left checks the only file in dir.
	left := func(name, want string) {
		t.Helper()
		des, err := os.ReadDir(dir)
		b, rerr := os.ReadFile(out)
		if err != nil || rerr != nil || len(des) != 1 || string(b) != want {
			t.Errorf("%s: %d files, %q (%v, %v), want %q alone", name, len(des), b, err, rerr, want)
		}
	}
	d.run(t, "download", "art_1", "-o", out).check(t, exit.OK, "saved    "+out+" (14 B)\n", "")
	left("a new file", fileBytes)
	if err := os.WriteFile(out, []byte("older"), 0o600); err != nil {
		t.Fatal(err)
	}

	good, digest := d.stored, d.digest
	send := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	for _, tc := range []struct {
		name, digest, stderr string
		stored               http.HandlerFunc
	}{
		{"other bytes", digest, "SHA-256", send(strings.ToUpper(fileBytes))},
		{"too few", digest, "SHA-256", send(fileBytes[1:])},
		{"too many", digest, "SHA-256", send(fileBytes + "x")},
		{"no digest", "", "SHA-256", good},
		{"refused", digest, "HTTP 403", func(w http.ResponseWriter, r *http.Request) { http.Error(w, r.URL.String(), http.StatusForbidden) }},
		{"cut off", digest, "cut off", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "14")
			_, _ = io.WriteString(w, "solid")
		}},
	} {
		d.stored, d.digest = tc.stored, tc.digest
		for _, args := range [][]string{{"-o", out}, {"-o", "-"}, nil} {
			r := d.run(t, append([]string{"download", "art_1"}, args...)...)
			if r.code() != exit.Failure || !strings.Contains(r.stderr, tc.stderr) || strings.Contains(r.stdout+r.stderr, linkSignature) || strings.Contains(r.stderr, "://") {
				t.Errorf("%s %v: %v %q %q", tc.name, args, r.err, r.stdout, r.stderr)
			}
		}
		left(tc.name, "older")
	}
	d.stored, d.digest = good, digest
	d.run(t, "download", "art_1", "-o", out).check(t, exit.OK, "saved    "+out+" (14 B)\n", "")
	left("replaced", fileBytes)
	d.run(t, "download", "art_1").check(t, exit.OK, fileBytes, "")
	r := d.run(t, "download", "art_1", "-o", filepath.Join(dir, "none", "x"))
	if r.code() != exit.Failure || r.stderr == "" {
		t.Errorf("no directory: %v %q", r.err, r.stderr)
	}
}
