// SPDX-License-Identifier: Apache-2.0

package pylon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func TestPreviews(t *testing.T) {
	var got []string
	answers := map[string]string{
		"POST /v1/endpoints":                 `{"endpoint":{"endpoint_id":"ep_1"}}`,
		"POST /v1/preview-targets":           `{"preview_ref":"pvref_1"}`,
		"GET /v1/endpoints/ep_1":             `{"endpoint":{"endpoint_id":"ep_1","source":"replicator","source_ref":"cad_1","revision":"7"}}`,
		"PATCH /v1/endpoints/ep_1":           `{}`,
		"DELETE /v1/preview-targets/pvref_1": ``,
		"GET /v1/endpoints": `{"endpoints":[{"endpoint_id":"ep_1","source":"replicator","source_ref":"cad_1"},
			{"endpoint_id":"ep_2","source":"replicator","source_ref":"cad_2"}]}`,
		"DELETE /v1/endpoints/ep_1": `{}`,
	}
	bodies := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		got = append(got, key)
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		bodies[key] = body
		answer, ok := answers[key]
		if !ok {
			http.Error(w, "a secret of Pylon", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	p := New(Config{URL: server.URL + "/", Source: "replicator", ProjectID: "proj", HTTP: server.Client()})
	ctx := t.Context()

	preview, err := p.Publish(ctx, "cad_1", domain.CADAddress{Host: "127.0.0.1", Port: 4000})
	if err != nil || preview != (domain.CADPreview{EndpointID: "ep_1", Ref: "pvref_1"}) {
		t.Fatalf("Publish = %+v, %v", preview, err)
	}
	endpoint, _ := bodies["POST /v1/endpoints"]["endpoint"].(map[string]any)
	address, _ := endpoint["address"].(map[string]any)
	if endpoint["source"] != "replicator" || endpoint["source_ref"] != "cad_1" || endpoint["project_id"] != "proj" || endpoint["protocol"] != "ROUTE_PROTOCOL_HTTP" ||
		endpoint["state"] != "ENDPOINT_STATE_AVAILABLE" || address["host"] != "127.0.0.1" || address["port"] != float64(4000) {
		t.Errorf("the endpoint: %v", endpoint)
	}
	if local, _ := bodies["POST /v1/preview-targets"]["local"].(map[string]any); local["endpoint_id"] != "ep_1" {
		t.Errorf("the target: %v", bodies["POST /v1/preview-targets"])
	}
	if err := p.Move(ctx, preview, domain.CADAddress{Host: "127.0.0.1", Port: 4001}); err != nil {
		t.Error(err)
	}
	if b := bodies["PATCH /v1/endpoints/ep_1"]; b["base_revision"] != "7" {
		t.Errorf("the change: %v", b)
	}

	got = nil
	if err := p.Unpublish(ctx, "cad_1", preview); err != nil {
		t.Error(err)
	}
	if want := []string{"DELETE /v1/preview-targets/pvref_1", "GET /v1/endpoints", "DELETE /v1/endpoints/ep_1"}; !slices.Equal(got, want) {
		t.Errorf("Unpublish did %v, want %v", got, want)
	}
	// What is gone already is no failure.
	delete(answers, "DELETE /v1/preview-targets/pvref_1")
	delete(answers, "DELETE /v1/endpoints/ep_1")
	if err := p.Unpublish(ctx, "cad_1", preview); err != nil {
		t.Error(err)
	}
	delete(answers, "POST /v1/endpoints")
	if _, err := p.Publish(ctx, "cad_1", domain.CADAddress{}); !errors.Is(err, domain.ErrCADPeer) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("a refusal: %v", err)
	}
	server.Close()
	if err := p.Unpublish(ctx, "cad_1", preview); !errors.Is(err, domain.ErrCADPeer) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("without Pylon: %v", err)
	}
}
