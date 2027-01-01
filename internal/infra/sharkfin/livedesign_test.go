// SPDX-License-Identifier: Apache-2.0

package sharkfin

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

type marked struct{ name string }

func (m marked) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Client", m.name)
	return http.DefaultTransport.RoundTrip(r)
}

func TestLiveDesigns(t *testing.T) {
	status, answer := http.StatusOK, ""
	var last *http.Request
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last, body = r, string(b)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	l := NewLiveDesigns(LiveDesignConfig{URL: server.URL, Service: &http.Client{Transport: marked{"service"}}, Delegated: &http.Client{Transport: marked{"delegated"}}})
	ctx := t.Context()
	agent := domain.Credential{Caller: domain.Caller{Issuer: "i", Subject: "agent"}, Token: "token-of-the-agent"}
	d := domain.LiveDesign{ID: "ld_1", MessageID: 7}
	sent := func(what, client, token, method, path string) {
		t.Helper()
		if last.Header.Get("X-Client") != client || last.Header.Get("Authorization") != token || last.Method != method || last.URL.Path != path {
			t.Errorf("%s: %s %s with %q, %q", what, last.Method, last.URL.Path, last.Header.Get("X-Client"), last.Header.Get("Authorization"))
		}
	}
	const bearer = "Bearer token-of-the-agent"

	answer = `{"id":"ld_1","channel_id":"ch","message_id":"7"}`
	got, err := l.StartLiveDesign(ctx, agent, "cad", "Part", "pvref_1")
	if err != nil || got != (domain.LiveDesign{ID: "ld_1", ChannelID: "ch", PreviewRef: "pvref_1", MessageID: 7}) {
		t.Errorf("StartLiveDesign = %+v, %v", got, err)
	}
	sent("start", "delegated", bearer, http.MethodPost, "/api/v1/live-designs")
	if !strings.Contains(strings.ReplaceAll(body, " ", ""), `"kind":"cad_live"`) || strings.Contains(body, "127.0.0.1") {
		t.Errorf("start: %s", body)
	}

	calls := map[string]func() error{
		"publish": func() error { return l.PublishStep(ctx, agent, d) },
		"end":     func() error { return l.EndLiveDesign(ctx, agent, d) },
		"write":   func() error { return l.CheckMayWrite(ctx, agent, d) },
	}
	paths := map[string][2]string{
		"publish": {http.MethodPatch, "/api/v1/live-designs/ld_1"}, "end": {http.MethodPost, "/api/v1/live-designs/ld_1/end"},
		"write": {http.MethodDelete, "/api/v1/messages/7/reactions/" + probeReaction},
	}
	for what, call := range calls {
		for _, c := range []struct {
			status int
			want   error
		}{
			{http.StatusOK, nil}, {http.StatusUnauthorized, domain.ErrAccessDenied}, {http.StatusForbidden, domain.ErrAccessDenied},
			{http.StatusNotFound, domain.ErrAccessDenied}, {http.StatusBadGateway, domain.ErrCADPeer},
		} {
			status = c.status
			if err := call(); !errors.Is(err, c.want) || (err != nil && strings.Contains(err.Error(), "token-of")) {
				t.Errorf("%s, HTTP %d: %v, want %v", what, c.status, err, c.want)
			}
			sent(what, "delegated", bearer, paths[what][0], paths[what][1])
		}
	}
	status = http.StatusConflict
	if err := l.PublishStep(ctx, agent, d); !errors.Is(err, domain.ErrCADEnded) {
		t.Errorf("a design that ended: %v", err)
	}
	// Only a 200 is a yes.
	for _, code := range []int{http.StatusAccepted, http.StatusNoContent, http.StatusFound, http.StatusConflict, http.StatusBadRequest} {
		status = code
		if err := l.CheckMayWrite(ctx, agent, d); !errors.Is(err, domain.ErrAccessDenied) {
			t.Errorf("may write, HTTP %d: %v, want ErrAccessDenied", code, err)
		}
	}
	status, last = http.StatusOK, nil
	if err := l.CheckMayWrite(ctx, domain.Credential{}, d); !errors.Is(err, domain.ErrAccessDenied) || last != nil {
		t.Errorf("without a token: %v", err)
	}
	if err := l.PublishStep(ctx, domain.Credential{}, d); !errors.Is(err, domain.ErrAccessDenied) || last != nil {
		t.Errorf("without a token: %v", err)
	}

	for text, want := range map[string]bool{`{}`: false, `{"allowed":false}`: false, `{"allowed":true}`: true} {
		answer = text
		if ok, err := l.MaySee(ctx, "pvref_1", "i", "kim"); err != nil || ok != want {
			t.Errorf("MaySee with %s = %t, %v", text, ok, err)
		}
	}
	sent("access check", "service", "", http.MethodPost, "/api/v1/live-designs/access-check")
	status = http.StatusForbidden
	if ok, err := l.MaySee(ctx, "pvref_1", "i", "kim"); ok || !errors.Is(err, domain.ErrCADPeer) {
		t.Errorf("MaySee without the capability = %t, %v; want an error, which is no answer", ok, err)
	}
}
