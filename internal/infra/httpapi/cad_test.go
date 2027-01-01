// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// fakeCAD notes what it is asked for.
type fakeCAD struct {
	credential domain.Credential
	step       service.CADStep
	started    string
	bound      [3]string
	result     json.RawMessage
	err        error
}

var cadTestView = &service.CADView{Viewers: 2, Design: &domain.CADDesign{
	ID: "cad_1", Title: "Part", ChannelID: "ch", LiveDesignID: "ld_1", Live: true, Step: 3, OwnerSubject: "owner-subject",
	Preview: domain.CADPreview{EndpointID: "ep_secret", Ref: "pvref_1"}, Address: domain.CADAddress{Host: "10.9.8.7", Port: 4000},
	Writer: domain.CADWriter{Generation: 2, Type: domain.ActorAgent}, State: domain.CADState{Document: domain.EmptyCADDocument("Part")},
}}

func (f *fakeCAD) Start(_ context.Context, c domain.Credential, channel, title string) (*service.CADView, error) {
	f.credential, f.started = c, channel+"/"+title
	return cadTestView, f.err
}
func (f *fakeCAD) Bind(_ context.Context, c domain.Credential, id, live, channel string) (*service.CADView, error) {
	f.credential, f.bound = c, [3]string{id, live, channel}
	return cadTestView, f.err
}
func (f *fakeCAD) Get(context.Context, domain.Caller, string) (*service.CADView, error) {
	return cadTestView, f.err
}
func (f *fakeCAD) Claim(context.Context, domain.Credential, string) (*service.CADView, error) {
	return cadTestView, f.err
}
func (f *fakeCAD) Step(_ context.Context, c domain.Credential, _ string, st service.CADStep) (*service.CADStepResult, error) {
	f.credential, f.step = c, st
	return &service.CADStepResult{Number: st.Number, Result: f.result}, f.err
}
func (f *fakeCAD) Takeover(context.Context, domain.Credential, string) (*service.CADTakeover, error) {
	return &service.CADTakeover{Generation: 3, PageToken: "page"}, f.err
}
func (f *fakeCAD) Save(context.Context, domain.Credential, string, int64) (*domain.CADCheckpoint, error) {
	return &domain.CADCheckpoint{ID: "cadcp_1", Step: 4}, f.err
}
func (f *fakeCAD) Release(context.Context, domain.Caller, string, int64) error { return f.err }
func (f *fakeCAD) End(context.Context, domain.Credential, string) error        { return f.err }

type cadAuth struct{}

func (cadAuth) Authenticate(_ context.Context, token string) (domain.Caller, error) {
	if token != "agent-token" {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	return domain.Caller{Issuer: "i", Subject: "agent", Type: domain.ActorAgent}, nil
}

func cadServer(t *testing.T) (*fakeCAD, string) {
	t.Helper()
	f, mux := &fakeCAD{result: json.RawMessage(`{"count":1}`)}, http.NewServeMux()
	registerCADRoutes(mux, f, "test")
	mux.HandleFunc("/", handleUnrouted)
	server := httptest.NewServer(WithAccess(cadAuth{}, mux))
	t.Cleanup(server.Close)
	return f, server.URL
}

func cadCall(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer agent-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Cache-Control") != "private, no-store" && resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
		t.Errorf("%s %s may be cached", method, url)
	}
	// The white space of ProtoJSON varies.
	var compact bytes.Buffer
	if json.Compact(&compact, b) == nil {
		b = compact.Bytes()
	}
	return resp.StatusCode, string(b)
}

func TestCADRoutes(t *testing.T) {
	f, url := cadServer(t)
	for _, c := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"POST", CADPath, `{"channel":"c","title":"t"}`, 201, `"live":true,"writer":"agent","generation":"2"`},
		{"GET", CADPath + "/cad_1", ``, 200, `"viewers":2`},
		{"GET", CADPath + "/cad_1/document", ``, 200, `solidcraft/`},
		{"POST", CADPath, `{"title":"t"}`, 201, `"preview_ref":"pvref_1"`},
		{"POST", CADPath + "/cad_1/bind", `{"live_design_id":"ld_1","channel_id":"ch"}`, 200, `"live_design_id":"ld_1"`},
		{"POST", CADPath + "/cad_1/bind", `{"live_design_id":"ld_1","channel_id":"ch","preview_ref":"x"}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/claim", `{}`, 200, `"step":"3"`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"view","args":{"view":"top"}}`, 200, `{"step":"4","result":{"count":1}}`},
		{"POST", CADPath + "/cad_1/takeover", `{}`, 200, `{"generation":"3","page_token":"page"}`},
		{"POST", CADPath + "/cad_1/save", `{"generation":"3"}`, 200, `{"id":"cadcp_1","step":"4"}`},
		{"POST", CADPath + "/cad_1/release", `{"generation":3}`, 204, ``},
		{"POST", CADPath + "/cad_1/end", `{}`, 204, ``},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"eval","args":{}}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"view","args":{"view":"top"},"code":"1"}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"view","args":{"view":"top","code":"1"}}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"view","args":{"view":1}}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"view","args":{}}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"finish_sketch"}`, 400, `args is missing`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":4,"op":"finish_sketch","args":[]}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/steps", `{"generation":2,"step":1.5,"op":"finish_sketch","args":{}}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/save", `{"id":"cad_1","generation":"3"}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/save", `{"generation":3}{}`, 400, `bad_request`},
		{"POST", CADPath + "/cad_1/save", ``, 400, `bad_request`},
		{"POST", CADPath, `{"channel":"` + strings.Repeat("x", maxCADBody) + `"}`, 413, `too_large`},
		{"POST", "/v1/cad-designs-other", `{}`, 403, ``},
		{"GET", "/v1/files", ``, 403, ``},
	} {
		status, body := cadCall(t, c.method, url+c.path, c.body)
		if status != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s %s %.60s: %d %s, want %d with %s", c.method, c.path, c.body, status, body, c.status, c.want)
		}
		if strings.Contains(body, "secret") || strings.Contains(body, "10.9.8.7") || strings.Contains(body, "owner-subject") {
			t.Errorf("%s %s tells what is none of the caller's business: %s", c.method, c.path, body)
		}
	}
	if f.credential.Token != "agent-token" || f.credential.Caller.Subject != "agent" || f.step != (service.CADStep{Generation: 2, Number: 4, Command: domain.CADView{View: "top"}}) {
		t.Errorf("the service was given %+v, %+v", f.credential.Caller, f.step)
	}

	// The client and the routes agree on numbers that JSON's would round, and on every
	// kind of result.
	client := NewClient(url).WithToken("agent-token")
	args, err := structpb.NewStruct(map[string]any{"center": []any{0, 0}, "corner": []any{-30.5, 20}})
	if err != nil {
		t.Fatal(err)
	}
	const big = 1<<53 + 1
	for _, result := range []string{`{"ok":true,"note":null}`, `[1,"edge-2",null]`, `"body-1"`, `""`, `12.25`, `0`, `false`, `null`, ``} {
		f.result = json.RawMessage(result)
		got, err := client.StepCAD(t.Context(), "cad_1", &replicatorv1.CADStepRequest{Generation: big, Step: big + 2, Op: "rectangle", Args: args})
		if err != nil {
			t.Fatal(err)
		}
		want := &structpb.Value{}
		if result == "" {
			result = "null"
		}
		if err := protojson.Unmarshal([]byte(result), want); err != nil {
			t.Fatal(err)
		}
		if got.GetStep() != big+2 || !proto.Equal(got.GetResult(), want) {
			t.Errorf("%s came back as step %d, %v", result, got.GetStep(), got.GetResult())
		}
	}
	if want := (service.CADStep{Generation: big, Number: big + 2, Command: domain.CADRectangle{Corner: [2]float64{-30.5, 20}}}); f.step != want {
		t.Errorf("the service was given %+v, want %+v", f.step, want)
	}
	if d, err := client.GetCAD(t.Context(), "cad_1"); err != nil || !proto.Equal(d, cadDesign(cadTestView)) {
		t.Errorf("GetCAD = %v, %v", d, err)
	}

	// The client tells the conflicts apart.
	for _, want := range append([]error{domain.ErrCADNotFound, domain.ErrCADPeer, domain.ErrAccessDenied}, func() (out []error) {
		for _, c := range domain.CADConflicts {
			out = append(out, c)
		}
		return out
	}()...) {
		f.err = want
		if _, err := client.GetCAD(t.Context(), "cad_1"); !errors.Is(err, want) || domain.PublicMessage(err) != domain.PublicMessage(want) {
			t.Errorf("%v came back as %v", want, err)
		}
	}
}

func TestCADMCP(t *testing.T) {
	f, url := cadServer(t)
	call := func(body string) (int, string) { t.Helper(); return cadCall(t, http.MethodPost, url+CADMCPPath, body) }
	for _, c := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, 200, `"protocolVersion":"2025-06-18"`},
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`, 200, `"protocolVersion":"` + mcpVersions[0] + `"`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, ``},
		{`{"jsonrpc":"2.0","id":"x","method":"ping"}`, 200, `{"jsonrpc":"2.0","id":"x","result":{}}`},
		{`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`, 200, `-32601`},
		{`{`, 200, `-32700`},
		{`[]`, 200, `-32600`},
		{`{"id":1,"method":"ping"}`, 200, `-32600`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_eval"}}`, 200, `-32602`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_takeover","arguments":{"design_id":"cad_1"}}}`, 200, `-32602`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_start","arguments":{"channel":"c","title":"t"}}}`, 200, `\"generation\":2,\"step\":3`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_start","arguments":{"channel":"c","title":"t","x":1}}}`, 200, `"isError":true`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_status","arguments":{}}}`, 200, `"isError":true`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_view","arguments":{"design_id":"cad_1","generation":2,"step":5,"view":"top","code":"1"}}}`, 200, `"isError":true`},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_view","arguments":{"design_id":"cad_1","generation":2,"step":5,"view":"top"}}}`, 200, `"isError":false`},
	} {
		if status, body := call(c.body); status != c.status || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want %d with %s", c.body, status, body, c.status, c.want)
		}
	}
	if f.step != (service.CADStep{Generation: 2, Number: 5, Command: domain.CADView{View: "top"}}) {
		t.Errorf("the service was given %+v", f.step)
	}
	for tool, want := range map[string]string{
		`{"name":"cad_start","arguments":{"title":"t"}}`:                                                            `\"preview_ref\":\"pvref_1\"`,
		`{"name":"cad_bind","arguments":{"design_id":"cad_1","live_design_id":"ld_9","channel_id":"ch_9"}}`:         `"isError":false`,
		`{"name":"cad_bind","arguments":{"design_id":"cad_1","live_design_id":"ld_9"}}`:                             `channel_id is missing`,
		`{"name":"cad_bind","arguments":{"design_id":"cad_1","live_design_id":"ld_9","channel_id":"ch_9","x":"y"}}`: `"isError":true`,
		`{"name":"cad_start","arguments":{"title":"t","channel":1}}`:                                                `channel is missing or has the wrong type`,
	} {
		if _, body := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + tool + `}`); !strings.Contains(body, want) {
			t.Errorf("%s: %s, want %s", tool, body, want)
		}
	}
	if f.started != "/t" || f.bound != [3]string{"cad_1", "ld_9", "ch_9"} {
		t.Errorf("the service was given %q, %q", f.started, f.bound)
	}
	if status, _ := cadCall(t, http.MethodGet, url+CADMCPPath, ""); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Errorf("a stream: %d", status)
	}
	f.err = domain.ErrCADHumanEdits
	if _, body := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_claim","arguments":{"design_id":"cad_1"}}}`); !strings.Contains(body, "human_editing: ") {
		t.Errorf("a conflict: %s", body)
	}
	f.err = errors.New("dial 10.9.8.7")
	if _, body := call(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cad_end","arguments":{"design_id":"cad_1"}}}`); strings.Contains(body, "10.9.8.7") || !strings.Contains(body, domain.InternalMessage) {
		t.Errorf("an internal error: %s", body)
	}
}

// Every command has a tool whose schema names exactly its arguments.
func TestCADToolsAreTheCommands(t *testing.T) {
	for _, c := range domain.CADCommands() {
		i := slices.IndexFunc(cadTools, func(tool mcpTool) bool { return tool.Name == "cad_"+c.Op() })
		if i < 0 || cadTools[i].Description == "" {
			t.Errorf("%s has no tool, or no description", c.Op())
			continue
		}
		raw, _ := json.Marshal(c)
		var args map[string]any
		_ = json.Unmarshal(raw, &args)
		args["design_id"], args["generation"], args["step"] = nil, nil, nil
		properties, _ := cadTools[i].InputSchema["properties"].(map[string]any)
		for name := range args {
			if properties[name] == nil {
				t.Errorf("%s: the schema lacks %s", c.Op(), name)
			}
		}
		if len(properties) != len(args) || cadTools[i].InputSchema["additionalProperties"] != false {
			t.Errorf("%s: the schema is %v", c.Op(), cadTools[i].InputSchema)
		}
	}
	i := slices.IndexFunc(cadTools, func(tool mcpTool) bool { return tool.Name == "cad_extrude" })
	properties, _ := cadTools[i].InputSchema["properties"].(map[string]any)
	if want := map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "minItems": 2, "maxItems": 2}; !reflect.DeepEqual(properties["inside"], want) {
		t.Errorf("inside: %v", properties["inside"])
	}
	if want := map[string]any{"type": "string", "enum": []string{"new", "join", "cut"}}; !reflect.DeepEqual(properties["operation"], want) {
		t.Errorf("operation: %v", properties["operation"])
	}
}
