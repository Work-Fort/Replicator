package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// refusal is an adapter's error with a message for the client, as the
// printer client's are: a refused request.
type refusal struct{ public string }

func (e *refusal) Error() string        { return "raw refusal from 192.0.2.10: " + e.public }
func (e *refusal) Public() string       { return e.public }
func (e *refusal) Is(target error) bool { return target == domain.ErrRejected }

func TestMapDomainErr(t *testing.T) {
	const raw = "open /some/path: permission denied"
	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantDetail string
	}{
		{"invalid input", domain.Invalidf("plate %q: want textured or smooth", "x"), http.StatusUnprocessableEntity, `plate "x": want textured or smooth`},
		{"invalid input sentinel", domain.ErrInvalidInput, http.StatusUnprocessableEntity, "invalid input"},
		{"file not found", fmt.Errorf("%s: %w", raw, domain.ErrFileNotFound), http.StatusNotFound, "the print file is not on the printer"},
		{"no thumbnail", domain.ErrNoThumbnail, http.StatusNotFound, "the print file has no thumbnail"},
		{"busy", domain.Busyf("printer is busy (printing printing)"), http.StatusConflict, "printer is busy (printing printing)"},
		{"busy sentinel", domain.ErrBusy, http.StatusConflict, "the printer is busy"},
		{"bed mesh missing", domain.ErrBedMeshMissing, http.StatusConflict, "the printer has no bed mesh; start the print with auto-leveling"},
		{"unavailable", domain.Unavailablef("ElegooSlicer is not installed"), http.StatusNotImplemented, "ElegooSlicer is not installed"},
		{"unavailable sentinel", domain.ErrUnavailable, http.StatusNotImplemented, "not available on this host"},
		{"not connected", domain.ErrNotConnected, http.StatusServiceUnavailable, "not connected to the printer"},
		{
			"not connected, with a public reason",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: domain.ErrUnauthorized},
			http.StatusServiceUnavailable, "not connected to the printer: the printer rejected the access code",
		},
		{
			"not connected, with a private reason",
			&domain.Error{Kind: domain.ErrNotConnected, Msg: "not connected to the printer", Cause: errors.New(raw)},
			http.StatusServiceUnavailable, "not connected to the printer",
		},
		{"connection lost", domain.ErrConnectionLost, http.StatusServiceUnavailable, "the printer connection was lost during the request"},
		{"closed", domain.ErrClosed, http.StatusServiceUnavailable, "the printer connection is closed"},
		{"too many clients", domain.ErrTooManyClients, http.StatusServiceUnavailable, "the printer allows only a few registered clients and its limit is reached; close another client (a second slicer, pycentauri) and retry"},
		{"registration timeout", domain.ErrRegistrationTimeout, http.StatusServiceUnavailable, "the printer did not answer the registration in time"},
		{"no printer", domain.ErrNoPrinter, http.StatusServiceUnavailable, "no printer is configured"},
		{"unauthorized", fmt.Errorf("%s: %w", raw, domain.ErrUnauthorized), http.StatusServiceUnavailable, "the printer rejected the access code"},
		{"rejected", &refusal{public: "the printer refused StartPrint: busy (error_code 1009)"}, http.StatusBadGateway, "the printer refused StartPrint: busy (error_code 1009)"},
		{"rejected, explained", domain.Explain(&refusal{public: "the printer refused UploadFile"}, "sliced, but the upload failed"), http.StatusBadGateway, "sliced, but the upload failed: the printer refused UploadFile"},
		{"unknown", errors.New(raw), http.StatusInternalServerError, "internal error"},
		{"unknown, wrapped", fmt.Errorf("listing files: %w", errors.New(raw)), http.StatusInternalServerError, "internal error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			got := mapDomainErr(tc.err)

			var se huma.StatusError
			if !errors.As(got, &se) {
				t.Fatalf("mapDomainErr returned %T, want a huma.StatusError", got)
			}
			if se.GetStatus() != tc.wantStatus {
				t.Errorf("status %d, want %d", se.GetStatus(), tc.wantStatus)
			}
			var model *huma.ErrorModel
			if !errors.As(got, &model) {
				t.Fatalf("mapDomainErr returned %T, want a *huma.ErrorModel", got)
			}
			if model.Detail != tc.wantDetail {
				t.Errorf("detail %q, want %q", model.Detail, tc.wantDetail)
			}
			for _, private := range []string{raw, "192.0.2.10", "raw refusal"} {
				if strings.Contains(got.Error(), private) || strings.Contains(model.Detail, private) {
					t.Errorf("the response carries %q: %q", private, got.Error())
				}
			}

			// Only an error nobody wrote a message for is logged here, in
			// full.
			recs := logs()
			if tc.wantStatus != http.StatusInternalServerError {
				if len(recs) != 0 {
					t.Errorf("log records %v, want none", recs)
				}
				return
			}
			if len(recs) != 1 || recs[0]["level"] != "ERROR" || recs[0]["error"] != tc.err.Error() {
				t.Errorf("log records %v, want one error record with %q", recs, tc.err.Error())
			}
		})
	}
}

// Every sentinel the API knows has its own kind, and a response says it in
// its type.
func TestProblemKinds(t *testing.T) {
	const raw = "open /some/path: permission denied"
	want := map[error]struct {
		status int
		kind   string
	}{
		domain.ErrControlDenied:       {http.StatusForbidden, "control_denied"},
		domain.ErrStopNotSent:         {http.StatusServiceUnavailable, "stop_not_sent"},
		domain.ErrJobNotFound:         {http.StatusNotFound, "job_not_found"},
		domain.ErrInvalidInput:        {http.StatusUnprocessableEntity, "invalid_input"},
		domain.ErrFileNotFound:        {http.StatusNotFound, "file_not_found"},
		domain.ErrNoThumbnail:         {http.StatusNotFound, "no_thumbnail"},
		domain.ErrBedMeshMissing:      {http.StatusConflict, "bed_mesh_missing"},
		domain.ErrTimelapseNotFound:   {http.StatusNotFound, "timelapse_not_found"},
		domain.ErrTimelapseFailed:     {http.StatusBadGateway, "timelapse_failed"},
		domain.ErrPrinterNotFound:     {http.StatusNotFound, "printer_not_found"},
		domain.ErrBadPage:             {http.StatusBadRequest, "bad_page"},
		domain.ErrArtifactNotFound:    {http.StatusNotFound, "artifact_not_found"},
		domain.ErrBadRequest:          {http.StatusBadRequest, "bad_request"},
		domain.ErrTooLarge:            {http.StatusRequestEntityTooLarge, "too_large"},
		domain.ErrUnauthenticated:     {http.StatusUnauthorized, "unauthenticated"},
		domain.ErrAccessDenied:        {http.StatusForbidden, "access_denied"},
		domain.ErrBusy:                {http.StatusConflict, "busy"},
		domain.ErrUnavailable:         {http.StatusNotImplemented, "unavailable"},
		domain.ErrTooManyClients:      {http.StatusServiceUnavailable, "too_many_clients"},
		domain.ErrUnauthorized:        {http.StatusServiceUnavailable, "unauthorized"},
		domain.ErrNoPrinter:           {http.StatusServiceUnavailable, "no_printer"},
		domain.ErrRegistrationTimeout: {http.StatusServiceUnavailable, "registration_timeout"},
		domain.ErrConnectionLost:      {http.StatusServiceUnavailable, "connection_lost"},
		domain.ErrClosed:              {http.StatusServiceUnavailable, "closed"},
		domain.ErrNotConnected:        {http.StatusServiceUnavailable, "not_connected"},
		context.DeadlineExceeded:      {http.StatusGatewayTimeout, "timeout"},
		context.Canceled:              {http.StatusGatewayTimeout, "cancelled"},
		domain.ErrRejected:            {http.StatusBadGateway, "rejected"},
		domain.ErrCredentialRejected:  {http.StatusUnprocessableEntity, "auth_failed"},
		domain.ErrPrinterMismatch:     {http.StatusConflict, "serial_mismatch"},
		domain.ErrManagedByBridge:     {http.StatusConflict, "managed_by_bridge"},
		domain.ErrPrinterUnreachable:  {http.StatusServiceUnavailable, "unreachable"},
		domain.ErrNoSealingKey:        {http.StatusServiceUnavailable, "sealing_key_unconfigured"},
		domain.ErrCADNotFound:         {http.StatusNotFound, "cad_design_not_found"},
		domain.ErrCADPeer:             {http.StatusServiceUnavailable, "cad_peer_unavailable"},
	}
	if len(errorKinds) != len(want) {
		t.Errorf("errorKinds has %d entries, this test knows %d", len(errorKinds), len(want))
	}
	seen := map[string]bool{}
	for _, k := range errorKinds {
		t.Run(k.kind, func(t *testing.T) {
			if seen[k.kind] {
				t.Errorf("kind %q is listed twice", k.kind)
			}
			seen[k.kind] = true
			w, ok := want[k.err]
			if !ok {
				t.Fatalf("errorKinds lists %v, which this test does not know", k.err)
			}
			// The sentinel alone, and wrapped in an error nobody wrote for
			// a client.
			for _, err := range []error{k.err, fmt.Errorf("%s: %w", raw, k.err)} {
				p := problem(err)
				if p.Status != w.status || p.Type != "urn:replicator:error:"+w.kind {
					t.Errorf("problem(%v) = %d %q, want %d %q", err, p.Status, p.Type, w.status, "urn:replicator:error:"+w.kind)
				}
				if p.Title != http.StatusText(w.status) {
					t.Errorf("title %q, want %q", p.Title, http.StatusText(w.status))
				}
				if p.Detail != domain.PublicMessage(err) || p.Detail == "" || strings.Contains(p.Detail, raw) {
					t.Errorf("detail %q, want the public message %q", p.Detail, domain.PublicMessage(err))
				}
			}
		})
	}

	t.Run("a timed-out printer request is 504", func(t *testing.T) {
		for _, tc := range []struct {
			err                  error
			wantKind, wantDetail string
		}{
			{fmt.Errorf("GetFileList: %w", context.DeadlineExceeded), "timeout", "timed out"},
			{fmt.Errorf("GetFileList: %w", context.Canceled), "cancelled", "cancelled"},
		} {
			p := problem(tc.err)
			if p.Status != http.StatusGatewayTimeout || p.Type != "urn:replicator:error:"+tc.wantKind || p.Detail != tc.wantDetail {
				t.Errorf("problem(%v) = %d %q %q, want 504 %q %q", tc.err, p.Status, p.Type, p.Detail, tc.wantKind, tc.wantDetail)
			}
		}
	})

	t.Run("an unknown error is internal, without its text", func(t *testing.T) {
		logs := captureLogs(t)
		p := problem(errors.New(raw))
		if p.Status != http.StatusInternalServerError || p.Type != "urn:replicator:error:internal" || p.Detail != "internal error" || p.Title != "Internal Server Error" {
			t.Errorf("problem = %+v, want 500 internal", *p)
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "permission denied") || strings.Contains(string(b), "/some/path") {
			t.Errorf("the response carries the raw error: %s", b)
		}
		if recs := logs(); len(recs) != 1 || recs[0]["error"] != raw {
			t.Errorf("log records %v, want the raw error once", recs)
		}
	})
}

// An error crosses the API and comes back as the same kind of error with
// the same words: the server's response, read by the client.
func TestAPIErrorRoundTrip(t *testing.T) {
	const raw = "open /some/path: permission denied"
	sentinels := make([]error, 0, len(errorKinds))
	for _, k := range errorKinds {
		sentinels = append(sentinels, k.err)
	}
	for i, k := range errorKinds {
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"the sentinel", k.err},
			{"wrapped", fmt.Errorf("%s: %w", raw, k.err)},
			{"with words for the client", &domain.Error{Kind: k.err, Msg: "words about " + k.kind, Cause: errors.New(raw)}},
		} {
			t.Run(k.kind+"/"+tc.name, func(t *testing.T) {
				p := problem(tc.err)
				body, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				var got error = apiError(p.Status, body)

				if !errors.Is(got, k.err) {
					t.Errorf("the client's error %v is not %v", got, k.err)
				}
				for j, other := range sentinels {
					if j != i && errors.Is(got, other) {
						t.Errorf("the client's error %v is also %v", got, other)
					}
				}
				if want := domain.PublicMessage(tc.err); domain.PublicMessage(got) != want {
					t.Errorf("public message %q, want the daemon's %q", domain.PublicMessage(got), want)
				}
				if strings.Contains(got.Error(), raw) {
					t.Errorf("the client's error carries the daemon's private text: %v", got)
				}
				var apiErr *APIError
				if !errors.As(got, &apiErr) || apiErr.Status != k.status || apiErr.Kind != k.kind {
					t.Errorf("error %#v, want an APIError %d %q", got, k.status, k.kind)
				}
				// It survives being explained on the client's side.
				explained := domain.Explain(got, "uploaded x.gcode, but starting it failed")
				if !errors.Is(explained, k.err) {
					t.Errorf("explained, it is no longer %v", k.err)
				}
				// (As on the daemon's side: a cause without words of its own
				// adds none.)
				if want := domain.PublicMessage(domain.Explain(tc.err, "uploaded x.gcode, but starting it failed")); domain.PublicMessage(explained) != want {
					t.Errorf("explained public message %q, want %q", domain.PublicMessage(explained), want)
				}
			})
		}
	}

	t.Run("internal", func(t *testing.T) {
		captureLogs(t)
		p := problem(errors.New(raw))
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var got error = apiError(p.Status, body)
		for _, s := range sentinels {
			if errors.Is(got, s) {
				t.Errorf("an internal error is %v", s)
			}
		}
		if msg := domain.PublicMessage(got); msg != domain.InternalMessage {
			t.Errorf("public message %q, want %q", msg, domain.InternalMessage)
		}
		if want := "daemon: HTTP Internal Server Error: internal error"; got.Error() != want {
			t.Errorf("Error() %q, want %q", got.Error(), want)
		}
	})

	t.Run("a response that is not a problem", func(t *testing.T) {
		for _, body := range []string{"", "<html>502</html>", `{"detail":""}`} {
			var got error = apiError(http.StatusBadGateway, []byte(body))
			for _, s := range sentinels {
				if errors.Is(got, s) {
					t.Errorf("body %q: the error is %v", body, s)
				}
			}
			if msg := domain.PublicMessage(got); msg != domain.InternalMessage {
				t.Errorf("body %q: public message %q, want %q", body, msg, domain.InternalMessage)
			}
		}
	})

	t.Run("an unknown kind matches nothing, and keeps its words", func(t *testing.T) {
		var got error = apiError(http.StatusTeapot, []byte(`{"type":"urn:replicator:error:teapot","detail":"short and stout"}`))
		for _, s := range sentinels {
			if errors.Is(got, s) {
				t.Errorf("the error is %v", s)
			}
		}
		if msg := domain.PublicMessage(got); msg != "short and stout" {
			t.Errorf("public message %q", msg)
		}
	})
}
