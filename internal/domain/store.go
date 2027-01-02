package domain

import (
	"context"
	"io"

	"github.com/qmuntal/stateless"
)

// Every method of the storage ports here, and of LifetimeStore and
// MaintenanceStore, is about one printer, whose ID comes first: it reads and
// changes that printer's records only. An ID that CheckPrinterID refuses fails with ErrInvalidInput, and
// nothing can be written for a printer that is not registered.

// SpoolStore keeps the per-slot filament tallies and how far the running
// print has been accounted to them.
type SpoolStore interface {
	// ListSpools returns every tally, ordered by Canvas and slot.
	ListSpools(ctx context.Context, printerID string) ([]*SpoolUsage, error)
	// GetSpool fails with ErrNotFound for a slot without a tally.
	GetSpool(ctx context.Context, printerID string, canvasID, trayID int) (*SpoolUsage, error)
	// SaveSpool creates or replaces the tally of s's slot.
	SaveSpool(ctx context.Context, printerID string, s *SpoolUsage) error
	// GetPrintTally fails with ErrNotFound before the first print.
	GetPrintTally(ctx context.Context, printerID string) (*PrintTally, error)
	// SavePrintTally replaces the print tally; there is one per printer. With it,
	// both or neither, p.AddedG goes to the printer's filament total, and is 0 then.
	SavePrintTally(ctx context.Context, printerID string, p *PrintTally) error
}

// JamFallbackStore keeps the jam fallbacks and their state.
type JamFallbackStore interface {
	// CreateJamFallback records c and sets its ID and times.
	CreateJamFallback(ctx context.Context, printerID string, c *JamFallback) error
	// UpdateJamFallback stores everything of c but its state, which only
	// the state machine's mutator writes.
	UpdateJamFallback(ctx context.Context, printerID string, c *JamFallback) error
	// LatestJamFallback fails with ErrNotFound when there has been none.
	LatestJamFallback(ctx context.Context, printerID string) (*JamFallback, error)
	// JamFallbackStateAccessor and JamFallbackStateMutator connect a
	// fallback's state machine to its record.
	JamFallbackStateAccessor(printerID, id string) func(ctx context.Context) (stateless.State, error)
	JamFallbackStateMutator(printerID, id string) func(ctx context.Context, state stateless.State) error
	// LogTransition appends to the audit log of state changes. actor is who
	// caused the change; one that Actor.Check refuses is not logged.
	LogTransition(ctx context.Context, printerID string, entityType, entityID string, from, to FallbackState, trigger FallbackTrigger, actor Actor) error
}

// Store combines all storage interfaces for use at the composition root.
// Consumers (handlers, services) accept individual interfaces, not Store.
type Store interface {
	PrinterIdentityStore
	SpoolStore
	JamFallbackStore
	LifetimeStore
	MaintenanceStore
	ArtifactStore
	ArtifactBlobStore
	QueueStore
	BridgeStore
	CredentialStore
	StatsStore
	CADStore
	HealthChecker
	io.Closer
}
