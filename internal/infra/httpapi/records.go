package httpapi

import (
	"net/url"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// PrinterScope is the query of every route of the daemon's own records (the
// spools, the lifetime counter, the maintenance): the printer whose records
// are meant.
type PrinterScope struct {
	PrinterID string `query:"printer_id" doc:"the printer whose records these are (prt_...); the daemon's own printer where it is left out, and the only one it keeps records of"`
}

// check fails unless the records of owner, the daemon's own printer, are
// meant: with domain.ErrInvalidInput for what is no printer ID, and
// domain.ErrPrinterNotFound for another printer. Nothing is read or changed
// then.
func (s PrinterScope) check(owner string) error {
	if s.PrinterID == "" {
		return nil
	}
	if err := domain.CheckPrinterID(s.PrinterID); err != nil {
		return err
	}
	if s.PrinterID != owner {
		return domain.ErrPrinterNotFound
	}
	return nil
}

// ForPrinter returns a client whose requests for the daemon's records name
// the printer id. "" leaves it to the daemon, which takes its own printer.
func (c *Client) ForPrinter(id string) *Client {
	out := *c
	out.printerID = id
	return &out
}

// scoped adds the printer to the query of a request for records.
func (c *Client) scoped(q url.Values) url.Values {
	if c.printerID == "" {
		return q
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("printer_id", c.printerID)
	return q
}
