// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"net/http"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
)

// The live CAD designs (cad.go). What only a person may do is not here: this client
// has only a token or a certificate, and is never one.

func cadPath(id, rest string) (string, error) {
	return queuePath("cad-designs", "live design", id, rest)
}

// StartCAD starts a live design.
func (c *Client) StartCAD(ctx context.Context, in *replicatorv1.StartCADDesignRequest) (*replicatorv1.CADDesign, error) {
	out := &replicatorv1.CADDesign{}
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
func (c *Client) GetCAD(ctx context.Context, id string) (*replicatorv1.CADDesign, error) {
	out := &replicatorv1.CADDesign{}
	return out, c.cad(ctx, http.MethodGet, id, "", nil, out)
}

// GetCADDocument returns the design itself, in the editor's own format.
func (c *Client) GetCADDocument(ctx context.Context, id string) (*replicatorv1.CADDocument, error) {
	out := &replicatorv1.CADDocument{}
	return out, c.cad(ctx, http.MethodGet, id, "/document", nil, out)
}

// BindCAD connects a design to the live design that its agent started in Chat.
func (c *Client) BindCAD(ctx context.Context, id string, in *replicatorv1.BindCADDesignRequest) (*replicatorv1.CADDesign, error) {
	out := &replicatorv1.CADDesign{}
	return out, c.cad(ctx, http.MethodPost, id, "/bind", in, out)
}

// ClaimCAD makes the caller the only writer of its design.
func (c *Client) ClaimCAD(ctx context.Context, id string) (*replicatorv1.CADDesign, error) {
	out := &replicatorv1.CADDesign{}
	return out, c.cad(ctx, http.MethodPost, id, "/claim", struct{}{}, out)
}

// StepCAD does one step.
func (c *Client) StepCAD(ctx context.Context, id string, in *replicatorv1.CADStepRequest) (*replicatorv1.CADStepResult, error) {
	out := &replicatorv1.CADStepResult{}
	return out, c.cad(ctx, http.MethodPost, id, "/steps", in, out)
}

// EndCAD ends a live design.
func (c *Client) EndCAD(ctx context.Context, id string) error {
	return c.cad(ctx, http.MethodPost, id, "/end", struct{}{}, nil)
}
