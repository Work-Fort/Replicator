package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"slices"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// MinTokenLen is the shortest token that is accepted in the configuration.
const MinTokenLen = 32

// StatusReader is a caller that may read the status of the named printers,
// and nothing else.
type StatusReader struct {
	Name, Token string
	Printers    []string
}

// AccessControl knows the callers by their bearer tokens, and what each may
// read. With no token configured there is nobody to tell apart: every caller
// is the operator, and who reaches the listener is the only protection.
type AccessControl struct {
	tokens []callerToken
	grants map[string]map[string]bool            // by subject, then printer ID
	files  map[string]artifactGrant              // by subject
	queue  map[string]map[string]map[string]bool // by subject, printer ID, then permission
	oidc   domain.TokenVerifier                  // nil for none
	signed []OIDCGrant                           // for the callers of oidc
}

// QueueClient is a caller that may use the print queues of the named printers,
// as far as its permissions go, and nothing else. A token is never a person:
// what only a person may do is denied to it, whatever it is given.
type QueueClient struct {
	Name, Token string
	// Permissions are some of domain.QueuePermissions.
	Permissions []string
	Printers    []string
}

// AddQueueClients makes the clients known. It fails like NewAccessControl.
func (a *AccessControl) AddQueueClients(clients ...QueueClient) error {
	for _, cl := range clients {
		subject := "queue-client:" + cl.Name
		if _, dup := a.queue[subject]; cl.Name == "" || dup {
			return domain.Invalidf("queue client %q: the name is empty or given twice", cl.Name)
		}
		if err := a.add("queue client "+cl.Name, cl.Token, domain.Caller{Subject: subject, Type: domain.ActorService}); err != nil {
			return err
		}
		perms := map[string]bool{}
		for _, p := range cl.Permissions {
			if !slices.Contains(domain.QueuePermissions, p) {
				return domain.Invalidf("queue client %s: %q is no permission", cl.Name, p)
			}
			perms[p] = true
		}
		a.queue[subject] = map[string]map[string]bool{}
		for _, id := range cl.Printers {
			if err := domain.CheckPrinterID(id); err != nil {
				return domain.Explain(err, "queue client %s", cl.Name)
			}
			a.queue[subject][id] = perms
		}
	}
	return nil
}

// MayUseQueue implements domain.QueueAuthorizer. The operator has every
// permission, which is not all it takes for what only a person may do.
func (a *AccessControl) MayUseQueue(_ context.Context, c domain.Caller, permission, printerID string) bool {
	if c.Issuer != "" {
		return a.granted(c, permission).Covers(printerID)
	}
	return c.Operator || a.queue[c.Subject][printerID][permission]
}

func (a *AccessControl) add(what, token string, c domain.Caller) error {
	if len(token) < MinTokenLen {
		return domain.Invalidf("the token of %s is shorter than %d characters", what, MinTokenLen)
	}
	sum := sha256.Sum256([]byte(token))
	for _, t := range a.tokens {
		if t.sum == sum {
			return domain.Invalidf("the token of %s is also that of another caller", what)
		}
	}
	a.tokens = append(a.tokens, callerToken{sum, c})
	return nil
}

// ArtifactClient is a caller that may use the stored files, and nothing else:
// no printer, no status, no camera.
type ArtifactClient struct {
	Name, Token string
	// Permissions are some of domain.PermArtifactsCreate and the others.
	Permissions []string
	// Printers are the printers whose files the permissions are for, or
	// UnassignedFiles for the files that belong to none.
	Printers []string
}

// UnassignedFiles stands among the printers of an ArtifactClient for the
// files that belong to no printer.
const UnassignedFiles = "unassigned"

type artifactGrant struct {
	permissions map[string]bool
	scope       domain.ArtifactScope
}

type callerToken struct {
	sum    [sha256.Size]byte
	caller domain.Caller
}

// NewAccessControl returns the access control for an operator's token (""
// for none), the status readers and the artifact clients. It fails with domain.ErrInvalidInput; the
// error never holds a token.
func NewAccessControl(operatorToken string, readers []StatusReader, clients ...ArtifactClient) (*AccessControl, error) {
	a := &AccessControl{grants: map[string]map[string]bool{}, files: map[string]artifactGrant{}, queue: map[string]map[string]map[string]bool{}}
	if operatorToken != "" {
		if err := a.add("the operator", operatorToken, operator); err != nil {
			return nil, err
		}
	}
	for _, r := range readers {
		subject := "reader:" + r.Name
		if r.Name == "" || a.grants[subject] != nil {
			return nil, domain.Invalidf("status reader %q: the name is empty or given twice", r.Name)
		}
		if err := a.add("status reader "+r.Name, r.Token, domain.Caller{Subject: subject}); err != nil {
			return nil, err
		}
		a.grants[subject] = map[string]bool{}
		for _, id := range r.Printers {
			if err := domain.CheckPrinterID(id); err != nil {
				return nil, domain.Explain(err, "status reader %s", r.Name)
			}
			a.grants[subject][id] = true
		}
	}
	for _, cl := range clients {
		subject := "client:" + cl.Name
		if _, dup := a.files[subject]; cl.Name == "" || dup {
			return nil, domain.Invalidf("artifact client %q: the name is empty or given twice", cl.Name)
		}
		if err := a.add("artifact client "+cl.Name, cl.Token, domain.Caller{Subject: subject}); err != nil {
			return nil, err
		}
		g := artifactGrant{permissions: map[string]bool{}}
		for _, p := range cl.Permissions {
			if !slices.Contains(artifactPermissions, p) {
				return nil, domain.Invalidf("artifact client %s: %q is no permission", cl.Name, p)
			}
			g.permissions[p] = true
		}
		for _, id := range cl.Printers {
			if id == UnassignedFiles {
				g.scope.Unassigned = true
				continue
			}
			if err := domain.CheckPrinterID(id); err != nil {
				return nil, domain.Explain(err, "artifact client %s", cl.Name)
			}
			g.scope.Printers = append(g.scope.Printers, id)
		}
		a.files[subject] = g
	}
	return a, nil
}

var artifactPermissions = []string{
	domain.PermArtifactsCreate, domain.PermArtifactsRead, domain.PermArtifactsDelete,
	domain.PermStorageTotals, domain.PermStorageImpact,
}

var operator = domain.Caller{Subject: "operator", Operator: true}

// TokensRequired reports whether a request needs a token.
func (a *AccessControl) TokensRequired() bool { return len(a.tokens) > 0 || a.oidc != nil }

// Authenticate returns the caller with the bearer token: one of the
// configuration, else one that the verifier of AddOIDC vouches for. It fails
// with domain.ErrUnauthenticated.
func (a *AccessControl) Authenticate(ctx context.Context, token string) (domain.Caller, error) {
	if !a.TokensRequired() {
		return operator, nil
	}
	sum := sha256.Sum256([]byte(token))
	var found *domain.Caller
	for i := range a.tokens {
		if subtle.ConstantTimeCompare(sum[:], a.tokens[i].sum[:]) == 1 {
			found = &a.tokens[i].caller
		}
	}
	switch {
	case found != nil:
		return *found, nil
	case a.oidc == nil || token == "":
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	c, err := a.oidc.VerifyToken(ctx, token)
	if err != nil {
		return domain.Caller{}, err
	}
	if c.Issuer == "" || c.Subject == "" || c.Operator {
		// It would be taken for a caller of the configuration.
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	return c, nil
}

// MayReadStatus implements domain.StatusReadAuthorizer.
func (a *AccessControl) MayReadStatus(_ context.Context, c domain.Caller, printerID string) bool {
	if c.Issuer != "" {
		return a.granted(c, domain.PermStatusRead).Covers(printerID)
	}
	return c.Operator || a.grants[c.Subject][printerID]
}

var _ domain.StorageUsageAuthorizer = (*AccessControl)(nil)

func (a *AccessControl) may(c domain.Caller, permission string) bool {
	if c.Issuer != "" {
		return slices.ContainsFunc(a.signed, func(g OIDCGrant) bool { return g.gives(c, permission) })
	}
	return c.Operator || a.files[c.Subject].permissions[permission]
}

// scope is what c has the permission for.
func (a *AccessControl) scope(c domain.Caller, permission string) domain.ArtifactScope {
	switch {
	case c.Issuer != "":
		return a.granted(c, permission)
	case c.Operator:
		return domain.ArtifactScope{All: true}
	case a.may(c, permission):
		return a.files[c.Subject].scope
	}
	return domain.ArtifactScope{}
}

// MayCreateArtifacts implements domain.ArtifactAuthorizer.
func (a *AccessControl) MayCreateArtifacts(_ context.Context, c domain.Caller) bool {
	return a.may(c, domain.PermArtifactsCreate)
}

// ArtifactStoreScope implements domain.ArtifactAuthorizer.
func (a *AccessControl) ArtifactStoreScope(_ context.Context, c domain.Caller) domain.ArtifactScope {
	return a.scope(c, domain.PermArtifactsCreate)
}

// ArtifactReadScope implements domain.ArtifactAuthorizer.
func (a *AccessControl) ArtifactReadScope(_ context.Context, c domain.Caller) domain.ArtifactScope {
	return a.scope(c, domain.PermArtifactsRead)
}

// ArtifactDeleteScope implements domain.ArtifactAuthorizer.
func (a *AccessControl) ArtifactDeleteScope(_ context.Context, c domain.Caller) domain.ArtifactScope {
	return a.scope(c, domain.PermArtifactsDelete)
}

// MayReadStorageTotals implements domain.StorageUsageAuthorizer.
func (a *AccessControl) MayReadStorageTotals(_ context.Context, c domain.Caller) bool {
	return a.may(c, domain.PermStorageTotals)
}

// MaySeeCleanupImpact implements domain.StorageUsageAuthorizer.
func (a *AccessControl) MaySeeCleanupImpact(_ context.Context, c domain.Caller) bool {
	return a.may(c, domain.PermStorageImpact)
}
