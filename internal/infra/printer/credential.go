package printer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Limits of the two steps of a credential's check.
const (
	endpointTimeout = 3 * time.Second
	signInTimeout   = 5 * time.Second
)

// VerifyEndpoint asks the device at opts.Host who it is, and sends it no
// credential. It returns opts for the IP address that answered, not for a name
// that could lead elsewhere by then, and with the serial number. It fails with
// domain.ErrEndpointUnverified without an answer, and with
// domain.ErrSerialMismatch for another serial number than opts has, if any. No
// error says where or what the device is.
func VerifyEndpoint(ctx context.Context, opts Options) (Options, error) {
	pctx, cancel := context.WithTimeout(ctx, endpointTimeout)
	defer cancel()
	found, err := ProbeHost(pctx, opts.Host, opts.DiscoveryPort)
	switch {
	case ctx.Err() != nil:
		return Options{}, ctx.Err()
	case err != nil:
		return Options{}, domain.ErrEndpointUnverified
	case found.SerialNumber == "", opts.SerialNumber != "" && found.SerialNumber != opts.SerialNumber:
		return Options{}, domain.ErrSerialMismatch
	}
	opts.Host, opts.SerialNumber = found.Host, found.SerialNumber
	return opts, nil
}

// Prober implements domain.CredentialProber for the printer that Options names.
type Prober struct {
	// Options gives how to reach the printer with a credential. Its error counts
	// as a printer that cannot be reached.
	Options func(ctx context.Context, c domain.PrinterCredential) (Options, error)
}

var _ domain.CredentialProber = Prober{}

// ProbeCredential implements domain.CredentialProber. The access code goes out
// once, over HTTP, and only to a device that first said, asked without it, that
// it is the printer.
func (p Prober) ProbeCredential(ctx context.Context, c domain.PrinterCredential) (string, error) {
	opts, err := p.Options(ctx, c)
	if err == nil {
		opts, err = VerifyEndpoint(ctx, opts)
	}
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, domain.ErrSerialMismatch):
		return "", domain.ErrPrinterMismatch
	case err != nil:
		return "", domain.ErrPrinterUnreachable
	}
	// A client of its own, which shares no connection with anything and takes no
	// proxy and no redirect, whatever the options have.
	opts.HTTPClient = NewHTTPClient(nil)
	defer opts.HTTPClient.CloseIdleConnections()
	opts.setDefaults()
	sctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	info, err := (&Client{opts: opts}).SystemInfo(sctx)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", refusalOf(err)
	case info.SerialNumber != opts.SerialNumber:
		return "", domain.ErrPrinterMismatch
	}
	return info.SerialNumber, nil
}

// refusalOf says what a failed SystemInfo means. Its text can have the address
// and is dropped. Only a printer that gives no answer, or says that it cannot
// answer now, is unreachable: what answers anything else is not the printer.
func refusalOf(err error) error {
	var (
		he     *HTTPError
		syntax *json.SyntaxError
		kind   *json.UnmarshalTypeError
	)
	switch {
	case errors.Is(err, domain.ErrUnauthorized):
		return domain.ErrCredentialRejected
	case errors.As(err, &he):
		switch {
		case he.StatusCode == http.StatusForbidden:
			return domain.ErrCredentialRejected
		case he.StatusCode == http.StatusOK, he.StatusCode >= 500:
			return domain.ErrPrinterUnreachable
		}
		return domain.ErrPrinterMismatch
	case errors.Is(err, errNoSystemInfo), errors.As(err, &syntax), errors.As(err, &kind):
		return domain.ErrPrinterMismatch
	}
	return domain.ErrPrinterUnreachable
}
