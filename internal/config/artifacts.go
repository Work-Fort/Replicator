package config

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultArtifactMaxMiB is the largest file that is stored when nothing else
// is configured.
const DefaultArtifactMaxMiB = 1024

// DefaultArtifactDBMaxMiB is that for the files in the database. They are in each of its
// backups, and in PostgreSQL's log of writes, too. More can be configured.
const DefaultArtifactDBMaxMiB = 256

// Where the stored files can be.
const (
	BackendFS = "fs" // a directory
	BackendS3 = "s3" // a bucket
	BackendDB = "db" // the daemon's database
)

// ArtifactClient is a caller that may use the stored files only.
type ArtifactClient struct {
	Name                  string
	Token                 Secret
	Permissions, Printers []string
}

// ArtifactSettings is the configuration of the stored files.
type ArtifactSettings struct {
	// Dir is where they are, "" with S3 or DB.
	Dir string
	// DB has them in the daemon's database.
	DB bool
	// S3 is the bucket they are in, if there is one.
	S3 S3Settings
	// URL is the listener's address for download links, "" for the host of the
	// request.
	URL string
	// LinkTTL is how long a link works; 0: service.DefaultLinkTTL.
	LinkTTL time.Duration
	// MaxBytes is the largest file; 0: any.
	MaxBytes int64
	// Limits bound the timelapses and the snapshots.
	Limits  map[domain.ArtifactKind]domain.ArtifactLimit
	Clients []ArtifactClient
}

// DefaultS3Region is the region where none is configured. The storages that have no
// regions take it, too.
const DefaultS3Region = "us-east-1"

// S3Settings is a bucket of an S3-compatible storage.
type S3Settings struct {
	Endpoint, PublicEndpoint     string
	Bucket, Region, Prefix       string
	PathStyle                    bool
	AccessKeyID, SecretAccessKey Secret
}

// Enabled reports whether there is a bucket.
func (s S3Settings) Enabled() bool { return s.Bucket != "" }

// s3Settings reads the configuration of the bucket.
func s3Settings() (S3Settings, error) {
	out := S3Settings{
		Endpoint: strings.TrimRight(K.String(KeyArtifactS3Endpoint), "/"), PublicEndpoint: strings.TrimRight(K.String(KeyArtifactS3PublicEndpoint), "/"),
		Bucket: K.String(KeyArtifactS3Bucket), Region: K.String(KeyArtifactS3Region), Prefix: K.String(KeyArtifactS3Prefix), PathStyle: true,
		AccessKeyID: NewSecret(K.String(KeyArtifactS3AccessKeyID)), SecretAccessKey: NewSecret(K.String(KeyArtifactS3SecretAccessKey)),
	}
	if !out.Enabled() {
		// Without this the files would go to the disk, and nobody would know.
		for _, key := range []string{KeyArtifactS3Endpoint, KeyArtifactS3PublicEndpoint, KeyArtifactS3Region, KeyArtifactS3Prefix, KeyArtifactS3PathStyle, KeyArtifactS3AccessKeyID, KeyArtifactS3SecretAccessKey} {
			if K.String(key) != "" {
				return S3Settings{}, fmt.Errorf("%s is not set, but %s is", KeyArtifactS3Bucket, key)
			}
		}
		return S3Settings{}, nil
	}
	for key, set := range map[string]bool{
		KeyArtifactS3Endpoint: out.Endpoint != "", KeyArtifactS3AccessKeyID: out.AccessKeyID.Set(), KeyArtifactS3SecretAccessKey: out.SecretAccessKey.Set(),
	} {
		if !set {
			return out, fmt.Errorf("%s is set, but %s is not", KeyArtifactS3Bucket, key)
		}
	}
	if out.Region == "" {
		out.Region = DefaultS3Region
	}
	if v := strings.TrimSpace(K.String(KeyArtifactS3PathStyle)); v != "" {
		var err error
		if out.PathStyle, err = strconv.ParseBool(v); err != nil {
			return out, fmt.Errorf("%s: %q is not true or false", KeyArtifactS3PathStyle, v)
		}
	}
	return out, nil
}

// Artifacts reads the configuration of the stored files, with its defaults.
// It fails on a value that makes no sense, naming the key.
func Artifacts() (ArtifactSettings, error) {
	out := ArtifactSettings{
		Dir: K.String(KeyArtifactDir), URL: strings.TrimRight(K.String(KeyArtifactURL), "/"),
		Limits: map[domain.ArtifactKind]domain.ArtifactLimit{},
	}
	var err error
	if out.S3, err = s3Settings(); err != nil {
		return out, err
	}
	backend, maxMiB := K.String(KeyArtifactBackend), int64(DefaultArtifactMaxMiB)
	if backend == "" {
		if backend = BackendFS; out.S3.Enabled() {
			backend = BackendS3
		}
	}
	switch {
	case backend != BackendFS && backend != BackendS3 && backend != BackendDB:
		return out, fmt.Errorf("%s: %q is not %s, %s or %s", KeyArtifactBackend, backend, BackendFS, BackendS3, BackendDB)
	case backend == BackendS3 && !out.S3.Enabled():
		return out, fmt.Errorf("%s is %s, but %s is not set", KeyArtifactBackend, backend, KeyArtifactS3Bucket)
	case backend != BackendS3 && out.S3.Enabled():
		return out, fmt.Errorf("%s is %s, but %s is set", KeyArtifactBackend, backend, KeyArtifactS3Bucket)
	case backend == BackendDB:
		out.DB, maxMiB = true, DefaultArtifactDBMaxMiB
	}
	if backend != BackendFS {
		out.Dir = ""
	} else if out.Dir == "" {
		out.Dir = filepath.Join(StatePath(), "artifacts")
	}
	// whole reads a whole number from least up, in units of unit.
	whole := func(key string, def, least, unit int64) int64 {
		if err != nil || !K.Exists(key) {
			return def * unit
		}
		n, perr := strconv.ParseInt(strings.TrimSpace(K.String(key)), 10, 64)
		if perr != nil || n < least || n > math.MaxInt64/unit {
			err = fmt.Errorf("%s: %q is not a whole number from %d up", key, K.String(key), least)
		}
		return n * unit
	}
	const mib, day = 1 << 20, int64(24 * time.Hour)
	out.LinkTTL = time.Duration(whole(KeyArtifactLinkTTL, 0, 1, int64(time.Second)))
	out.MaxBytes = whole(KeyArtifactMaxSize, maxMiB, 0, mib)
	for kind, keys := range map[domain.ArtifactKind][2]string{
		domain.ArtifactTimelapse: {KeyTimelapseMaxAge, KeyTimelapseMaxSize},
		domain.ArtifactSnapshot:  {KeySnapshotMaxAge, KeySnapshotMaxSize},
	} {
		l := domain.ArtifactLimit{MaxAge: time.Duration(whole(keys[0], 0, 0, day)), MaxBytes: whole(keys[1], 0, 0, mib)}
		if l != (domain.ArtifactLimit{}) {
			out.Limits[kind] = l
		}
	}
	for _, name := range K.MapKeys(KeyArtifactClients) {
		key := KeyArtifactClients + "." + name
		out.Clients = append(out.Clients, ArtifactClient{
			Name: name, Token: NewSecret(K.String(key + ".token")),
			Permissions: stringList(key + ".permissions"), Printers: stringList(key + ".printers"),
		})
	}
	return out, err
}

// NewArtifactID returns a new random artifact ID.
func NewArtifactID() string { return "art_" + uuid.NewString() }
