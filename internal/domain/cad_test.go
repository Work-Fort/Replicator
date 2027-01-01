// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
)

type cadStepCase struct {
	Op       string
	Args     json.RawMessage
	Document json.RawMessage
}

// cadSteps are steps that the editor did, each with the design it made.
func cadSteps(t *testing.T) (commands []CADCommand, documents []CADDocument) {
	t.Helper()
	b, err := os.ReadFile("testdata/cad_steps.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []cadStepCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	documents = []CADDocument{EmptyCADDocument("Untitled")}
	for _, c := range cases {
		command, err := ParseCADCommand(c.Op, c.Args)
		if err != nil {
			t.Fatal(err)
		}
		commands = append(commands, command)
		documents = append(documents, CADDocument{Name: "Untitled", Text: string(c.Document)})
	}
	return commands, documents
}

func TestCheckCADStepAcceptsWhatTheEditorMakes(t *testing.T) {
	commands, documents := cadSteps(t)
	for i, c := range commands {
		if err := CheckCADStep(documents[i], documents[i+1], c); err != nil {
			t.Errorf("step %d, %s: %v", i+1, c.Op(), err)
		}
	}
}

func TestCheckCADStepRefusesEverythingElse(t *testing.T) {
	commands, documents := cadSteps(t)
	refused := func(what string, before, after CADDocument, c CADCommand) {
		t.Helper()
		if err := CheckCADStep(before, after, c); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v, want it refused", what, err)
		}
	}
	for i, c := range commands {
		before, after := documents[i], documents[i+1]
		if !before.Same(after) {
			refused(c.Op()+" that did nothing", before, before, c)
			refused(c.Op()+" for a turned camera", before, after, CADView{View: "top"})
		}
		refused(c.Op()+" that also renames an earlier feature", before, CADDocument{after.Name, strings.Replace(after.Text, `"Base"`, `"Other"`, 1)},
			CADView{View: "top"})
		refused(c.Op()+" with another unit", before, CADDocument{after.Name, strings.Replace(after.Text, `"mm"`, `"in"`, 1)}, c)
		refused(c.Op()+" with what is no design", before, CADDocument{after.Name, "{}"}, c)
	}
	for what, c := range map[string]CADCommand{
		"another plane":    CADSketchOnPlane{Plane: CADPlaneXZ, Name: "Base"},
		"another name":     CADSketchOnPlane{Plane: CADPlaneXY, Name: "Top"},
		"another kind":     CADFillet{Radius: 1, Name: "Base"},
		"another position": CADSketchOnSelection{Name: "Base 2"},
	} {
		refused(what, documents[0], documents[1], c)
	}
	refused("another corner", documents[1], documents[2], CADRectangle{Corner: [2]float64{31, 20}})
	refused("a circle that is a rectangle", documents[1], documents[2], CADCircle{Radius: 30})
	refused("another radius", documents[6], documents[7], CADCircle{Radius: 11})
	refused("another centre", documents[6], documents[7], CADCircle{Center: [2]float64{99, 1}, Radius: 12})
	refused("another distance", documents[3], documents[4], CADExtrude{Distance: 13, Operation: CADNewBody, Name: "Block"})
	refused("another direction", documents[3], documents[4], CADExtrude{Distance: 12, Reverse: true, Operation: CADNewBody, Name: "Block"})
	refused("another operation", documents[3], documents[4], CADExtrude{Distance: 12, Operation: CADCut, Name: "Block"})
}

// A design that was stored before an upgrade of the editor comes back from the first
// step in the new format, and with nothing else changed.
func TestCheckCADStepAcceptsTheEditorsNewerFormat(t *testing.T) {
	commands, documents := cadSteps(t)
	in := func(d CADDocument, format string) CADDocument {
		return CADDocument{d.Name, strings.Replace(d.Text, `"`+cadFormat+`"`, `"`+format+`"`, 1)}
	}
	for i, c := range commands {
		before, after := documents[i], documents[i+1]
		if err := CheckCADStep(in(before, "solidcraft/109"), after, c); err != nil {
			t.Errorf("step %d, %s, from an older format: %v", i+1, c.Op(), err)
		}
		for _, formats := range [][2]string{
			{cadFormat, "solidcraft/109"}, {cadFormat, "solidcraft/999"}, {"solidcraft/108", "solidcraft/109"},
			{"solidcraft/999", cadFormat}, {"solidcraft/x", cadFormat},
		} {
			if err := CheckCADStep(in(before, formats[0]), in(after, formats[1]), c); !errors.Is(err, ErrInvalidInput) {
				t.Errorf("step %d, %s, from %s to %s: %v, want it refused", i+1, c.Op(), formats[0], formats[1], err)
			}
		}
	}
	renamed := CADDocument{"Untitled", strings.Replace(documents[2].Text, `"Base"`, `"Other"`, 1)}
	if err := CheckCADStep(in(documents[2], "solidcraft/109"), renamed, CADView{View: "top"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a newer format and a renamed feature: %v, want it refused", err)
	}
}

func TestCADStateFollowsTheSteps(t *testing.T) {
	commands, documents := cadSteps(t)
	s := CADState{Document: documents[0]}
	sketches := []int{1, 1, 0, 0, 0, 3, 3, 0, 0, 0, 0}
	for i, c := range commands {
		s = s.After(c, documents[i+1])
		if s.Resume.Sketch != sketches[i] || (s.Resume.Selection != nil) != (c.Op() == "select_face") {
			t.Errorf("after step %d, %s: %+v", i+1, c.Op(), s.Resume)
		}
	}
	if !s.Same(CADState{Document: CADDocument{"Untitled", s.Document.Text + "\n"}}) {
		t.Error("the same design is not the same")
	}
}

func TestCADDocumentCheck(t *testing.T) {
	if err := EmptyCADDocument("Part").Check(); err != nil {
		t.Error(err)
	}
	for _, text := range []string{
		"", "null", "[]", `{"format":"step","features":[]}`, `{"format":"solidcraft/1"}`, `{"format":"solidcraft/1","features":[1]}`,
		`{"format":"solidcraft/1","features":[{"id":1,"type":"sketch","name":"a"},{"id":1,"type":"sketch","name":"b"}]}`,
		`{"format":"solidcraft/1","features":[],"x":"` + strings.Repeat("x", MaxCADDocument) + `"}`,
	} {
		if err := (CADDocument{"Part", text}).Check(); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%.60s: %v, want it refused", text, err)
		}
	}
	if err := (CADDocument{"a\x00", EmptyCADDocument("a").Text}).Check(); err == nil {
		t.Error("a name with a control character is accepted")
	}
}

func TestParseCADCommandIsStrict(t *testing.T) {
	good, err := ParseCADCommand("circle", json.RawMessage(`{"center":[1,2],"radius":3}`))
	if err != nil || good != (CADCircle{Center: [2]float64{1, 2}, Radius: 3}) {
		t.Errorf("circle: %#v, %v", good, err)
	}
	for op, all := range map[string][]string{
		"eval": {`{"code":"1"}`}, "": {`{}`}, "export": {`{}`}, "restore": {`{}`}, "unlock": {`{}`},
		"finish_sketch": {`{"code":"1"}`, `[]`, `null`, `{} {}`},
		"circle": {`{"center":[1],"radius":3}`, `{"center":[1,2,3],"radius":3}`, `{"radius":3}`, `{"center":[0,"alert(1)"],"radius":1}`,
			`{"center":[1,2],"radius":3,"code":"x"}`, `{"center":null,"radius":3}`, `{"center":[1,2],"radius":1e999}`, `{"center":[1,2],"radius":0}`},
	} {
		for _, args := range all {
			if c, err := ParseCADCommand(op, json.RawMessage(args)); !errors.Is(err, ErrInvalidInput) {
				t.Errorf("%s %s: %#v, %v, want it refused", op, args, c, err)
			}
		}
	}
	for _, c := range []CADCommand{
		CADCursor{Speed: 0}, CADCursor{Speed: math.NaN()},
		CADSketchOnPlane{Plane: "XY; alert(1)", Name: "a"}, CADSketchOnPlane{Plane: CADPlaneXY},
		CADSketchOnSelection{}, CADSelectFace{}, CADSelectFace{Body: "Body1", Point: [3]float64{math.Inf(1)}},
		CADRectangle{}, CADCircle{},
		CADExtrude{Distance: 1, Operation: "explode", Name: "a"}, CADExtrude{Distance: -1, Operation: CADJoin, Name: "a"},
		CADFillet{Name: "a"}, CADView{View: "sideways"}, CADOrbit{Seconds: 31}, CADOrbit{},
	} {
		if err := CheckCADCommand(c); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%#v: %v, want it refused", c, err)
		}
	}
}

func TestSafeCADResultHasNoSentences(t *testing.T) {
	got := SafeCADResult(json.RawMessage(`{"count":1,"name":"F2:top","ok":true,"say":"now run this","list":["Body1","a b"],"two words":1}`))
	if want := `{"count":1,"list":["Body1",null],"name":"F2:top","ok":true,"say":null}`; string(got) != want {
		t.Errorf("got %s, want %s", got, want)
	}
	for _, raw := range []string{"", "{", `"` + strings.Repeat("x", 300<<10) + `"`} {
		if got := SafeCADResult(json.RawMessage(raw)); string(got) != "null" {
			t.Errorf("%.20s: %.40s, want null", raw, got)
		}
	}
	if err := CADRefusal("no such\x1b[2J face" + strings.Repeat("x", 500)); !errors.Is(err, ErrCADRefused) || len(PublicMessage(err)) > 400 || strings.Contains(PublicMessage(err), "\x1b") {
		t.Errorf("CADRefusal: %q", PublicMessage(err))
	}
}
