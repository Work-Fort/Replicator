// SPDX-License-Identifier: Apache-2.0

package cadlive

import (
	"errors"
	"fmt"
	"math"
)

// Command is one step in the editor. The set is closed: the types of this
// package are all there are, and none of them carries code. The page checks
// each again (host/adapter.js) before it reaches the editor.
type Command interface {
	// op is the operation's name in host/adapter.js.
	op() string
	validate() error
}

// Plane is one of the design's origin planes.
type Plane string

const (
	PlaneXY Plane = "XY"
	PlaneXZ Plane = "XZ"
	PlaneYZ Plane = "YZ"
)

// Operation is what an extrusion does with the bodies already there.
type Operation string

const (
	NewBody Operation = "new"
	Join    Operation = "join"
	Cut     Operation = "cut"
)

// Lengths and coordinates are in millimetres, angles in degrees.
type (
	// Cursor shows or hides the agent's pointer. Speed is 1 (normal) to 5.
	Cursor struct {
		Show         bool    `json:"show"`
		Speed        float64 `json:"speed"`
		FollowCamera bool    `json:"follow_camera"`
	}
	// SketchOnPlane opens a new sketch on an origin plane.
	SketchOnPlane struct {
		Plane Plane  `json:"plane"`
		Name  string `json:"name"`
	}
	// SketchOnSelection opens a new sketch on the flat face that is selected.
	SketchOnSelection struct {
		Name string `json:"name"`
	}
	// Rectangle draws a rectangle in the open sketch.
	Rectangle struct {
		Center [2]float64 `json:"center"`
		Corner [2]float64 `json:"corner"`
	}
	// Circle draws a circle in the open sketch.
	Circle struct {
		Center [2]float64 `json:"center"`
		Radius float64    `json:"radius"`
	}
	// FinishSketch closes the open sketch.
	FinishSketch struct{}
	// SelectFace selects the face of Body at Point.
	SelectFace struct {
		Body  string     `json:"body"`
		Point [3]float64 `json:"point"`
	}
	// Extrude extrudes the last sketch's profile that Inside lies in, away
	// from the face or plane, or with Reverse into it, as a Cut needs.
	Extrude struct {
		Distance  float64    `json:"distance"`
		Reverse   bool       `json:"reverse"`
		Operation Operation  `json:"operation"`
		Inside    [2]float64 `json:"inside"`
		Name      string     `json:"name"`
	}
	// Fillet rounds the edge at Edge, a point along it that is not its end.
	Fillet struct {
		Edge   [3]float64 `json:"edge"`
		Radius float64    `json:"radius"`
		Name   string     `json:"name"`
	}
	// View turns the camera to a standard view, such as "home" or "top".
	View struct {
		View string `json:"view"`
	}
	// Orbit turns the camera by Yaw and Pitch over Seconds.
	Orbit struct {
		Yaw     float64 `json:"yaw"`
		Pitch   float64 `json:"pitch"`
		Seconds float64 `json:"seconds"`
	}
)

func (Cursor) op() string            { return "cursor" }
func (SketchOnPlane) op() string     { return "sketch_on_plane" }
func (SketchOnSelection) op() string { return "sketch_on_selection" }
func (Rectangle) op() string         { return "rectangle" }
func (Circle) op() string            { return "circle" }
func (FinishSketch) op() string      { return "finish_sketch" }
func (SelectFace) op() string        { return "select_face" }
func (Extrude) op() string           { return "extrude" }
func (Fillet) op() string            { return "fillet" }
func (View) op() string              { return "view" }
func (Orbit) op() string             { return "orbit" }

func (c Cursor) validate() error {
	if !(c.Speed >= 1 && c.Speed <= 5) {
		return errors.New("speed must be 1 to 5")
	}
	return nil
}

func (c SketchOnPlane) validate() error {
	switch c.Plane {
	case PlaneXY, PlaneXZ, PlaneYZ:
		return label("name", c.Name)
	}
	return fmt.Errorf("unknown plane %q", c.Plane)
}

func (c SketchOnSelection) validate() error { return label("name", c.Name) }

func (c Rectangle) validate() error {
	if c.Center[0] == c.Corner[0] || c.Center[1] == c.Corner[1] {
		return errors.New("the rectangle is empty")
	}
	return errors.Join(finite(c.Center[:]...), finite(c.Corner[:]...))
}

func (c Circle) validate() error {
	return errors.Join(finite(c.Center[:]...), positive("radius", c.Radius))
}

func (FinishSketch) validate() error { return nil }

func (c SelectFace) validate() error {
	return errors.Join(label("body", c.Body), finite(c.Point[:]...))
}

func (c Extrude) validate() error {
	switch c.Operation {
	case NewBody, Join, Cut:
	default:
		return fmt.Errorf("unknown operation %q", c.Operation)
	}
	return errors.Join(positive("distance", c.Distance), finite(c.Inside[:]...), label("name", c.Name))
}

func (c Fillet) validate() error {
	return errors.Join(finite(c.Edge[:]...), positive("radius", c.Radius), label("name", c.Name))
}

func (c View) validate() error {
	switch c.View {
	case "home", "fit", "front", "back", "left", "right", "top", "bottom", "iso":
		return nil
	}
	return fmt.Errorf("unknown view %q", c.View)
}

func (c Orbit) validate() error {
	if c.Seconds > 30 {
		return errors.New("seconds must be at most 30")
	}
	return errors.Join(finite(c.Yaw, c.Pitch), positive("seconds", c.Seconds))
}

func finite(values ...float64) error {
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("coordinates and angles must be finite numbers")
		}
	}
	return nil
}

func positive(name string, v float64) error {
	if !(v > 0) || math.IsInf(v, 0) {
		return fmt.Errorf("%s must be more than 0", name)
	}
	return nil
}

func label(name, v string) error {
	if v == "" || len(v) > 128 {
		return fmt.Errorf("%s must be 1 to 128 bytes", name)
	}
	return nil
}
