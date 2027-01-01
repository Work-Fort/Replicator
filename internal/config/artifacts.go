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

// ArtifactClient is a caller that may use the stored files only.
type ArtifactClient struct {
	Name                  string
	Token                 Secret
	Permissions, Printers []string
}

// ArtifactSettings is the configuration of the stored files.
type ArtifactSettings struct {
	// Dir is where they are.
	Dir string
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

// Artifacts reads the configuration of the stored files, with its defaults.
// It fails on a value that makes no sense, naming the key.
func Artifacts() (ArtifactSettings, error) {
	out := ArtifactSettings{
		Dir: K.String(KeyArtifactDir), URL: strings.TrimRight(K.String(KeyArtifactURL), "/"),
		Limits: map[domain.ArtifactKind]domain.ArtifactLimit{},
	}
	if out.Dir == "" {
		out.Dir = filepath.Join(StatePath(), "artifacts")
	}
	var err error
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
	out.MaxBytes = whole(KeyArtifactMaxSize, DefaultArtifactMaxMiB, 0, mib)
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
