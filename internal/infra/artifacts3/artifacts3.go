// SPDX-License-Identifier: Apache-2.0

// Package artifacts3 keeps the artifacts' files in a bucket of an S3-compatible
// storage, such as Cloudflare R2. It writes nothing to this host's disk: an upload goes
// on to the bucket part by part, and the links are the storage's own, so a download
// does not pass through the daemon. It implements domain.ArtifactStoragePort and
// domain.ArtifactObjectReader.
//
// Below the prefix the bucket holds what the directory of artifactfs does:
//
//	models/, gcode/          files that are kept until they are deleted
//	timelapses/, snapshots/  bulky files, which can be limited
//	staging/                 uploads on their way
package artifacts3

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Replicator/internal/domain"
)

const (
	stagingArea = "staging"
	// stagingAge is how old an upload is that nobody is at work on any more. Another
	// daemon may use the bucket, as while one takes over from the one before.
	stagingAge = 24 * time.Hour
	// partSize is what an upload keeps in memory, and the size of its parts. All but
	// the last have to be as large as each other, and at least 5 MiB.
	partSize = 8 << 20
	// copySize is the largest object that is copied in one request, and the size of
	// the parts of a larger one. A storage copies at most 5 GiB at once.
	copySize = 512 << 20
	// blockSize is what ReadAt reads at once, and maxBlocks how often it does for one
	// upload, whose content decides where it is read.
	blockSize = 1 << 20
	maxBlocks = 512
	// maxLinkTTL is the longest that a signed link can work.
	maxLinkTTL = 7 * 24 * time.Hour
)

// Config is what a Storage works with. Endpoint, Bucket, Region and the keys are
// required.
type Config struct {
	// Endpoint is the address of the storage, such as "https://s3.example", and
	// PublicEndpoint the one in the links, if clients reach it at another.
	Endpoint, PublicEndpoint string
	Bucket, Region           string
	// Prefix is what all names begin with, such as "replicator/fort-1". It can be empty.
	Prefix string
	// PathStyle has the bucket in the path of an address, not in the host name.
	PathStyle bool

	AccessKeyID, SecretAccessKey string

	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Storage is the bucket.
type Storage struct {
	c      *client
	public url.URL // of the bucket, for the links
	bucket string
	prefix string
	now    func() time.Time
	// copySize is copySize, but for tests.
	copySize int64
}

var (
	_ domain.ArtifactStoragePort  = (*Storage)(nil)
	_ domain.ArtifactObjectReader = (*Storage)(nil)
)

var (
	bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// Nothing in a name needs escaping, so an address reads the same everywhere.
	prefixPattern = regexp.MustCompile(`^([A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*)?$`)
	regionPattern = regexp.MustCompile(`^[a-z0-9-]+$`)
	// versionPattern is what a version looks like. It becomes an object's name.
	versionPattern = regexp.MustCompile(`^ver_[0-9a-f-]{36}$`)
)

// New checks the configuration. It does not ask the storage for anything yet. It fails
// with domain.ErrInvalidInput, and no error has a key in it.
func New(cfg Config) (*Storage, error) {
	prefix := strings.Trim(cfg.Prefix, "/")
	switch {
	case !bucketPattern.MatchString(cfg.Bucket):
		return nil, domain.Invalidf("the bucket is not the name of one")
	case !prefixPattern.MatchString(prefix):
		return nil, domain.Invalidf("the prefix may have letters, digits, \".\", \"_\" and \"-\", and \"/\" between names that do not begin with a \".\"")
	case !regionPattern.MatchString(cfg.Region):
		return nil, domain.Invalidf("the region is not the name of one")
	case cfg.AccessKeyID == "" || cfg.SecretAccessKey == "":
		return nil, domain.Invalidf("the storage needs an access key ID and a secret access key")
	}
	if cfg.PublicEndpoint == "" {
		cfg.PublicEndpoint = cfg.Endpoint
	}
	base, err := bucketURL(cfg.Endpoint, cfg)
	if err != nil {
		return nil, err
	}
	public, err := bucketURL(cfg.PublicEndpoint, cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if prefix != "" {
		prefix += "/"
	}
	s := signer{keyID: cfg.AccessKeyID, secret: cfg.SecretAccessKey, region: cfg.Region}
	return &Storage{c: newClient(base, s, cfg.Now), public: public, bucket: cfg.Bucket, prefix: prefix, now: cfg.Now, copySize: copySize}, nil
}

// bucketURL is the address of the bucket at an endpoint.
func bucketURL(endpoint string, cfg Config) (url.URL, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return url.URL{}, domain.Invalidf("the endpoint must be http:// or https:// and a host, without a path")
	}
	host := strings.ToLower(u.Host)
	// A browser leaves the standard port out of the Host header, which is signed.
	if p := u.Port(); u.Scheme == "http" && p == "80" || u.Scheme == "https" && p == "443" {
		host = strings.TrimSuffix(host, ":"+p)
	}
	out := url.URL{Scheme: u.Scheme, Host: host, Path: "/" + cfg.Bucket}
	if !cfg.PathStyle {
		out.Host, out.Path = cfg.Bucket+"."+host, ""
	}
	return out, nil
}

// key is the name of an object.
func (s *Storage) key(area, version string) (string, error) {
	if !slices.Contains(domain.ArtifactAreas, area) || !versionPattern.MatchString(version) {
		return "", fmt.Errorf("artifact storage: no such place: %q, %q", area, version)
	}
	return s.prefix + area + "/" + version, nil
}

// staged is an upload in staging/, where it is until it is committed: so an object
// that no record knows is never among the others.
type staged struct {
	s          *Storage
	ctx        context.Context // of the upload: ReadAt and Discard get none
	key, final string
	version    string
	sum        hash.Hash
	size       int64
	done       bool

	// head is the beginning of the file, and block what ReadAt read last, from the
	// byte blockAt on.
	head, block   []byte
	blockAt, read int64
}

// Stage sends r on to staging/, and keeps no more than two parts of it in memory.
func (s *Storage) Stage(ctx context.Context, area string, r io.Reader, maxBytes int64) (domain.StagedObject, error) {
	version := "ver_" + uuid.NewString()
	final, err := s.key(area, version)
	if err != nil {
		return nil, err
	}
	o := &staged{s: s, ctx: ctx, key: s.prefix + stagingArea + "/" + version, final: final, version: version, sum: sha256.New()}
	if maxBytes > 0 {
		r = io.LimitReader(r, maxBytes+1)
	}
	if err := o.receive(ctx, r, maxBytes); err != nil {
		o.discard(ctx)
		return nil, fmt.Errorf("artifact storage: receiving a file: %w", err)
	}
	return o, nil
}

// receive stores r. A file of one part is sent in one request.
func (o *staged) receive(ctx context.Context, r io.Reader, maxBytes int64) (err error) {
	var upload *multipart
	defer func(ctx context.Context) {
		if err != nil && upload != nil {
			upload.abort(ctx)
		}
	}(ctx)
	// next reads the next part into b. last is that nothing comes after it.
	next := func(b []byte) (part []byte, last bool, err error) {
		n, err := io.ReadFull(r, b)
		if last = errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF); last {
			err = nil
		}
		o.size += int64(n)
		_, _ = o.sum.Write(b[:n]) // it never fails
		if err == nil && maxBytes > 0 && o.size > maxBytes {
			err = domain.ErrTooLarge
		}
		return b[:n], last, err
	}
	var last bool
	if o.head, last, err = next(make([]byte, partSize)); err != nil {
		return err
	}
	if last {
		if o.size == 0 {
			return nil // it is refused, so there is nothing to store
		}
		return o.s.c.put(ctx, o.key, o.head)
	}
	if upload, err = o.s.c.multipart(ctx, o.key); err != nil {
		return err
	}
	if err = upload.add(ctx, o.head, nil); err != nil {
		return err
	}
	buf := make([]byte, partSize)
	for !last {
		var p []byte
		if p, last, err = next(buf); err != nil {
			return err
		}
		if len(p) == 0 {
			break
		}
		if err = upload.add(ctx, p, nil); err != nil {
			return err
		}
	}
	return upload.complete(ctx)
}

func (o *staged) Version() string { return o.version }
func (o *staged) SHA256() string  { return hex.EncodeToString(o.sum.Sum(nil)) }
func (o *staged) Size() int64     { return o.size }

// ReadAt reads the beginning of the file from memory and the rest from the bucket, a
// block at a time. It is for one reader at a time.
func (o *staged) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("artifact storage: reading before the beginning")
	}
	n := 0
	for n < len(p) {
		at := off + int64(n)
		switch {
		case at >= o.size:
			return n, io.EOF
		case at < int64(len(o.head)):
			n += copy(p[n:], o.head[at:])
			continue
		case at < o.blockAt || at >= o.blockAt+int64(len(o.block)):
			if err := o.load(at - at%blockSize); err != nil {
				return n, fmt.Errorf("artifact storage: %w", err)
			}
		}
		n += copy(p[n:], o.block[at-o.blockAt:])
	}
	return n, nil
}

func (o *staged) load(at int64) error {
	if o.read++; o.read > maxBlocks {
		return errors.New("the file is read in too many places")
	}
	b := make([]byte, min(blockSize, o.size-at))
	if err := o.s.c.readRange(o.ctx, o.key, b, at); err != nil {
		return err
	}
	o.block, o.blockAt = b, at
	return nil
}

// Commit copies the object to its place, within the storage.
func (o *staged) Commit(ctx context.Context) error {
	err := o.s.copy(ctx, o.key, o.final, o.size)
	o.discard(ctx)
	if err != nil {
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}

func (s *Storage) copy(ctx context.Context, from, to string, size int64) error {
	source := "/" + s.bucket + "/" + from
	if size <= s.copySize {
		_, _, err := s.c.call(ctx, http.MethodPut, to, nil, map[string]string{"X-Amz-Copy-Source": source}, nil)
		return err
	}
	m, err := s.c.multipart(ctx, to)
	if err != nil {
		return err
	}
	for at := int64(0); at < size && err == nil; at += s.copySize {
		err = m.add(ctx, nil, map[string]string{"X-Amz-Copy-Source": source, "X-Amz-Copy-Source-Range": byteRange(at, min(s.copySize, size-at))})
	}
	if err == nil {
		err = m.complete(ctx)
	}
	if err != nil {
		m.abort(ctx)
	}
	return err
}

// Discard removes what is in staging/. Clean does where this fails.
func (o *staged) Discard() { o.discard(o.ctx) }

func (o *staged) discard(ctx context.Context) {
	if o.done {
		return
	}
	o.done, o.head, o.block = true, nil, nil
	if o.size == 0 {
		return
	}
	ctx, cancel := cleanup(ctx)
	defer cancel()
	_ = o.s.c.remove(ctx, o.key)
}

// Clean removes the uploads that an earlier run left unfinished. Of one that was cut
// off between two parts the bucket's own rule for incomplete uploads has to.
func (s *Storage) Clean(ctx context.Context) error {
	q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + stagingArea + "/"}}
	for {
		page, _, err := s.c.call(ctx, http.MethodGet, "", q, nil, nil)
		if err != nil {
			return fmt.Errorf("artifact storage: unfinished uploads: %w", err)
		}
		for _, o := range page.Contents {
			name, ok := strings.CutPrefix(o.Key, s.prefix+stagingArea+"/")
			if !ok || !versionPattern.MatchString(name) || s.now().Sub(o.LastModified) < stagingAge {
				continue
			}
			if err := s.c.remove(ctx, o.Key); err != nil {
				return fmt.Errorf("artifact storage: unfinished uploads: %w", err)
			}
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return nil
		}
		q.Set("continuation-token", page.NextContinuationToken)
	}
}

// OpenObject opens an object, or fails with domain.ErrArtifactNotFound.
func (s *Storage) OpenObject(ctx context.Context, area, version string) (io.ReadCloser, error) {
	key, err := s.key(area, version)
	if err != nil {
		return nil, err
	}
	resp, err := s.c.send(ctx, http.MethodGet, key, nil, nil, nil)
	if missing(err) {
		return nil, domain.ErrArtifactNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("artifact storage: %w", err)
	}
	return resp.Body, nil
}

// Remove removes an object.
func (s *Storage) Remove(ctx context.Context, area, version string) error {
	key, err := s.key(area, version)
	if err != nil {
		return err
	}
	if err := s.c.remove(ctx, key); err != nil {
		return fmt.Errorf("artifact storage: %w", err)
	}
	return nil
}

// SignDownload returns the storage's own link for g. The signature covers the content
// type and the filename that the storage answers with. A link for one start has the name
// of its attempt there.
func (s *Storage) SignDownload(_ context.Context, g domain.DownloadGrant) (string, time.Time, error) {
	key, err := s.key(g.Artifact.Kind.Area(), g.Artifact.Version)
	if err != nil {
		return "", time.Time{}, err
	}
	filename := g.Artifact.Filename
	if g.AttemptID != "" {
		if !domain.CheckAttemptID(g.AttemptID) {
			return "", time.Time{}, domain.Invalidf("not the ID of an attempt")
		}
		filename = domain.AttemptFilename(g.AttemptID)
	}
	now := s.now().Truncate(time.Second)
	seconds := min(g.ExpiresAt.Unix()-now.Unix(), int64(maxLinkTTL/time.Second))
	if seconds < 1 {
		return "", time.Time{}, domain.Invalidf("a link that has ended already")
	}
	u := s.public
	u.Path += "/" + key
	link := s.c.signer.link(u, url.Values{
		"response-cache-control":       {"private, no-store"},
		"response-content-disposition": {mime.FormatMediaType(string(g.Disposition), map[string]string{"filename": filename})},
		"response-content-type":        {g.Artifact.ContentType},
	}, now, seconds)
	return link, time.Unix(now.Unix()+seconds, 0).UTC(), nil
}

// SafeInline: the only types that are shown in place are images and videos whose bytes
// were checked. The link fixes the type, with which no browser takes them for a page,
// and the storage's origin has nothing of the daemon's.
func (s *Storage) SafeInline() bool { return true }
