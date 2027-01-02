// SPDX-License-Identifier: Apache-2.0

package artifacts3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifacts3/s3test"
)

const version = "ver_00000000-0000-4000-8000-000000000001"

func open(t *testing.T, mod func(*Config)) (*Storage, *s3test.Server) {
	t.Helper()
	srv := s3test.New(t)
	cfg := Config{
		Endpoint: srv.URL, Bucket: s3test.Bucket, Region: s3test.Region, Prefix: "replicator/one", PathStyle: true,
		AccessKeyID: s3test.KeyID, SecretAccessKey: s3test.SecretKey,
	}
	if mod != nil {
		mod(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.c.pause = time.Millisecond
	return s, srv
}

func content(n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{1})
	_, _ = r.Read(b)
	return b
}

// The examples of the "Signature Version 4" chapters of Amazon's S3 API reference.
func TestSignatureExamples(t *testing.T) {
	s := signer{keyID: "AKIAIOSFODNN7EXAMPLE", secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", region: "us-east-1"}
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	const address = "https://examplebucket.s3.amazonaws.com/test.txt"
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	r.Header.Set("Range", "bytes=0-9")
	s.header(r, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", now)
	if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Errorf("in the header: %s", got)
	}
	u, _ := url.Parse(address)
	if got := s.link(*u, url.Values{}, now, 86400); !strings.HasSuffix(got, "&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404") {
		t.Errorf("in a link: %s", got)
	}
}

// What is stored comes back as it was, from files of no part to several parts.
func TestStageCommitOpenRemove(t *testing.T) {
	t.Parallel()
	for name, size := range map[string]int{"small": 10, "one part": partSize, "a part and a byte": partSize + 1, "three parts": 2*partSize + 12345} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, srv := open(t, nil)
			want := content(size)
			o, err := s.Stage(t.Context(), "gcode", bytes.NewReader(want), int64(size))
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(want)
			if o.Size() != int64(size) || o.SHA256() != hex.EncodeToString(sum[:]) {
				t.Errorf("size %d, digest %s", o.Size(), o.SHA256())
			}
			if keys := srv.Keys(); len(keys) != 1 || keys[0] != "replicator/one/staging/"+o.Version() {
				t.Errorf("before the commit there is %q", keys)
			}
			if got, err := io.ReadAll(io.NewSectionReader(o, 0, o.Size())); err != nil || !bytes.Equal(got, want) {
				t.Errorf("ReadAt gives something else, %v", err)
			}
			if err := o.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			o.Discard()
			if keys := srv.Keys(); len(keys) != 1 || keys[0] != "replicator/one/gcode/"+o.Version() || srv.Uploads() != 0 {
				t.Errorf("after the commit there is %q, and %d uploads", keys, srv.Uploads())
			}
			f, err := s.OpenObject(t.Context(), "gcode", o.Version())
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(f)
			if _ = f.Close(); err != nil || !bytes.Equal(got, want) {
				t.Errorf("OpenObject gives something else, %v", err)
			}
			for range 2 { // one that is not there is no error
				if err := s.Remove(t.Context(), "gcode", o.Version()); err != nil {
					t.Error(err)
				}
			}
			if _, err := s.OpenObject(t.Context(), "gcode", o.Version()); !errors.Is(err, domain.ErrArtifactNotFound) {
				t.Errorf("a removed object: %v", err)
			}
		})
	}
}

// ReadAt asks the storage only for what it does not have in memory, and not without end.
func TestReadAt(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	want := content(partSize + 3*blockSize + 100)
	o, err := s.Stage(t.Context(), "models", bytes.NewReader(want), 0)
	if err != nil {
		t.Fatal(err)
	}
	gets := func() (n int) {
		for _, r := range srv.Requests() {
			if strings.HasPrefix(r, "GET ") {
				n++
			}
		}
		return n
	}
	size := int64(len(want))
	for _, tc := range []struct{ off, n, gets int64 }{
		{0, 512, 0}, {partSize - 10, 10, 0}, {partSize - 10, 20, 1}, {partSize + 50, 100, 1},
		{partSize + blockSize - 5, 10, 2}, {size - 50, 50, 3}, {size - 70, 30, 3},
	} {
		p := make([]byte, tc.n)
		if n, err := o.ReadAt(p, tc.off); err != nil || n != len(p) || !bytes.Equal(p, want[tc.off:tc.off+tc.n]) {
			t.Errorf("%d bytes at %d: %d, %v", tc.n, tc.off, n, err)
		}
		if got := gets(); int64(got) != tc.gets {
			t.Errorf("%d bytes at %d: %d requests, want %d", tc.n, tc.off, got, tc.gets)
		}
	}
	if n, err := o.ReadAt(make([]byte, 20), size-5); n != 5 || !errors.Is(err, io.EOF) {
		t.Errorf("over the end: %d, %v", n, err)
	}
	if _, err := o.ReadAt(make([]byte, 1), -1); err == nil {
		t.Error("read before the beginning")
	}
	for i := range int64(2 * maxBlocks) {
		_, err = o.ReadAt(make([]byte, 1), partSize+i%2*blockSize)
	}
	if err == nil || gets() > maxBlocks {
		t.Errorf("%d requests for one file, %v", gets(), err)
	}
	o.Discard()
	if keys := srv.Keys(); len(keys) != 0 {
		t.Errorf("after Discard there is %q", keys)
	}
}

// Whatever ends an upload, nothing of it stays.
func TestStageFails(t *testing.T) {
	t.Parallel()
	broken := errors.New("cut off")
	for name, tc := range map[string]struct {
		body io.Reader
		max  int64
		want error
	}{
		"too large":                {bytes.NewReader(content(101)), 100, domain.ErrTooLarge},
		"too large in a part":      {bytes.NewReader(content(2*partSize + 1)), 2 * partSize, domain.ErrTooLarge},
		"cut off":                  {io.MultiReader(bytes.NewReader(content(10)), failing{broken}), 0, broken},
		"cut off in a later part":  {io.MultiReader(bytes.NewReader(content(partSize+10)), failing{broken}), 0, broken},
		"an area that is not one":  {strings.NewReader("x"), 0, nil},
		"a storage that is broken": {strings.NewReader("x"), 0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, srv := open(t, nil)
			area := "models"
			if strings.HasPrefix(name, "an area") {
				area = "../models"
			}
			if strings.HasPrefix(name, "a storage") {
				srv.Fail(func(r *http.Request) (int, string) { return http.StatusInternalServerError, "InternalError" })
			}
			if _, err := s.Stage(t.Context(), area, tc.body, tc.max); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("%v, want %v", err, tc.want)
			}
			if keys := srv.Keys(); len(keys) != 0 || srv.Uploads() != 0 {
				t.Errorf("%q stays, and %d uploads", keys, srv.Uploads())
			}
		})
	}
	s, srv := open(t, nil)
	o, err := s.Stage(t.Context(), "models", strings.NewReader(""), 0)
	if err != nil || o.Size() != 0 {
		t.Fatalf("an empty file: %v", err)
	}
	if o.Discard(); len(srv.Requests()) != 0 {
		t.Errorf("an empty file is stored: %q", srv.Requests())
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// An upload is discarded also when its client has gone.
func TestDiscardAfterCancel(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	o, err := s.Stage(ctx, "models", strings.NewReader("solid"), 0)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if o.Discard(); len(srv.Keys()) != 0 {
		t.Errorf("%q stays", srv.Keys())
	}
}

// An error in an answer that began with 200 is one. A busy storage is asked again.
func TestFailures(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	o, err := s.Stage(t.Context(), "gcode", strings.NewReader("G28\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv.Fail(func(r *http.Request) (int, string) {
		if r.Header.Get("X-Amz-Copy-Source") != "" {
			return http.StatusOK, "InternalError"
		}
		return 0, ""
	})
	if err := o.Commit(t.Context()); err == nil {
		t.Error("a copy that failed is committed")
	}
	if len(srv.Keys()) != 0 {
		t.Errorf("%q stays", srv.Keys())
	}

	tries := 0
	srv.Fail(func(*http.Request) (int, string) {
		if tries++; tries < attempts {
			return http.StatusServiceUnavailable, "SlowDown"
		}
		return 0, ""
	})
	if o, err = s.Stage(t.Context(), "gcode", strings.NewReader("G28\n"), 0); err != nil || tries != attempts {
		t.Errorf("a busy storage: %v after %d tries", err, tries)
	} else {
		o.Discard()
	}

	// Without the bucket it is not known whether there was such an object.
	for _, code := range []string{"NoSuchBucket", "AccessDenied"} {
		srv.Fail(func(*http.Request) (int, string) { return http.StatusNotFound, code })
		if _, err := s.OpenObject(t.Context(), "gcode", version); err == nil || errors.Is(err, domain.ErrArtifactNotFound) {
			t.Errorf("OpenObject with %s: %v", code, err)
		}
		if err := s.Remove(t.Context(), "gcode", version); err == nil {
			t.Errorf("Remove with %s: no error", code)
		}
	}
}

// A large object is copied in parts, which are the whole of it.
func TestCopyInParts(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	s.copySize = 6 << 20
	want := content(2*6<<20 + 1)
	o, err := s.Stage(t.Context(), "models", bytes.NewReader(want), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if keys := srv.Keys(); len(keys) != 1 || !bytes.Equal(srv.Get(keys[0]), want) || srv.Uploads() != 0 {
		t.Errorf("there is %q, and %d uploads stay", keys, srv.Uploads())
	}
	if n := len(slices.DeleteFunc(srv.Requests(), func(r string) bool { return r != "PUT replicator/one/models/"+o.Version()+"?partNumber" })); n != 3 {
		t.Errorf("copied in %d parts, want 3", n)
	}

	if err := s.copy(t.Context(), "nothing", "to", s.copySize+1); err == nil || srv.Uploads() != 0 {
		t.Errorf("the copy of nothing: %v, and %d uploads stay", err, srv.Uploads())
	}
}

// Clean leaves alone what another daemon may be at work on, and what is not its own.
func TestClean(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	old := time.Now().Add(-25 * time.Hour)
	other := strings.Replace(version, "1", "2", 1)
	third := strings.Replace(version, "1", "3", 1)
	srv.Put("replicator/one/staging/"+version, nil, old)
	srv.Put("replicator/one/staging/"+third, nil, old)
	keep := []string{"replicator/one/gcode/" + version, "replicator/one/staging/" + other, "replicator/one/staging/notes.txt", "replicator/two/staging/" + version}
	for _, k := range keep {
		srv.Put(k, nil, old)
	}
	srv.Put("replicator/one/staging/"+other, nil, time.Now())
	if err := s.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	slices.Sort(keep)
	if got := srv.Keys(); !slices.Equal(got, keep) {
		t.Errorf("there is %q, want %q", got, keep)
	}
}

func fetch(t *testing.T, method, link string) (*http.Response, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestSignDownload(t *testing.T) {
	t.Parallel()
	s, srv := open(t, nil)
	srv.Put("replicator/one/gcode/"+version, []byte("G28\n"), time.Now())
	a := domain.Artifact{Kind: domain.ArtifactGCode, Version: version, Filename: `a "b" + ü&c.gcode`, ContentType: "text/x.gcode", SizeBytes: 4}
	g := domain.DownloadGrant{Artifact: a, Disposition: domain.Attachment, ExpiresAt: time.Now().Add(5 * time.Minute)}
	link, expires, err := s.SignDownload(t.Context(), g)
	if err != nil {
		t.Fatal(err)
	}
	if expires.Unix() != g.ExpiresAt.Unix() {
		t.Errorf("ends at %v, want %v", expires, g.ExpiresAt)
	}
	if strings.Contains(link, s3test.SecretKey) {
		t.Error("the link has the secret key")
	}
	resp, body := fetch(t, http.MethodGet, link)
	h := resp.Header
	if resp.StatusCode != 200 || body != "G28\n" || h.Get("Content-Type") != a.ContentType || h.Get("Cache-Control") != "private, no-store" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment; filename*=utf-8''") {
		t.Errorf("HTTP %d %q with %v", resp.StatusCode, body, h)
	}
	for what, bad := range map[string]string{
		"another type":   strings.Replace(link, "text%2Fx.gcode", "text%2Fhtml", 1),
		"another object": strings.Replace(link, version, strings.Replace(version, "1", "2", 1), 1),
		"a longer life":  strings.Replace(link, "X-Amz-Expires=", "X-Amz-Expires=1", 1),
	} {
		if resp, _ := fetch(t, http.MethodGet, bad); bad == link || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: HTTP %d", what, resp.StatusCode)
		}
	}
	if resp, _ := fetch(t, http.MethodDelete, link); resp.StatusCode != http.StatusForbidden || srv.Get("replicator/one/gcode/"+version) == nil {
		t.Errorf("DELETE: HTTP %d", resp.StatusCode)
	}

	const attempt = "attempt_00000000-0000-4000-8000-000000000009"
	g.AttemptID = attempt
	if link, _, err = s.SignDownload(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if resp, _ := fetch(t, http.MethodGet, link); !strings.Contains(resp.Header.Get("Content-Disposition"), domain.AttemptFilename(attempt)) {
		t.Errorf("the link for a start gives %v", resp.Header)
	}
	g.AttemptID = "no attempt"
	if _, _, err := s.SignDownload(t.Context(), g); err == nil {
		t.Error("a link for no attempt")
	}
	g.AttemptID, g.ExpiresAt = "", time.Now().Add(30*24*time.Hour)
	if _, expires, err := s.SignDownload(t.Context(), g); err != nil || time.Until(expires) > maxLinkTTL {
		t.Errorf("a link for a month ends at %v, %v", expires, err)
	}
	g.ExpiresAt = time.Now().Add(-time.Second)
	if _, _, err := s.SignDownload(t.Context(), g); err == nil {
		t.Error("a link that has ended")
	}
}

func TestNew(t *testing.T) {
	good := Config{Endpoint: "https://s3.example", Bucket: "files", Region: "auto", AccessKeyID: "id", SecretAccessKey: "hunter2secret"}
	for name, mod := range map[string]func(*Config){
		"no endpoint":      func(c *Config) { c.Endpoint = "" },
		"endpoint path":    func(c *Config) { c.Endpoint = "https://s3.example/files" },
		"endpoint user":    func(c *Config) { c.Endpoint = "https://hunter2secret@s3.example" },
		"public endpoint":  func(c *Config) { c.PublicEndpoint = "files.example" },
		"no bucket":        func(c *Config) { c.Bucket = "" },
		"bucket path":      func(c *Config) { c.Bucket = "files/a" },
		"prefix dots":      func(c *Config) { c.Prefix = "a/../b" },
		"prefix space":     func(c *Config) { c.Prefix = "a b" },
		"no region":        func(c *Config) { c.Region = "" },
		"no access key ID": func(c *Config) { c.AccessKeyID = "" },
		"no secret key":    func(c *Config) { c.SecretAccessKey = "" },
	} {
		cfg := good
		mod(&cfg)
		if _, err := New(cfg); !errors.Is(err, domain.ErrInvalidInput) || strings.Contains(err.Error(), "hunter2secret") {
			t.Errorf("%s: %v", name, err)
		}
	}
	good.PublicEndpoint, good.Prefix = "https://Files.example:443/", "/fort/"
	s, err := New(good)
	if err != nil {
		t.Fatal(err)
	}
	link, _, err := s.SignDownload(t.Context(), domain.DownloadGrant{
		Artifact: domain.Artifact{Kind: domain.ArtifactGCode, Version: version}, Disposition: domain.Attachment, ExpiresAt: time.Now().Add(time.Minute),
	})
	if want := "https://files.files.example/fort/gcode/" + version + "?"; err != nil || !strings.HasPrefix(link, want) {
		t.Errorf("the link is %s, want %s..., %v", link, want, err)
	}
}
