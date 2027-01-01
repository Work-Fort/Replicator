// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"unicode"
)

// CADCommand is one step in the editor of a live CAD design. The set is closed:
// the types of this file are all there are, and none of them carries code. The
// page checks each again (cadpage/host/adapter.js) before it reaches the editor.
type CADCommand interface {
	// Op is the operation's name.
	Op() string
	check() error
}

// CADCommands are an empty command of every kind there is.
func CADCommands() []CADCommand {
	return []CADCommand{
		CADCursor{}, CADSketchOnPlane{}, CADSketchOnSelection{}, CADRectangle{}, CADCircle{}, CADFinishSketch{},
		CADSelectFace{}, CADExtrude{}, CADFillet{}, CADView{}, CADOrbit{},
	}
}

// ParseCADCommand reads the arguments of an operation. An unknown operation, a
// field that the operation does not have, a missing one and a wrong type fail
// with ErrInvalidInput.
func ParseCADCommand(op string, args json.RawMessage) (CADCommand, error) {
	for _, kind := range CADCommands() {
		if kind.Op() != op {
			continue
		}
		into := reflect.New(reflect.TypeOf(kind))
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		var given map[string]json.RawMessage
		if err := json.Unmarshal(args, &given); err != nil || given == nil {
			return nil, Invalidf("%s: the arguments are not an object", op)
		}
		d := json.NewDecoder(bytes.NewReader(args))
		d.DisallowUnknownFields()
		if err := d.Decode(into.Interface()); err != nil {
			return nil, Invalidf("%s: an argument is unknown or has the wrong type", op)
		}
		c, _ := into.Elem().Interface().(CADCommand)
		// A list that is too short or too long would be filled up or cut.
		back, err := json.Marshal(c)
		if err != nil {
			return nil, Invalidf("%s: the arguments are not valid", op)
		}
		var want map[string]json.RawMessage
		if err := json.Unmarshal(back, &want); err != nil {
			return nil, err
		}
		for name, v := range want {
			g, ok := given[name]
			if !ok || string(g) == "null" {
				return nil, Invalidf("%s: %s is missing", op, name)
			}
			var a, b []json.RawMessage
			if json.Unmarshal(v, &a) == nil && (json.Unmarshal(g, &b) != nil || len(a) != len(b)) {
				return nil, Invalidf("%s: %s must be %d numbers", op, name, len(a))
			}
		}
		return c, CheckCADCommand(c)
	}
	return nil, Invalidf("there is no operation of that name")
}

// CheckCADCommand fails with ErrInvalidInput unless the editor can be asked to do c.
func CheckCADCommand(c CADCommand) error {
	if err := c.check(); err != nil {
		return Invalidf("%s: %s", c.Op(), strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return nil
}

// CADPlane is one of the design's origin planes.
type CADPlane string

const (
	CADPlaneXY CADPlane = "XY"
	CADPlaneXZ CADPlane = "XZ"
	CADPlaneYZ CADPlane = "YZ"
)

// CADOperation is what an extrusion does with the bodies already there.
type CADOperation string

const (
	CADNewBody CADOperation = "new"
	CADJoin    CADOperation = "join"
	CADCut     CADOperation = "cut"
)

// Lengths and coordinates are in millimetres, angles in degrees.
type (
	// CADCursor shows or hides the agent's pointer. Speed is 1 (normal) to 5.
	CADCursor struct {
		Show         bool    `json:"show"`
		Speed        float64 `json:"speed"`
		FollowCamera bool    `json:"follow_camera"`
	}
	// CADSketchOnPlane opens a new sketch on an origin plane.
	CADSketchOnPlane struct {
		Plane CADPlane `json:"plane" enum:"XY,XZ,YZ"`
		Name  string   `json:"name"`
	}
	// CADSketchOnSelection opens a new sketch on the flat face that is selected.
	CADSketchOnSelection struct {
		Name string `json:"name"`
	}
	// CADRectangle draws a rectangle in the open sketch.
	CADRectangle struct {
		Center [2]float64 `json:"center"`
		Corner [2]float64 `json:"corner"`
	}
	// CADCircle draws a circle in the open sketch.
	CADCircle struct {
		Center [2]float64 `json:"center"`
		Radius float64    `json:"radius"`
	}
	// CADFinishSketch closes the open sketch.
	CADFinishSketch struct{}
	// CADSelectFace selects the face of Body at Point.
	CADSelectFace struct {
		Body  string     `json:"body"`
		Point [3]float64 `json:"point"`
	}
	// CADExtrude extrudes the last sketch's profile that Inside lies in, away
	// from the face or plane, or with Reverse into it, as a CADCut needs.
	CADExtrude struct {
		Distance  float64      `json:"distance"`
		Reverse   bool         `json:"reverse"`
		Operation CADOperation `json:"operation" enum:"new,join,cut"`
		Inside    [2]float64   `json:"inside"`
		Name      string       `json:"name"`
	}
	// CADFillet rounds the edge at Edge, a point along it that is not its end.
	CADFillet struct {
		Edge   [3]float64 `json:"edge"`
		Radius float64    `json:"radius"`
		Name   string     `json:"name"`
	}
	// CADView turns the camera to a standard view, such as "home" or "top".
	CADView struct {
		View string `json:"view" enum:"home,fit,front,back,left,right,top,bottom,iso"`
	}
	// CADOrbit turns the camera by Yaw and Pitch over Seconds.
	CADOrbit struct {
		Yaw     float64 `json:"yaw"`
		Pitch   float64 `json:"pitch"`
		Seconds float64 `json:"seconds"`
	}
)

func (CADCursor) Op() string            { return "cursor" }
func (CADSketchOnPlane) Op() string     { return "sketch_on_plane" }
func (CADSketchOnSelection) Op() string { return "sketch_on_selection" }
func (CADRectangle) Op() string         { return "rectangle" }
func (CADCircle) Op() string            { return "circle" }
func (CADFinishSketch) Op() string      { return "finish_sketch" }
func (CADSelectFace) Op() string        { return "select_face" }
func (CADExtrude) Op() string           { return "extrude" }
func (CADFillet) Op() string            { return "fillet" }
func (CADView) Op() string              { return "view" }
func (CADOrbit) Op() string             { return "orbit" }

func (c CADCursor) check() error {
	if !(c.Speed >= 1 && c.Speed <= 5) {
		return errors.New("speed must be 1 to 5")
	}
	return nil
}

func (c CADSketchOnPlane) check() error {
	switch c.Plane {
	case CADPlaneXY, CADPlaneXZ, CADPlaneYZ:
		return cadLabel("name", c.Name)
	}
	return fmt.Errorf("unknown plane %q", c.Plane)
}

func (c CADSketchOnSelection) check() error { return cadLabel("name", c.Name) }

func (c CADRectangle) check() error {
	if c.Center[0] == c.Corner[0] || c.Center[1] == c.Corner[1] {
		return errors.New("the rectangle is empty")
	}
	return errors.Join(cadFinite(c.Center[:]...), cadFinite(c.Corner[:]...))
}

func (c CADCircle) check() error {
	return errors.Join(cadFinite(c.Center[:]...), cadPositive("radius", c.Radius))
}

func (CADFinishSketch) check() error { return nil }

func (c CADSelectFace) check() error {
	return errors.Join(cadLabel("body", c.Body), cadFinite(c.Point[:]...))
}

func (c CADExtrude) check() error {
	switch c.Operation {
	case CADNewBody, CADJoin, CADCut:
	default:
		return fmt.Errorf("unknown operation %q", c.Operation)
	}
	return errors.Join(cadPositive("distance", c.Distance), cadFinite(c.Inside[:]...), cadLabel("name", c.Name))
}

func (c CADFillet) check() error {
	return errors.Join(cadFinite(c.Edge[:]...), cadPositive("radius", c.Radius), cadLabel("name", c.Name))
}

func (c CADView) check() error {
	switch c.View {
	case "home", "fit", "front", "back", "left", "right", "top", "bottom", "iso":
		return nil
	}
	return fmt.Errorf("unknown view %q", c.View)
}

func (c CADOrbit) check() error {
	if c.Seconds > 30 {
		return errors.New("seconds must be at most 30")
	}
	return errors.Join(cadFinite(c.Yaw, c.Pitch), cadPositive("seconds", c.Seconds))
}

func cadFinite(values ...float64) error {
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("coordinates and angles must be finite numbers")
		}
	}
	return nil
}

func cadPositive(name string, v float64) error {
	if !(v > 0) || math.IsInf(v, 0) {
		return fmt.Errorf("%s must be more than 0", name)
	}
	return nil
}

func cadLabel(name, v string) error {
	if v == "" || len(v) > 128 {
		return fmt.Errorf("%s must be 1 to 128 bytes", name)
	}
	if strings.ContainsFunc(v, unicode.IsControl) {
		return fmt.Errorf("%s must not have control characters", name)
	}
	return nil
}
