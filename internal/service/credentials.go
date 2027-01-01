package service

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// credentialSaveTimeout bounds storing a credential.
const credentialSaveTimeout = 10 * time.Second

// maxAccessCode is the longest access code, in bytes.
const maxAccessCode = 256

// CredentialConfig is what a CredentialService works with. All but Sealer and
// Logger is required.
type CredentialConfig struct {
	Store domain.CredentialStore
	// Sealer is nil without a key: nothing can be saved then, and nothing saved
	// can be read.
	Sealer   domain.CredentialSealer
	Auth     domain.PrinterConfigureAuthorizer
	Printers *PrinterRegistry
	Logger   *slog.Logger
}

// CredentialService changes the access codes of the printers that the daemon
// connects to itself, and gives them to the connections. No error and no log line
// of it says what a code is or where a printer is.
type CredentialService struct {
	cfg    CredentialConfig
	direct map[string]*directPrinter
}

// DirectPrinter is a printer that the daemon connects to itself.
type DirectPrinter struct {
	Prober domain.CredentialProber
	// KnownSerial is the serial number of the printer the daemon connected to
	// last, "" for none.
	KnownSerial func() string
	// Reload has the connection made anew. It must return at once.
	Reload func()
}

type directPrinter struct {
	DirectPrinter
	busy chan struct{} // holds a value during a change
}

// NewCredentialService returns the service, without any printer.
func NewCredentialService(cfg CredentialConfig) *CredentialService {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &CredentialService{cfg: cfg, direct: map[string]*directPrinter{}}
}

// AddDirect makes a printer known, before the service is used.
func (s *CredentialService) AddDirect(printerID string, p DirectPrinter) {
	s.direct[printerID] = &directPrinter{DirectPrinter: p, busy: make(chan struct{}, 1)}
}

// Saved returns the printer's saved credential, which is used in place of the
// configured one. It fails with domain.ErrNotFound only where there is none. One
// that cannot be decrypted is domain.ErrCredentialUnreadable.
func (s *CredentialService) Saved(ctx context.Context, printerID string) (domain.PrinterCredential, error) {
	sealed, err := s.cfg.Store.GetPrinterCredential(ctx, printerID)
	if err != nil {
		return domain.PrinterCredential{}, err
	}
	if s.cfg.Sealer == nil {
		return domain.PrinterCredential{}, domain.ErrCredentialUnreadable
	}
	c, err := s.cfg.Sealer.Open(sealed)
	if err != nil {
		return domain.PrinterCredential{}, domain.ErrCredentialUnreadable
	}
	return c, nil
}

// NewAccessCode is a request to change an access code.
type NewAccessCode struct {
	AccessCode string
	// Force saves it also where the printer is unreachable, and only there.
	Force bool
}

// String keeps the access code out of every log.
func (NewAccessCode) String() string { return "[redacted]" }

// GoString keeps %#v from printing it too.
func (NewAccessCode) GoString() string { return "service.NewAccessCode{[redacted]}" }

func (n NewAccessCode) check() error {
	// It becomes a part of an HTTP header.
	if strings.TrimSpace(n.AccessCode) == "" || len(n.AccessCode) > maxAccessCode || strings.ContainsFunc(n.AccessCode, unicode.IsControl) {
		return domain.BadRequestf("access_code is missing or is not an access code")
	}
	return nil
}

// CredentialChange is an access code that was saved. One of Verified and Forced
// is true.
type CredentialChange struct {
	PrinterID        string
	Verified, Forced bool
	Link             domain.PrinterLink
}

// Update changes the access code of a printer. It fails with
// domain.ErrPrinterNotFound, whether c may not do that or there is no such
// printer, and only then with domain.ErrManagedByBridge. read gives the request,
// and is called only for a caller with access. Changes of one printer wait for
// each other, and each is tried and saved on its own. Whatever it fails with, the
// saved access code is as before.
func (s *CredentialService) Update(ctx context.Context, c domain.Caller, printerID string, read func() (NewAccessCode, error)) (CredentialChange, error) {
	none := CredentialChange{}
	if !s.cfg.Auth.MayConfigurePrinter(ctx, c, printerID) {
		return none, domain.ErrPrinterNotFound
	}
	known, ok := s.cfg.Printers.Lookup(printerID)
	if !ok {
		return none, domain.ErrPrinterNotFound
	}
	p := s.direct[printerID]
	switch {
	case known.Management == domain.ManagementBridged:
		return none, domain.ErrManagedByBridge
	case known.Management != domain.ManagementDirect, p == nil:
		return none, domain.ErrPrinterNotFound // it has no access code
	}
	in, err := read()
	if err == nil {
		err = in.check()
	}
	if err != nil {
		return none, err
	}
	if s.cfg.Sealer == nil {
		return none, domain.ErrNoSealingKey
	}
	select {
	case p.busy <- struct{}{}:
	case <-ctx.Done():
		return none, ctx.Err()
	}
	defer func() { <-p.busy }()
	out, err := s.change(ctx, c, printerID, p, in)
	if err != nil {
		var refusal *domain.CredentialRefusal
		if errors.As(err, &refusal) {
			s.cfg.Logger.Info("a new access code was refused", "printer_id", printerID, "code", refusal.Code)
		}
		return none, err
	}
	return out, nil
}

func (s *CredentialService) change(ctx context.Context, c domain.Caller, printerID string, p *directPrinter, in NewAccessCode) (CredentialChange, error) {
	next := domain.PrinterCredential{AccessCode: in.AccessCode, SerialNumber: p.KnownSerial()}
	if next.SerialNumber == "" {
		old, err := s.Saved(ctx, printerID)
		if err != nil && !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrCredentialUnreadable) {
			return CredentialChange{}, err
		}
		next.SerialNumber = old.SerialNumber
	}
	out := CredentialChange{PrinterID: printerID}
	serial, err := p.Prober.ProbeCredential(ctx, next)
	switch {
	case err == nil:
		out.Verified, next.SerialNumber = true, serial
	case in.Force && errors.Is(err, domain.ErrPrinterUnreachable):
		out.Forced = true
	default:
		return CredentialChange{}, err
	}
	sealed, err := s.cfg.Sealer.Seal(printerID, next)
	if err != nil {
		return CredentialChange{}, err
	}
	// A caller that hangs up now does not leave it unknown whether it is saved.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), credentialSaveTimeout)
	defer cancel()
	if err := s.cfg.Store.SavePrinterCredential(sctx, sealed, domain.AuditEvent{
		EntityType: domain.AuditPrinter, EntityID: printerID, Action: "credentials_updated", Actor: c.Actor(),
		Metadata: map[string]string{"verified": strconv.FormatBool(out.Verified), "forced": strconv.FormatBool(out.Forced)},
	}); err != nil {
		return CredentialChange{}, err
	}
	p.Reload()
	s.cfg.Logger.Info("the access code was changed", "printer_id", printerID, "verified", out.Verified, "forced", out.Forced)
	if now, ok := s.cfg.Printers.Lookup(printerID); ok {
		out.Link = now.Link
	}
	return out, nil
}
