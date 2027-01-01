package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
)

func box(kind, body string) string {
	return string(binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))) + kind + body
}

func zipped(names ...string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, n := range names {
		_, _ = z.Create(n)
	}
	_ = z.Close()
	return b.String()
}

func TestDetectContentType(t *testing.T) {
	var p, j bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	if err := errors.Join(png.Encode(&p, img), jpeg.Encode(&j, img, nil)); err != nil {
		t.Fatal(err)
	}
	ftyp := box("ftyp", "isom\x00\x00\x02\x00isommp42")
	binarySTL := strings.Repeat("\x00", 80) + "\x02\x00\x00\x00" + strings.Repeat("\x01", 100)
	for name, tc := range map[string]struct{ body, want string }{
		"PNG":                     {p.String(), "image/png"},
		"PNG signature only":      {"\x89PNG\r\n\x1a\n<html>", unknownType},
		"JPEG":                    {j.String(), "image/jpeg"},
		"JPEG signature only":     {"\xff\xd8\xff<script>", unknownType},
		"MP4":                     {ftyp + box("moov", "x") + box("mdat", "frames"), "video/mp4"},
		"MP4, last box open":      {ftyp + box("moov", "x") + "\x00\x00\x00\x00mdatframes", "video/mp4"},
		"MP4 without a movie":     {ftyp + box("mdat", "frames"), unknownType},
		"MP4 cut off":             {(ftyp + box("moov", "abcdef"))[:len(ftyp)+10], unknownType},
		"MP4 with a tail":         {ftyp + box("moov", "x") + "<html>", unknownType},
		"MP4, 64-bit box too big": {ftyp + "\x00\x00\x00\x01moov\xff\xff\xff\xff\xff\xff\xff\xff", unknownType},
		"HEIC":                    {box("ftyp", "heic\x00\x00\x00\x00") + box("moov", "x"), unknownType},
		"3MF":                     {zipped("[Content_Types].xml", "3D/3dmodel.model"), "model/3mf"},
		"another ZIP":             {zipped("[Content_Types].xml", "word/document.xml"), unknownType},
		"broken ZIP":              {"PK\x03\x04 and no more", unknownType},
		"STEP":                    {"ISO-10303-21;\nHEADER;\n", "model/step"},
		"binary STL":              {binarySTL, "model/stl"},
		"binary STL cut off":      {binarySTL[:150], unknownType},
		"text STL":                {"solid x\n facet normal 0 0 1\n endfacet\nendsolid x\n", "model/stl"},
		"text like STL":           {"solid advice", unknownType},
		"G-code":                  {"; made by a slicer\n\n;" + strings.Repeat("A", 1000) + "\nG28 X Y\n", "text/x.gcode"},
		"comments only":           {"; nothing\n", unknownType},
		"HTML":                    {"<!DOCTYPE html><script>1</script>", unknownType},
		"HTML after a comment":    {"; x\n<script>1</script>", unknownType},
		"SVG":                     {`<svg xmlns="http://www.w3.org/2000/svg"/>`, unknownType},
		"one byte":                {"G", unknownType},
	} {
		if got := detectContentType(strings.NewReader(tc.body), int64(len(tc.body))); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	// A hostile archive's directory is not read to its end.
	names := make([]string, 100)
	for i := range names {
		names[i] = strings.Repeat("n", 50_000) + strconv.Itoa(i)
	}
	big := zipped(append(names, "[Content_Types].xml", "3D/3dmodel.model")...)
	if got := detectContentType(strings.NewReader(big), int64(len(big))); got != unknownType {
		t.Errorf("a huge directory: %s", got)
	}
}

// faultyStorage fails to remove or commit files while told to.
type faultyStorage struct {
	domain.ArtifactStoragePort
	removeErr, commitErr error
}

func (f *faultyStorage) Remove(ctx context.Context, area, version string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	return f.ArtifactStoragePort.Remove(ctx, area, version)
}

func (f *faultyStorage) Stage(ctx context.Context, area string, r io.Reader, most int64) (domain.StagedObject, error) {
	o, err := f.ArtifactStoragePort.Stage(ctx, area, r, most)
	if f.commitErr != nil && err == nil {
		o = faultyObject{o, f.commitErr}
	}
	return o, err
}

type faultyObject struct {
	domain.StagedObject
	err error
}

// Commit puts the file in place, and then the daemon "crashes".
func (o faultyObject) Commit(ctx context.Context) error {
	return errors.Join(o.StagedObject.Commit(ctx), o.err)
}

type artifactRig struct {
	t       *testing.T
	dir     string
	store   *sqlite.Store
	storage *faultyStorage
	clock   *testClock
	s       *ArtifactService
}

func newArtifactRig(t *testing.T, limits map[domain.ArtifactKind]domain.ArtifactLimit) *artifactRig {
	t.Helper()
	r := &artifactRig{t: t, dir: t.TempDir(), clock: &testClock{t: time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)}}
	var err error
	if r.store, err = sqlite.Open(""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.store.Close() })
	files, err := artifactfs.Open(artifactfs.Config{Dir: r.dir, Records: r.store, Path: "/o/", BaseURL: "https://files.example", Now: r.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	r.storage = &faultyStorage{ArtifactStoragePort: files}
	access, err := NewAccessControl("", nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	r.s = NewArtifactService(ArtifactConfig{
		Store: r.store, Storage: r.storage, Auth: access, Limits: limits, Now: r.clock.now,
		NewID: func() string { n++; return "art_" + strconv.Itoa(n) },
	})
	return r
}

func (r *artifactRig) put(kind domain.ArtifactKind, size int) error {
	_, err := r.s.Create(r.t.Context(), operator, NewArtifact{Kind: kind, Filename: "x", Body: strings.NewReader(strings.Repeat("x", size))})
	return err
}

func (r *artifactRig) want(what, ids string, files int, pending int64) {
	r.t.Helper()
	page, err := r.s.List(r.t.Context(), operator, 0, "")
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, a := range page.Artifacts {
		got = append(got, strings.TrimPrefix(a.ID, "art_"))
	}
	n := 0
	for _, area := range domain.ArtifactAreas {
		des, err := os.ReadDir(filepath.Join(r.dir, area))
		if err != nil {
			r.t.Fatal(err)
		}
		n += len(des)
	}
	u, err := r.s.Usage(r.t.Context(), operator, StorageUsageQuery{})
	if err != nil {
		r.t.Fatal(err)
	}
	if strings.Join(got, " ") != ids || n != files || u.Totals.PendingBytes != pending {
		r.t.Errorf("%s: artifacts %v, %d files, %d bytes pending; want %s, %d and %d", what, got, n, u.Totals.PendingBytes, ids, files, pending)
	}
}

// TestArtifactLimits: timelapses and snapshots are bounded, each on its own;
// models and G-code stay whatever happens.
func TestArtifactLimits(t *testing.T) {
	r := newArtifactRig(t, map[domain.ArtifactKind]domain.ArtifactLimit{
		domain.ArtifactTimelapse: {MaxBytes: 25}, domain.ArtifactSnapshot: {MaxAge: time.Hour},
	})
	for _, kind := range []domain.ArtifactKind{
		domain.ArtifactModelSTL, domain.ArtifactGCode, domain.ArtifactSnapshot, // 1 2 3
		domain.ArtifactTimelapse, domain.ArtifactTimelapse, domain.ArtifactTimelapse, // 4 5 6
	} {
		r.clock.advance(time.Minute)
		if err := r.put(kind, 10); err != nil {
			t.Fatal(err)
		}
	}
	r.want("size", "6 5 3 2 1", 5, 0)
	if err := r.put(domain.ArtifactTimelapse, 26); !errors.Is(err, domain.ErrTooLarge) {
		t.Errorf("a timelapse larger than all may be: %v", err)
	}
	r.want("after a refused one", "6 5 3 2 1", 5, 0)
	r.clock.advance(2 * time.Hour)
	if err := r.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.want("age", "6 5 2 1", 4, 0)
}

// TestArtifactCleanup: a file that cannot be removed is gone for clients,
// counted as pending, and removed later; and so is one whose upload ended
// between the file and the record.
func TestArtifactCleanup(t *testing.T) {
	r := newArtifactRig(t, nil)
	if err := errors.Join(r.put(domain.ArtifactGCode, 10), r.put(domain.ArtifactGCode, 10)); err != nil {
		t.Fatal(err)
	}
	r.storage.removeErr = errors.New("disk")
	if err := r.s.Delete(t.Context(), operator, "art_1"); err != nil {
		t.Errorf("Delete = %v, though the artifact is gone", err)
	}
	r.want("not removed", "2", 2, 10)
	if err := r.s.Delete(t.Context(), operator, "art_1"); !errors.Is(err, domain.ErrArtifactNotFound) {
		t.Errorf("deleting it again: %v", err)
	}
	if err := r.s.Sweep(t.Context()); err == nil {
		t.Error("the sweep hides that it failed")
	}
	r.storage.removeErr = nil
	if err := r.s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.want("removed", "2", 1, 0)

	r.storage.commitErr = errors.New("crash")
	if err := r.put(domain.ArtifactModelSTL, 5); err == nil {
		t.Error("a failed upload is reported as stored")
	}
	r.want("crashed", "2", 2, 0)
	if err := r.s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.want("recovered", "2", 1, 0)
}

func TestLinkLifetime(t *testing.T) {
	r := newArtifactRig(t, nil)
	if err := r.put(domain.ArtifactGCode, 1); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(300 * time.Millisecond)
	l, err := r.s.Link(t.Context(), operator, "art_1", nil, "ignored.example")
	if err != nil {
		t.Fatal(err)
	}
	if left := l.ExpiresAt.Sub(r.clock.now()); left < DefaultLinkTTL || left >= DefaultLinkTTL+time.Second || !strings.HasPrefix(l.URL, "https://files.example/o/ver_") {
		t.Errorf("the link works for %v", left)
	}
}

func TestArtifactClients(t *testing.T) {
	const token = "client-0123456789-0123456789-0123456789"
	for name, c := range map[string]ArtifactClient{
		"no name":    {Token: token},
		"short":      {Name: "a", Token: "short"},
		"permission": {Name: "a", Token: token, Permissions: []string{"replicator:print:start"}},
		"printer":    {Name: "a", Token: token, Printers: []string{"192.0.2.1"}},
	} {
		if _, err := NewAccessControl("", nil, c); !errors.Is(err, domain.ErrInvalidInput) || strings.Contains(err.Error(), token) {
			t.Errorf("%s: %v", name, err)
		}
	}
	a, err := NewAccessControl("", nil, ArtifactClient{Name: "a", Token: token, Permissions: []string{domain.PermArtifactsRead}, Printers: []string{"prt_a", UnassignedFiles}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := a.Authenticate(t.Context(), token)
	if err != nil || c.Operator || c.Subject != "client:a" {
		t.Fatalf("%+v, %v", c, err)
	}
	ctx := t.Context()
	read, del := a.ArtifactReadScope(ctx, c), a.ArtifactDeleteScope(ctx, c)
	if !read.Covers("prt_a") || !read.Covers("") || read.Covers("prt_b") || del.Covers("prt_a") || del.Covers("") ||
		a.MayCreateArtifacts(ctx, c) || a.MayReadStorageTotals(ctx, c) || a.MaySeeCleanupImpact(ctx, c) || a.MayReadStatus(ctx, c, "prt_a") {
		t.Errorf("read %+v, delete %+v", read, del)
	}
	if _, err := a.Authenticate(t.Context(), ""); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("no token: %v, though one is configured", err)
	}
}
