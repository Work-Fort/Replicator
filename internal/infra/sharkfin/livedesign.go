// SPDX-License-Identifier: Apache-2.0

package sharkfin

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"google.golang.org/protobuf/proto"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// maxAnswer bounds an answer.
const maxAnswer = 1 << 20

// LiveDesignConfig is what LiveDesigns works with. All but ServiceURL is required.
type LiveDesignConfig struct {
	// URL is the base URL of the server, where it takes the tokens of the callers.
	// ServiceURL is that of its listener for client certificates, where Replicator asks its
	// own questions. Empty: URL, for a server with one listener for both.
	URL, ServiceURL string
	// Service presents Replicator's client certificate, and is used for its own
	// questions only, which need the capability sharkfin:live_designs:check_access.
	Service *http.Client
	// Delegated must not present one: it sends the token of a caller, and Sharkfin
	// has to decide by that alone. Neither may follow redirects.
	Delegated *http.Client
}

// LiveDesigns implements domain.LiveDesigns. What a caller does is done with the
// caller's own token, so nobody gets from Replicator what Sharkfin refuses them.
type LiveDesigns struct{ cfg LiveDesignConfig }

var _ domain.LiveDesigns = (*LiveDesigns)(nil)

// NewLiveDesigns returns the live designs of a server.
func NewLiveDesigns(cfg LiveDesignConfig) *LiveDesigns {
	if cfg.ServiceURL == "" {
		cfg.ServiceURL = cfg.URL
	}
	cfg.URL, cfg.ServiceURL = strings.TrimRight(cfg.URL, "/"), strings.TrimRight(cfg.ServiceURL, "/")
	return &LiveDesigns{cfg}
}

// StartLiveDesign implements domain.LiveDesigns.
func (l *LiveDesigns) StartLiveDesign(ctx context.Context, c domain.Credential, channel, title, previewRef string) (domain.LiveDesign, error) {
	var out sharkfinv1.LiveDesignSession
	err := l.as(ctx, c, http.MethodPost, "", &sharkfinv1.StartLiveDesignRequest{Channel: channel, Title: title, Kind: "cad_live", PreviewRef: previewRef}, &out)
	if err != nil {
		return domain.LiveDesign{}, fmt.Errorf("start the live design: %w", err)
	}
	if out.GetId() == "" || out.GetMessageId() == 0 {
		return domain.LiveDesign{}, fmt.Errorf("start the live design: the answer is not complete: %w", domain.ErrCADPeer)
	}
	return domain.LiveDesign{ID: out.GetId(), ChannelID: out.GetChannelId(), PreviewRef: previewRef, MessageID: out.GetMessageId()}, nil
}

// PublishStep implements domain.LiveDesigns.
func (l *LiveDesigns) PublishStep(ctx context.Context, c domain.Credential, d domain.LiveDesign) error {
	if err := l.as(ctx, c, http.MethodPatch, "/"+url.PathEscape(d.ID), &sharkfinv1.PublishLiveDesignRevisionRequest{}, nil); err != nil {
		return fmt.Errorf("publish the revision: %w", err)
	}
	return nil
}

// EndLiveDesign implements domain.LiveDesigns.
func (l *LiveDesigns) EndLiveDesign(ctx context.Context, c domain.Credential, d domain.LiveDesign) error {
	if err := l.as(ctx, c, http.MethodPost, "/"+url.PathEscape(d.ID)+"/end", &sharkfinv1.EndLiveDesignRequest{}, nil); err != nil {
		return fmt.Errorf("end the live design: %w", err)
	}
	return nil
}

// CheckMayWrite implements domain.LiveDesigns. Sharkfin says it of the caller of this
// request only, and the answer has to be about the same design in the same channel.
func (l *LiveDesigns) CheckMayWrite(ctx context.Context, c domain.Credential, d domain.LiveDesign) error {
	if d.ID == "" {
		return domain.ErrAccessDenied
	}
	var out sharkfinv1.LiveDesignSession
	if err := l.as(ctx, c, http.MethodGet, "/"+url.PathEscape(d.ID), nil, &out); err != nil {
		return fmt.Errorf("ask whether the caller may write in the channel: %w", err)
	}
	switch {
	case out.GetId() != d.ID || out.GetChannelId() != d.ChannelID || out.GetPreviewRef() != d.PreviewRef:
		return domain.ErrAccessDenied
	case out.GetStatus() == "ended":
		return domain.ErrCADEnded
	case out.GetStatus() != "live" || !out.GetCanWrite():
		return domain.ErrAccessDenied
	}
	return nil
}

// Stands implements domain.LiveDesigns. The question names no person: Sharkfin has the
// owner. Only its own word for it ends a design, so a status such as 404, which a server
// without this route gives, is an error.
func (l *LiveDesigns) Stands(ctx context.Context, d domain.LiveDesign) (bool, error) {
	stands, _, err := l.checkOwner(ctx, d, "")
	return stands, err
}

// CheckOwnerMayWrite implements domain.LiveDesigns.
func (l *LiveDesigns) CheckOwnerMayWrite(ctx context.Context, d domain.LiveDesign, ownerAuthID string) error {
	if d.ID == "" || d.ChannelID == "" || d.PreviewRef == "" || ownerAuthID == "" {
		return domain.ErrAccessDenied // Sharkfin would not compare what is left out
	}
	stands, writes, err := l.checkOwner(ctx, d, ownerAuthID)
	if err == nil && (!stands || !writes) {
		return domain.ErrAccessDenied
	}
	return err
}

// checkOwner asks whether the session stands, and whether its owner may write in the
// channel. With an auth ID, it does not stand if its owner is somebody else.
func (l *LiveDesigns) checkOwner(ctx context.Context, d domain.LiveDesign, ownerAuthID string) (stands, writes bool, err error) {
	in := &sharkfinv1.CheckLiveDesignOwnerSessionRequest{SessionId: d.ID, ChannelId: d.ChannelID, PreviewRef: d.PreviewRef, ExpectedOwnerAuthId: ownerAuthID}
	status, b, err := l.ask(ctx, "/api/v1/live-designs/owner-check", in)
	if err != nil {
		return false, false, fmt.Errorf("check the session of the live design: %w", err)
	}
	var out sharkfinv1.CheckLiveDesignOwnerSessionResponse
	if status != http.StatusOK || wire.Unmarshal(b, &out) != nil {
		return false, false, fmt.Errorf("check the session of the live design: HTTP %d (Replicator needs the capability sharkfin:live_designs:check_access): %w", status, domain.ErrCADPeer)
	}
	switch {
	case out.GetOutcome() == "inactive":
		return false, false, nil
	case out.GetOutcome() == "live" && out.GetStatus() == "live" && out.GetSessionId() == d.ID:
		return true, out.GetCanWrite(), nil
	}
	return false, false, fmt.Errorf("check the session of the live design: Chat cannot tell now: %w", domain.ErrCADPeer)
}

// MaySee implements domain.LiveDesigns.
func (l *LiveDesigns) MaySee(ctx context.Context, previewRef, issuer, subject string) (bool, error) {
	in := &sharkfinv1.CheckLiveDesignAccessRequest{PreviewRef: previewRef, Issuer: issuer, Subject: subject}
	status, b, err := l.ask(ctx, "/api/v1/live-designs/access-check", in)
	if err != nil {
		return false, fmt.Errorf("check the access to the live design: %w", err)
	}
	var out sharkfinv1.CheckLiveDesignAccessResponse
	if status != http.StatusOK || wire.Unmarshal(b, &out) != nil {
		return false, fmt.Errorf("check the access to the live design: HTTP %d (Replicator needs the capability sharkfin:live_designs:check_access): %w", status, domain.ErrCADPeer)
	}
	return out.GetAllowed(), nil
}

// ask sends a question of Replicator's own.
func (l *LiveDesigns) ask(ctx context.Context, path string, in proto.Message) (int, []byte, error) {
	return l.send(ctx, l.cfg.Service, "", http.MethodPost, l.cfg.ServiceURL+path, in)
}

// as sends a request about the live designs with the caller's token.
func (l *LiveDesigns) as(ctx context.Context, c domain.Credential, method, path string, in, out proto.Message) error {
	if c.Token == "" {
		return domain.ErrAccessDenied
	}
	status, b, err := l.send(ctx, l.cfg.Delegated, c.Token, method, l.cfg.URL+"/api/v1/live-designs"+path, in)
	switch {
	case err != nil:
		return err
	case status == http.StatusConflict:
		return domain.ErrCADEnded
	case status == http.StatusBadRequest:
		return domain.Invalidf("Chat does not accept the channel or the title")
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusNotFound:
		return domain.ErrAccessDenied
	case status != http.StatusOK && status != http.StatusCreated:
		return fmt.Errorf("HTTP %d: %w", status, domain.ErrCADPeer)
	case out == nil:
		return nil
	}
	if err := wire.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the answer cannot be read: %w", domain.ErrCADPeer)
	}
	return nil
}

// send returns the status and the body. No error holds an address, a token or what
// the server wrote.
func (l *LiveDesigns) send(ctx context.Context, client *http.Client, token, method, address string, in proto.Message) (int, []byte, error) {
	var body io.Reader
	if in != nil {
		b, err := wire.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return 0, nil, fmt.Errorf("the configured URL is not valid: %w", domain.ErrCADPeer)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w: %w", sendError(ctx, err), domain.ErrCADPeer)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return 0, nil, fmt.Errorf("no complete answer: %w", domain.ErrCADPeer)
	}
	return resp.StatusCode, b, nil
}
