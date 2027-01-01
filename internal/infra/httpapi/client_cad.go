// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"net/http"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The live CAD designs (cad.go). What only a person may do is not here: this client
// has only a token, and is never one.

func cadPath(id, rest string) (string, error) {
	return queuePath("cad-designs", "live design", id, rest)
}

// StartCAD starts a live design.
func (c *Client) StartCAD(ctx context.Context, in CADStart) (*CADDesign, error) {
	out := &CADDesign{}
	return out, c.do(ctx, http.MethodPost, CADPath, nil, in, out)
}

func (c *Client) cad(ctx context.Context, method, id, rest string, in, out any) error {
	path, err := cadPath(id, rest)
	if err != nil {
		return err
	}
	return c.do(ctx, method, path, nil, in, out)
}

// GetCAD returns a live design.
func (c *Client) GetCAD(ctx context.Context, id string) (*CADDesign, error) {
	out := &CADDesign{}
	return out, c.cad(ctx, http.MethodGet, id, "", nil, out)
}

// GetCADDocument returns the design itself, in the editor's own format.
func (c *Client) GetCADDocument(ctx context.Context, id string) (*domain.CADDocument, error) {
	out := &domain.CADDocument{}
	return out, c.cad(ctx, http.MethodGet, id, "/document", nil, out)
}

// ClaimCAD makes the caller the only writer of its design.
func (c *Client) ClaimCAD(ctx context.Context, id string) (*CADDesign, error) {
	out := &CADDesign{}
	return out, c.cad(ctx, http.MethodPost, id, "/claim", struct{}{}, out)
}

// StepCAD does one step.
func (c *Client) StepCAD(ctx context.Context, id string, in CADStep) (*CADStepResult, error) {
	out := &CADStepResult{}
	return out, c.cad(ctx, http.MethodPost, id, "/steps", in, out)
}

// EndCAD ends a live design.
func (c *Client) EndCAD(ctx context.Context, id string) error {
	return c.cad(ctx, http.MethodPost, id, "/end", struct{}{}, nil)
}
