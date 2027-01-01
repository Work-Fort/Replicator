package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The print queue, in the contract workfort.replicator.v1 (queue.proto).

// PrintQueue is the daemon's print queues as the API serves them. It decides
// what a caller may do, and asks for the body of a request only once the
// caller has access.
type PrintQueue interface {
	List(ctx context.Context, c domain.Caller, printerID string, size func() (int, error), token string) (service.JobPage, error)
	Get(ctx context.Context, c domain.Caller, id string) (*service.JobView, error)
	Enqueue(ctx context.Context, c domain.Caller, printerID string, read func() (service.NewJob, error)) (*service.JobView, error)
	Reorder(ctx context.Context, c domain.Caller, printerID string, read func() (service.NewOrder, error)) (service.JobPage, error)
	Challenge(ctx context.Context, c domain.Caller, jobID string, read func() error) (*service.Challenge, error)
	ConfirmStart(ctx context.Context, c domain.Caller, jobID string, read func() (service.Confirmation, error)) (*service.JobView, error)
	Reconcile(ctx context.Context, c domain.Caller, jobID string, read func() (service.Reconciliation, error)) (*service.JobView, error)
	Pause(ctx context.Context, c domain.Caller, jobID string, read func() error) (*service.JobView, error)
	Cancel(ctx context.Context, c domain.Caller, jobID string, read func() error) (*service.JobView, error)
	Resume(ctx context.Context, c domain.Caller, jobID string, read func() (service.Resume, error)) (*service.JobView, error)
	EmergencyStop(ctx context.Context, c domain.Caller, printerID string, read func() error) error
}

// maxQueueBody is the largest body of a queue request.
const maxQueueBody = 256 << 10

// queueRoutes are the routes of this file, as patterns of path.Match.
var queueRoutes = map[string][]string{
	http.MethodGet: {"/v1/printers/*/jobs", "/v1/jobs/*"},
	http.MethodPost: {
		"/v1/printers/*/jobs", "/v1/printers/*/queue/reorder", "/v1/printers/*/emergency-stop",
		"/v1/jobs/*/confirmation-challenge", "/v1/jobs/*/confirm-start", "/v1/jobs/*/reconcile-dispatch",
		"/v1/jobs/*/pause", "/v1/jobs/*/cancel", "/v1/jobs/*/resume",
	},
}

// isQueueRoute reports whether the request is for a route of this file, which
// decides itself what a caller may do.
func isQueueRoute(method, p string) bool {
	if path.Clean(p) != p {
		return false
	}
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, pattern := range queueRoutes[method] {
		if ok, _ := path.Match(pattern, p); ok {
			return true
		}
	}
	return false
}

func registerQueueRoutes(mux *http.ServeMux, queue PrintQueue) {
	handle := func(pattern string, f func(w http.ResponseWriter, r *http.Request, c domain.Caller) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			noStore(w)
			if err := f(w, r, callerOf(r.Context())); err != nil {
				writeQueueProblem(w, err)
			}
		})
	}
	job := func(w http.ResponseWriter, code int, j *service.JobView, err error) error {
		if err == nil {
			writeProto(w, code, &replicatorv1.PrintJobResponse{Job: jobToProto(j)})
		}
		return err
	}
	page := func(w http.ResponseWriter, p service.JobPage, err error) error {
		if err != nil {
			return err
		}
		out := &replicatorv1.ListJobsResponse{NextPageToken: p.NextToken}
		for i := range p.Jobs {
			out.Jobs = append(out.Jobs, jobToProto(&p.Jobs[i]))
		}
		writeProto(w, http.StatusOK, out)
		return nil
	}

	handle("GET /v1/printers/{printer_id}/jobs", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		p, err := queue.List(r.Context(), c, r.PathValue("printer_id"), func() (int, error) { return pageSizeOf(r) }, r.URL.Query().Get("page_token"))
		return page(w, p, err)
	})
	handle("GET /v1/jobs/{job_id}", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		j, err := queue.Get(r.Context(), c, r.PathValue("job_id"))
		return job(w, http.StatusOK, j, err)
	})
	handle("POST /v1/printers/{printer_id}/jobs", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("printer_id")
		j, err := queue.Enqueue(r.Context(), c, id, func() (service.NewJob, error) {
			in := &replicatorv1.EnqueueJobRequest{}
			if err := readStrict(w, r, in, "printer_id", id, in.GetPrinterId); err != nil {
				return service.NewJob{}, err
			}
			return service.NewJob{
				SourceArtifactID: in.SourceArtifactId, PrintableArtifactID: in.GetPrintableArtifactId(), Options: optionsFromProto(in.GetOptions()),
			}, nil
		})
		return job(w, http.StatusCreated, j, err)
	})
	handle("POST /v1/printers/{printer_id}/queue/reorder", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("printer_id")
		p, err := queue.Reorder(r.Context(), c, id, func() (service.NewOrder, error) {
			in := &replicatorv1.ReorderQueueRequest{}
			err := readStrict(w, r, in, "printer_id", id, in.GetPrinterId)
			return service.NewOrder{ExpectedVersion: in.GetExpectedQueueVersion(), JobIDs: in.GetJobIds()}, err
		})
		return page(w, p, err)
	})
	handle("POST /v1/jobs/{job_id}/confirmation-challenge", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("job_id")
		ch, err := queue.Challenge(r.Context(), c, id, func() error {
			in := &replicatorv1.CreateConfirmationChallengeRequest{}
			return readStrict(w, r, in, "job_id", id, in.GetJobId)
		})
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, &replicatorv1.ConfirmationChallengeResponse{Challenge: &replicatorv1.ConfirmationChallenge{
			ConfirmationToken: ch.Token, PrinterId: ch.PrinterID, JobId: ch.JobID, QueueVersion: ch.QueueVersion,
			ConnectionGeneration: ch.ConnectionGeneration, PrintableSha256: ch.PrintableSHA256, OptionsHash: ch.OptionsHash,
			BoundHumanIssuer: ch.HumanIssuer, BoundHumanSubject: ch.HumanSubject, ExpiresAt: timestamppb.New(ch.ExpiresAt),
		}})
		return nil
	})
	handle("POST /v1/jobs/{job_id}/confirm-start", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("job_id")
		j, err := queue.ConfirmStart(r.Context(), c, id, func() (service.Confirmation, error) {
			in := &replicatorv1.ConfirmStartRequest{}
			err := readStrict(w, r, in, "job_id", id, in.GetJobId)
			return service.Confirmation{
				Token: in.GetConfirmationToken(), BedClear: in.GetBedClearConfirmed(), ExpectedVersion: in.GetExpectedQueueVersion(),
				ExpectedConnection: in.GetExpectedConnectionGeneration(), ExpectedPrintableSHA256: in.GetExpectedPrintableSha256(),
				ExpectedOptionsHash: in.GetExpectedOptionsHash(),
			}, err
		})
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, &replicatorv1.ConfirmStartResponse{Job: jobToProto(j)})
		return nil
	})
	handle("POST /v1/jobs/{job_id}/reconcile-dispatch", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("job_id")
		j, err := queue.Reconcile(r.Context(), c, id, func() (service.Reconciliation, error) {
			in := &replicatorv1.ReconcileDispatchUnknownRequest{}
			out := service.Reconciliation{}
			if err := readStrict(w, r, in, "job_id", id, in.GetJobId); err != nil {
				return out, err
			}
			switch in.GetOutcome() {
			case replicatorv1.DispatchReconciliationOutcome_DISPATCH_RECONCILIATION_OUTCOME_RUNNING_ON_PRINTER:
				out.Running = true
			case replicatorv1.DispatchReconciliationOutcome_DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE:
			default:
				return out, domain.BadRequestf("outcome is missing or not known")
			}
			out.PrinterID, out.Note, out.ObservedUUID = in.GetPrinterId(), in.GetNote(), in.ObservedPrinterJobUuid
			return out, nil
		})
		if err != nil {
			return err
		}
		writeProto(w, http.StatusOK, &replicatorv1.ReconcileDispatchUnknownResponse{Job: jobToProto(j)})
		return nil
	})
	control := func(run func(ctx context.Context, c domain.Caller, jobID string, read func() error) (*service.JobView, error)) func(http.ResponseWriter, *http.Request, domain.Caller) error {
		return func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
			id := r.PathValue("job_id")
			j, err := run(r.Context(), c, id, func() error {
				in := &replicatorv1.JobControlRequest{}
				return readStrict(w, r, in, "job_id", id, in.GetJobId)
			})
			return job(w, http.StatusOK, j, err)
		}
	}
	handle("POST /v1/jobs/{job_id}/pause", control(queue.Pause))
	handle("POST /v1/jobs/{job_id}/cancel", control(queue.Cancel))
	handle("POST /v1/jobs/{job_id}/resume", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("job_id")
		j, err := queue.Resume(r.Context(), c, id, func() (service.Resume, error) {
			in := &replicatorv1.ResumeJobRequest{}
			err := readStrict(w, r, in, "job_id", id, in.GetJobId)
			return service.Resume{PauseGeneration: in.GetExpectedPauseGeneration(), ConnectionGeneration: in.GetExpectedConnectionGeneration()}, err
		})
		return job(w, http.StatusOK, j, err)
	})
	handle("POST /v1/printers/{printer_id}/emergency-stop", func(w http.ResponseWriter, r *http.Request, c domain.Caller) error {
		id := r.PathValue("printer_id")
		err := queue.EmergencyStop(r.Context(), c, id, func() error {
			in := &replicatorv1.EmergencyStopRequest{}
			return readStrict(w, r, in, "printer_id", id, in.GetPrinterId)
		})
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
		}
		return err
	})
}

// readStrict reads a body into in: an unknown field is refused, and so is an
// ID that is not the one in the path. No body is an empty one.
func readStrict(w http.ResponseWriter, r *http.Request, in proto.Message, field, pathID string, bodyID func() string) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxQueueBody))
	if err == nil && len(strings.TrimSpace(string(body))) > 0 {
		err = protojson.UnmarshalOptions{DiscardUnknown: false}.Unmarshal(body, in)
	}
	if err != nil {
		// The error can quote the body, which can have a secret.
		return domain.BadRequestf("the body is not a %s", in.ProtoReflect().Descriptor().Name())
	}
	if id := bodyID(); id != "" && id != pathID {
		return domain.BadRequestf("%s is not the one in the path", field)
	}
	return nil
}

// writeQueueProblem writes an error as a workfort.common.v1.Problem. One that
// does not fit the state now, or refuses an access code, has the code of the
// contract.
func writeQueueProblem(w http.ResponseWriter, err error) {
	var conflict *domain.QueueConflict
	var refusal *domain.CredentialRefusal
	var cad *domain.CADConflict
	out := &commonv1.Problem{}
	if errors.As(err, &conflict) {
		out.Type, out.Title, out.Status = errorTypePrefix+conflict.Code, http.StatusText(http.StatusConflict), http.StatusConflict
		out.Detail, out.Code = conflict.Public(), conflict.Code
	} else if errors.As(err, &cad) {
		out.Type, out.Title, out.Status = errorTypePrefix+cad.Code, http.StatusText(http.StatusConflict), http.StatusConflict
		out.Detail, out.Code = cad.Public(), cad.Code
	} else {
		p := problem(err)
		out.Type, out.Title, out.Status, out.Detail = p.Type, p.Title, int32(p.Status), p.Detail
		if errors.As(err, &refusal) {
			out.Code = refusal.Code
		}
	}
	b, merr := protojson.MarshalOptions{UseProtoNames: true}.Marshal(out)
	if merr != nil {
		http.Error(w, domain.InternalMessage, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(int(out.GetStatus()))
	_, _ = w.Write(b)
}

func optionsFromProto(o *replicatorv1.PrintOptions) *domain.PrintOptions {
	if o == nil {
		return nil
	}
	out := &domain.PrintOptions{
		BedType: o.GetBedType(), BedLeveling: o.GetBedLeveling(), BedLevelForce: o.GetBedLevelForce(), Timelapse: o.GetTimelapse(), AutoRefill: o.AutoRefill,
	}
	for _, m := range o.GetSlotMap() {
		out.SlotMap = append(out.SlotMap, domain.SlotMapping{Tool: m.GetTool(), UnitID: m.GetUnitId(), SlotID: m.GetSlotId()})
	}
	return out
}

func optionsToProto(o domain.PrintOptions) *replicatorv1.PrintOptions {
	out := &replicatorv1.PrintOptions{
		BedType: o.BedType, BedLeveling: o.BedLeveling, BedLevelForce: o.BedLevelForce, Timelapse: o.Timelapse, AutoRefill: o.AutoRefill,
	}
	for _, m := range o.SlotMap {
		out.SlotMap = append(out.SlotMap, &replicatorv1.SlotMapping{Tool: m.Tool, UnitId: m.UnitID, SlotId: m.SlotID})
	}
	return out
}

var jobStatusToProto = map[domain.JobStatus]replicatorv1.JobStatus{
	domain.JobQueued:               replicatorv1.JobStatus_JOB_STATUS_QUEUED,
	domain.JobAwaitingConfirmation: replicatorv1.JobStatus_JOB_STATUS_AWAITING_CONFIRMATION,
	domain.JobDispatching:          replicatorv1.JobStatus_JOB_STATUS_DISPATCHING,
	domain.JobPrinting:             replicatorv1.JobStatus_JOB_STATUS_PRINTING,
	domain.JobPaused:               replicatorv1.JobStatus_JOB_STATUS_PAUSED,
	domain.JobCompleted:            replicatorv1.JobStatus_JOB_STATUS_COMPLETED,
	domain.JobFailed:               replicatorv1.JobStatus_JOB_STATUS_FAILED,
	domain.JobCancelled:            replicatorv1.JobStatus_JOB_STATUS_CANCELLED,
	domain.JobDispatchUnknown:      replicatorv1.JobStatus_JOB_STATUS_DISPATCH_UNKNOWN,
}

func jobToProto(j *service.JobView) *replicatorv1.PrintJob {
	out := &replicatorv1.PrintJob{
		JobId: j.ID, PrinterId: j.PrinterID, QueueVersion: j.QueueVersion, Position: int32(j.Position), Status: jobStatusToProto[j.Status],
		PrintableArtifactId: j.PrintableArtifactID, PrintableSha256: j.PrintableSHA256,
		Options:     optionsToProto(j.Options),
		OptionsHash: j.OptionsHash, CreatedBy: j.CreatedBy, CreatedAt: timestamppb.New(j.CreatedAt), UpdatedAt: timestamppb.New(j.UpdatedAt),
		DispatchFenceReason: j.FenceReason,
	}
	if j.SourceArtifactID != "" {
		out.SourceArtifactId = &j.SourceArtifactID
	}
	if j.Pause != nil {
		out.Pause = &replicatorv1.JobPause{PauseGeneration: j.Pause.PauseGeneration, ConnectionGeneration: j.Pause.ConnectionGeneration}
	}
	return out
}
