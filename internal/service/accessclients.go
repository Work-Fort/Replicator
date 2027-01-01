package service

import (
	"slices"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Client is a caller with one token for any of the status, the stored files and
// the print queues of the named printers, as far as its permissions go. A token
// is never a person: what only a person may do is denied to it, whatever it is
// given.
type Client struct {
	Name, Token string
	// Permissions are some of domain.PermStatusRead, domain.QueuePermissions and
	// those of the files.
	Permissions []string
	// Printers are the printers the permissions are for, or UnassignedFiles for
	// the files that belong to none.
	Printers []string
}

// AddClients makes the clients known. It fails like NewAccessControl.
func (a *AccessControl) AddClients(clients ...Client) error {
	for _, cl := range clients {
		subject := "static-client:" + cl.Name
		if _, dup := a.files[subject]; cl.Name == "" || dup {
			return domain.Invalidf("client %q: the name is empty or given twice", cl.Name)
		}
		if len(cl.Permissions) == 0 {
			return domain.Invalidf("client %s has no permissions", cl.Name)
		}
		status, files, queue := false, map[string]bool{}, map[string]bool{}
		for _, p := range cl.Permissions {
			switch {
			case p == domain.PermStatusRead:
				status = true
			case slices.Contains(artifactPermissions, p):
				files[p] = true
			case slices.Contains(domain.QueuePermissions, p):
				queue[p] = true
			default:
				return domain.Invalidf("client %s: %q is no permission", cl.Name, p)
			}
		}
		var scope domain.ArtifactScope
		for _, id := range cl.Printers {
			if id == UnassignedFiles {
				scope.Unassigned = true
				continue
			}
			if err := domain.CheckPrinterID(id); err != nil {
				return domain.Explain(err, "client %s", cl.Name)
			}
			scope.Printers = append(scope.Printers, id)
		}
		if err := a.add("client "+cl.Name, cl.Token, domain.Caller{Subject: subject, Type: domain.ActorService}); err != nil {
			return err
		}
		a.files[subject] = artifactGrant{permissions: files, scope: scope}
		a.grants[subject], a.queue[subject] = map[string]bool{}, map[string]map[string]bool{}
		for _, id := range scope.Printers {
			a.grants[subject][id] = status
			a.queue[subject][id] = queue
		}
	}
	return nil
}
