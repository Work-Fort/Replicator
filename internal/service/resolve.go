package service

import (
	"context"
	"errors"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// PrinterSettings are the explicit settings of the printer to dial. Each may
// be empty.
type PrinterSettings struct {
	// Address is host or host:port.
	Address string
	// AccessCode and SerialNumber win over the printer list's.
	AccessCode, SerialNumber string
}

// ResolvePrinter works out which printer to dial, its access code and its
// serial number:
//
//   - address given: that printer; the printer list (ElegooSlicer's) supplies
//     the access code and the serial number it holds for that host;
//   - no address: the list's only Centauri Carbon 2.
//
// An access code or a serial number in set wins over the list's. It returns
// the endpoint with Host, Port, AccessCode and SerialNumber (if known) set.
// It fails with a domain.ErrNoPrinter error, also where there is no access
// code. Errors never contain the access code or the serial number.
func ResolvePrinter(ctx context.Context, list domain.PrinterDirectory, set PrinterSettings) (domain.PrinterEndpoint, error) {
	var ep domain.PrinterEndpoint
	var listErr error
	if set.Address == "" {
		sp, err := list.Sole(ctx)
		if err != nil {
			return domain.PrinterEndpoint{}, &domain.Error{Kind: domain.ErrNoPrinter, Cause: err,
				Msg: "no printer host: set host in the config file (or REPLICATOR_HOST), or add exactly one Centauri Carbon 2 in ElegooSlicer"}
		}
		ep = sp.Endpoint()
	} else {
		host, port, err := domain.SplitPrinterAddress(set.Address)
		if err != nil {
			return domain.PrinterEndpoint{}, &domain.Error{Kind: domain.ErrNoPrinter, Cause: err, Msg: "no printer host"}
		}
		var sp *domain.SlicerPrinter
		if sp, listErr = list.Lookup(ctx, host); listErr == nil {
			ep = sp.Endpoint()
		}
		ep.Host, ep.Port = host, port
	}
	if set.AccessCode != "" {
		ep.AccessCode = set.AccessCode
	}
	if set.SerialNumber != "" {
		ep.SerialNumber = set.SerialNumber
	}
	if ep.AccessCode == "" {
		if listErr == nil {
			listErr = errors.New("replicator: the printer list has no access code for " + ep.Host)
		}
		return domain.PrinterEndpoint{}, &domain.Error{Kind: domain.ErrNoPrinter, Cause: listErr,
			Msg: "no access code: set access.code in the secrets file (or REPLICATOR_ACCESS_CODE), or add the printer in ElegooSlicer"}
	}
	return ep, nil
}
