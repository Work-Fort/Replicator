package service

import (
	"context"
	"slices"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Everything stands for all printers in OIDCGrant.Printers, for all
// permissions in Permissions, and for every person in Subject.
const Everything = "*"

// OIDCGrant is what a caller with a signed token may do. The grants that fit a
// caller add up.
type OIDCGrant struct {
	// Subject is the exact subject, or Everything for every person who is
	// signed in: never an agent, a service or a token on behalf of somebody.
	Subject string
	// Printers are the printers the permissions are for. Everything is all of
	// them, and UnassignedFiles the files that belong to none.
	Printers []string
	// Permissions are some of domain.PermStatusRead, domain.PermPrinterBridge,
	// domain.PermPrinterConfigure, domain.QueuePermissions and those of the files, or Everything.
	Permissions []string
}

func (g OIDCGrant) check() error {
	if g.Subject == "" {
		return domain.Invalidf("a grant has no subject")
	}
	if len(g.Permissions) == 0 {
		return domain.Invalidf("the grant of %q has no permissions", g.Subject)
	}
	for _, p := range g.Permissions {
		if p != Everything && p != domain.PermStatusRead && p != domain.PermPrinterBridge && p != domain.PermPrinterConfigure && !slices.Contains(artifactPermissions, p) && !slices.Contains(domain.QueuePermissions, p) {
			return domain.Invalidf("the grant of %q: %q is no permission", g.Subject, p)
		}
	}
	for _, id := range g.Printers {
		if id == Everything || id == UnassignedFiles {
			continue
		}
		if err := domain.CheckPrinterID(id); err != nil {
			return domain.Explain(err, "the grant of %q", g.Subject)
		}
	}
	return nil
}

// gives reports whether g gives c the permission, for whichever printers.
func (g OIDCGrant) gives(c domain.Caller, permission string) bool {
	if g.Subject == Everything {
		if !c.InteractiveHuman() {
			return false
		}
	} else if g.Subject != c.Subject {
		return false
	}
	return slices.Contains(g.Permissions, Everything) || slices.Contains(g.Permissions, permission)
}

// AddOIDC has the tokens that v vouches for accepted, with these grants. It
// fails with domain.ErrInvalidInput.
func (a *AccessControl) AddOIDC(v domain.TokenVerifier, grants ...OIDCGrant) error {
	for _, g := range grants {
		if err := g.check(); err != nil {
			return err
		}
	}
	a.oidc, a.signed = v, grants
	return nil
}

// granted is what c, a caller with a signed token, has the permission for. Its
// subject is not one of the configuration's, even where the two are the same.
func (a *AccessControl) granted(c domain.Caller, permission string) domain.ArtifactScope {
	var out domain.ArtifactScope
	for _, g := range a.signed {
		if !g.gives(c, permission) {
			continue
		}
		for _, id := range g.Printers {
			switch id {
			case Everything:
				out.AllPrinters = true
			case UnassignedFiles:
				out.Unassigned = true
			default:
				out.Printers = append(out.Printers, id)
			}
		}
	}
	return out
}

// MayBridge implements domain.BridgeAuthorizer. A caller of the configuration, the
// operator too, has no identity that a printer could belong to.
func (a *AccessControl) MayBridge(_ context.Context, c domain.Caller, printerID string) bool {
	if c.Issuer == "" || c.Subject == "" {
		return false
	}
	if printerID == "" {
		return a.may(c, domain.PermPrinterBridge)
	}
	return a.granted(c, domain.PermPrinterBridge).Covers(printerID)
}

// MayConfigurePrinter implements domain.PrinterConfigureAuthorizer. Who is not a
// person who is there in person may not, whatever the grants say.
func (a *AccessControl) MayConfigurePrinter(_ context.Context, c domain.Caller, printerID string) bool {
	return c.InteractiveHuman() && a.granted(c, domain.PermPrinterConfigure).Covers(printerID)
}

var _ interface {
	domain.BridgeAuthorizer
	domain.PrinterConfigureAuthorizer
	domain.QueueAuthorizer
	domain.StatusReadAuthorizer
	Authenticate(ctx context.Context, token string) (domain.Caller, error)
} = (*AccessControl)(nil)
