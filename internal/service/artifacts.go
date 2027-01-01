package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Defaults of the artifacts.
const (
	// DefaultLinkTTL is how long a download link works.
	DefaultLinkTTL = 5 * time.Minute
	// artifactSweep is how often old files are looked for.
	artifactSweep = 10 * time.Minute
)

// inlineTypes are the media a link may show in place: they cannot run
// anything.
var inlineTypes = []string{"image/jpeg", "image/png", "video/mp4"}

// ArtifactConfig is what an ArtifactService works with. Store, Storage, Auth
// and NewID are required.
type ArtifactConfig struct {
	Store   domain.ArtifactStore
	Storage domain.ArtifactStoragePort
	Auth    domain.StorageUsageAuthorizer
	// NewID gives a new artifact's ID.
	NewID func() string
	// MaxBytes is the largest file that is taken. 0: any.
	MaxBytes int64
	// Limits bound the files of a kind; the oldest go first.
	Limits map[domain.ArtifactKind]domain.ArtifactLimit
	// LinkTTL is how long a link works (default DefaultLinkTTL).
	LinkTTL time.Duration
	Logger  *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// ArtifactService stores files, says who may see them, and gives out links to
// them. It holds no port to a printer.
type ArtifactService struct {
	cfg    ArtifactConfig
	list   pageTokens
	usage  pageTokens
	sweeps sync.Mutex // one sweep at a time
}

// NewArtifactService returns the service. Run starts its cleanup.
func NewArtifactService(cfg ArtifactConfig) *ArtifactService {
	if cfg.LinkTTL <= 0 {
		cfg.LinkTTL = DefaultLinkTTL
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &ArtifactService{cfg: cfg, list: newPageTokens(), usage: newPageTokens()}
}

// MaxBytes is the largest file that is taken, 0 for any.
func (s *ArtifactService) MaxBytes() int64 { return s.cfg.MaxBytes }

// CheckCreate fails with domain.ErrAccessDenied unless c may store files at
// all. It is asked before the upload is looked at.
func (s *ArtifactService) CheckCreate(ctx context.Context, c domain.Caller) error {
	if !s.cfg.Auth.MayCreateArtifacts(ctx, c) {
		return domain.ErrAccessDenied
	}
	return nil
}

// NewArtifact is an upload.
type NewArtifact struct {
	Kind      domain.ArtifactKind
	PrinterID string // "" for none
	Filename  string
	// Body is the file.
	Body io.Reader
	// Finish, if set, is called after Body was read to its end. If it fails,
	// nothing is stored.
	Finish func() error
}

// Create stores a file. It fails with domain.ErrAccessDenied, with
// domain.ErrPrinterNotFound for a printer that c may not store files for or
// that does not exist, with domain.ErrBadRequest and with domain.ErrTooLarge.
// Whatever it fails with, nothing is stored.
func (s *ArtifactService) Create(ctx context.Context, c domain.Caller, in NewArtifact) (*domain.Artifact, error) {
	if err := s.CheckCreate(ctx, c); err != nil {
		return nil, err
	}
	if in.Kind.Area() == "" {
		return nil, domain.BadRequestf("unknown kind")
	}
	if err := domain.CheckFilename(in.Filename); err != nil {
		return nil, err
	}
	if in.PrinterID != "" {
		known, err := s.cfg.Store.HasPrinter(ctx, in.PrinterID)
		if err != nil {
			return nil, err
		}
		if !known || domain.CheckPrinterID(in.PrinterID) != nil || !s.cfg.Auth.ArtifactStoreScope(ctx, c).Covers(in.PrinterID) {
			return nil, domain.ErrPrinterNotFound
		}
	}
	// A file that is larger than all files of its kind together may be would
	// be removed at once.
	maxBytes := s.cfg.MaxBytes
	if l := s.cfg.Limits[in.Kind].MaxBytes; l > 0 && (maxBytes == 0 || l < maxBytes) {
		maxBytes = l
	}
	obj, err := s.cfg.Storage.Stage(ctx, in.Kind.Area(), in.Body, maxBytes)
	if err != nil {
		return nil, err
	}
	defer obj.Discard()
	if obj.Size() == 0 {
		return nil, domain.BadRequestf("the file is empty")
	}
	if in.Finish != nil {
		if err := in.Finish(); err != nil {
			return nil, err
		}
	}
	a := &domain.Artifact{
		ID: s.cfg.NewID(), PrinterID: in.PrinterID, Kind: in.Kind, Filename: in.Filename,
		ContentType: detectContentType(obj, obj.Size()), SizeBytes: obj.Size(), SHA256: obj.SHA256(), Version: obj.Version(),
		CreatedBy: c.Subject, CreatedAt: s.cfg.Now().UTC().Truncate(time.Microsecond),
	}
	if err := s.cfg.Store.AddArtifact(ctx, a); err != nil {
		return nil, err
	}
	err = obj.Commit(ctx)
	if err == nil {
		err = s.cfg.Store.PublishArtifact(ctx, a.ID)
	}
	if err != nil {
		// The next start removes the record, and the object if it is there.
		return nil, fmt.Errorf("storing artifact %s: %w", a.ID, err)
	}
	if _, limited := s.cfg.Limits[a.Kind]; limited {
		// The file is stored, also when the caller has gone or this fails.
		if err := s.Sweep(context.WithoutCancel(ctx)); err != nil {
			s.cfg.Logger.Warn("removing old artifacts failed, to be tried again", "error", err)
		}
	}
	return a, nil
}

// Get returns an artifact. It fails with domain.ErrArtifactNotFound, whether
// there is none or c may not read it.
func (s *ArtifactService) Get(ctx context.Context, c domain.Caller, id string) (*domain.Artifact, error) {
	scope := s.cfg.Auth.ArtifactReadScope(ctx, c)
	a, err := s.cfg.Store.GetArtifact(ctx, id)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return nil, domain.ErrArtifactNotFound
	case err != nil:
		return nil, err
	case !scope.Covers(a.PrinterID):
		return nil, domain.ErrArtifactNotFound
	}
	return a, nil
}

// ArtifactPage is one page of the list.
type ArtifactPage struct {
	Artifacts []*domain.Artifact
	// NextToken asks for the next page. Empty on the last.
	NextToken string
}

// List returns a page of the artifacts c may read, newest first. The others
// are left out before the pages are made. It fails with domain.ErrBadPage.
func (s *ArtifactService) List(ctx context.Context, c domain.Caller, size int, token string) (ArtifactPage, error) {
	size, err := pageSize(size)
	if err != nil {
		return ArtifactPage{}, err
	}
	var after *domain.ArtifactCursor
	if token != "" {
		cursor, ok := s.list.open(c, token)
		at, id, _ := strings.Cut(cursor, " ")
		us, err := strconv.ParseInt(at, 10, 64)
		if !ok || err != nil {
			return ArtifactPage{}, domain.ErrBadPage
		}
		after = &domain.ArtifactCursor{CreatedAt: time.UnixMicro(us), ID: id}
	}
	list, err := s.cfg.Store.ListArtifacts(ctx, s.cfg.Auth.ArtifactReadScope(ctx, c), after, size+1)
	if err != nil {
		return ArtifactPage{}, err
	}
	page := ArtifactPage{Artifacts: list}
	if len(list) > size {
		page.Artifacts = list[:size]
		last := list[size-1]
		page.NextToken = s.list.seal(c, strconv.FormatInt(last.CreatedAt.UnixMicro(), 10)+" "+last.ID)
	}
	return page, nil
}

// Delete removes an artifact. It fails with domain.ErrArtifactNotFound as Get
// does, and with domain.ErrAccessDenied if c may read it but not delete it.
func (s *ArtifactService) Delete(ctx context.Context, c domain.Caller, id string) error {
	a, err := s.Get(ctx, c, id)
	if err != nil {
		return err
	}
	if !s.cfg.Auth.ArtifactDeleteScope(ctx, c).Covers(a.PrinterID) {
		return domain.ErrAccessDenied
	}
	err = s.cfg.Store.RetireArtifact(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrArtifactNotFound // somebody else was faster
	}
	if err != nil {
		return err
	}
	// From here on it is gone for every client; the bytes follow, now or with
	// the next sweep.
	if err := s.collect(context.WithoutCancel(ctx), a); err != nil {
		s.cfg.Logger.Warn("removing a deleted artifact's file failed, to be tried again", "artifact_id", id, "error", err)
	}
	return nil
}

// DownloadLink is a signed link to one version of an artifact. All of URL is
// a secret.
type DownloadLink struct {
	URL       string
	ExpiresAt time.Time
	Artifact  domain.Artifact
}

// Link gives out a link, new each time: the access is checked for each, so
// asking again is how a link is refreshed. disposition nil means attachment,
// and host is where the caller reached the daemon. It fails with
// domain.ErrArtifactNotFound as Get does, and only then with
// domain.ErrBadRequest, before anything is signed.
func (s *ArtifactService) Link(ctx context.Context, c domain.Caller, id string, disposition *string, host string) (*DownloadLink, error) {
	a, err := s.Get(ctx, c, id)
	if err != nil {
		return nil, err
	}
	d := domain.Attachment
	if disposition != nil {
		d = domain.Disposition(*disposition)
	}
	switch d {
	case domain.Attachment:
	case domain.Inline:
		if !slices.Contains(inlineTypes, a.ContentType) || !s.cfg.Storage.SafeInline() {
			return nil, domain.BadRequestf("this file can only be downloaded as an attachment")
		}
	default:
		return nil, domain.BadRequestf("the disposition must be inline or attachment")
	}
	// Whole seconds, and never less than was asked for.
	expires := s.cfg.Now().UTC().Add(s.cfg.LinkTTL + time.Second - 1).Truncate(time.Second)
	url, expires, err := s.cfg.Storage.SignDownload(ctx, domain.DownloadGrant{Artifact: *a, Disposition: d, ExpiresAt: expires, Host: host})
	if err != nil {
		return nil, err
	}
	return &DownloadLink{URL: url, ExpiresAt: expires, Artifact: *a}, nil
}

// Recover cleans up after an earlier run. It is called once, before the
// first upload.
func (s *ArtifactService) Recover(ctx context.Context) error {
	return errors.Join(s.cfg.Store.RetireUnpublishedArtifacts(ctx), s.Sweep(ctx))
}

// Run removes old files from time to time, until ctx is done.
func (s *ArtifactService) Run(ctx context.Context) {
	tick := time.NewTicker(artifactSweep)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
				s.cfg.Logger.Warn("removing old artifacts failed, to be tried again", "error", err)
			}
		}
	}
}

// Sweep removes the files that the limits do not let stay, and those whose
// removal failed before.
func (s *ArtifactService) Sweep(ctx context.Context) error {
	s.sweeps.Lock()
	defer s.sweeps.Unlock()
	for kind, limit := range s.cfg.Limits {
		if err := s.cfg.Store.RetireExcessArtifacts(ctx, kind, limit, s.cfg.Now()); err != nil {
			return err
		}
	}
	const batch = 100
	for {
		retired, err := s.cfg.Store.RetiredArtifacts(ctx, batch)
		if err != nil {
			return err
		}
		for _, a := range retired {
			if err := s.collect(ctx, a); err != nil {
				return err
			}
		}
		if len(retired) < batch {
			return nil
		}
	}
}

// collect removes a retired artifact's object, and then its record.
func (s *ArtifactService) collect(ctx context.Context, a *domain.Artifact) error {
	if err := s.cfg.Storage.Remove(ctx, a.Kind.Area(), a.Version); err != nil {
		return err
	}
	if err := s.cfg.Store.ForgetArtifact(ctx, a.ID); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	return nil
}
