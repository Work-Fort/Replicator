package domain

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The statistics of one printer. Their rules are those of the contract
// workfort.replicator.v1 (stats.proto): what is not known is absent, and never 0.

// Person is a person whom an OpenID Connect issuer vouched for, the zero value for
// nobody. Only Issuer and Subject together tell one from another.
type Person struct {
	Issuer, Subject string
	// Name is safe to show (SafeDisplayName), "" where there is none.
	Name string
}

// maxDisplayName is the longest name of a person, in characters.
const maxDisplayName = 80

// SafeDisplayName is name where it can be shown to others, else "": not what
// looks like an address, a token or an ID, above all not subject, which is the
// person's own.
func SafeDisplayName(name, subject string) string {
	name = strings.Join(strings.Fields(name), " ")
	lower, sub := strings.ToLower(name), strings.ToLower(subject)
	switch {
	case name == "", !utf8.ValidString(name), utf8.RuneCountInString(name) > maxDisplayName,
		strings.Contains(name, "@"), strings.Contains(name, "://"),
		lower == sub, len(sub) >= 6 && strings.Contains(lower, sub),
		strings.HasPrefix(lower, "usr_"), strings.HasPrefix(lower, "eyj") && strings.Contains(name, "."),
		!strings.ContainsFunc(name, unicode.IsLetter),
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }),
		// One long word with a digit in it is an ID.
		len(name) >= 20 && !strings.Contains(name, " ") && strings.ContainsFunc(name, unicode.IsDigit):
		return ""
	}
	return name
}

// PrintRun is one print of the queue that the printer began.
type PrintRun struct {
	JobID string
	// AttemptID and PrinterJobUUID are the names of the print at the printer, as in
	// JobState.
	AttemptID, PrinterJobUUID string
	Status                    JobStatus
	Person                    Person
	StartedAt                 time.Time
	// EndedAt is zero while the print runs, and where its end is not known. Then
	// UpdatedAt is the last that is known of it.
	EndedAt, UpdatedAt time.Time
	// LastLayer is the last one that the printer reported, 0 where it is not known.
	LastLayer int
	// PrintableArtifactID is the file.
	PrintableArtifactID string
	// Profiled: what became of its filament is stored.
	Profiled bool
}

// StatsCoverage says since when the numbers of a printer are counted. A zero time:
// not yet.
type StatsCoverage struct {
	// PrintsSince: every print that began since is known, from the printer's own
	// history.
	PrintsSince time.Time
	// QueueSince: the prints of the queue have their times and their people.
	QueueSince time.Time
	// FilamentTotalG is the filament of all prints since FilamentSince. It counts
	// on when a spool is changed.
	FilamentTotalG float64
	FilamentSince  time.Time
}

// PrintFilament is where the filament of one print went, in grams. Every gram is
// in one field only.
type PrintFilament struct{ PartG, SupportsG, FailedG, PurgeG float64 }

// FilamentTotals is the filament of every print that could be read.
type FilamentTotals struct {
	PrintFilament
	Prints int
	// Since is when the first of them began.
	Since time.Time
}

// StatsStore keeps what the statistics are made of.
type StatsStore interface {
	// StatsCoverage is the zero value for a printer that nothing is counted for.
	StatsCoverage(ctx context.Context, printerID string) (StatsCoverage, error)
	// SetPrintsSince sets StatsCoverage.PrintsSince.
	SetPrintsSince(ctx context.Context, printerID string, since time.Time) error
	// PrintRuns returns the queue's prints that began, oldest first.
	PrintRuns(ctx context.Context, printerID string) ([]PrintRun, error)
	// SavePrintFilament stores where the filament of a job's print went, once. nil:
	// that cannot be read.
	SavePrintFilament(ctx context.Context, printerID, jobID string, f *PrintFilament) error
	// FilamentTotals sums up what SavePrintFilament stored.
	FilamentTotals(ctx context.Context, printerID string) (FilamentTotals, error)
}

// FilamentUse is what a part of a G-code file extrudes, in grams.
type FilamentUse struct{ PartG, SupportsG, PurgeG float64 }

// FilamentProfile is what a G-code file extrudes.
type FilamentProfile struct {
	Total FilamentUse
	// Layers has, for each layer, what is extruded from the beginning to its end.
	// There is at least one.
	Layers []FilamentUse
}

// Finished is the filament of a print that ran to its end.
func (p *FilamentProfile) Finished() PrintFilament {
	return PrintFilament{PartG: p.Total.PartG, SupportsG: p.Total.SupportsG, PurgeG: p.Total.PurgeG}
}

// Stopped is the filament of a print that ended in layer, from 1.
func (p *FilamentProfile) Stopped(layer int) PrintFilament {
	u := p.Layers[min(max(layer, 1), len(p.Layers))-1]
	return PrintFilament{FailedG: u.PartG + u.SupportsG, PurgeG: u.PurgeG}
}

// FilamentProfiler reads what a G-code file extrudes.
type FilamentProfiler interface {
	// ProfileFilament fails with ErrNoFilamentProfile for a file that does not say
	// enough, and never guesses.
	ProfileFilament(r io.Reader) (*FilamentProfile, error)
}

// ErrNoFilamentProfile: a G-code file does not say what it extrudes for what.
var ErrNoFilamentProfile = errors.New("the G-code does not say where its filament goes")
