package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// memDir is a SaveDir in memory: files by name, one directory "out".
type memDir struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (d *memDir) Check(dir string) error {
	if dir != "out" {
		return domain.Invalidf("%s is not a directory", dir)
	}
	return nil
}

func (d *memDir) Find(_, stem string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for name := range d.files {
		if ext, ok := strings.CutPrefix(name, stem+"."); ok && ext != "" && !strings.Contains(ext, ".") {
			return "out/" + name, nil
		}
	}
	return "", nil
}

type memPartial struct {
	d    *memDir
	name string
	b    bytes.Buffer
}

func (p *memPartial) Write(b []byte) (int, error) { return p.b.Write(b) }
func (p *memPartial) Commit() (string, error) {
	p.d.mu.Lock()
	defer p.d.mu.Unlock()
	p.d.files[p.name] = p.b.Bytes()
	return "out/" + p.name, nil
}
func (p *memPartial) Abort() {}

func (d *memDir) Create(_, name string) (domain.PartialFile, error) {
	return &memPartial{d: d, name: name}, nil
}

// fakeSource is the daemon's timelapse export over a stub printer: the
// daemon's service itself.
type fakeSource struct {
	svc *TimelapseService
}

func (f fakeSource) Timelapses(ctx context.Context) ([]domain.HistoryTask, error) {
	return f.svc.List(ctx)
}
func (f fakeSource) GenerateTimelapse(ctx context.Context, id string, progress func(string)) (*TimelapseVideo, error) {
	return f.svc.Generate(ctx, id, progress)
}
func (f fakeSource) DownloadTimelapse(ctx context.Context, id string, w io.Writer) (int64, error) {
	return f.svc.Download(ctx, id, w, nil)
}

// stubFeed is the daemon's status feed over the stub printer.
type stubFeed struct{ p *stubTimelapser }

func (f stubFeed) Status(ctx context.Context, after uint64, wait time.Duration) (StatusUpdate, error) {
	if after != 0 {
		select {
		case <-ctx.Done():
			return StatusUpdate{}, ctx.Err()
		case <-time.After(min(wait, 5*time.Millisecond)):
		}
	}
	st, _ := f.p.Status(ctx)
	return StatusUpdate{Seq: after + 1, Link: domain.LinkState{Phase: domain.LinkUp}, Status: st}, nil
}

func newFetcher(p *stubTimelapser, dir *memDir) *TimelapseFetcher {
	return NewTimelapseFetcher(TimelapseFetchConfig{
		Source: fakeSource{newTimelapses(p)}, Status: stubFeed{p}, Dir: dir, Location: time.UTC, IdleWait: 20 * time.Millisecond,
	})
}

func TestFetchAll(t *testing.T) {
	p := newStubTimelapser()
	p.onGenerate = composes(domain.SubVideoComposed)
	dir := &memDir{files: map[string][]byte{}}
	f := newFetcher(p, dir)

	entries, err := f.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].FileName != "done-1970-01-01-0050.mp4" || entries[1].FileName != "part-1970-01-01-0016.mp4" {
		t.Fatalf("List: %+v", entries)
	}

	var events []string
	rs, err := f.Fetch(context.Background(), FetchOptions{All: true, Dir: "out"}, func(ev FetchEvent) { events = append(events, ev.Message) })
	if err != nil {
		t.Fatal(err)
	}
	// Oldest first: part (generated), then done (direct).
	if len(rs) != 2 || rs[0].Outcome != FetchSaved || rs[0].Path != "out/part-1970-01-01-0016.mp4" ||
		rs[1].Outcome != FetchSaved || rs[1].Path != "out/done-1970-01-01-0050.mp4" {
		t.Fatalf("results %+v", rs)
	}
	if string(dir.files["part-1970-01-01-0016.mp4"]) != "PART" || string(dir.files["done-1970-01-01-0050.mp4"]) != "DONE" {
		t.Errorf("files %q", dir.files)
	}
	if len(p.gens) != 1 {
		t.Errorf("%d generations, want 1 (only the frames)", len(p.gens))
	}
	if !strings.Contains(strings.Join(events, "|"), "generating the video") {
		t.Errorf("events %q", events)
	}

	// Again: both are there, nothing is fetched.
	downs := len(p.downs)
	rs, err = f.Fetch(context.Background(), FetchOptions{All: true, Dir: "out"}, nil)
	if err != nil || len(rs) != 2 || rs[0].Outcome != FetchSkipped || rs[1].Outcome != FetchSkipped || len(p.downs) != downs {
		t.Errorf("second run: %+v, %v, %d downloads", rs, err, len(p.downs)-downs)
	}
}

// A file under the same name with another extension counts as there.
func TestFetchSkipsOtherExtension(t *testing.T) {
	p := newStubTimelapser()
	dir := &memDir{files: map[string][]byte{"done-1970-01-01-0050.mkv": []byte("x")}}
	rs, err := newFetcher(p, dir).Fetch(context.Background(), FetchOptions{Select: []string{"done"}, Dir: "out"}, nil)
	if err != nil || len(rs) != 1 || rs[0].Outcome != FetchSkipped || len(p.downs) != 0 {
		t.Errorf("%+v, %v", rs, err)
	}
}

func TestFetchSelect(t *testing.T) {
	f := newFetcher(newStubTimelapser(), &memDir{files: map[string][]byte{}})
	entries, _ := f.List(context.Background())
	for _, want := range []string{"t1", "part.gcode", "part", "part-1970-01-01-0016", "part-1970-01-01-0016.mp4"} {
		got, err := f.Select(entries, FetchOptions{Select: []string{want}})
		if err != nil || len(got) != 1 || got[0].Task.TaskID != "t1" {
			t.Errorf("select %q: %+v, %v", want, got, err)
		}
	}
	if _, err := f.Select(entries, FetchOptions{Select: []string{"nope"}}); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("no match: %v", err)
	}
}

// Not idle: refused at once, nothing sent, and the error says so.
func TestFetchNotIdle(t *testing.T) {
	p := newStubTimelapser()
	p.state = domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075}
	_, err := newFetcher(p, &memDir{files: map[string][]byte{}}).Fetch(context.Background(), FetchOptions{All: true, Dir: "out"}, nil)
	if !errors.Is(err, ErrNotIdle) || !strings.Contains(domain.PublicMessage(err), "printing") {
		t.Fatalf("Fetch = %v", err)
	}
	if len(p.gens) != 0 || len(p.downs) != 0 {
		t.Errorf("sent %d generations, %d downloads while printing", len(p.gens), len(p.downs))
	}
}

// --wait-idle: it waits, then goes on.
func TestFetchWaitIdle(t *testing.T) {
	p := newStubTimelapser()
	p.state = domain.MachineStatus{Status: domain.StatePrinting, SubStatus: 2075}
	dir := &memDir{files: map[string][]byte{}}
	go func() {
		time.Sleep(50 * time.Millisecond)
		p.set(tlIdle)
	}()
	var events []string
	var mu sync.Mutex
	rs, err := newFetcher(p, dir).Fetch(context.Background(), FetchOptions{Select: []string{"t2"}, Dir: "out", WaitIdle: true},
		func(ev FetchEvent) { mu.Lock(); events = append(events, ev.Message); mu.Unlock() })
	if err != nil || len(rs) != 1 || rs[0].Outcome != FetchSaved {
		t.Fatalf("%+v, %v", rs, err)
	}
	if !strings.Contains(strings.Join(events, "|"), "waiting for the printer to be idle") {
		t.Errorf("events %q", events)
	}
}

// A failed generation is reported and the next one goes on.
func TestFetchFailureGoesOn(t *testing.T) {
	p := newStubTimelapser()
	p.onGenerate = composes(domain.SubVideoComposingFailed)
	dir := &memDir{files: map[string][]byte{}}
	rs, err := newFetcher(p, dir).Fetch(context.Background(), FetchOptions{All: true, Dir: "out"}, nil)
	if err != nil || len(rs) != 2 || rs[0].Outcome != FetchFailed || rs[1].Outcome != FetchSaved {
		t.Fatalf("%+v, %v", rs, err)
	}
	if !strings.Contains(rs[0].Reason, "could not build") {
		t.Errorf("reason %q", rs[0].Reason)
	}
	if _, ok := dir.files["part-1970-01-01-0016.mp4"]; ok {
		t.Error("a failed video was saved")
	}
}
