// Package artifactfs keeps the artifacts' files in a directory of this host,
// and serves them itself through links it signs. It implements
// domain.ArtifactStoragePort; a storage with links of its own, such as an S3
// bucket, would be another adapter of the same port.
//
// The directory holds:
//
//	models/, gcode/          files that are kept until they are deleted
//	timelapses/, snapshots/  bulky files, which can be limited
//	staging/                 uploads on their way
//	link.key                 the key the links are signed with
package artifactfs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	stagingDir = "staging"
	keyFile    = "link.key"
	keySize    = 32
)

// Records is where the storage looks up what it serves.
type Records interface {
	// GetArtifactVersion fails with domain.ErrNotFound, also for an artifact
	// that was deleted.
	GetArtifactVersion(ctx context.Context, version string) (*domain.Artifact, error)
}

// Config is what a Storage works with. All but BaseURL and Now is required.
type Config struct {
	// Dir is the directory. It is made if it is not there.
	Dir string
	// Records are the artifacts' records.
	Records Records
	// Path is the path the Storage is served under, with a "/" at its end.
	Path string
	// BaseURL is the address clients reach the listener at, such as
	// "https://files.example". Empty: http and the host of the request that
	// asked for the link.
	BaseURL string
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Storage is the directory. It is an http.Handler, for the links.
type Storage struct {
	cfg Config
	key []byte
}

var (
	_ domain.ArtifactStoragePort  = (*Storage)(nil)
	_ domain.ArtifactObjectReader = (*Storage)(nil)
)

// Open prepares the directory, and drops the uploads an earlier run left
// unfinished. One daemon uses a directory at a time.
func Open(cfg Config) (*Storage, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.BaseURL != "" {
		if err := CheckBaseURL(cfg.BaseURL); err != nil {
			return nil, err
		}
	}
	for _, d := range append([]string{stagingDir}, domain.ArtifactAreas...) {
		if err := os.MkdirAll(filepath.Join(cfg.Dir, d), 0o700); err != nil {
			return nil, fmt.Errorf("artifact directory: %w", err)
		}
	}
	left, err := filepath.Glob(filepath.Join(cfg.Dir, stagingDir, "upload-*"))
	if err != nil {
		return nil, fmt.Errorf("artifact directory: %w", err)
	}
	for _, f := range left {
		if err := os.Remove(f); err != nil {
			return nil, fmt.Errorf("unfinished upload: %w", err)
		}
	}
	key, err := loadKey(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("key of the download links: %w", err)
	}
	return &Storage{cfg: cfg, key: key}, nil
}

// CheckBaseURL fails with domain.ErrInvalidInput unless raw is the http or
// https address of a host, and nothing more.
func CheckBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.Scheme+"://"+u.Host != raw {
		return domain.Invalidf("the address for download links must be http:// or https:// and a host, without a path")
	}
	return nil
}

// loadKey returns the key in dir, and makes one the first time. It is kept,
// so that a link outlives a restart.
func loadKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, keyFile)
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		key := make([]byte, keySize)
		_, _ = rand.Read(key) // it never fails
		// Written beside it first: a key is there whole or not at all.
		tmp := filepath.Join(dir, stagingDir, "upload-key")
		if err := os.WriteFile(tmp, key, 0o600); err != nil {
			return nil, err
		}
		return key, os.Rename(tmp, path)
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is open to others: make it readable by its owner only (chmod 600)", path)
	}
	key, err := os.ReadFile(path)
	if err == nil && len(key) != keySize {
		err = fmt.Errorf("%s is not a key: remove it to have a new one made", path)
	}
	return key, err
}

// versionPattern is what a version looks like. It becomes a file's name, so
// nothing else gets near the file system.
var versionPattern = regexp.MustCompile(`^ver_[0-9a-f-]{36}$`)

func (s *Storage) path(area, version string) (string, error) {
	if !slices.Contains(domain.ArtifactAreas, area) || !versionPattern.MatchString(version) {
		return "", fmt.Errorf("artifact storage: no such place: %q, %q", area, version)
	}
	return filepath.Join(s.cfg.Dir, area, version), nil
}

// staged is an upload in the staging directory.
type staged struct {
	f       *os.File
	final   string
	version string
	sum     hash.Hash
	size    int64
	done    bool
}

// Stage writes r to the staging directory.
func (s *Storage) Stage(_ context.Context, area string, r io.Reader, maxBytes int64) (domain.StagedObject, error) {
	version := "ver_" + uuid.NewString()
	final, err := s.path(area, version)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(filepath.Join(s.cfg.Dir, stagingDir), "upload-*")
	if err != nil {
		return nil, fmt.Errorf("artifact storage: %w", err)
	}
	o := &staged{f: f, final: final, version: version, sum: sha256.New()}
	if maxBytes > 0 {
		r = io.LimitReader(r, maxBytes+1)
	}
	o.size, err = io.Copy(io.MultiWriter(f, o.sum), r)
	if err == nil && maxBytes > 0 && o.size > maxBytes {
		err = domain.ErrTooLarge
	}
	if err != nil {
		o.Discard()
		return nil, fmt.Errorf("artifact storage: receiving a file: %w", err)
	}
	return o, nil
}

func (o *staged) ReadAt(p []byte, off int64) (int, error) { return o.f.ReadAt(p, off) }
func (o *staged) Version() string                         { return o.version }
func (o *staged) SHA256() string                          { return hex.EncodeToString(o.sum.Sum(nil)) }
func (o *staged) Size() int64                             { return o.size }

// Commit moves the file to its place, on the disk for good and read-only.
func (o *staged) Commit(context.Context) error {
	o.done = true
	err := errors.Join(o.f.Chmod(0o400), o.f.Sync(), o.f.Close())
	if err == nil {
		err = os.Rename(o.f.Name(), o.final)
	}
	if err == nil {
		err = syncDir(filepath.Dir(o.final))
	}
	if err != nil {
		_ = os.Remove(o.f.Name())
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func (o *staged) Discard() {
	if o.done {
		return
	}
	o.done = true
	_ = o.f.Close()
	_ = os.Remove(o.f.Name())
}

// OpenObject opens a file, or fails with domain.ErrArtifactNotFound.
func (s *Storage) OpenObject(_ context.Context, area, version string) (io.ReadCloser, error) {
	path, err := s.path(area, version)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, domain.ErrArtifactNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("artifact storage: %w", err)
	}
	return f, nil
}

// Remove removes a file.
func (s *Storage) Remove(_ context.Context, area, version string) error {
	path, err := s.path(area, version)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}

// SafeInline: ServeHTTP sends every header that inline needs.
func (s *Storage) SafeInline() bool { return true }
