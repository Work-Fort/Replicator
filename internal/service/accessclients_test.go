package service

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestClients(t *testing.T) {
	const token, op, planner = "client-0123456789-0123456789-0123", "operator-0123456789-0123456789-0", "queue-0123456789-0123456789-01234"
	a, err := NewAccessControl(op, []StatusReader{{Name: "cad", Token: "reader-0123456789-0123456789-0123", Printers: []string{"prt_b"}}},
		ArtifactClient{Name: "cad", Token: "files-0123456789-0123456789-01234", Permissions: []string{domain.PermArtifactsRead}, Printers: []string{"prt_b"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddQueueClients(QueueClient{Name: "cad", Token: planner, Permissions: domain.QueuePermissions, Printers: []string{"prt_b"}}); err != nil {
		t.Fatal(err)
	}
	// Every permission there is, and the same name as the callers of prt_b.
	perms := slices.Concat([]string{domain.PermStatusRead}, artifactPermissions, domain.QueuePermissions)
	if err := a.AddClients(Client{Name: "cad", Token: token, Permissions: perms, Printers: []string{"prt_a", UnassignedFiles}}); err != nil {
		t.Fatal(err)
	}
	const other = "another-0123456789-0123456789-012"
	read := []string{domain.PermStatusRead}
	for name, c := range map[string]Client{
		"no name":               {Token: other, Permissions: read},
		"name given twice":      {Name: "cad", Token: other, Permissions: read},
		"short token":           {Name: "a", Token: "hush-0123", Permissions: read},
		"no token":              {Name: "a", Permissions: read},
		"operator's token":      {Name: "a", Token: op, Permissions: read},
		"queue client's token":  {Name: "a", Token: planner, Permissions: read},
		"no permissions":        {Name: "a", Token: other},
		"unknown permission":    {Name: "a", Token: other, Permissions: []string{"queue:everything"}},
		"all permissions":       {Name: "a", Token: other, Permissions: []string{Everything}},
		"permission to bridge":  {Name: "a", Token: other, Permissions: []string{domain.PermPrinterBridge}},
		"printer that is no ID": {Name: "a", Token: other, Permissions: read, Printers: []string{"bad id"}},
		"all printers":          {Name: "a", Token: other, Permissions: read, Printers: []string{Everything}},
		"reserved printer ID":   {Name: "a", Token: other, Permissions: read, Printers: []string{domain.LegacyPrinterID}},
	} {
		err := a.AddClients(c)
		if !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		} else if c.Token != "" && strings.Contains(err.Error(), c.Token) {
			t.Errorf("%s: the error has the token: %v", name, err)
		}
	}
	if _, err := a.Authenticate(t.Context(), other); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("the token of a refused client: %v", err)
	}

	c, err := a.Authenticate(t.Context(), token)
	if err != nil || c.InteractiveHuman() || c.DirectHumanSession || c.Operator || c.Issuer != "" || c.Type != domain.ActorService || c.Actor().Type != domain.ActorService {
		t.Fatalf("caller %+v (%v)", c, err)
	}
	for id, want := range map[string]bool{"prt_a": true, "prt_b": false, UnassignedFiles: false, "": false} {
		if got := a.MayReadStatus(t.Context(), c, id); got != want {
			t.Errorf("status of %q: %v", id, got)
		}
		for _, p := range domain.QueuePermissions {
			if got := a.MayUseQueue(t.Context(), c, p, id); got != want {
				t.Errorf("%s at %q: %v", p, id, got)
			}
		}
	}
	for name, s := range map[string]domain.ArtifactScope{
		"store": a.ArtifactStoreScope(t.Context(), c), "read": a.ArtifactReadScope(t.Context(), c), "delete": a.ArtifactDeleteScope(t.Context(), c),
	} {
		if !s.Covers("prt_a") || !s.Covers("") || s.Covers("prt_b") {
			t.Errorf("%s: %+v", name, s)
		}
	}
	if !a.MayCreateArtifacts(t.Context(), c) || !a.MayReadStorageTotals(t.Context(), c) || !a.MaySeeCleanupImpact(t.Context(), c) {
		t.Error("a permission of the files is missing")
	}
	if a.MayBridge(t.Context(), c, "") || a.MayBridge(t.Context(), c, "prt_a") {
		t.Error("a client may connect a bridge")
	}
}

// Each permission gives what it says and nothing else.
func TestClientPermissionsAreSeparate(t *testing.T) {
	const token = "client-0123456789-0123456789-0123"
	all := slices.Concat([]string{domain.PermStatusRead}, artifactPermissions, domain.QueuePermissions)
	for _, given := range all {
		a, err := NewAccessControl("", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.AddClients(Client{Name: "one", Token: token, Permissions: []string{given}, Printers: []string{"prt_a"}}); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		c, err := a.Authenticate(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		has := map[string]bool{
			domain.PermStatusRead:      a.MayReadStatus(ctx, c, "prt_a"),
			domain.PermArtifactsCreate: a.MayCreateArtifacts(ctx, c) && a.ArtifactStoreScope(ctx, c).Covers("prt_a"),
			domain.PermArtifactsRead:   a.ArtifactReadScope(ctx, c).Covers("prt_a"),
			domain.PermArtifactsDelete: a.ArtifactDeleteScope(ctx, c).Covers("prt_a"),
			domain.PermStorageTotals:   a.MayReadStorageTotals(ctx, c),
			domain.PermStorageImpact:   a.MaySeeCleanupImpact(ctx, c),
		}
		for _, p := range domain.QueuePermissions {
			has[p] = a.MayUseQueue(ctx, c, p, "prt_a")
		}
		for _, p := range all {
			if has[p] != (p == given) {
				t.Errorf("with %s: %s is %v", given, p, has[p])
			}
		}
	}
}
