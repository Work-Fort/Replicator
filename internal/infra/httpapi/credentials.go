package httpapi

import (
	"context"
	"net/http"
	"path"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// Changing the access code of a printer, in the contract workfort.replicator.v1
// (credentials.proto). Nothing here reads one.

// Credentials changes access codes. It decides who may, and asks for the body of a
// request only once the caller has access.
type Credentials interface {
	Update(ctx context.Context, c domain.Caller, printerID string, read func() (service.NewAccessCode, error)) (service.CredentialChange, error)
}

const (
	maxCredentialBody = 4 << 10
	// A change can wait for others of the same printer, each of which asks the
	// printer: longer than the server's timeouts.
	credentialTimeout = 50 * time.Second
)

// isCredentialRoute reports whether the request is for the route of this file,
// which decides itself who may use it.
func isCredentialRoute(method, p string) bool {
	ok, _ := path.Match("/v1/printers/*/credentials", p)
	return ok && method == http.MethodPost && path.Clean(p) == p
}

func registerCredentialRoutes(mux *http.ServeMux, credentials Credentials) {
	mux.HandleFunc("POST /v1/printers/{printer_id}/credentials", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		ctx, cancel := context.WithTimeout(r.Context(), credentialTimeout)
		defer cancel()
		out, err := credentials.Update(ctx, callerOf(r.Context()), r.PathValue("printer_id"), func() (service.NewAccessCode, error) {
			// A writer that cannot change its deadlines keeps the server's. The one for
			// reading would end the wait, too.
			rc, until := http.NewResponseController(w), time.Now().Add(credentialTimeout+10*time.Second)
			_, _ = rc.SetReadDeadline(until), rc.SetWriteDeadline(until)
			r.Body = http.MaxBytesReader(w, r.Body, maxCredentialBody)
			in := &replicatorv1.UpdatePrinterCredentialsRequest{}
			err := readStrict(w, r, in, "", "", func() string { return "" })
			return service.NewAccessCode{AccessCode: in.GetAccessCode(), Force: in.GetForce()}, err
		})
		if err != nil {
			writeQueueProblem(w, err)
			return
		}
		writeProto(w, http.StatusOK, &replicatorv1.UpdatePrinterCredentialsResponse{
			PrinterId: out.PrinterID, Verified: out.Verified, Forced: out.Forced, Link: linkToProto(out.Link),
		})
	})
}
