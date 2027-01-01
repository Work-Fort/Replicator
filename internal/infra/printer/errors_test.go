package printer

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The printer's errors tell a client what the printer refused and why, in
// words, without the "replicator:" prefix of the log text.
func TestErrorsPublic(t *testing.T) {
	const (
		unauthorized = "the printer rejected the access code"
		tooMany      = "the printer allows only a few registered clients and its limit is reached; close another client (a second slicer, pycentauri) and retry"
	)
	for _, tc := range []struct {
		name string
		err  error
		want string
		// is and isNot are sentinels the error must and must not match.
		is, isNot []error
	}{
		{"printer error", &PrinterError{Method: MethodStartPrint, Code: CodePrinterBusy},
			"the printer refused StartPrint: printer is busy (error_code 1009)",
			[]error{domain.ErrRejected}, []error{domain.ErrFileNotFound, domain.ErrUnauthorized}},
		{"printer error, file not found", &PrinterError{Method: MethodGetFileDetail, Code: CodePrintFileNotExist},
			"the printer refused GetFileDetail: print file not found (error_code 1021)",
			[]error{domain.ErrRejected, domain.ErrFileNotFound}, []error{domain.ErrNoThumbnail}},
		{"printer error, no thumbnail", &PrinterError{Method: MethodGetFileThumbnail, Code: CodeThumbnailNotExist},
			"the printer refused GetFileThumbnail: thumbnail does not exist (error_code 1015)",
			[]error{domain.ErrRejected, domain.ErrNoThumbnail}, []error{domain.ErrFileNotFound}},
		{"printer error, bed mesh missing", &PrinterError{Method: MethodStartPrint, Code: CodeBedMeshDataMissing},
			"the printer refused StartPrint: bed mesh data missing (error_code 1026)",
			[]error{domain.ErrRejected, domain.ErrBedMeshMissing}, nil},
		{"printer error, unknown code and method", &PrinterError{Method: Method(4242), Code: ErrorCode(77)},
			"the printer refused Method(4242): error 77 (error_code 77)",
			[]error{domain.ErrRejected}, []error{domain.ErrFileNotFound}},
		{"HTTP status", &HTTPError{Op: "upload", StatusCode: 500},
			"the printer answered upload with HTTP 500",
			[]error{domain.ErrRejected}, []error{domain.ErrUnauthorized}},
		{"HTTP 401", &HTTPError{Op: "upload", StatusCode: 401}, unauthorized,
			[]error{domain.ErrUnauthorized}, []error{domain.ErrFileNotFound}},
		{"HTTP body, token validation failed", &HTTPError{Op: "snapshot", StatusCode: 200, Code: CodeTokenValidationFailed}, unauthorized,
			[]error{domain.ErrUnauthorized}, nil},
		{"HTTP body error_code", &HTTPError{Op: "upload", StatusCode: 200, Code: CodeMD5CheckFailed},
			"the printer refused upload: MD5 check failed (error_code 9004)",
			[]error{domain.ErrRejected}, []error{domain.ErrUnauthorized}},
		{"HTTP body error_code, no status", &HTTPError{Op: "upload", Code: CodeFileWriteFailed},
			"the printer refused upload: file write failed (error_code 1004)",
			[]error{domain.ErrRejected}, nil},
		{"registration, too many clients", &RegistrationError{Reason: "too many clients"}, tooMany,
			[]error{domain.ErrTooManyClients}, []error{domain.ErrRejected, domain.ErrUnauthorized}},
		{"registration, another reason", &RegistrationError{Reason: "client_id mismatch: 1_PC_1"},
			"the printer rejected the client registration: client_id mismatch: 1_PC_1",
			nil, []error{domain.ErrTooManyClients}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pe domain.PublicError
			if !errors.As(tc.err, &pe) {
				t.Fatalf("%T is not a domain.PublicError", tc.err)
			}
			if got := pe.Public(); got != tc.want {
				t.Errorf("Public = %q, want %q", got, tc.want)
			}
			// Wrapped on its way up, the client still gets the same text,
			// and never the log's.
			wrapped := fmt.Errorf("192.0.2.10: %w", tc.err)
			if got := domain.PublicMessage(wrapped); got != tc.want {
				t.Errorf("PublicMessage(wrapped) = %q, want %q", got, tc.want)
			}
			if tc.err.Error() == tc.want {
				t.Errorf("Error and Public are both %q", tc.want)
			}
			for _, target := range tc.is {
				if !errors.Is(wrapped, target) {
					t.Errorf("errors.Is(%v) = false", target)
				}
			}
			for _, target := range tc.isNot {
				if errors.Is(wrapped, target) {
					t.Errorf("errors.Is(%v) = true", target)
				}
			}
		})
	}
}
