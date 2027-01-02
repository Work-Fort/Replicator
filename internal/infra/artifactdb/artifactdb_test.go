// SPDX-License-Identifier: Apache-2.0

package artifactdb

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	mathrand "math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/infra/db"
)

// eachDatabase runs test with a new, empty database of each kind: the DSN for the store
// and a connection of its own beside it. PostgreSQL only where
// REPLICATOR_TEST_POSTGRES_DSN names a server, as in the store's tests.
func eachDatabase(t *testing.T, test func(t *testing.T, newDSN func(t *testing.T) (dsn string, raw *sql.DB))) {
	t.Helper()
	connect := func(t *testing.T, driver, dsn string) *sql.DB {
		t.Helper()
		raw, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = raw.Close() })
		return raw
	}
	t.Run("sqlite", func(t *testing.T) {
		test(t, func(t *testing.T) (string, *sql.DB) {
			path := filepath.Join(t.TempDir(), "replicator.db")
			return path, connect(t, "sqlite", path+"?_pragma=busy_timeout(5000)")
		})
	})
	t.Run("postgres", func(t *testing.T) {
		server := os.Getenv("REPLICATOR_TEST_POSTGRES_DSN")
		if server == "" {
			t.Skip("REPLICATOR_TEST_POSTGRES_DSN not set")
		}
		u, err := url.Parse(server)
		if err != nil {
			t.Fatal("REPLICATOR_TEST_POSTGRES_DSN is not a URL")
		}
		test(t, func(t *testing.T) (string, *sql.DB) {
			admin := connect(t, "pgx", server)
			name := "replicator_files_" + strings.ToLower(rand.Text()) // nothing to quote
			if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
					t.Error(err)
				}
			})
			own := *u
			own.Path = "/" + name
			return own.String(), connect(t, "pgx", own.String())
		})
	})
}

func openStorage(t *testing.T, dsn string, records linktest.Records, now func() time.Time) *Storage {
	t.Helper()
	store, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s, err := Open(t.Context(), Config{Blobs: store, Records: records, Path: linktest.Path, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// damaged is the storage with what the contract needs besides.
type damaged struct {
	*Storage
	raw *sql.DB
}

func (d damaged) Damage(t *testing.T, _, version string) {
	t.Helper()
	// The version is one that Stage made.
	if _, err := d.raw.ExecContext(t.Context(), `UPDATE artifact_blobs SET size_bytes = size_bytes + 1 WHERE version = '`+version+`'`); err != nil {
		t.Fatal(err)
	}
}

func TestLinks(t *testing.T) {
	eachDatabase(t, func(t *testing.T, newDSN func(*testing.T) (string, *sql.DB)) {
		type database struct {
			dsn string
			raw *sql.DB
		}
		databases := map[*testing.T]database{}
		linktest.Run(t, func(t *testing.T, records linktest.Records, now func() time.Time) linktest.Storage {
			t.Helper()
			d, again := databases[t]
			if !again {
				d.dsn, d.raw = newDSN(t)
				databases[t] = d
			}
			return damaged{openStorage(t, d.dsn, records, now), d.raw}
		})
	})
}

func content(n int) []byte {
	b := make([]byte, n)
	_, _ = mathrand.NewChaCha8([32]byte{1}).Read(b)
	return b
}

func count(t *testing.T, raw *sql.DB, what string) (n int) {
	t.Helper()
	if err := raw.QueryRowContext(t.Context(), `SELECT count(*) FROM `+what).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// What is stored comes back as it was, from files of no whole chunk to several.
func TestStageCommitOpenRemove(t *testing.T) {
	t.Parallel()
	eachDatabase(t, func(t *testing.T, newDSN func(*testing.T) (string, *sql.DB)) {
		dsn, raw := newDSN(t)
		s := openStorage(t, dsn, nil, nil)
		for name, size := range map[string]int{"small": 10, "one chunk": chunkSize, "a chunk and a byte": chunkSize + 1, "three chunks": 2*chunkSize + 12345} {
			want := content(size)
			// However the bytes come in.
			o, err := s.Stage(t.Context(), "gcode", iotest.DataErrReader(iotest.HalfReader(bytes.NewReader(want))), int64(size))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			sum := sha256.Sum256(want)
			if o.Size() != int64(size) || o.SHA256() != hex.EncodeToString(sum[:]) {
				t.Errorf("%s: size %d, digest %s", name, o.Size(), o.SHA256())
			}
			if n, most := count(t, raw, "artifact_blob_chunks"), (size+chunkSize-1)/chunkSize; n != most {
				t.Errorf("%s: %d chunks, want %d", name, n, most)
			}
			if _, err := s.OpenObject(t.Context(), "gcode", o.Version()); !errors.Is(err, domain.ErrArtifactNotFound) {
				t.Errorf("%s: before the commit: %v", name, err)
			}
			if got, err := io.ReadAll(io.NewSectionReader(o, 0, o.Size())); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: ReadAt gives something else, %v", name, err)
			}
			// Across two chunks, and over the end.
			p, at := make([]byte, 20), max(0, int64(size)-chunkSize-10)
			if n, err := o.ReadAt(p, at); !bytes.Equal(p[:n], want[at:min(at+20, int64(size))]) || (n < len(p)) != errors.Is(err, io.EOF) {
				t.Errorf("%s: ReadAt from %d: %d bytes, %v", name, at, n, err)
			}
			if err := o.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			o.Discard()
			f, err := s.OpenObject(t.Context(), "gcode", o.Version())
			if err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(f); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: OpenObject gives something else, %v", name, err)
			}
			seek := f.(io.ReadSeeker)
			for _, at := range []int64{int64(size) - 1, 0, int64(size) / 2} {
				p := make([]byte, min(100, int64(size)-at))
				_, err := seek.Seek(at, io.SeekStart)
				if _, rerr := io.ReadFull(seek, p); err != nil || rerr != nil || !bytes.Equal(p, want[at:at+int64(len(p))]) {
					t.Errorf("%s: from %d: %v, %v", name, at, err, rerr)
				}
			}
			_ = f.Close()
			var digest string
			if err := raw.QueryRowContext(t.Context(), `SELECT sha256 FROM artifact_blobs`).Scan(&digest); err != nil || digest != o.SHA256() {
				t.Errorf("%s: the digest in the database: %q, %v", name, digest, err)
			}
			for range 2 { // one that is not there is no error
				if err := s.Remove(t.Context(), "gcode", o.Version()); err != nil {
					t.Error(err)
				}
			}
			if _, err := s.OpenObject(t.Context(), "gcode", o.Version()); !errors.Is(err, domain.ErrArtifactNotFound) || count(t, raw, "artifact_blob_chunks") != 0 {
				t.Errorf("%s: after the removal: %v", name, err)
			}
		}
	})
}

// An upload that fails, or that nobody commits, leaves nothing.
func TestStageFailures(t *testing.T) {
	t.Parallel()
	eachDatabase(t, func(t *testing.T, newDSN func(*testing.T) (string, *sql.DB)) {
		dsn, raw := newDSN(t)
		now := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
		s := openStorage(t, dsn, nil, func() time.Time { return now })
		ctx, cancel := context.WithCancel(t.Context())
		gone := readerFunc(func([]byte) (int, error) { cancel(); return 0, context.Canceled })
		for name, tc := range map[string]struct {
			area string
			r    io.Reader
			most int64
			want error
		}{
			"a byte too many":      {"models", strings.NewReader("12345"), 4, domain.ErrTooLarge},
			"a chunk too many":     {"models", bytes.NewReader(content(2*chunkSize + 1)), 2 * chunkSize, domain.ErrTooLarge},
			"cut off":              {"models", io.MultiReader(strings.NewReader("123"), iotest.ErrReader(io.ErrUnexpectedEOF)), 0, io.ErrUnexpectedEOF},
			"the caller has gone":  {"models", io.MultiReader(bytes.NewReader(content(chunkSize+1)), gone), 0, context.Canceled},
			"a place that is none": {"../models", strings.NewReader("1"), 0, nil},
		} {
			c := t.Context()
			if name == "the caller has gone" {
				c = ctx
			}
			if _, err := s.Stage(c, tc.area, tc.r, tc.most); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("%s: %v", name, err)
			}
			if n := count(t, raw, "artifact_blobs") + count(t, raw, "artifact_blob_chunks"); n != 0 {
				t.Errorf("%s: %d rows are left", name, n)
			}
		}
		if err := s.Remove(t.Context(), "models", "../x"); err == nil {
			t.Error("a path was taken for a version")
		}
		stage := func() domain.StagedObject {
			t.Helper()
			o, err := s.Stage(t.Context(), "models", strings.NewReader("1"), 1)
			if err != nil {
				t.Fatal(err)
			}
			return o
		}
		stage().Discard()
		if count(t, raw, "artifact_blobs") != 0 {
			t.Error("a discarded upload was left")
		}

		// An earlier run ended during an upload. Another may still be at work on one.
		old := stage()
		now = now.Add(unfinishedAge + time.Second)
		stage()
		if err := s.Clean(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := count(t, raw, "artifact_blobs"); n != 1 {
			t.Errorf("%d uploads are left, want the new one", n)
		}
		if err := old.Commit(t.Context()); err == nil {
			t.Error("an upload that was removed is committed")
		}
	})
}

// A file whose chunks are not all there is not handed out as if it were whole.
func TestMissingChunk(t *testing.T) {
	t.Parallel()
	eachDatabase(t, func(t *testing.T, newDSN func(*testing.T) (string, *sql.DB)) {
		dsn, raw := newDSN(t)
		s := openStorage(t, dsn, nil, nil)
		o, err := s.Stage(t.Context(), "models", bytes.NewReader(content(3*chunkSize)), 0)
		if err == nil {
			err = o.Commit(t.Context())
		}
		if err == nil {
			_, err = raw.ExecContext(t.Context(), `DELETE FROM artifact_blob_chunks WHERE start_byte = 1048576`)
		}
		if err != nil {
			t.Fatal(err)
		}
		f, err := s.OpenObject(t.Context(), "models", o.Version())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(f); err == nil || len(got) != chunkSize {
			t.Errorf("%d bytes, %v", len(got), err)
		}
	})
}

// A download that is not read on does not keep the database from others: SQLite has one
// connection.
func TestOpenObjectHoldsNoConnection(t *testing.T) {
	t.Parallel()
	eachDatabase(t, func(t *testing.T, newDSN func(*testing.T) (string, *sql.DB)) {
		dsn, _ := newDSN(t)
		s := openStorage(t, dsn, nil, nil)
		o, err := s.Stage(t.Context(), "models", bytes.NewReader(content(2*chunkSize)), 0)
		if err == nil {
			err = o.Commit(t.Context())
		}
		if err != nil {
			t.Fatal(err)
		}
		f, err := s.OpenObject(t.Context(), "models", o.Version())
		if err == nil {
			_, err = f.Read(make([]byte, 10))
		}
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := s.Stage(ctx, "models", strings.NewReader("1"), 0); err != nil {
			t.Errorf("an upload beside it: %v", err)
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestOpenSettings(t *testing.T) {
	store, err := db.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, bad := range []string{"files.example", "https://files.example/x", "https://u:p@files.example"} {
		if _, err := Open(t.Context(), Config{Blobs: store, BaseURL: bad}); err == nil || strings.Contains(err.Error(), "u:p") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
