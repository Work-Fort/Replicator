package domain

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Artifacts are the files Replicator stores: models, G-code, saved
// timelapses and stored snapshots. None of this reaches a printer, and a live
// camera frame is never an artifact.

// ArtifactKind is what a stored file is, by the word of its uploader. It
// decides where the file is kept and how long, never how safe its bytes are.
type ArtifactKind string

// The kinds, as the store keeps them.
const (
	ArtifactModelSTL  ArtifactKind = "model_stl"
	ArtifactModel3MF  ArtifactKind = "model_3mf"
	ArtifactModelSTEP ArtifactKind = "model_step"
	ArtifactGCode     ArtifactKind = "gcode"
	ArtifactTimelapse ArtifactKind = "timelapse"
	ArtifactSnapshot  ArtifactKind = "snapshot"
)

// Area is the part of the storage that files of this kind are kept in, or ""
// for a kind that is none. Timelapses and snapshots, which are bulky and can
// be limited (ArtifactLimit), are apart from the models and the G-code.
func (k ArtifactKind) Area() string {
	switch k {
	case ArtifactModelSTL, ArtifactModel3MF, ArtifactModelSTEP:
		return "models"
	case ArtifactGCode:
		return "gcode"
	case ArtifactTimelapse:
		return "timelapses"
	case ArtifactSnapshot:
		return "snapshots"
	}
	return ""
}

// ArtifactAreas are the areas of all kinds.
var ArtifactAreas = []string{"models", "gcode", "timelapses", "snapshots"}

// Artifact is one stored file.
type Artifact struct {
	// ID is "art_" and a UUID.
	ID string
	// PrinterID is the printer the file belongs to, "" for none.
	PrinterID string
	Kind      ArtifactKind
	// Filename is a plain base name, for people (CheckFilename).
	Filename string
	// ContentType is found out from the bytes, never taken from the upload.
	ContentType string
	SizeBytes   int64
	// SHA256 is the digest of the bytes in lower-case hex.
	SHA256 string
	// Version names the stored object. It always has the same bytes.
	Version string
	// CreatedBy is the subject of who stored it.
	CreatedBy string
	// CreatedAt is in whole microseconds, which every store keeps.
	CreatedAt time.Time
}

// CheckFilename fails with ErrBadRequest unless name is a plain base name of
// 1 to 255 bytes: no path, no control character.
func CheckFilename(name string) error {
	if name == "" || len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return r == '/' || r == '\\' || unicode.IsControl(r) }) {
		return BadRequestf("the filename must be a plain name of 1 to 255 bytes, without a path")
	}
	return nil
}

// ArtifactScope is the set of artifacts a permission covers, by the printer
// they belong to. The zero value covers none.
type ArtifactScope struct {
	// All covers every artifact.
	All bool
	// Unassigned covers the artifacts that belong to no printer.
	Unassigned bool
	// AllPrinters covers the artifacts of every printer, but not those that
	// belong to none.
	AllPrinters bool
	// Printers covers the artifacts of these printers.
	Printers []string
}

// Covers reports whether an artifact of printerID ("" for none) is in s.
func (s ArtifactScope) Covers(printerID string) bool {
	switch {
	case s.All:
		return true
	case printerID == "":
		return s.Unassigned
	case s.AllPrinters:
		return true
	}
	return slices.Contains(s.Printers, printerID)
}

// Permissions a caller can have besides the operator, who has them all. None
// gives access to a printer, its status, its camera or its controls.
const (
	PermArtifactsCreate = "replicator:artifacts:create"
	PermArtifactsRead   = "replicator:artifacts:read"
	PermArtifactsDelete = "replicator:artifacts:delete"
	// PermStorageTotals is to read how much Replicator stores in all, also of
	// what the caller cannot see.
	PermStorageTotals = "replicator:storage:read_totals"
	// PermStorageImpact is to learn what a cleanup would free, which can
	// depend on what the caller cannot see.
	PermStorageImpact = "replicator:storage:read_impact"
)

// ArtifactAuthorizer decides what a caller may do with artifacts.
type ArtifactAuthorizer interface {
	// MayCreateArtifacts is the permission to store a file at all. One for a
	// printer needs that printer in ArtifactStoreScope too.
	MayCreateArtifacts(ctx context.Context, c Caller) bool
	ArtifactStoreScope(ctx context.Context, c Caller) ArtifactScope
	ArtifactReadScope(ctx context.Context, c Caller) ArtifactScope
	ArtifactDeleteScope(ctx context.Context, c Caller) ArtifactScope
}

// StorageUsageAuthorizer decides what a caller may learn about the storage.
type StorageUsageAuthorizer interface {
	ArtifactAuthorizer
	// MayReadStorageTotals is PermStorageTotals.
	MayReadStorageTotals(ctx context.Context, c Caller) bool
	// MaySeeCleanupImpact is PermStorageImpact.
	MaySeeCleanupImpact(ctx context.Context, c Caller) bool
}

// ArtifactCursor is a place in the list of artifacts: just after the one it
// names.
type ArtifactCursor struct {
	CreatedAt time.Time
	ID        string
}

// ArtifactStore keeps the artifacts' records. A record is stored before its
// object and removed after it, so the storage never has an object that no
// record knows: AddArtifact, the object, PublishArtifact; then RetireArtifact,
// the object, ForgetArtifact. Only a published artifact can be read or listed.
type ArtifactStore interface {
	// AddArtifact records a, not published yet.
	AddArtifact(ctx context.Context, a *Artifact) error
	// PublishArtifact makes an added artifact readable. It fails with
	// ErrNotFound if there is none.
	PublishArtifact(ctx context.Context, id string) error
	// GetArtifact and GetArtifactVersion fail with ErrNotFound.
	GetArtifact(ctx context.Context, id string) (*Artifact, error)
	GetArtifactVersion(ctx context.Context, version string) (*Artifact, error)
	// ListArtifacts returns up to limit artifacts of the scope after the
	// cursor (nil: from the start), newest first, then by ID.
	ListArtifacts(ctx context.Context, scope ArtifactScope, after *ArtifactCursor, limit int) ([]*Artifact, error)
	// RetireArtifact unpublishes an artifact. It fails with ErrNotFound if it
	// is not published.
	RetireArtifact(ctx context.Context, id string) error
	// RetireExcessArtifacts retires the artifacts of a kind that l does not
	// let stay at the time now, the oldest first.
	RetireExcessArtifacts(ctx context.Context, kind ArtifactKind, l ArtifactLimit, now time.Time) error
	// RetireUnpublishedArtifacts retires those that were added and never
	// published. Only for the start of the daemon, when no upload runs.
	RetireUnpublishedArtifacts(ctx context.Context) error
	// RetiredArtifacts are up to limit artifacts whose object is to be removed.
	RetiredArtifacts(ctx context.Context, limit int) ([]*Artifact, error)
	// ForgetArtifact removes the record of a retired artifact.
	ForgetArtifact(ctx context.Context, id string) error
	// ArtifactUsage counts the bytes of all artifacts, all at one moment.
	ArtifactUsage(ctx context.Context) (*ArtifactUsage, error)
	// HasPrinter reports whether the store knows the printer. An artifact can
	// belong to no other.
	HasPrinter(ctx context.Context, printerID string) (bool, error)
}

// ArtifactBlobStore keeps the artifacts' bytes in the database, for the storage that has
// them there. A blob is added, gets its bytes in chunks one after the other, and is there
// once it is committed: no call holds more than one chunk, or the database for longer than
// that takes.
type ArtifactBlobStore interface {
	// AddArtifactBlob begins a blob at the time now.
	AddArtifactBlob(ctx context.Context, area, version string, now time.Time) error
	// AppendArtifactBlob stores the bytes of a blob from the byte at on. It fails if
	// there is no such blob.
	AppendArtifactBlob(ctx context.Context, version string, at int64, chunk []byte) error
	// CommitArtifactBlob makes an added blob readable. It fails with ErrNotFound if there
	// is none.
	CommitArtifactBlob(ctx context.Context, version string, size int64, sha256 string) error
	// ArtifactBlobSize is the length of a committed blob. It fails with ErrNotFound.
	ArtifactBlobSize(ctx context.Context, area, version string) (int64, error)
	// ArtifactBlobChunk returns the chunk of a blob that has the byte at, or the last one
	// before it, and where the chunk begins. The blob need not be committed. It fails with
	// ErrNotFound if there is none.
	ArtifactBlobChunk(ctx context.Context, version string, at int64) (chunk []byte, start int64, err error)
	// RemoveArtifactBlob removes a blob, committed or not. One that is not there is no
	// error.
	RemoveArtifactBlob(ctx context.Context, area, version string) error
	// RemoveUnfinishedArtifactBlobs removes those that were added before a time and never
	// committed.
	RemoveUnfinishedArtifactBlobs(ctx context.Context, before time.Time) error
	// ArtifactLinkKey returns the key the download links are signed with. The first time
	// that is fresh, which is kept.
	ArtifactLinkKey(ctx context.Context, fresh []byte) ([]byte, error)
}

// ArtifactUsage is what the artifacts take up. Every artifact has an object
// of its own, so each byte is counted once.
type ArtifactUsage struct {
	// Printers has the published artifacts by printer; PrinterID "" are those
	// that belong to none. A printer without artifacts is left out.
	Printers []PrinterArtifactUsage
	// RetiredBytes are those of the objects that are still to be removed.
	RetiredBytes int64
}

// PrinterArtifactUsage is what the artifacts of one printer take up.
type PrinterArtifactUsage struct {
	PrinterID, DisplayName string
	Bytes                  int64
}

// ArtifactLimit bounds the artifacts of one kind. 0 is no bound.
type ArtifactLimit struct {
	MaxAge   time.Duration
	MaxBytes int64
}

// StagedObject is an object on its way into the storage. It is there only
// once it is committed.
type StagedObject interface {
	io.ReaderAt
	Version() string
	SHA256() string
	Size() int64
	Commit(ctx context.Context) error
	// Discard drops it. After Commit it does nothing.
	Discard()
}

// Disposition is how a browser treats a download.
type Disposition string

// The dispositions.
const (
	Attachment Disposition = "attachment"
	Inline     Disposition = "inline"
)

// DownloadGrant is what a link gives: one version of one artifact, to GET,
// until ExpiresAt.
type DownloadGrant struct {
	Artifact    Artifact
	Disposition Disposition
	ExpiresAt   time.Time
	// Host is the host the caller reached Replicator at. A storage that has
	// an address of its own ignores it.
	Host string
	// AttemptID, if set, makes it the link for one start: it is good for that
	// attempt only, and the file has the attempt's name (AttemptFilename).
	AttemptID string
}

// ArtifactStoragePort keeps the artifacts' bytes, each version once and
// unchanged, and hands them out itself through signed links: they never pass
// through Replicator's API.
type ArtifactStoragePort interface {
	// Stage takes in the bytes of a new object for an area. It fails with
	// ErrTooLarge after maxBytes (0: no bound).
	Stage(ctx context.Context, area string, r io.Reader, maxBytes int64) (StagedObject, error)
	// Remove removes an object. One that is not there is no error.
	Remove(ctx context.Context, area, version string) error
	// SignDownload returns the link for g and when it ends, which can be
	// before g.ExpiresAt. The link is a secret: it is never logged, and no
	// error holds it.
	SignDownload(ctx context.Context, g DownloadGrant) (url string, expiresAt time.Time, err error)
	// SafeInline reports whether the storage sends every header that showing
	// a file in place needs. Without it all links are attachments.
	SafeInline() bool
}

var (
	// ErrArtifactNotFound: there is no such artifact, or the caller may not
	// read it. The two are never told apart.
	ErrArtifactNotFound = errors.New("artifact not found")
	// ErrBadRequest: the request breaks the contract of its route.
	ErrBadRequest = errors.New("bad request")
	// ErrTooLarge: the file is larger than the daemon takes.
	ErrTooLarge = errors.New("the file is too large")
)
