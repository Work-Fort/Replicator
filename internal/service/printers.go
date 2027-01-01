package service

import (
	"context"
	"slices"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultStatusMaxAge is how old an observation may be and still be fresh.
const DefaultStatusMaxAge = time.Minute

// PrinterRegistry is every printer by its ID, for reading: what a caller may
// see of the list and of each status is decided here. It holds feeds only,
// and nothing that reaches a printer.
type PrinterRegistry struct {
	auth    domain.StatusReadAuthorizer
	maxAge  time.Duration
	tokens  pageTokens
	ids     []string // sorted
	entries map[string]printerEntry
}

type printerEntry struct {
	info domain.PrinterInfo
	feed *StatusFeed
}

// NewPrinterRegistry returns an empty registry. maxAge is how old an
// observation may be and still be fresh (default DefaultStatusMaxAge).
func NewPrinterRegistry(auth domain.StatusReadAuthorizer, maxAge time.Duration) *PrinterRegistry {
	if maxAge <= 0 {
		maxAge = DefaultStatusMaxAge
	}
	return &PrinterRegistry{auth: auth, maxAge: maxAge, tokens: newPageTokens(), entries: map[string]printerEntry{}}
}

// Add registers a printer and the feed that holds its status. All printers
// are added before the registry is read.
func (r *PrinterRegistry) Add(info domain.PrinterInfo, feed *StatusFeed) error {
	if err := domain.CheckPrinterID(info.ID); err != nil {
		return err
	}
	if _, ok := r.entries[info.ID]; ok {
		return domain.Invalidf("printer ID %q is given twice", info.ID)
	}
	r.entries[info.ID] = printerEntry{info, feed}
	r.ids = append(r.ids, info.ID)
	slices.Sort(r.ids)
	return nil
}

// PrinterSummary is a printer in the list.
type PrinterSummary struct {
	domain.PrinterInfo
	Link domain.PrinterLink
}

// PrinterPage is one page of the list.
type PrinterPage struct {
	Printers []PrinterSummary
	// NextToken asks for the next page. Empty on the last.
	NextToken string
}

// List returns a page of the printers whose status c may read, by ID. The
// others are left out before the pages are made, so neither a short page nor
// a token shows that there are any. It fails with domain.ErrBadPage.
func (r *PrinterRegistry) List(ctx context.Context, c domain.Caller, size int, token string) (PrinterPage, error) {
	size, err := pageSize(size)
	if err != nil {
		return PrinterPage{}, err
	}
	after := ""
	if token != "" {
		var ok bool
		if after, ok = r.tokens.open(c, token); !ok {
			return PrinterPage{}, domain.ErrBadPage
		}
	}
	var page PrinterPage
	for _, id := range r.ids {
		if id <= after || !r.auth.MayReadStatus(ctx, c, id) {
			continue
		}
		if len(page.Printers) == size {
			page.NextToken = r.tokens.seal(c, page.Printers[size-1].ID)
			break
		}
		e := r.entries[id]
		page.Printers = append(page.Printers, PrinterSummary{e.info, e.feed.Observation(r.maxAge).Link})
	}
	return page, nil
}

// Status returns the printer id with its last observation. It fails with
// domain.ErrPrinterNotFound, whether there is no such printer or c may not
// read it.
func (r *PrinterRegistry) Status(ctx context.Context, c domain.Caller, id string) (domain.PrinterReading, error) {
	allowed := r.auth.MayReadStatus(ctx, c, id)
	e, ok := r.entries[id]
	if !allowed || !ok {
		return domain.PrinterReading{}, domain.ErrPrinterNotFound
	}
	o := e.feed.Observation(r.maxAge)
	out := domain.PrinterReading{PrinterInfo: e.info, Link: o.Link, Freshness: o.Freshness, ObservedAt: o.ObservedAt}
	if o.Status != nil {
		out.Telemetry = domain.TelemetryOf(o.Status)
	}
	if o.Link.Phase != domain.LinkUp {
		out.State = domain.PrinterOffline
	}
	return out, nil
}
