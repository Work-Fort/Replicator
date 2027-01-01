package domain

import (
	"context"
	"errors"
	"time"
)

// The access code of a printer that Replicator connects to itself, changed by a
// person and kept encrypted (workfort.replicator.v1, credentials.proto). It is
// write-only: nothing gives it to a caller.

// PermPrinterConfigure is to change the access code of a printer, and to record
// that its maintenance was done. No other permission includes it, and only a person
// who is there in person can use it.
const PermPrinterConfigure = "printer:configure"

// PrinterConfigureAuthorizer decides who may change a printer's access code and
// record its maintenance.
type PrinterConfigureAuthorizer interface {
	// MayConfigurePrinter is only ever true for an InteractiveHuman.
	MayConfigurePrinter(ctx context.Context, c Caller, printerID string) bool
}

// PrinterCredential is what it takes to sign in to a printer. All of it is
// secret.
type PrinterCredential struct {
	AccessCode string
	// SerialNumber is that of the printer the access code is for: it is sent to
	// no other. Empty where it was not known.
	SerialNumber string
}

// String keeps the credential out of every log.
func (PrinterCredential) String() string { return "[redacted]" }

// GoString keeps %#v from printing it too.
func (PrinterCredential) GoString() string { return "domain.PrinterCredential{[redacted]}" }

// SealedCredential is an encrypted PrinterCredential, as it is stored.
type SealedCredential struct {
	PrinterID string
	// KeyID names the key it was encrypted with.
	KeyID             string
	Nonce, Ciphertext []byte
	UpdatedAt         time.Time
}

// CredentialSealer encrypts credentials. No error of it holds any of one.
type CredentialSealer interface {
	Seal(printerID string, c PrinterCredential) (SealedCredential, error)
	// Open fails for one that was made with another key or for another printer,
	// or that was changed.
	Open(s SealedCredential) (PrinterCredential, error)
}

// CredentialStore keeps the sealed credentials, one for each printer at most.
type CredentialStore interface {
	// GetPrinterCredential fails with ErrNotFound where there is none.
	GetPrinterCredential(ctx context.Context, printerID string) (SealedCredential, error)
	// SavePrinterCredential replaces the one of c.PrinterID, and stores the
	// event with it: both or neither.
	SavePrinterCredential(ctx context.Context, c SealedCredential, event AuditEvent) error
}

// CredentialProber tries a credential on the one printer it is for, at the
// address that is configured for it.
type CredentialProber interface {
	// ProbeCredential returns the serial number of the printer that accepted the
	// access code. Where c has one, no other printer gets the code. It fails with
	// ErrCredentialRejected, ErrPrinterUnreachable or ErrPrinterMismatch, or with
	// ctx's error.
	ProbeCredential(ctx context.Context, c PrinterCredential) (serialNumber string, err error)
}

// CredentialRefusal is why an access code was not saved. The codes are a closed
// set of the contract.
type CredentialRefusal struct{ Code, msg string }

func (r *CredentialRefusal) Error() string { return r.msg }

// Public is the message for a client.
func (r *CredentialRefusal) Public() string { return r.msg }

// The refusals. None says where the printer is or what was sent.
var (
	ErrCredentialRejected = &CredentialRefusal{"auth_failed", "the printer rejected the new access code"}
	ErrPrinterUnreachable = &CredentialRefusal{"unreachable", "the printer did not answer"}
	ErrPrinterMismatch    = &CredentialRefusal{"serial_mismatch", "another printer answered than the configured one"}
	ErrManagedByBridge    = &CredentialRefusal{"managed_by_bridge", "the access code of this printer is kept by the bridge that connects it"}
	ErrNoSealingKey       = &CredentialRefusal{"sealing_key_unconfigured", "the daemon has no key to encrypt the access code with"}
)

// Why a connection with a saved access code is not made.
var (
	// ErrCredentialUnreadable: there is a saved access code, and it cannot be
	// decrypted. No other one is used in its place.
	ErrCredentialUnreadable = errors.New("the saved access code cannot be read")
	// ErrSerialMismatch: another device answers at the printer's address. It was
	// sent no credential.
	ErrSerialMismatch = errors.New("another printer answers at the configured address")
	// ErrEndpointUnverified: nothing at the printer's address says that it is the
	// printer. It was sent no credential.
	ErrEndpointUnverified = errors.New("the printer's address could not be verified")
)
