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
	d := domain.LiveDesign{ID: "ld_1", ChannelID: "ch", PreviewRef: "pvref_1", MessageID: 7}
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

	const writable = `{"id":"ld_1","channel_id":"ch","preview_ref":"pvref_1","status":"live","can_write":true}`
	answer = writable
	calls := map[string]func() error{
		"publish": func() error { return l.PublishStep(ctx, agent, d) },
		"end":     func() error { return l.EndLiveDesign(ctx, agent, d) },
		"write":   func() error { return l.CheckMayWrite(ctx, agent, d) },
	}
	paths := map[string][2]string{
		"publish": {http.MethodPatch, "/api/v1/live-designs/ld_1"}, "end": {http.MethodPost, "/api/v1/live-designs/ld_1/end"},
		"write": {http.MethodGet, "/api/v1/live-designs/ld_1"},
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
	// Only a complete yes about this design is one.
	for _, code := range []int{http.StatusAccepted, http.StatusNoContent, http.StatusFound, http.StatusConflict, http.StatusBadRequest} {
		status = code
		if err := l.CheckMayWrite(ctx, agent, d); err == nil {
			t.Errorf("may write, HTTP %d", code)
		}
	}
	status = http.StatusOK
	for text, want := range map[string]error{
		writable: nil,
		strings.Replace(writable, `,"can_write":true`, "", 1):  domain.ErrAccessDenied, // also an older server
		strings.Replace(writable, `true`, `false`, 1):          domain.ErrAccessDenied,
		strings.Replace(writable, `"live"`, `"ended"`, 1):      domain.ErrCADEnded,
		strings.Replace(writable, `"live"`, `"paused"`, 1):     domain.ErrAccessDenied,
		strings.Replace(writable, `"ld_1"`, `"ld_2"`, 1):       domain.ErrAccessDenied,
		strings.Replace(writable, `"ch"`, `"other"`, 1):        domain.ErrAccessDenied,
		strings.Replace(writable, `"pvref_1"`, `"pvref_2"`, 1): domain.ErrAccessDenied,
		`{}`: domain.ErrAccessDenied, `<html>`: domain.ErrCADPeer, ``: domain.ErrCADPeer,
	} {
		answer = text
		if err := l.CheckMayWrite(ctx, agent, d); !errors.Is(err, want) {
			t.Errorf("may write with %s: %v, want %v", text, err, want)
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
	// Whether a session stands: only Chat's own word ends a design, and only it lets one go on.
	for _, c := range []struct {
		status        int
		answer        string
		stands, known bool
	}{
		{200, `{"outcome":"live","status":"live","session_id":"ld_1"}`, true, true},
		{200, `{"outcome":"inactive"}`, false, true},
		{200, `{"outcome":"indeterminate"}`, false, false},
		{200, `{"outcome":"something new"}`, false, false},
		{200, `{}`, false, false},
		{200, `{"outcome":"live","status":"live","session_id":"ld_2"}`, false, false},
		{200, `{"outcome":"live"}`, false, false},
		{200, `<html>`, false, false},
		{202, `{"outcome":"inactive"}`, false, false},
		{403, `{"outcome":"inactive"}`, false, false},
		{404, ``, false, false}, // a server without the route
		{503, ``, false, false},
	} {
		status, answer = c.status, c.answer
		if stands, err := l.Stands(ctx, d); stands != c.stands || (err == nil) != c.known || err != nil && !errors.Is(err, domain.ErrCADPeer) {
			t.Errorf("Stands with HTTP %d %s = %t, %v", c.status, c.answer, stands, err)
		}
		sent("owner check", "service", "", http.MethodPost, "/api/v1/live-designs/owner-check")
	}
	if want := `{"session_id":"ld_1","channel_id":"ch","preview_ref":"pvref_1"}`; body != want {
		t.Errorf("owner check: %s, want %s", body, want)
	}

	status, answer = http.StatusOK, `{"allowed":true}`
	if _, err := l.MaySee(ctx, "pvref_1", "i", "kim"); err != nil {
		t.Error(err)
	}
	sent("access check", "service", "", http.MethodPost, "/api/v1/live-designs/access-check")
	status = http.StatusForbidden
	if ok, err := l.MaySee(ctx, "pvref_1", "i", "kim"); ok || !errors.Is(err, domain.ErrCADPeer) {
		t.Errorf("MaySee without the capability = %t, %v; want an error, which is no answer", ok, err)
	}
}

// TestLiveDesignOwnerMayWrite: only a complete yes of Chat about this design, this owner
// and writing is one, and it is asked where Replicator's certificate is taken.
func TestLiveDesignOwnerMayWrite(t *testing.T) {
	var answer, body string
	status, asked := http.StatusOK, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked, body = asked+1, string(b)
		if r.Method != http.MethodPost || r.URL.Path != "/mtls/api/v1/live-designs/owner-check" || r.Header.Get("X-Client") != "service" || r.Header.Get("Authorization") != "" {
			t.Errorf("%s %s with %q, %q", r.Method, r.URL.Path, r.Header.Get("X-Client"), r.Header.Get("Authorization"))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	l := NewLiveDesigns(LiveDesignConfig{
		URL: server.URL, ServiceURL: server.URL + "/mtls/", Service: &http.Client{Transport: marked{"service"}}, Delegated: &http.Client{Transport: marked{"delegated"}},
	})
	d := domain.LiveDesign{ID: "ld_1", ChannelID: "ch", PreviewRef: "pvref_1"}
	for _, c := range []struct {
		status int
		answer string
		want   error
	}{
		{200, `{"outcome":"live","status":"live","session_id":"ld_1","can_write":true}`, nil},
		{200, `{"outcome":"live","status":"live","session_id":"ld_1"}`, domain.ErrAccessDenied}, // also an older server
		{200, `{"outcome":"live","status":"live","session_id":"ld_2","can_write":true}`, domain.ErrCADPeer},
		{200, `{"outcome":"live","status":"ended","session_id":"ld_1","can_write":true}`, domain.ErrCADPeer},
		{200, `{"outcome":"inactive","can_write":true}`, domain.ErrAccessDenied},
		{200, `{"outcome":"indeterminate","can_write":true}`, domain.ErrCADPeer},
		{200, `{"can_write":true}`, domain.ErrCADPeer},
		{403, `{"outcome":"live","status":"live","session_id":"ld_1","can_write":true}`, domain.ErrCADPeer},
		{503, ``, domain.ErrCADPeer},
	} {
		status, answer = c.status, c.answer
		if err := l.CheckOwnerMayWrite(t.Context(), d, "mtls:modeler"); !errors.Is(err, c.want) {
			t.Errorf("HTTP %d %s: %v, want %v", c.status, c.answer, err, c.want)
		}
	}
	if want := `{"session_id":"ld_1","channel_id":"ch","preview_ref":"pvref_1","expected_owner_auth_id":"mtls:modeler"}`; body != want {
		t.Errorf("owner check: %s, want %s", body, want)
	}
	// What is left out is not compared, so it is never asked without.
	asked = 0
	for _, d := range []domain.LiveDesign{{ChannelID: "ch", PreviewRef: "p"}, {ID: "ld_1", PreviewRef: "p"}, {ID: "ld_1", ChannelID: "ch"}} {
		if err := l.CheckOwnerMayWrite(t.Context(), d, "mtls:modeler"); !errors.Is(err, domain.ErrAccessDenied) {
			t.Errorf("%+v: %v", d, err)
		}
	}
	if err := l.CheckOwnerMayWrite(t.Context(), d, ""); !errors.Is(err, domain.ErrAccessDenied) || asked != 0 {
		t.Errorf("without an owner: %v, asked %d times", err, asked)
	}
}
