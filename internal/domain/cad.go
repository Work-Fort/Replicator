// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A live CAD design: an agent models a part step by step in the SolidCraft web
// editor, and everybody who may read the channel watches it in Chat. Replicator
// has the design; the editors in the viewers' browsers only show it.
//
// What a browser page sends is a proposal. Pylon removes every credential before a
// request reaches the preview, so nobody knows who a page belongs to, and a design
// from one counts only as far as CheckCADStep or an authorized person vouches for it.

// MaxCADDocument is the editor's own limit on a design, in bytes.
const MaxCADDocument = 16 << 20

// cadFormat is the version of the design format that the editor writes. It changes
// with the editor's release (BundleVersion in cadpage): a page answers every step in
// its editor's format, so with another one here each step is refused.
const cadFormat = "solidcraft/110"

// CADDocument is a design as the editor exports it. Text is its JSON.
type CADDocument struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// EmptyCADDocument is a design without features.
func EmptyCADDocument(name string) CADDocument {
	b, _ := json.Marshal(map[string]any{ // it has nothing that cannot be encoded
		"features": []any{}, "format": cadFormat, "name": name, "next_component_color_index": 0, "next_id": 1,
		"params": []any{}, "units": "mm",
	})
	return CADDocument{Name: name, Text: string(b)}
}

type cadObject = map[string]any

// parse reads the design and fails with ErrInvalidInput for what is none.
func (d CADDocument) parse() (cadObject, []cadObject, error) {
	if err := cadLabel("the name of the design", d.Name); err != nil {
		return nil, nil, Invalidf("%s", err)
	}
	if len(d.Text) > MaxCADDocument {
		return nil, nil, Invalidf("the design is larger than 16 MiB")
	}
	var top cadObject
	if err := json.Unmarshal([]byte(d.Text), &top); err != nil || top == nil {
		return nil, nil, Invalidf("the design is not a JSON object")
	}
	if format, _ := top["format"].(string); !strings.HasPrefix(format, "solidcraft/") {
		return nil, nil, Invalidf("the design has an unknown format")
	}
	list, ok := top["features"].([]any)
	if !ok {
		return nil, nil, Invalidf("the design has no list of features")
	}
	features, seen := make([]cadObject, 0, len(list)), map[float64]bool{}
	for _, v := range list {
		f, _ := v.(cadObject)
		id, _ := f["id"].(float64)
		kind, _ := f["type"].(string)
		name, _ := f["name"].(string)
		if id < 1 || id != math.Trunc(id) || seen[id] || kind == "" || cadLabel("name", name) != nil {
			return nil, nil, Invalidf("the design has a feature without a valid id, type or name")
		}
		seen[id] = true
		features = append(features, f)
	}
	return top, features, nil
}

// Check fails with ErrInvalidInput unless d is a design of a size and shape that
// the editor can open.
func (d CADDocument) Check() error {
	_, _, err := d.parse()
	return err
}

// Same reports whether both are the same design, however their JSON is written.
func (d CADDocument) Same(other CADDocument) bool {
	if d == other {
		return true
	}
	a, _, err := d.parse()
	b, _, err2 := other.parse()
	return err == nil && err2 == nil && reflect.DeepEqual(a, b)
}

// errCADStep: a design does not follow from the one before by the command.
func errCADStep(why string) error {
	return Invalidf("the design does not follow from the step: %s", why)
}

// CheckCADStep fails with ErrInvalidInput unless after is what the command makes
// of before: everything that was there is unchanged, and what is new is what the
// command asked for.
func CheckCADStep(before, after CADDocument, c CADCommand) error {
	top, old, err := before.parse()
	if err != nil {
		return err
	}
	topNow, now, err := after.parse()
	if err != nil {
		return err
	}
	if !cadFormatFollows(top["format"], topNow["format"]) {
		return errCADStep("format changed")
	}
	for _, key := range []string{"units", "params"} {
		if !reflect.DeepEqual(top[key], topNow[key]) {
			return errCADStep(key + " changed")
		}
	}
	added, redrawn := "", false
	switch c.(type) {
	case CADSketchOnPlane, CADSketchOnSelection:
		added = "sketch"
	case CADExtrude:
		added = "extrude"
	case CADFillet:
		added = "fillet"
	case CADRectangle, CADCircle, CADFinishSketch:
		redrawn = true
	}
	want := len(old)
	if added != "" {
		want++
	}
	if len(now) != want || redrawn && want == 0 {
		return errCADStep("the number of features is wrong")
	}
	for i, f := range old {
		if redrawn && i == len(old)-1 {
			break
		}
		if !reflect.DeepEqual(f, now[i]) {
			return errCADStep("an earlier feature changed")
		}
	}
	switch {
	case redrawn:
		return checkCADSketch(old[len(old)-1], now[len(now)-1], c)
	case added != "":
		last := now[len(now)-1]
		if last["type"] != added {
			return errCADStep("the new feature is of another type")
		}
		return checkCADFeature(last, c)
	}
	return nil
}

// cadFormatFollows reports whether a step may leave a design in the format now: the one
// it had, or the editor's if it was stored by a release with an older editor.
func cadFormatFollows(before, now any) bool {
	if before == now {
		return true
	}
	version := func(format any) int {
		s, _ := format.(string)
		n, err := strconv.Atoi(strings.TrimPrefix(s, "solidcraft/"))
		if err != nil {
			return 0
		}
		return n
	}
	was := version(before)
	return now == cadFormat && was > 0 && was < version(cadFormat)
}

func checkCADFeature(f cadObject, c CADCommand) error {
	var name string
	ok := true
	switch c := c.(type) {
	case CADSketchOnPlane:
		name = c.Name
		plane, _ := f["plane"].(cadObject)
		ok = plane["name"] == string(c.Plane)
	case CADSketchOnSelection:
		name = c.Name
	case CADExtrude:
		name = c.Name
		extent, _ := f["extent"].(cadObject)
		direction := map[bool]string{false: "positive", true: "negative"}[c.Reverse]
		operation := map[CADOperation]string{CADNewBody: "new_body", CADJoin: "join", CADCut: "cut"}[c.Operation]
		ok = cadNumber(extent["distance"], c.Distance) && extent["direction"] == direction && f["operation"] == operation
	case CADFillet:
		name = c.Name
		ok = cadNumber(f["radius"], c.Radius)
	}
	if f["name"] != name || !ok {
		return errCADStep("the new feature has other values")
	}
	return nil
}

// checkCADSketch checks what a command drew in the last sketch.
func checkCADSketch(before, after cadObject, c CADCommand) error {
	rest := func(f cadObject) cadObject {
		out := cadObject{}
		for k, v := range f {
			if k != "sketch" {
				out[k] = v
			}
		}
		return out
	}
	if before["type"] != "sketch" || !reflect.DeepEqual(rest(before), rest(after)) {
		return errCADStep("something other than the last sketch changed")
	}
	was, _ := before["sketch"].(cadObject)
	is, _ := after["sketch"].(cadObject)
	if _, done := c.(CADFinishSketch); done {
		if !reflect.DeepEqual(was, is) {
			return errCADStep("the sketch changed")
		}
		return nil
	}
	drawn := func(what string) ([]any, bool) {
		a, _ := was[what].([]any)
		b, _ := is[what].([]any)
		if len(b) < len(a) || !reflect.DeepEqual(append([]any{}, a...), append([]any{}, b[:len(a)]...)) {
			return nil, false
		}
		return b[len(a):], true
	}
	curves, ok := drawn("curves")
	points, ok2 := drawn("points")
	if !ok || !ok2 {
		return errCADStep("what was in the sketch changed")
	}
	at := func(x, y float64) bool {
		return slices.ContainsFunc(append(slices.Clone(points), cadList(was["points"])...), func(v any) bool {
			p, _ := v.(cadObject)
			pos := cadList(p["pos"])
			return len(pos) == 2 && cadNumber(pos[0], x) && cadNumber(pos[1], y)
		})
	}
	// The curves that are no construction lines are the shape itself.
	var shape []cadObject
	for _, v := range curves {
		if curve, _ := v.(cadObject); curve["construction"] != true {
			shape = append(shape, curve)
		}
	}
	switch c := c.(type) {
	case CADRectangle:
		dx, dy := c.Corner[0]-c.Center[0], c.Corner[1]-c.Center[1]
		ok = len(shape) == 4 && !slices.ContainsFunc(shape, func(s cadObject) bool { return s["type"] != "line" })
		for _, sign := range [][2]float64{{1, 1}, {1, -1}, {-1, 1}, {-1, -1}} {
			ok = ok && at(c.Center[0]+sign[0]*dx, c.Center[1]+sign[1]*dy)
		}
	case CADCircle:
		ok = len(shape) == 1 && shape[0]["type"] == "circle" && cadNumber(shape[0]["r"], c.Radius) && at(c.Center[0], c.Center[1])
	}
	if !ok {
		return errCADStep("the sketch has another shape")
	}
	return nil
}

func cadList(v any) []any { l, _ := v.([]any); return l }

// cadNumber reports whether v, a number or its text, is want but for rounding.
func cadNumber(v any, want float64) bool {
	n, ok := v.(float64)
	if s, isText := v.(string); isText {
		var err error
		n, err = strconv.ParseFloat(s, 64)
		ok = err == nil
	}
	return ok && math.Abs(n-want) <= 1e-6*max(1, math.Abs(want))
}

// CADResume is what a page needs beside the design to go on where the last step
// left off. None of it is part of the design.
type CADResume struct {
	// Sketch is the feature ID of the sketch that is open, 0 for none.
	Sketch    int            `json:"sketch,omitempty"`
	Selection *CADSelectFace `json:"selection,omitempty"`
	Cursor    *CADCursor     `json:"cursor,omitempty"`
}

// CADState is a design between two steps.
type CADState struct {
	Document CADDocument
	Resume   CADResume
}

// After is the state once c has made after of the design.
func (s CADState) After(c CADCommand, after CADDocument) CADState {
	out := CADState{Document: after, Resume: s.Resume}
	switch c := c.(type) {
	case CADCursor:
		out.Resume.Cursor = &c
	case CADSelectFace:
		out.Resume.Selection = &c
	case CADView, CADOrbit:
	case CADRectangle, CADCircle:
		out.Resume.Selection = nil
	case CADSketchOnPlane, CADSketchOnSelection:
		out.Resume.Sketch, out.Resume.Selection = 0, nil
		if _, features, err := after.parse(); err == nil && len(features) > 0 {
			id, _ := features[len(features)-1]["id"].(float64)
			out.Resume.Sketch = int(id)
		}
	default:
		out.Resume.Sketch, out.Resume.Selection = 0, nil
	}
	return out
}

// Same reports whether a page in one state is in the other, too.
func (s CADState) Same(other CADState) bool {
	return reflect.DeepEqual(s.Resume, other.Resume) && s.Document.Same(other.Document)
}

var cadResultText = regexp.MustCompile(`^[\w.:|#+-]{0,64}$`)

// SafeCADResult is what the editor in a page answered, for the agent. Whoever can
// see the preview could have written it, so only numbers, flags and short names
// without a space are left of it: nothing that an agent could take for instructions.
func SafeCADResult(raw json.RawMessage) json.RawMessage {
	var v any
	if len(raw) > 256<<10 || json.Unmarshal(raw, &v) != nil {
		return json.RawMessage("null")
	}
	var clean func(v any) any
	clean = func(v any) any {
		switch v := v.(type) {
		case string:
			if !cadResultText.MatchString(v) {
				return nil
			}
		case []any:
			for i := range v {
				v[i] = clean(v[i])
			}
		case cadObject:
			for k := range v {
				if !cadResultText.MatchString(k) {
					delete(v, k)
				} else {
					v[k] = clean(v[k])
				}
			}
		}
		return v
	}
	b, err := json.Marshal(clean(v))
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// CADWriter is who may change a design now. Generation grows with every change of
// the writer, and a request that names an older one is refused.
type CADWriter struct {
	Generation int64
	// Type is ActorAgent, ActorHuman after a takeover, or "" for nobody.
	Type            ActorType
	Issuer, Subject string
	// Since is when this generation began.
	Since time.Time
}

// Is reports whether w is c.
func (w CADWriter) Is(c Caller) bool {
	return w.Type != "" && c.Issuer != "" && w.Issuer == c.Issuer && w.Subject == c.Subject
}

// CADPreview is how Pylon reaches the viewers' side of one design. Both are ""
// where Pylon has nothing of it.
type CADPreview struct{ EndpointID, Ref string }

// CADDesign is one live design.
type CADDesign struct {
	ID, Title string
	// ChannelID is the channel's UUID. LiveDesignID and MessageID are Sharkfin's.
	ChannelID, LiveDesignID string
	MessageID               int64
	Preview                 CADPreview
	// Address is where Pylon may still look for the viewers' side, and the zero
	// value once it does not. Nothing else may listen there until then: the viewers
	// of this design would see it.
	Address CADAddress
	// OwnerIssuer and OwnerSubject are the agent who started it.
	OwnerIssuer, OwnerSubject string
	Live                      bool
	Writer                    CADWriter
	// Step is the number of the last step that was acknowledged, StepDigest the
	// digest of what was asked for and StepResult the answer to it.
	Step       int64
	StepDigest string
	StepResult json.RawMessage
	State      CADState
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Owner reports whether c started the design.
func (d *CADDesign) Owner(c Caller) bool {
	return c.Issuer != "" && c.Issuer == d.OwnerIssuer && c.Subject == d.OwnerSubject
}

// Unbound reports whether the design waits for its agent to bind it to the live design
// that the agent itself starts in Chat, which is how one without a token does it. The
// agent was told the preview's reference for that.
func (d *CADDesign) Unbound() bool {
	return d.Live && d.OwnerIssuer == MTLSIssuer && d.LiveDesignID == "" && d.Preview.Ref != ""
}

// CADCheckpoint is a design that a person saved.
type CADCheckpoint struct {
	ID       string
	Step     int64
	Document CADDocument
	SavedBy  Actor
}

// CADStore keeps the live designs.
type CADStore interface {
	CreateCADDesign(ctx context.Context, d *CADDesign) error
	// GetCADDesign fails with ErrCADNotFound.
	GetCADDesign(ctx context.Context, id string) (*CADDesign, error)
	// ListOpenCADDesigns returns those that are live, and those that have an address.
	ListOpenCADDesigns(ctx context.Context) ([]*CADDesign, error)
	// ChangeCADDesign runs change on the design in one transaction, one at a time
	// for each, and stores the checkpoint it returns, if any. change must not call
	// the store. What never changes of a design stays as it is.
	ChangeCADDesign(ctx context.Context, id string, change func(d *CADDesign) (*CADCheckpoint, error)) (*CADDesign, error)
}

// Credential is a caller with the token that proves who it is, so that Sharkfin
// can decide for itself what that caller may do. The token is never stored.
type Credential struct {
	Caller Caller
	Token  string
}

// LiveDesign is a live design as Sharkfin has it.
type LiveDesign struct {
	ID, ChannelID, PreviewRef string
	MessageID                 int64
}

// LiveDesigns is Chat, which knows the channels and who may do what in them.
// Refusals are ErrAccessDenied, and ErrCADEnded for a design that is no longer live.
type LiveDesigns interface {
	// StartLiveDesign shows the preview in the channel as the caller's own design.
	StartLiveDesign(ctx context.Context, c Credential, channel, title, previewRef string) (LiveDesign, error)
	// PublishStep tells the channel of a new revision, which only the owner can who
	// may write in the channel now.
	PublishStep(ctx context.Context, c Credential, d LiveDesign) error
	// CheckMayWrite fails unless the caller may write in the design's channel now.
	CheckMayWrite(ctx context.Context, c Credential, d LiveDesign) error
	// CheckOwnerMayWrite fails unless the design is live in its channel, belongs to the
	// agent that Chat knows by that auth ID, and that agent may write there now. It is
	// Replicator's own question, for an agent that it has no token of.
	CheckOwnerMayWrite(ctx context.Context, d LiveDesign, ownerAuthID string) error
	EndLiveDesign(ctx context.Context, c Credential, d LiveDesign) error
	// Stands reports whether the design is still live in its channel and its owner,
	// whom Chat knows, may still read there. An error says nothing about it: it neither
	// allows anything nor ends the design.
	Stands(ctx context.Context, d LiveDesign) (bool, error)
	// MaySee reports whether the design is live and the person may read its channel
	// now. It is false for every agent. An error says nothing about either.
	MaySee(ctx context.Context, previewRef, issuer, subject string) (bool, error)
}

// CADAddress is where the viewers' side of one design listens.
type CADAddress struct {
	Host string
	Port int
}

// CADPreviews is Pylon, which lets viewers reach the viewers' side of a design.
type CADPreviews interface {
	// Publish registers a target for one design and nothing else.
	Publish(ctx context.Context, designID string, at CADAddress) (CADPreview, error)
	// Move has Pylon look for the same target at another address.
	Move(ctx context.Context, p CADPreview, at CADAddress) error
	// Unpublish ends every preview of the design and forgets its address, also if p
	// does not say all that Publish did. It succeeds if there is nothing of it.
	Unpublish(ctx context.Context, designID string, p CADPreview) error
}

// CADPages are the browser pages that show the designs.
type CADPages interface {
	// Open starts to listen for the pages of one design, at the port it had if that
	// is free, and never at one of taken.
	Open(ctx context.Context, id string, s CADState, port int, taken []int) (CADAddress, error)
	// Close cuts every connection of the design at once. Nothing listens after it.
	Close(id string)
	// Viewers is how many pages show the design and are ready.
	Viewers(id string) int
	// Run has every page do c, and returns the answer of the first one that accept
	// agrees with. The pages are not at the new state for good before Settle. It
	// fails with ErrCADNoViewer where no page can, and ErrCADRefused.
	Run(ctx context.Context, id string, c CADCommand, accept func(CADDocument) error) (CADDocument, json.RawMessage, error)
	// Settle makes s the state that every page shows.
	Settle(id string, s CADState)
	// Invite lets the one page that shows the token be edited by a person, until
	// Lock. Only the page's own viewer sees the changes before they are saved.
	Invite(id, token string)
	Lock(id string)
	// Editing reports whether such a page is connected.
	Editing(id string) bool
	// Edited returns the design in that page, which fails with ErrCADNoEditor.
	Edited(ctx context.Context, id string) (CADDocument, error)
}

// CADConflict is a request that does not fit the state of a design now.
type CADConflict struct{ Code, Msg string }

func (e *CADConflict) Error() string { return "cad conflict: " + e.Code }

// Is matches every conflict of the same code.
func (e *CADConflict) Is(target error) bool {
	c, ok := target.(*CADConflict)
	return ok && c.Code == e.Code
}

// CADRefusal is ErrCADRefused with what the page gave as the reason, which is
// text that nobody vouches for.
func CADRefusal(reason string) error {
	reason = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(reason, ""))
	if r := []rune(reason); len(r) > 200 {
		reason = string(r[:200])
	}
	return &CADConflict{ErrCADRefused.Code, fmt.Sprintf("the editor in a viewer's page refused the step and gave this reason, which is not verified: %q", reason)}
}

// Public implements PublicError.
func (e *CADConflict) Public() string { return e.Msg }

// The conflicts of a live design.
var (
	ErrCADEnded       = &CADConflict{"design_ended", "the live design has ended"}
	ErrCADStaleWriter = &CADConflict{"stale_writer", "somebody else has taken over the design, or it was claimed again"}
	ErrCADStaleStep   = &CADConflict{"stale_step", "that is not the number of the next step"}
	ErrCADHumanEdits  = &CADConflict{"human_editing", "a person is editing the design"}
	ErrCADNoViewer    = &CADConflict{"no_viewer", "nobody has the design open, or only in a hidden tab, so there is no editor to work in"}
	ErrCADTimeout     = &CADConflict{"step_timeout", "the editor did not finish the step in time, and the design is as it was before it"}
	ErrCADNoEditor    = &CADConflict{"no_editor", "the page of the person who took over is not connected"}
	ErrCADRefused     = &CADConflict{"step_refused", "the editor refused the step"}
	ErrCADBound       = &CADConflict{"already_bound", "the design is bound to another live design already"}
)

// CADConflicts are all of them.
var CADConflicts = []*CADConflict{
	ErrCADEnded, ErrCADStaleWriter, ErrCADStaleStep, ErrCADHumanEdits, ErrCADNoViewer, ErrCADTimeout, ErrCADNoEditor,
	ErrCADRefused, ErrCADBound,
}

// ErrCADPeer: Chat or Pylon cannot be reached, or refuses Replicator itself.
var ErrCADPeer = errors.New("Chat or Pylon is not available")

// ErrCADNotFound: there is no such design, or the caller may not see it. The two
// are never told apart.
var ErrCADNotFound = errors.New("live design not found")
