package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// errorTypePrefix starts the "type" of an error response. What follows is
// the kind of the error, which the API's client turns back into the domain's
// sentinel.
const errorTypePrefix = "urn:replicator:error:"

// errorKinds maps the domain's sentinels to an HTTP status and a kind, in
// the order they are checked: the specific ones first.
var errorKinds = []struct {
	err    error
	status int
	kind   string
}{
	{domain.ErrStopNotSent, http.StatusServiceUnavailable, "stop_not_sent"},
	{domain.ErrCADNotFound, http.StatusNotFound, "cad_design_not_found"},
	{domain.ErrCADPeer, http.StatusServiceUnavailable, "cad_peer_unavailable"},
	{domain.ErrJobNotFound, http.StatusNotFound, "job_not_found"},
	{domain.ErrInvalidInput, http.StatusUnprocessableEntity, "invalid_input"},
	{domain.ErrFileNotFound, http.StatusNotFound, "file_not_found"},
	{domain.ErrNoThumbnail, http.StatusNotFound, "no_thumbnail"},
	{domain.ErrBedMeshMissing, http.StatusConflict, "bed_mesh_missing"},
	{domain.ErrTimelapseNotFound, http.StatusNotFound, "timelapse_not_found"},
	{domain.ErrTimelapseFailed, http.StatusBadGateway, "timelapse_failed"},
	{domain.ErrControlDenied, http.StatusForbidden, "control_denied"},
	{domain.ErrPrinterNotFound, http.StatusNotFound, "printer_not_found"},
	{domain.ErrArtifactNotFound, http.StatusNotFound, "artifact_not_found"},
	{domain.ErrBadRequest, http.StatusBadRequest, "bad_request"},
	{domain.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
	{domain.ErrBadPage, http.StatusBadRequest, "bad_page"},
	{domain.ErrUnauthenticated, http.StatusUnauthorized, "unauthenticated"},
	{domain.ErrAccessDenied, http.StatusForbidden, "access_denied"},
	{domain.ErrCredentialRejected, http.StatusUnprocessableEntity, domain.ErrCredentialRejected.Code},
	{domain.ErrPrinterMismatch, http.StatusConflict, domain.ErrPrinterMismatch.Code},
	{domain.ErrManagedByBridge, http.StatusConflict, domain.ErrManagedByBridge.Code},
	{domain.ErrPrinterUnreachable, http.StatusServiceUnavailable, domain.ErrPrinterUnreachable.Code},
	{domain.ErrNoSealingKey, http.StatusServiceUnavailable, domain.ErrNoSealingKey.Code},
	{domain.ErrBusy, http.StatusConflict, "busy"},
	{domain.ErrUnavailable, http.StatusNotImplemented, "unavailable"},
	// The daemon has no usable printer connection.
	{domain.ErrTooManyClients, http.StatusServiceUnavailable, "too_many_clients"},
	{domain.ErrUnauthorized, http.StatusServiceUnavailable, "unauthorized"},
	{domain.ErrNoPrinter, http.StatusServiceUnavailable, "no_printer"},
	{domain.ErrRegistrationTimeout, http.StatusServiceUnavailable, "registration_timeout"},
	{domain.ErrConnectionLost, http.StatusServiceUnavailable, "connection_lost"},
	{domain.ErrClosed, http.StatusServiceUnavailable, "closed"},
	{domain.ErrNotConnected, http.StatusServiceUnavailable, "not_connected"},
	// The printer did not answer in time, or the caller gave up.
	{context.DeadlineExceeded, http.StatusGatewayTimeout, "timeout"},
	{context.Canceled, http.StatusGatewayTimeout, "cancelled"},
	{domain.ErrRejected, http.StatusBadGateway, "rejected"},
}

// queueConflicts are the sentinels of the codes that a 409 of the print queue
// can have.
var queueConflicts = []*domain.QueueConflict{
	domain.ErrQueueChanged, domain.ErrJobState, domain.ErrPrinterNotReady, domain.ErrDispatchUnknown,
	domain.ErrConfirmationInvalid, domain.ErrConfirmationStale, domain.ErrResumeStale, domain.ErrAttemptMismatch,
}

// problem is the error response for err: its status, its kind and its
// public message. An error of no known kind is logged and answered with
// "internal error".
func problem(err error) *huma.ErrorModel {
	for _, k := range errorKinds {
		if errors.Is(err, k.err) {
			return &huma.ErrorModel{
				Type: errorTypePrefix + k.kind, Title: http.StatusText(k.status),
				Status: k.status, Detail: domain.PublicMessage(err),
			}
		}
	}
	slog.Error("unhandled domain error", "error", err)
	return &huma.ErrorModel{
		Type: errorTypePrefix + "internal", Title: http.StatusText(http.StatusInternalServerError),
		Status: http.StatusInternalServerError, Detail: domain.InternalMessage,
	}
}

// mapDomainErr turns a domain error into an HTTP error. The body carries
// the error's public message only.
func mapDomainErr(err error) error { return problem(err) }

// APIError is an error response of the daemon. It is the domain error the
// daemon met, as far as the response says: errors.Is matches the sentinel of
// its kind, and its public message is the daemon's.
type APIError struct {
	Status int
	Kind   string
	Detail string
}

func (e *APIError) Error() string {
	return "daemon: HTTP " + http.StatusText(e.Status) + ": " + e.Detail
}

// Is matches the sentinel the error's kind stands for.
func (e *APIError) Is(target error) bool {
	for _, k := range errorKinds {
		if k.kind == e.Kind {
			return k.err == target
		}
	}
	for _, q := range queueConflicts {
		if e.Status == http.StatusConflict && q.Code == e.Kind {
			return q == target
		}
	}
	for _, q := range domain.CADConflicts {
		if e.Status == http.StatusConflict && q.Code == e.Kind {
			return error(q) == target
		}
	}
	return false
}

// Public is the daemon's message; it was written for a client there.
func (e *APIError) Public() string {
	if e.Detail == "" {
		return domain.InternalMessage
	}
	return e.Detail
}
