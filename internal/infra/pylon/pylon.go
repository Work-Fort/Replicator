// SPDX-License-Identifier: Apache-2.0

// Package pylon registers the viewers' side of the live CAD designs with Pylon, each
// as an endpoint and a preview target of its own. It implements domain.CADPreviews.
//
// Pylon knows Replicator by its client certificate. Nothing here is done for a caller.
package pylon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"google.golang.org/protobuf/proto"

	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// endpointName is the name of every endpoint. They differ in source_ref, which is
// the design's ID.
const endpointName = "cad-live"

// maxAnswer bounds an answer.
const maxAnswer = 1 << 20

// Config is what a Previews works with. All is required.
type Config struct {
	// URL is Pylon's base URL.
	URL string
	// Source is the endpoint source that Pylon has for the client certificate, and
	// ProjectID the project that the endpoints belong to.
	Source, ProjectID string
	// HTTP presents the client certificate. It must not follow redirects.
	HTTP *http.Client
}

// Previews implements domain.CADPreviews.
type Previews struct{ cfg Config }

var _ domain.CADPreviews = (*Previews)(nil)

// New returns the previews of a Pylon.
func New(cfg Config) *Previews {
	cfg.URL = strings.TrimRight(cfg.URL, "/")
	return &Previews{cfg}
}

func (p *Previews) entry(designID string, at domain.CADAddress) *pylonv1.EndpointEntry {
	return &pylonv1.EndpointEntry{
		Source: p.cfg.Source, SourceRef: designID, Name: endpointName, ProjectId: p.cfg.ProjectID,
		Protocol: pylonv1.RouteProtocol_ROUTE_PROTOCOL_HTTP, State: pylonv1.EndpointState_ENDPOINT_STATE_AVAILABLE,
		Address: &pylonv1.EndpointAddress{Host: at.Host, Port: uint32(at.Port)}, // #nosec G115 -- the port of a listener
	}
}

// Publish implements domain.CADPreviews.
func (p *Previews) Publish(ctx context.Context, designID string, at domain.CADAddress) (domain.CADPreview, error) {
	var created pylonv1.CreateEndpointResponse
	if err := p.do(ctx, http.MethodPost, "/v1/endpoints", &pylonv1.CreateEndpointRequest{Endpoint: p.entry(designID, at)}, &created); err != nil {
		return domain.CADPreview{}, fmt.Errorf("register the endpoint: %w", err)
	}
	out := domain.CADPreview{EndpointID: created.GetEndpoint().GetEndpointId()}
	var target pylonv1.CreatePreviewTargetResponse
	if err := p.do(ctx, http.MethodPost, "/v1/preview-targets", &pylonv1.CreatePreviewTargetRequest{
		Target: &pylonv1.CreatePreviewTargetRequest_Local{Local: &pylonv1.LocalPreviewTarget{EndpointId: out.EndpointID}},
	}, &target); err != nil {
		return out, fmt.Errorf("register the preview target: %w", err)
	}
	if out.Ref = target.GetPreviewRef(); out.EndpointID == "" || out.Ref == "" {
		return out, fmt.Errorf("the answer of Pylon is not complete: %w", domain.ErrCADPeer)
	}
	return out, nil
}

// Move implements domain.CADPreviews.
func (p *Previews) Move(ctx context.Context, preview domain.CADPreview, at domain.CADAddress) error {
	path := "/v1/endpoints/" + url.PathEscape(preview.EndpointID)
	var now pylonv1.GetEndpointResponse
	if err := p.do(ctx, http.MethodGet, path, nil, &now); err != nil {
		return fmt.Errorf("read the endpoint: %w", err)
	}
	if err := p.do(ctx, http.MethodPatch, path, &pylonv1.UpdateEndpointRequest{
		EndpointId: preview.EndpointID, Endpoint: p.entry(now.GetEndpoint().GetSourceRef(), at), BaseRevision: now.GetEndpoint().GetRevision(),
	}, nil); err != nil {
		return fmt.Errorf("move the endpoint: %w", err)
	}
	return nil
}

// Unpublish implements domain.CADPreviews. The target goes first, which ends the
// previews of it at once.
func (p *Previews) Unpublish(ctx context.Context, designID string, preview domain.CADPreview) error {
	if preview.Ref != "" {
		if err := p.do(ctx, http.MethodDelete, "/v1/preview-targets/"+url.PathEscape(preview.Ref), nil, nil); err != nil && !errors.Is(err, errNotFound) {
			return fmt.Errorf("remove the preview target: %w", err)
		}
	}
	// An endpoint whose registration got no answer is known only by the design.
	query := url.Values{"source": {p.cfg.Source}, "source_ref": {designID}}
	var list pylonv1.ListEndpointsResponse
	if err := p.do(ctx, http.MethodGet, "/v1/endpoints?"+query.Encode(), nil, &list); err != nil {
		return fmt.Errorf("list the endpoints: %w", err)
	}
	for _, e := range list.GetEndpoints() {
		if e.GetSource() != p.cfg.Source || e.GetSourceRef() != designID {
			continue
		}
		if err := p.do(ctx, http.MethodDelete, "/v1/endpoints/"+url.PathEscape(e.GetEndpointId()), nil, nil); err != nil && !errors.Is(err, errNotFound) {
			return fmt.Errorf("remove the endpoint: %w", err)
		}
	}
	return nil
}

var errNotFound = errors.New("Pylon has no such thing")

// do sends one request. No error holds an address or what Pylon wrote.
func (p *Previews) do(ctx context.Context, method, path string, in, out proto.Message) error {
	var body io.Reader
	if in != nil {
		b, err := wire.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.cfg.URL+path, body)
	if err != nil {
		return fmt.Errorf("the configured URL is not valid: %w", domain.ErrCADPeer)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.cfg.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("no answer from Pylon: %w", domain.ErrCADPeer)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	switch {
	case err != nil:
		return fmt.Errorf("no complete answer from Pylon: %w", domain.ErrCADPeer)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %w", errNotFound, domain.ErrCADPeer)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("Pylon answered HTTP %d: %w", resp.StatusCode, domain.ErrCADPeer)
	case out == nil:
		return nil
	}
	if err := wire.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the answer of Pylon cannot be read: %w", domain.ErrCADPeer)
	}
	return nil
}
