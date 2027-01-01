package printer

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// ErrorCode is the printer's error_code from a response "result" or an HTTP
// JSON body. 0 is success.
//
// Values and names come from the bh enum in Elegoo's LAN web UI; the subset
// in elegoo-link's convertRequestErrorToElegooError carries the same meaning.
type ErrorCode int

const (
	CodeSuccess                        ErrorCode = 0
	CodeFilamentRunout                 ErrorCode = 109
	CodeTokenValidationFailed          ErrorCode = 1000
	CodeUnknownInterface               ErrorCode = 1001
	CodeFolderOpenFailed               ErrorCode = 1002
	CodeInvalidParameter               ErrorCode = 1003
	CodeFileWriteFailed                ErrorCode = 1004
	CodeUpdateTokenFailed              ErrorCode = 1005
	CodeSendUpdateMosFailed            ErrorCode = 1006
	CodeFileDeleteFailed               ErrorCode = 1007
	CodeResponseDataEmpty              ErrorCode = 1008
	CodePrinterBusy                    ErrorCode = 1009
	CodePrinterNotPrinting             ErrorCode = 1010
	CodeFileCopyFailed                 ErrorCode = 1011
	CodeTaskNotFound                   ErrorCode = 1012
	CodeDatabaseOperationFailed        ErrorCode = 1013
	CodeGcodeFileInvalid               ErrorCode = 1014
	CodeThumbnailNotExist              ErrorCode = 1015
	CodeParseThumbnailFailed           ErrorCode = 1016
	CodeUDiskNotDetected               ErrorCode = 1017
	CodeUDiskRemoved                   ErrorCode = 1018
	CodeTimeLapseVideoGenerateFailed   ErrorCode = 1019
	CodeTimeLapseVideoNotExist         ErrorCode = 1020
	CodePrintFileNotExist              ErrorCode = 1021
	CodeBedMeshDataMissing             ErrorCode = 1026
	CodeComponentNotUpgraded           ErrorCode = 1036
	CodeFileOffsetMismatch             ErrorCode = 9000
	CodeFileWriteOpenFailed            ErrorCode = 9001
	CodeFileWriteFailed2               ErrorCode = 9002
	CodeFileSeekFailed                 ErrorCode = 9003
	CodeMD5CheckFailed                 ErrorCode = 9004
	CodeNoCancelNeeded                 ErrorCode = 9005
	CodeCancelFailed                   ErrorCode = 9006
	CodeUploadPathNotExist             ErrorCode = 9007
	CodeMD5CheckFailedSystemError      ErrorCode = 9008
	CodeMD5CheckFailedReadError        ErrorCode = 9009
	CodeUploadDeleteSameNameFileFailed ErrorCode = 9010
	CodeUnknownError                   ErrorCode = 9999
)

var codeNames = map[ErrorCode]string{
	CodeSuccess: "success", CodeFilamentRunout: "filament runout",
	CodeTokenValidationFailed: "token validation failed", CodeUnknownInterface: "unknown interface",
	CodeFolderOpenFailed: "failed to open folder", CodeInvalidParameter: "invalid parameter",
	CodeFileWriteFailed: "file write failed", CodeUpdateTokenFailed: "failed to update token",
	CodeSendUpdateMosFailed: "failed to send update to MOS", CodeFileDeleteFailed: "file deletion failed",
	CodeResponseDataEmpty: "response data is empty", CodePrinterBusy: "printer is busy",
	CodePrinterNotPrinting: "printer is not printing", CodeFileCopyFailed: "file copy failed",
	CodeTaskNotFound: "task not found", CodeDatabaseOperationFailed: "database operation failed",
	CodeGcodeFileInvalid: "G-code file invalid", CodeThumbnailNotExist: "thumbnail does not exist",
	CodeParseThumbnailFailed: "failed to parse thumbnail", CodeUDiskNotDetected: "USB disk not detected",
	CodeUDiskRemoved: "USB disk removed", CodeTimeLapseVideoGenerateFailed: "time-lapse video generation failed",
	CodeTimeLapseVideoNotExist: "time-lapse video does not exist", CodePrintFileNotExist: "print file not found",
	CodeBedMeshDataMissing: "bed mesh data missing", CodeComponentNotUpgraded: "component not upgraded",
	CodeFileOffsetMismatch: "file offset does not match", CodeFileWriteOpenFailed: "failed to open file for writing",
	CodeFileWriteFailed2: "file write failed", CodeFileSeekFailed: "file seek failed",
	CodeMD5CheckFailed: "MD5 check failed", CodeNoCancelNeeded: "no cancellation required",
	CodeCancelFailed: "cancellation failed", CodeUploadPathNotExist: "upload path does not exist",
	CodeMD5CheckFailedSystemError: "MD5 check failed (system error)", CodeMD5CheckFailedReadError: "MD5 check failed (read error)",
	CodeUploadDeleteSameNameFileFailed: "failed to delete existing file with same name", CodeUnknownError: "unknown error",
}

func (c ErrorCode) String() string {
	if n, ok := codeNames[c]; ok {
		return n
	}
	return "error " + strconv.Itoa(int(c))
}

// PrinterError is returned when the printer answers a request with a non-zero
// error_code.
type PrinterError struct {
	Method Method
	Code   ErrorCode
}

func (e *PrinterError) Error() string {
	return fmt.Sprintf("replicator: %s failed: %s (error_code %d)", e.Method, e.Code, int(e.Code))
}

// Is maps the printer's error_code to the domain sentinels, so callers can
// use errors.Is(err, domain.ErrFileNotFound) without knowing the protocol.
func (e *PrinterError) Is(target error) bool {
	return target == domain.ErrRejected || codeIs(e.Code, target)
}

// codeSentinels maps the domain sentinels to the error_code that means them.
var codeSentinels = map[error]ErrorCode{
	domain.ErrFileNotFound:      CodePrintFileNotExist,
	domain.ErrNoThumbnail:       CodeThumbnailNotExist,
	domain.ErrBedMeshMissing:    CodeBedMeshDataMissing,
	domain.ErrTimelapseFailed:   CodeTimeLapseVideoGenerateFailed,
	domain.ErrTimelapseNotFound: CodeTimeLapseVideoNotExist,
}

// codeIs reports whether an error_code means the domain sentinel target.
func codeIs(code ErrorCode, target error) bool {
	want, ok := codeSentinels[target]
	return ok && want == code
}

// IsCode reports whether err is a *PrinterError or *HTTPError carrying code.
func IsCode(err error, code ErrorCode) bool {
	var pe *PrinterError
	if errors.As(err, &pe) {
		return pe.Code == code
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Code == code
	}
	return false
}

// HTTPError is returned by the HTTP endpoints (upload, download, system info,
// camera) for a non-2xx status or a non-zero error_code in the JSON body.
type HTTPError struct {
	Op         string
	StatusCode int
	Code       ErrorCode // from the JSON body, if any
}

func (e *HTTPError) Error() string {
	if e.StatusCode != 0 && e.StatusCode != 200 {
		return fmt.Sprintf("replicator: %s: HTTP %d", e.Op, e.StatusCode)
	}
	return fmt.Sprintf("replicator: %s: %s (error_code %d)", e.Op, e.Code, int(e.Code))
}

// Is maps HTTP 401 and error_code 1000 to domain.ErrUnauthorized, as
// elegoo-link does, and the other codes as codeIs does.
func (e *HTTPError) Is(target error) bool {
	if target == domain.ErrUnauthorized {
		return e.StatusCode == 401 || e.Code == CodeTokenValidationFailed
	}
	return target == domain.ErrRejected || codeIs(e.Code, target)
}

// RegistrationError is returned when the printer rejects the api_register
// handshake. Reason is the printer's "error" string.
type RegistrationError struct {
	Reason string
}

func (e *RegistrationError) Error() string {
	return "replicator: printer rejected client registration: " + e.Reason
}

// Is lets errors.Is(err, ErrTooManyClients) match the printer's
// "too many clients" rejection.
func (e *RegistrationError) Is(target error) bool {
	return target == domain.ErrTooManyClients && e.Reason == registerTooManyClients
}

func itoa(i int) string { return strconv.Itoa(i) }

// The messages of the printer's errors that a client of the daemon may be
// shown (domain.PublicError): what the printer refused and why, never an
// address or the access code.

// Public is the refusal in words: the method and the printer's reason.
func (e *PrinterError) Public() string {
	return fmt.Sprintf("the printer refused %s: %s (error_code %d)", e.Method, e.Code, int(e.Code))
}

// Public is the failed operation and the printer's answer.
func (e *HTTPError) Public() string {
	if e.StatusCode == 401 || e.Code == CodeTokenValidationFailed {
		return domain.PublicMessage(domain.ErrUnauthorized)
	}
	if e.StatusCode != 0 && e.StatusCode != 200 {
		return fmt.Sprintf("the printer answered %s with HTTP %d", e.Op, e.StatusCode)
	}
	return fmt.Sprintf("the printer refused %s: %s (error_code %d)", e.Op, e.Code, int(e.Code))
}

// Public is the printer's reason for refusing the registration.
func (e *RegistrationError) Public() string {
	if e.Reason == registerTooManyClients {
		return domain.PublicMessage(domain.ErrTooManyClients)
	}
	return "the printer rejected the client registration: " + e.Reason
}
