package domain

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// LegacyPrinterID owns the records of a database from before printers had
// IDs, from the migration until the daemon's start gives them the printer's
// own ID. It is no printer's ID: CheckPrinterID refuses it, so it can be
// neither configured, nor served, nor written under.
const LegacyPrinterID = "prt_legacy_default"

// ErrPrinterIdentity: the database's records belong to another printer than
// the one the daemon was told it has, or it cannot be told whose they are.
// The daemon does not start: it never gives a printer's records another ID.
var ErrPrinterIdentity = errors.New("printer identity conflict")

// PrinterIdentityRequest is what the daemon knows of its printer when it
// starts.
type PrinterIdentityRequest struct {
	// PrinterID is the configured ID, "" if there is none.
	PrinterID string
	// Candidate gives the ID for a database that has none yet, where none is
	// configured. It is not called otherwise.
	Candidate func() (string, error)
	// DisplayName and Driver describe the printer.
	DisplayName string
	Driver      PrinterDriver
}

// PrinterIdentityState is what the database knows of the printers.
type PrinterIdentityState struct {
	// Primary is the ID of the daemon's own printer, "" before the first
	// start.
	Primary string
	// Printers are the IDs of all printers, LegacyPrinterID included.
	Printers []string
}

// PrimaryPrinter is the daemon's own printer.
type PrimaryPrinter struct {
	ID string
	// New: the database did not know it before.
	New bool
	// Adopted: the records from before printers had IDs are now its own.
	Adopted bool
}

// Decide says which printer is the daemon's own. A store calls it inside the
// transaction that then stores the answer. It fails with ErrPrinterIdentity
// rather than give records to another printer, and with ErrInvalidInput for
// an ID that is none.
func (r PrinterIdentityRequest) Decide(st PrinterIdentityState) (PrimaryPrinter, error) {
	none := PrimaryPrinter{}
	if r.PrinterID != "" {
		if err := CheckPrinterID(r.PrinterID); err != nil {
			return none, err
		}
	}
	legacy := slices.Contains(st.Printers, LegacyPrinterID)
	if st.Primary != "" {
		switch {
		case legacy:
			return none, fmt.Errorf("%w: the database belongs to printer %s and also holds records of no known printer", ErrPrinterIdentity, st.Primary)
		case r.PrinterID != "" && r.PrinterID != st.Primary:
			return none, fmt.Errorf("%w: printer.id is %s, but the database belongs to printer %s", ErrPrinterIdentity, r.PrinterID, st.Primary)
		}
		return PrimaryPrinter{ID: st.Primary}, nil
	}
	for _, id := range st.Printers {
		if id != LegacyPrinterID {
			return none, fmt.Errorf("%w: the database holds printer %s but does not say which printer is the daemon's own", ErrPrinterIdentity, id)
		}
	}
	id := r.PrinterID
	if id == "" {
		if r.Candidate == nil {
			return none, Invalidf("no printer ID is given")
		}
		var err error
		if id, err = r.Candidate(); err != nil {
			return none, err
		}
		if err = CheckPrinterID(id); err != nil {
			return none, err
		}
	}
	return PrimaryPrinter{ID: id, New: true, Adopted: legacy}, nil
}

// PrinterIdentityStore keeps which printer is the daemon's own.
type PrinterIdentityStore interface {
	// ResolvePrimaryPrinter finds the daemon's printer, or registers it on
	// the first start, and gives it the records from before printers had IDs:
	// all in one transaction, one daemon at a time. Every other method of the
	// store needs an ID that was registered. For its failures see Decide.
	ResolvePrimaryPrinter(ctx context.Context, req PrinterIdentityRequest) (PrimaryPrinter, error)
}

// ActorType is the kind of an Actor.
type ActorType string

// The kinds of actors.
const (
	ActorHuman   ActorType = "human"
	ActorAgent   ActorType = "agent"
	ActorService ActorType = "service"
)

// Actor is who caused a change of state. In the log, entries from before
// actors were recorded have none: who caused those is not known.
type Actor struct {
	// Issuer is who vouches for Subject, "" where nobody does.
	Issuer  string
	Subject string
	Type    ActorType
}

// DaemonActor is the daemon acting on its own.
var DaemonActor = Actor{Subject: "replicator", Type: ActorService}

// Check fails with ErrInvalidInput unless a says who acted.
func (a Actor) Check() error {
	switch a.Type {
	case ActorHuman, ActorAgent, ActorService:
		if a.Subject != "" {
			return nil
		}
	}
	return Invalidf("actor %q of type %q: want a subject, and human, agent or service", a.Subject, string(a.Type))
}
