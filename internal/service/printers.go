package service

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// DefaultStatusMaxAge is how old an observation may be and still be fresh.
const DefaultStatusMaxAge = time.Minute

// PrinterRegistry is every printer by its ID, for reading: what a caller may
// see of the list and of each status is decided here. It holds feeds only,
// and nothing that reaches a printer.
type PrinterRegistry struct {
	auth   domain.StatusReadAuthorizer
	maxAge time.Duration
	tokens pageTokens

	mu      sync.RWMutex // of the two below
	ids     []string     // sorted
	entries map[string]printerEntry

	// printTime gives a printer's print time, nil where it is not known. It is set
	// before the registry is used.
	printTime func(ctx context.Context, printerID string) *int64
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

// Add registers a printer and the feed that holds its status.
func (r *PrinterRegistry) Add(info domain.PrinterInfo, feed *StatusFeed) error {
	if err := domain.CheckPrinterID(info.ID); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.entries[info.ID]; ok {
		return domain.Invalidf("printer ID %q is given twice", info.ID)
	}
	r.entries[info.ID] = printerEntry{info, feed}
	r.ids = append(r.ids, info.ID)
	slices.Sort(r.ids)
	return nil
}

// CountPrintTime has the list say how long each printer has printed.
func (r *PrinterRegistry) CountPrintTime(f func(ctx context.Context, printerID string) *int64) {
	r.printTime = f
}

// Rename gives a printer another display name.
func (r *PrinterRegistry) Rename(id, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries[id]; ok {
		e.info.DisplayName = name
		r.entries[id] = e
	}
}

// Lookup returns a printer and its link, for a caller whose access was checked.
func (r *PrinterRegistry) Lookup(id string) (PrinterSummary, bool) {
	r.mu.RLock()
	e, ok := r.entries[id]
	r.mu.RUnlock()
	if !ok {
		return PrinterSummary{}, false
	}
	return PrinterSummary{PrinterInfo: e.info, Link: e.feed.Observation(r.maxAge).Link}, true
}

// all returns the IDs of every printer.
func (r *PrinterRegistry) all() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.ids)
}

// PrinterSummary is a printer in the list.
type PrinterSummary struct {
	domain.PrinterInfo
	Link domain.PrinterLink
	// PrintTimeS is how long it has printed in total, in seconds. Nil: not known.
	PrintTimeS *int64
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
	page := r.page(ctx, c, size, after)
	if r.printTime != nil { // not under the lock: it asks the database
		for i := range page.Printers {
			page.Printers[i].PrintTimeS = r.printTime(ctx, page.Printers[i].ID)
		}
	}
	return page, nil
}

func (r *PrinterRegistry) page(ctx context.Context, c domain.Caller, size int, after string) PrinterPage {
	var page PrinterPage
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.ids {
		if id <= after || !r.auth.MayReadStatus(ctx, c, id) {
			continue
		}
		if len(page.Printers) == size {
			page.NextToken = r.tokens.seal(c, page.Printers[size-1].ID)
			break
		}
		e := r.entries[id]
		page.Printers = append(page.Printers, PrinterSummary{PrinterInfo: e.info, Link: e.feed.Observation(r.maxAge).Link})
	}
	return page
}

// Status returns the printer id with its last observation. It fails with
// domain.ErrPrinterNotFound, whether there is no such printer or c may not
// read it.
func (r *PrinterRegistry) Status(ctx context.Context, c domain.Caller, id string) (domain.PrinterReading, error) {
	allowed := r.auth.MayReadStatus(ctx, c, id)
	r.mu.RLock()
	e, ok := r.entries[id]
	r.mu.RUnlock()
	if !allowed || !ok {
		return domain.PrinterReading{}, domain.ErrPrinterNotFound
	}
	o := e.feed.Observation(r.maxAge)
	out := domain.PrinterReading{PrinterInfo: e.info, Link: o.Link, Freshness: o.Freshness, Control: o.Control, ObservedAt: o.ObservedAt}
	if o.Status != nil {
		out.Telemetry = domain.TelemetryOf(o.Status)
	}
	if o.Link.Phase != domain.LinkUp {
		out.State = domain.PrinterOffline
	}
	return out, nil
}
