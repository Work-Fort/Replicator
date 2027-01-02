// SPDX-License-Identifier: Apache-2.0

// Package artifactdb keeps the artifacts' files in the daemon's database, SQLite or
// PostgreSQL, and serves them itself through links it signs. It writes nothing to this
// host's disk. It implements domain.ArtifactStoragePort and domain.ArtifactObjectReader.
//
// A file is stored in chunks, so its size is not bound by what one value of the database
// can hold (1 GB), one chunk at a time is in memory, and a slow upload or download does
// not keep the database from others: SQLite has a single connection.
package artifactdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactlink"
)

const (
	// chunkSize is the size of the chunks that are written. Those that are read can have
	// any.
	chunkSize = 1 << 20
	// unfinishedAge is how old an upload is that nobody is at work on any more. Another
	// daemon may use the database, as while one takes over from the one before.
	unfinishedAge = 24 * time.Hour
)

// Config is what a Storage works with. All but BaseURL and Now is required.
type Config struct {
	// Blobs is the database.
	Blobs domain.ArtifactBlobStore
	// Records are the artifacts' records.
	Records artifactlink.Records
	// Path is the path the Storage is served under, with a "/" at its end.
	Path string
	// BaseURL is the address clients reach the listener at, such as
	// "https://files.example". Empty: http and the host of the request that
	// asked for the link.
	BaseURL string
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Storage is the database. It is an http.Handler, for the links.
type Storage struct {
	*artifactlink.Links
	blobs domain.ArtifactBlobStore
	now   func() time.Time
}

var (
	_ domain.ArtifactStoragePort  = (*Storage)(nil)
	_ domain.ArtifactObjectReader = (*Storage)(nil)
)

// Open gets the key of the links, which is made the first time.
func Open(ctx context.Context, cfg Config) (*Storage, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	key, err := cfg.Blobs.ArtifactLinkKey(ctx, artifactlink.NewKey())
	if err != nil {
		return nil, err
	}
	s := &Storage{blobs: cfg.Blobs, now: cfg.Now}
	s.Links, err = artifactlink.New(artifactlink.Config{
		Key: key, Records: cfg.Records, Path: cfg.Path, BaseURL: cfg.BaseURL, Now: cfg.Now,
		Open: func(ctx context.Context, a *domain.Artifact) (io.ReadSeekCloser, error) {
			o, err := s.open(ctx, a.Kind.Area(), a.Version)
			if err == nil && o.size != a.SizeBytes {
				err = fmt.Errorf("the file of artifact %s has %d bytes instead of %d", a.ID, o.size, a.SizeBytes)
			}
			if err != nil {
				return nil, err // a nil *object beside it would not be nil
			}
			return o, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Clean removes the uploads that an earlier run left unfinished.
func (s *Storage) Clean(ctx context.Context) error {
	if err := s.blobs.RemoveUnfinishedArtifactBlobs(ctx, s.now().Add(-unfinishedAge)); err != nil {
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}

// chunks reads a blob, and keeps the chunk it read last. It is for one reader at a time.
type chunks struct {
	blobs   domain.ArtifactBlobStore
	version string
	size    int64
	chunk   []byte
	start   int64
}

// readAt reads what there is from the byte at on, up to the end of a chunk.
func (c *chunks) readAt(ctx context.Context, p []byte, at int64) (int, error) {
	if at >= c.size {
		return 0, io.EOF
	}
	if at < c.start || at >= c.start+int64(len(c.chunk)) {
		chunk, start, err := c.blobs.ArtifactBlobChunk(ctx, c.version, at)
		if err != nil {
			return 0, fmt.Errorf("artifact storage: %w", err)
		}
		if at < start || at >= start+int64(len(chunk)) {
			return 0, fmt.Errorf("artifact storage: object %s has no byte %d", c.version, at)
		}
		c.chunk, c.start = chunk, start
	}
	return copy(p, c.chunk[at-c.start:]), nil
}

// staged is an upload that is not committed.
type staged struct {
	s    *Storage
	ctx  context.Context // of the upload: ReadAt and Discard get none
	area string
	sum  hash.Hash
	done bool
	chunks
}

// Stage writes r to the database, chunk by chunk.
func (s *Storage) Stage(ctx context.Context, area string, r io.Reader, maxBytes int64) (domain.StagedObject, error) {
	version := "ver_" + uuid.NewString()
	if err := artifactlink.CheckPlace(area, version); err != nil {
		return nil, err
	}
	if err := s.blobs.AddArtifactBlob(ctx, area, version, s.now()); err != nil {
		return nil, fmt.Errorf("artifact storage: %w", err)
	}
	o := &staged{s: s, ctx: ctx, area: area, sum: sha256.New(), chunks: chunks{blobs: s.blobs, version: version}}
	if err := o.receive(ctx, r, maxBytes); err != nil {
		o.discard(ctx)
		return nil, fmt.Errorf("artifact storage: receiving a file: %w", err)
	}
	return o, nil
}

func (o *staged) receive(ctx context.Context, r io.Reader, maxBytes int64) error {
	if maxBytes > 0 {
		r = io.LimitReader(r, maxBytes+1)
	}
	buf := make([]byte, chunkSize)
	for {
		// Not io.ReadFull: its io.ErrUnexpectedEOF for a last chunk is what an upload
		// that was cut off gives, too.
		n, last := 0, false
		for n < len(buf) && !last {
			m, err := r.Read(buf[n:])
			n += m
			if last = errors.Is(err, io.EOF); err != nil && !last {
				return err
			}
		}
		if maxBytes > 0 && o.size+int64(n) > maxBytes {
			return domain.ErrTooLarge
		}
		if n > 0 {
			if err := o.blobs.AppendArtifactBlob(ctx, o.version, o.size, buf[:n]); err != nil {
				return err
			}
			_, _ = o.sum.Write(buf[:n]) // it never fails
			o.size += int64(n)
		}
		if last {
			return nil
		}
	}
}

func (o *staged) Version() string { return o.version }
func (o *staged) SHA256() string  { return hex.EncodeToString(o.sum.Sum(nil)) }
func (o *staged) Size() int64     { return o.size }

func (o *staged) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("artifact storage: reading before the beginning")
	}
	n := 0
	for n < len(p) {
		m, err := o.readAt(o.ctx, p[n:], off+int64(n))
		if n += m; err != nil {
			return n, err
		}
	}
	return n, nil
}

// Commit makes the object readable, in one statement: its bytes are there already.
func (o *staged) Commit(ctx context.Context) error {
	if err := o.blobs.CommitArtifactBlob(ctx, o.version, o.size, o.SHA256()); err != nil {
		o.discard(ctx)
		return fmt.Errorf("artifact storage: %w", err)
	}
	o.done, o.chunk = true, nil
	return nil
}

// Discard removes the upload. Clean does where this fails.
func (o *staged) Discard() { o.discard(o.ctx) }

func (o *staged) discard(ctx context.Context) {
	if o.done {
		return
	}
	o.done, o.chunk = true, nil
	// Also when the caller has gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = o.blobs.RemoveArtifactBlob(ctx, o.area, o.version)
}

// object is a committed object that is read from the place at.
type object struct {
	ctx context.Context // of who opened it: Read gets none
	at  int64
	chunks
}

func (s *Storage) open(ctx context.Context, area, version string) (*object, error) {
	size, err := s.blobs.ArtifactBlobSize(ctx, area, version)
	if err != nil {
		return nil, fmt.Errorf("artifact storage: %w", err)
	}
	return &object{ctx: ctx, chunks: chunks{blobs: s.blobs, version: version, size: size}}, nil
}

func (o *object) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := o.readAt(o.ctx, p, o.at)
	o.at += int64(n)
	return n, err
}

func (o *object) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += o.at
	case io.SeekEnd:
		offset += o.size
	default:
		return 0, errors.New("artifact storage: seeking from nowhere")
	}
	if offset < 0 {
		return 0, errors.New("artifact storage: seeking before the beginning")
	}
	o.at = offset
	return offset, nil
}

func (o *object) Close() error {
	o.chunk = nil
	return nil
}

// OpenObject opens an object, or fails with domain.ErrArtifactNotFound.
func (s *Storage) OpenObject(ctx context.Context, area, version string) (io.ReadCloser, error) {
	if err := artifactlink.CheckPlace(area, version); err != nil {
		return nil, err
	}
	o, err := s.open(ctx, area, version)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrArtifactNotFound
	}
	if err != nil {
		return nil, err
	}
	return o, nil
}

// Remove removes an object.
func (s *Storage) Remove(ctx context.Context, area, version string) error {
	if err := artifactlink.CheckPlace(area, version); err != nil {
		return err
	}
	if err := s.blobs.RemoveArtifactBlob(ctx, area, version); err != nil {
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}
