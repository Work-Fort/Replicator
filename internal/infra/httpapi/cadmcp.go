// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The live designs for agents, as the tools of an MCP server: the Streamable HTTP
// transport without sessions and without streams, so each request has one JSON answer.
// The tools are the routes of cad.go that an agent may use, with one tool for each
// command. There is none that takes code, and none for what only a person may do.

// mcpVersions are the versions of the protocol that this works with, newest first.
var mcpVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

const (
	mcpParseError     = -32700
	mcpInvalidRequest = -32600
	mcpNoMethod       = -32601
	mcpInvalidParams  = -32602
)

const cadInstructions = "Models a part step by step in a CAD editor that the people of a channel watch. " +
	"Start a design. If you sign in with a client certificate, leave out the channel: start the live design in the chat yourself, with the preview_ref of the answer " +
	"and the kind cad_live, and give cad_bind the IDs of it and its channel; end it there yourself, too. Wait until cad_status says that it has viewers, and send the steps one after the other. " +
	"Every step needs the generation of cad_start or cad_claim and the next step number. Send a step whose answer was lost again with the same number: " +
	"it is done once. Lengths are in millimetres, angles in degrees. When a person takes over, stop, and claim the design after they have released it."

type mcpRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// mcpObject is the schema of an object with those properties. All are required but the
// optional ones.
func mcpObject(properties map[string]any, optional ...string) map[string]any {
	names := make([]string, 0, len(properties))
	for name := range properties {
		if !slices.Contains(optional, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return map[string]any{"type": "object", "properties": properties, "required": names, "additionalProperties": false}
}

var cadDescriptions = map[string]string{
	"cursor":              "Shows or hides your pointer in the editor. speed is 1 (normal) to 5.",
	"sketch_on_plane":     "Opens a new sketch on an origin plane.",
	"sketch_on_selection": "Opens a new sketch on the flat face that is selected.",
	"rectangle":           "Draws a rectangle in the open sketch, from its center to a corner.",
	"circle":              "Draws a circle in the open sketch.",
	"finish_sketch":       "Closes the open sketch.",
	"select_face":         "Selects the face of a body at a point [x, y, z].",
	"extrude":             "Extrudes the profile of the last sketch that the point inside lies in, away from its face or plane, or with reverse into it, as a cut needs.",
	"fillet":              "Rounds the edge at a point [x, y, z] along it that is not its end.",
	"view":                "Turns the camera to a standard view.",
	"orbit":               "Turns the camera by yaw and pitch over some seconds, 30 at most.",
}

// cadTools are the tools, and what each command's tool runs.
var cadTools, cadOps = func() ([]mcpTool, map[string]string) {
	id := map[string]any{"type": "string", "description": "The ID of the design."}
	tools := []mcpTool{
		{"cad_start", "Starts an empty live design, as your own.", mcpObject(map[string]any{
			"channel": map[string]any{"type": "string", "description": "The name of the channel to show it in. Leave it out if you sign in with a client certificate, and call cad_bind."},
			"title":   map[string]any{"type": "string", "maxLength": 128},
		}, "channel")},
		{"cad_bind", "Connects your design to the live design that you started in the chat with its preview_ref.", mcpObject(map[string]any{
			"design_id":      id,
			"live_design_id": map[string]any{"type": "string", "description": "The ID of the live design in the chat."},
			"channel_id":     map[string]any{"type": "string", "description": "The UUID of its channel, not the name."},
		})},
		{"cad_status", "Shows a live design: who may change it, its last step and how many people see it.", mcpObject(map[string]any{"design_id": id})},
		{"cad_claim", "Makes you the only writer of your design again, for example after a restart, and returns the new generation.", mcpObject(map[string]any{"design_id": id})},
		{"cad_end", "Ends your design for good. The viewers no longer see it.", mcpObject(map[string]any{"design_id": id})},
	}
	ops := map[string]string{}
	for _, c := range domain.CADCommands() {
		properties := map[string]any{
			"design_id":  id,
			"generation": map[string]any{"type": "integer", "description": "The generation of your start or claim."},
			"step":       map[string]any{"type": "integer", "description": "One more than the last step that was done."},
		}
		for f := range reflect.TypeOf(c).Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			properties[name] = mcpSchema(f)
		}
		name := "cad_" + c.Op()
		ops[name] = c.Op()
		tools = append(tools, mcpTool{name, cadDescriptions[c.Op()], mcpObject(properties)})
	}
	return tools, ops
}()

func mcpSchema(f reflect.StructField) map[string]any {
	switch f.Type.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Array:
		return map[string]any{"type": "array", "items": map[string]any{"type": "number"}, "minItems": f.Type.Len(), "maxItems": f.Type.Len()}
	}
	out := map[string]any{"type": "string"}
	if values := f.Tag.Get("enum"); values != "" {
		out["enum"] = strings.Split(values, ",")
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// What the tools answer with. An agent reads these as they are, so unlike the routes'
// they have plain numbers, as the tools take them, and leave nothing out.
type (
	mcpCADDesign struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		ChannelID    string `json:"channel_id"`
		LiveDesignID string `json:"live_design_id"`
		PreviewRef   string `json:"preview_ref"`
		Live         bool   `json:"live"`
		Writer       string `json:"writer"`
		Generation   int64  `json:"generation"`
		Step         int64  `json:"step"`
		Viewers      int    `json:"viewers"`
		Editing      bool   `json:"editing"`
	}
	mcpCADStepResult struct {
		Step     int64           `json:"step"`
		Repeated bool            `json:"repeated"`
		Result   json.RawMessage `json:"result"`
	}
)

func mcpDesign(v *service.CADView) mcpCADDesign {
	d := v.Design
	return mcpCADDesign{
		ID: d.ID, Title: d.Title, ChannelID: d.ChannelID, LiveDesignID: d.LiveDesignID, PreviewRef: d.Preview.Ref, Live: d.Live,
		Writer: string(d.Writer.Type), Generation: d.Writer.Generation, Step: d.Step, Viewers: v.Viewers, Editing: v.Editing,
	}
}

func serveCADMCP(w http.ResponseWriter, r *http.Request, cad CAD, c domain.Credential, version string) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCADBody))
	if err != nil {
		return domain.ErrTooLarge
	}
	answer := func(id json.RawMessage, result any, fail *mcpError) error {
		if id == nil {
			id = json.RawMessage("null")
		}
		writeJSON(w, http.StatusOK, mcpResponse{"2.0", id, result, fail})
		return nil
	}
	var in mcpRequest
	if err := json.Unmarshal(body, &in); err != nil {
		code := mcpParseError
		if json.Valid(body) {
			code = mcpInvalidRequest // a batch, which the protocol no longer has
		}
		return answer(nil, nil, &mcpError{code, "not one JSON-RPC request"})
	}
	if in.Version != "2.0" || in.Method == "" {
		return answer(in.ID, nil, &mcpError{mcpInvalidRequest, "not a JSON-RPC 2.0 request"})
	}
	if in.ID == nil {
		w.WriteHeader(http.StatusAccepted) // a notification
		return nil
	}
	switch in.Method {
	case "initialize":
		var params struct {
			Version string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(in.Params, &params)
		if !slices.Contains(mcpVersions, params.Version) {
			params.Version = mcpVersions[0]
		}
		return answer(in.ID, map[string]any{
			"protocolVersion": params.Version, "capabilities": map[string]any{"tools": struct{}{}},
			"serverInfo": map[string]string{"name": "replicator-cad", "version": version}, "instructions": cadInstructions,
		}, nil)
	case "ping":
		return answer(in.ID, struct{}{}, nil)
	case "tools/list":
		return answer(in.ID, map[string]any{"tools": cadTools}, nil)
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(in.Params, &params); err != nil || !slices.ContainsFunc(cadTools, func(t mcpTool) bool { return t.Name == params.Name }) {
			return answer(in.ID, nil, &mcpError{mcpInvalidParams, "no such tool"})
		}
		result, err := callCADTool(r.Context(), cad, c, params.Name, params.Arguments)
		if err != nil {
			if !domain.IsPublic(err) {
				slog.Error("a tool of the live designs failed", "tool", params.Name, "error", err)
			}
			text := domain.PublicMessage(err)
			var conflict *domain.CADConflict
			if errors.As(err, &conflict) {
				text = conflict.Code + ": " + text
			}
			return answer(in.ID, mcpText(text, true), nil)
		}
		text, err := json.Marshal(result)
		if err != nil {
			return err
		}
		return answer(in.ID, mcpText(string(text), false), nil)
	}
	return answer(in.ID, nil, &mcpError{mcpNoMethod, "no such method"})
}

func mcpText(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isError}
}

func callCADTool(ctx context.Context, cad CAD, c domain.Credential, name string, raw json.RawMessage) (any, error) {
	args := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil || args == nil {
			return nil, domain.Invalidf("the arguments are not an object")
		}
	}
	// take moves an argument out of args.
	take := func(name string, into any) error {
		v, ok := args[name]
		delete(args, name)
		if !ok || string(v) == "null" || json.Unmarshal(v, into) != nil {
			return domain.Invalidf("%s is missing or has the wrong type", name)
		}
		return nil
	}
	rest := func() error {
		if len(args) != 0 {
			return domain.Invalidf("there is an argument that the tool does not have")
		}
		return nil
	}
	if name == "cad_start" {
		var channel, title string
		if _, ok := args["channel"]; ok {
			if err := take("channel", &channel); err != nil {
				return nil, err
			}
		}
		if err := errors.Join(take("title", &title), rest()); err != nil {
			return nil, err
		}
		v, err := cad.Start(ctx, c, channel, title)
		if err != nil {
			return nil, err
		}
		return mcpDesign(v), nil
	}
	var id string
	if err := take("design_id", &id); err != nil {
		return nil, err
	}
	if op, ok := cadOps[name]; ok {
		var generation, number int64
		if err := errors.Join(take("generation", &generation), take("step", &number)); err != nil {
			return nil, err
		}
		command, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		out, err := cadStep(ctx, cad, c, id, generation, number, op, command)
		if err != nil {
			return nil, err
		}
		return mcpCADStepResult{out.Number, out.Repeated, out.Result}, nil
	}
	var liveDesign, channel string
	if name == "cad_bind" {
		if err := errors.Join(take("live_design_id", &liveDesign), take("channel_id", &channel)); err != nil {
			return nil, err
		}
	}
	if err := rest(); err != nil {
		return nil, err
	}
	if name == "cad_end" {
		return map[string]bool{"ended": true}, cad.End(ctx, c, id)
	}
	get := func() (*service.CADView, error) { return cad.Get(ctx, c.Caller, id) }
	switch name {
	case "cad_claim":
		get = func() (*service.CADView, error) { return cad.Claim(ctx, c, id) }
	case "cad_bind":
		get = func() (*service.CADView, error) { return cad.Bind(ctx, c, id, liveDesign, channel) }
	}
	v, err := get()
	if err != nil {
		return nil, err
	}
	return mcpDesign(v), nil
}
