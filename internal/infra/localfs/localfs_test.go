package localfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// newLocalFiles returns the adapter as the port the services take.
func newLocalFiles() domain.LocalFiles { return Files{} }

func TestSize(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "part.gcode")
	if err := os.WriteFile(file, []byte("G28\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := newLocalFiles()
	for _, tc := range []struct {
		name string
		path string
		want int64
		err  error
	}{
		{name: "regular file", path: file, want: 4},
		{name: "missing", path: filepath.Join(dir, "nope.gcode"), err: domain.ErrInvalidInput},
		{name: "directory", path: dir, err: domain.ErrInvalidInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := files.Size(context.Background(), tc.path)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if got != tc.want {
				t.Errorf("size = %d, want %d", got, tc.want)
			}
			if err != nil && !domain.IsPublic(err) {
				t.Errorf("error %v has no public message", err)
			}
		})
	}
}

// newSpooler returns the adapter, keeping its files in dir, as the port the
// daemon's upload service takes.
func newSpooler(dir string) domain.Spooler { return Spool{Dir: dir} }

func TestSpool(t *testing.T) {
	body := bytes.Repeat([]byte("G1 X10 Y10 ; \x00\xff\n"), 50_000)

	t.Run("writes the stream and removes it", func(t *testing.T) {
		// The directory does not exist yet, two levels down.
		dir := filepath.Join(t.TempDir(), "state", "spool")
		path, size, remove, err := newSpooler(dir).Spool(context.Background(), iotest.HalfReader(bytes.NewReader(body)))
		if err != nil {
			t.Fatal(err)
		}
		if size != int64(len(body)) {
			t.Errorf("size %d, want %d", size, len(body))
		}
		if filepath.Dir(path) != dir || !filepath.IsAbs(path) {
			t.Errorf("path %q, want a file in %q", path, dir)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, body) {
			t.Errorf("the file holds %d bytes that are not the stream's %d", len(got), len(body))
		}
		// Readable by its owner only, in a directory of its owner only.
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v (err %v), want 0600", fi.Mode().Perm(), err)
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode %v (err %v), want 0700", fi.Mode().Perm(), err)
		}

		remove()
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("after remove: stat error %v, want not exist", err)
		}
		// Removing twice is harmless.
		remove()
	})

	t.Run("an empty stream is an empty file", func(t *testing.T) {
		path, size, remove, err := newSpooler(t.TempDir()).Spool(context.Background(), strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		defer remove()
		if fi, err := os.Stat(path); err != nil || fi.Size() != 0 || size != 0 {
			t.Errorf("size %d, file %v (err %v), want an empty file", size, fi, err)
		}
	})

	t.Run("two streams are two files", func(t *testing.T) {
		sp := newSpooler(t.TempDir())
		a, _, removeA, err := sp.Spool(context.Background(), strings.NewReader("first"))
		if err != nil {
			t.Fatal(err)
		}
		defer removeA()
		b, _, removeB, err := sp.Spool(context.Background(), strings.NewReader("second"))
		if err != nil {
			t.Fatal(err)
		}
		if a == b {
			t.Fatalf("both streams went to %q", a)
		}
		// Removing one leaves the other.
		removeB()
		if got, err := os.ReadFile(a); err != nil || string(got) != "first" {
			t.Errorf("the first file holds %q (err %v) after the second was removed", got, err)
		}
	})

	t.Run("a failing reader leaves no file behind", func(t *testing.T) {
		dir := t.TempDir()
		broken := errors.New("the client hung up")
		r := io.MultiReader(bytes.NewReader(body[:4096]), iotest.ErrReader(broken))
		path, size, remove, err := newSpooler(dir).Spool(context.Background(), r)
		if !errors.Is(err, broken) {
			t.Fatalf("err %v, want the reader's", err)
		}
		if path != "" || size != 0 || remove != nil {
			t.Errorf("got path %q, size %d, remove set: %v; want nothing with an error", path, size, remove != nil)
		}
		left, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(left) != 0 {
			t.Errorf("%d files left in the spool directory, want none", len(left))
		}
	})

	t.Run("a directory that cannot be made", func(t *testing.T) {
		// A file stands where the directory should be.
		blocker := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, remove, err := newSpooler(filepath.Join(blocker, "spool")).Spool(context.Background(), strings.NewReader("G28\n"))
		if err == nil || remove != nil {
			t.Fatalf("err %v, remove set: %v; want an error and nothing to remove", err, remove != nil)
		}
	})

	t.Run("without a directory: the system's temporary one", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		path, _, remove, err := newSpooler("").Spool(context.Background(), strings.NewReader("G28\n"))
		if err != nil {
			t.Fatal(err)
		}
		defer remove()
		if filepath.Dir(path) != tmp {
			t.Errorf("path %q, want a file in %q", path, tmp)
		}
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v (err %v), want 0600", fi.Mode().Perm(), err)
		}
	})
}

// Clean removes what an earlier run left in the spool directory, and
// nothing else.
func TestSpoolClean(t *testing.T) {
	t.Run("removes left-over uploads only", func(t *testing.T) {
		dir := t.TempDir()
		sp := Spool{Dir: dir}
		left, _, _, err := sp.Spool(context.Background(), strings.NewReader("G28\n"))
		if err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(dir, "notes.txt")
		if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := sp.Clean(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(left); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the left-over upload is still there (stat error %v)", err)
		}
		if _, err := os.Stat(other); err != nil {
			t.Errorf("a file that is not an upload was removed: %v", err)
		}
	})

	t.Run("a directory that is not there yet", func(t *testing.T) {
		if err := (Spool{Dir: filepath.Join(t.TempDir(), "spool")}).Clean(); err != nil {
			t.Errorf("Clean: %v", err)
		}
	})

	t.Run("without a directory it touches nothing", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("TMPDIR", tmp)
		theirs := filepath.Join(tmp, "upload-someone-elses")
		if err := os.WriteFile(theirs, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (Spool{}).Clean(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(theirs); err != nil {
			t.Errorf("a file in the shared temporary directory was removed: %v", err)
		}
	})
}
