package httpapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The stored files, in the contract workfort.replicator.v1 (artifact.proto),
// and how much they take up, in workfort.common.v1 (storage_usage.proto).
// None of these routes answers with the bytes of a file, or reaches a printer.

// Artifacts is the daemon's artifacts as the API serves them. It decides what
// a caller may see and do.
type Artifacts interface {
	MaxBytes() int64
	CheckCreate(ctx context.Context, c domain.Caller) error
	Create(ctx context.Context, c domain.Caller, in service.NewArtifact) (*domain.Artifact, error)
	Get(ctx context.Context, c domain.Caller, id string) (*domain.Artifact, error)
	List(ctx context.Context, c domain.Caller, size int, token string) (service.ArtifactPage, error)
	Delete(ctx context.Context, c domain.Caller, id string) error
	Link(ctx context.Context, c domain.Caller, id string, disposition *string, host string) (*service.DownloadLink, error)
	Usage(ctx context.Context, c domain.Caller, q service.StorageUsageQuery) (*service.StorageUsage, error)
}

// ObjectsPath is where the daemon serves the storage's download links, beside
// the API (WithObjects).
const ObjectsPath = "/v1/artifact-objects/"

func isObjectsPath(p string) bool {
	return strings.HasPrefix(path.Clean("/"+p)+"/", ObjectsPath)
}

// WithObjects sends the requests for download links to the storage and all
// others to next. A link needs no token, so this goes around WithAccess; and
// around the mux, whose redirects would repeat the link.
func WithObjects(storage, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isObjectsPath(r.URL.Path) {
			storage.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logPath is a request's path for the log, without what a download link has.
func logPath(r *http.Request) string {
	if isObjectsPath(r.URL.Path) {
		return ObjectsPath + "[redacted]"
	}
	return r.URL.Path
}

// isArtifactPath reports whether p belongs to the routes of this file, which
// decide themselves what a caller may do.
func isArtifactPath(p string) bool {
	return path.Clean(p) == p && (p == "/v1/artifacts" || strings.HasPrefix(p, "/v1/artifacts/") || p == "/v1/storage/usage")
}

func registerArtifactRoutes(mux *http.ServeMux, artifacts Artifacts) {
	handle := func(pattern string, f func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			if err := f(w, r); err != nil {
				writeProblem(w, err)
			}
		})
	}
	handle("GET /v1/artifacts", func(w http.ResponseWriter, r *http.Request) error {
		size, err := pageSizeOf(r)
		if err != nil {
			return err
		}
		page, err := artifacts.List(r.Context(), callerOf(r.Context()), size, r.URL.Query().Get("page_token"))
		if err != nil {
			return err
		}
		out := &replicatorv1.ListArtifactsResponse{NextPageToken: page.NextToken}
		for _, a := range page.Artifacts {
			out.Artifacts = append(out.Artifacts, artifactToProto(a))
		}
		writeProto(w, http.StatusOK, out)
		return nil
	})
	handle("POST /v1/artifacts", func(w http.ResponseWriter, r *http.Request) error {
		a, err := receiveArtifact(w, r, artifacts)
		if err != nil {
			return err
		}
		writeProto(w, http.StatusCreated, &replicatorv1.ArtifactResponse{Artifact: artifactToProto(a)})
		return nil
	})
	handle("GET /v1/artifacts/{artifact_id}", func(w http.ResponseWriter, r *http.Request) error {
		a, err := artifacts.Get(r.Context(), callerOf(r.Context()), r.PathValue("artifact_id"))
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, &replicatorv1.ArtifactResponse{Artifact: artifactToProto(a)})
		return nil
	})
	handle("DELETE /v1/artifacts/{artifact_id}", func(w http.ResponseWriter, r *http.Request) error {
		if err := artifacts.Delete(r.Context(), callerOf(r.Context()), r.PathValue("artifact_id")); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	handle("POST /v1/artifacts/{artifact_id}/download-link", func(w http.ResponseWriter, r *http.Request) error {
		id, c := r.PathValue("artifact_id"), callerOf(r.Context())
		// Before the body is judged: whoever may not read the artifact learns
		// nothing from what is wrong with the request.
		if _, err := artifacts.Get(r.Context(), c, id); err != nil {
			return err
		}
		in := &replicatorv1.CreateDownloadLinkRequest{}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err == nil && len(body) > 0 {
			err = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(body, in)
		}
		if err != nil {
			return domain.BadRequestf("the body is not a CreateDownloadLinkRequest")
		}
		if in.GetArtifactId() != "" && in.GetArtifactId() != id {
			return domain.BadRequestf("artifact_id is not the one in the path")
		}
		l, err := artifacts.Link(r.Context(), c, id, in.Disposition, r.Host)
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, &replicatorv1.DownloadLinkResponse{
			Url: l.URL, ExpiresAt: timestamppb.New(l.ExpiresAt), Sha256: l.Artifact.SHA256, Version: l.Artifact.Version,
			SizeBytes: l.Artifact.SizeBytes, ContentType: l.Artifact.ContentType,
		})
		return nil
	})
	handle("GET /v1/storage/usage", func(w http.ResponseWriter, r *http.Request) error {
		size, err := pageSizeOf(r)
		if err != nil {
			return err
		}
		q := r.URL.Query()
		u, err := artifacts.Usage(r.Context(), callerOf(r.Context()), service.StorageUsageQuery{
			BucketKind: q.Get("bucket_kind"), PageSize: size, PageToken: q.Get("page_token"),
		})
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, usageToProto(u))
		return nil
	})
}

// pageSizeOf reads the page_size of a list. It fails with domain.ErrBadPage.
func pageSizeOf(r *http.Request) (int, error) {
	s := r.URL.Query().Get("page_size")
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return 0, domain.ErrBadPage
	}
	return int(n), nil
}

// receiveArtifact reads an upload part by part and stores its file. The parts
// are exactly those of the contract: a kind, at most one printer_id, and the
// file at the end.
func receiveArtifact(w http.ResponseWriter, r *http.Request, artifacts Artifacts) (*domain.Artifact, error) {
	ctx, c := r.Context(), callerOf(r.Context())
	if err := artifacts.CheckCreate(ctx, c); err != nil {
		return nil, err
	}
	// A large file takes longer than the server's timeouts.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	if limit := artifacts.MaxBytes(); limit > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10) // the file and the rest of the form
	}
	form, err := r.MultipartReader()
	if err != nil {
		return nil, domain.BadRequestf("the body is not multipart/form-data")
	}
	text := map[string]string{}
	for {
		p, err := form.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, domain.BadRequestf("the upload has no file")
		}
		if err != nil {
			return nil, uploadError(err)
		}
		name := p.FormName()
		switch name {
		case "kind", "printer_id":
			value, err := io.ReadAll(io.LimitReader(p, 257))
			if err != nil {
				return nil, uploadError(err)
			}
			if _, twice := text[name]; twice || len(value) == 0 || len(value) > 256 {
				return nil, domain.BadRequestf("%s is empty, too long or there twice", name)
			}
			text[name] = string(value)
		case "file":
			kind, ok := kindsFromProto[replicatorv1.ArtifactKind(replicatorv1.ArtifactKind_value[text["kind"]])]
			if !ok {
				return nil, domain.BadRequestf("the upload needs a kind before the file, by its full name")
			}
			return artifacts.Create(ctx, c, service.NewArtifact{
				Kind: kind, PrinterID: text["printer_id"], Filename: rawFilename(p), Body: uploadReader{p},
				Finish: func() error {
					if _, err := form.NextPart(); !errors.Is(err, io.EOF) {
						if err != nil {
							return uploadError(err)
						}
						return domain.BadRequestf("the file must be the last part, and the only file")
					}
					return nil
				},
			})
		default:
			return nil, domain.BadRequestf("the upload has a part that is not kind, printer_id or file")
		}
	}
}

// rawFilename is the filename as it was sent. Part.FileName would make a base
// name of a path, which is to be refused.
func rawFilename(p *multipart.Part) string {
	_, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// uploadReader makes the errors of reading an upload the client's.
type uploadReader struct{ r io.Reader }

func (u uploadReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = uploadError(err)
	}
	return n, err
}

func uploadError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return domain.ErrTooLarge
	}
	return &domain.Error{Kind: domain.ErrBadRequest, Msg: "the upload is broken or was cut off", Cause: err}
}

var kindsFromProto = map[replicatorv1.ArtifactKind]domain.ArtifactKind{
	replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_STL:  domain.ArtifactModelSTL,
	replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_3MF:  domain.ArtifactModel3MF,
	replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_STEP: domain.ArtifactModelSTEP,
	replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE:      domain.ArtifactGCode,
	replicatorv1.ArtifactKind_ARTIFACT_KIND_TIMELAPSE:  domain.ArtifactTimelapse,
	replicatorv1.ArtifactKind_ARTIFACT_KIND_SNAPSHOT:   domain.ArtifactSnapshot,
}

func artifactToProto(a *domain.Artifact) *replicatorv1.Artifact {
	out := &replicatorv1.Artifact{
		ArtifactId: a.ID, Filename: a.Filename, ContentType: a.ContentType, SizeBytes: a.SizeBytes, Sha256: a.SHA256,
		Version: a.Version, CreatedBy: a.CreatedBy, CreatedAt: timestamppb.New(a.CreatedAt),
	}
	for k, v := range kindsFromProto {
		if v == a.Kind {
			out.Kind = k
		}
	}
	if a.PrinterID != "" {
		out.PrinterId = &a.PrinterID
	}
	return out
}

func usageToProto(u *service.StorageUsage) *commonv1.StorageUsage {
	out := &commonv1.StorageUsage{
		Service: "replicator", AsOf: timestamppb.New(u.AsOf), FortTotalsWithheld: u.Totals == nil,
		VisibleLiveBytes: &u.VisibleBytes, NextPageToken: u.NextToken,
	}
	if t := u.Totals; t != nil {
		// Backups are made outside the daemon: their size is not known here.
		out.FortTotals = &commonv1.StorageTotals{
			LiveBytes: &t.LiveBytes, EstimatedReclaimableBytes: &t.ReclaimableBytes, PendingGcBytes: &t.PendingBytes,
		}
	}
	for _, b := range u.Buckets {
		out.Buckets = append(out.Buckets, &commonv1.StorageBucket{
			Kind: b.Kind, Id: b.ID, Name: b.Name, LiveBytes: &b.Bytes, EstimatedReclaimableBytes: b.ReclaimableBytes,
		})
	}
	return out
}
