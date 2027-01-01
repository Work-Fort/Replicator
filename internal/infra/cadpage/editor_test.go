// SPDX-License-Identifier: Apache-2.0

package cadpage_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/cadpage"
	"github.com/Work-Fort/Replicator/internal/infra/cadpage/browsertest"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after 30 s: %s", what)
		}
	}
}

type camera struct {
	Yaw, Pitch, Distance float64
	Target               [3]float64
}

// TestCADLiveEditor models a part in the real editor, as Chat shows it, loads the page
// again in the middle of a sketch, and has the viewer look around and take over.
func TestCADLiveEditor(t *testing.T) {
	browsertest.Require(t)
	bundle, err := cadpage.OpenBundle(browsertest.Upstream(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bundle.Close() })
	stage := cadpage.New(cadpage.Config{Editor: bundle, Bind: "127.0.0.1",
		Logger: slog.New(slog.NewTextHandler(t.Output(), nil))})
	state := domain.CADState{Document: domain.EmptyCADDocument("Part")}
	at, err := stage.Open(t.Context(), "a", state, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stage.Close("a") })
	var src string
	pane := browsertest.NewPane(t, &src)
	preview := browsertest.NewPreview(t, func() (string, bool) { return net.JoinHostPort(at.Host, strconv.Itoa(at.Port)), true }, pane)
	src = preview.URL + "/"
	b := browsertest.Start(t)
	b.Open(pane)
	ready := func() bool { return stage.Viewers("a") == 1 }
	waitFor(t, "the editor is not ready", ready)

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	do := func(c domain.CADCommand) json.RawMessage {
		t.Helper()
		began := time.Now()
		doc, result, err := stage.Run(ctx, "a", c, func(d domain.CADDocument) error { return domain.CheckCADStep(state.Document, d, c) })
		if err != nil {
			t.Fatalf("%s: %v", c.Op(), err)
		}
		state = state.After(c, doc)
		stage.Settle("a", state)
		t.Logf("%-20s %5d ms %.120s", c.Op(), time.Since(began).Milliseconds(), domain.SafeCADResult(result))
		return result
	}
	// CADLIVE_VIDEO=<file>.mp4 records it at a speed that a person can follow.
	speed, stop := 5.0, func() {}
	if video := os.Getenv("CADLIVE_VIDEO"); video != "" {
		speed, stop = 1, b.Record(video)
	}
	do(domain.CADCursor{Show: true, Speed: speed, FollowCamera: true})
	do(domain.CADSketchOnPlane{Plane: domain.CADPlaneXY, Name: "Base"})
	do(domain.CADRectangle{Corner: [2]float64{30, 20}})
	do(domain.CADFinishSketch{})
	do(domain.CADExtrude{Distance: 12, Operation: domain.CADNewBody, Name: "Block"})
	do(domain.CADView{View: "home"})
	do(domain.CADSelectFace{Body: "Body1", Point: [3]float64{0, 0, 12}})

	again := func(back bool) {
		t.Helper()
		b.Open("about:blank")
		waitFor(t, "the page is still connected", func() bool { return stage.Viewers("a") == 0 })
		if back {
			b.IsTrue(`history.back()`)
		} else {
			b.Open(pane)
		}
		waitFor(t, "the editor is not ready again", ready)
	}
	// The selection comes back with the design, and so does an open sketch. Chrome keeps a
	// page that is left for its back button, which the headless shell of Chromium does not.
	// What is stored by then is as an older editor left it, before an upgrade.
	older := strings.Replace(state.Document.Text, `"solidcraft/110"`, `"solidcraft/109"`, 1)
	if older == state.Document.Text {
		t.Fatal("the editor writes another format than solidcraft/110")
	}
	state.Document.Text = older
	stage.Settle("a", state)
	again(false)
	do(domain.CADSketchOnSelection{Name: "Boss sketch"})
	again(true)
	do(domain.CADCircle{Radius: 12})
	do(domain.CADFinishSketch{})
	do(domain.CADExtrude{Distance: 15, Operation: domain.CADJoin, Name: "Boss"})
	do(domain.CADFillet{Edge: [3]float64{30, -20, 6}, Radius: 8, Name: "Corner"})
	do(domain.CADOrbit{Yaw: 90, Seconds: 1})
	stop()

	var design struct {
		Bodies []struct {
			Volume float64 `json:"volume_mm3"`
			Closed bool
		}
	}
	b.InFrame(`window.solidcraft.inspect({measure: true})`, &design)
	want := 60*40*12 + math.Pi*12*12*15 - (1-math.Pi/4)*8*8*12
	if len(design.Bodies) != 1 || !design.Bodies[0].Closed || math.Abs(design.Bodies[0].Volume-want) > 0.01 {
		t.Errorf("bodies %+v, want one closed body of %.2f mm³", design.Bodies, want)
	}

	// The viewer turns the design, and can do nothing else with it.
	export := func() (d domain.CADDocument) {
		t.Helper()
		b.InFrame(`window.solidcraft.request("document.export", {}).then(({name, text}) => ({name, text}))`, &d)
		return d
	}
	look := func() (c camera) {
		t.Helper()
		b.InFrame(`window.solidcraft.request("ui.camera", {})`, &c)
		return c
	}
	mouse := func(kind string, x, y float64, more map[string]any) {
		t.Helper()
		args := map[string]any{"type": kind, "x": x, "y": y, "button": "left", "clickCount": 1}
		for k, v := range more {
			args[k] = v
		}
		b.Call("Input.dispatchMouseEvent", args)
	}
	before := look()
	mouse("mousePressed", 600, 400, nil)
	mouse("mouseMoved", 700, 440, map[string]any{"buttons": 1})
	mouse("mouseReleased", 700, 440, nil)
	waitFor(t, "dragging did not turn the camera", func() bool { c := look(); return c.Yaw != before.Yaw && c.Pitch != before.Pitch })
	turned := look()
	mouse("mouseWheel", 600, 400, map[string]any{"deltaX": 0, "deltaY": 200})
	waitFor(t, "the wheel did not zoom", func() bool { return look().Distance > turned.Distance })
	undo := func() {
		t.Helper()
		// In the middle: how much of the window the page has depends on the browser.
		mouse("mousePressed", 600, 400, nil)
		mouse("mouseReleased", 600, 400, nil)
		// A click gives a locked page no focus, but the keyboard does. The pane's frame has
		// a process of its own, and gets it a little later.
		b.Call("Runtime.evaluate", map[string]any{"expression": `document.querySelector("iframe").focus()`})
		waitFor(t, "the editor did not get the focus", func() (focused bool) { b.InFrame(`document.hasFocus()`, &focused); return focused })
		for _, kind := range []string{"keyDown", "keyUp"} {
			b.Call("Input.dispatchKeyEvent", map[string]any{"type": kind, "key": "z", "code": "KeyZ", "windowsVirtualKeyCode": 90, "modifiers": 2})
			time.Sleep(200 * time.Millisecond)
		}
	}
	undo()
	if d := export(); !d.Same(state.Document) {
		t.Errorf("a viewer changed the design: %s", d.Text)
	}

	// The same page after a takeover.
	stage.Invite("a", "the token")
	b.Call("Runtime.evaluate", map[string]any{"expression": `frames[0].postMessage({type: "workfort.cad.takeover", token: "the token"}, "*")`})
	waitFor(t, "nobody is editing", func() bool { return stage.Editing("a") })
	if _, err := stage.Edited(ctx, "a"); err != nil { // after the unlocking
		t.Fatal(err)
	}
	undo()
	var edited domain.CADDocument
	waitFor(t, "Ctrl+Z did not reach the editor", func() bool {
		if edited, err = stage.Edited(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		return !edited.Same(state.Document)
	})
	if err := edited.Check(); err != nil {
		t.Error(err)
	}
	stage.Lock("a")
	waitFor(t, "the page is still edited", func() bool { return !stage.Editing("a") && stage.Viewers("a") == 1 })
	waitFor(t, "the edits are still there", func() bool { d := export(); return d.Same(state.Document) })

	if n := preview.ServiceWorkers.Load(); n != 0 {
		t.Errorf("the host page tried to register %d service workers", n)
	}
}

// TestCADLiveUpstreamPageLoadsWithoutServiceWorker loads upstream's own page, which
// does register a service worker, where that is refused with 403.
func TestCADLiveUpstreamPageLoadsWithoutServiceWorker(t *testing.T) {
	browsertest.Require(t)
	bundle, err := cadpage.OpenBundle(browsertest.Upstream(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bundle.Close() })
	p := browsertest.NewPreview(t, browsertest.Serve(t, bundle), "'none'")
	b := browsertest.Start(t)
	b.Call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `window.blocked = [];
		addEventListener("securitypolicyviolation", (e) => blocked.push(e.effectiveDirective + " " + e.blockedURI));`})
	b.Open(p.URL + "/index.html?embed=editor")
	waitFor(t, "the editor did not start, or registered no service worker", func() bool {
		return b.IsTrue(`!!window.solidcraft && !document.getElementById("solidcraft_loading")`) && p.ServiceWorkers.Load() > 0
	})
	if !b.IsTrue(`blocked.length === 0`) {
		t.Error("the preview's content security policy blocked something")
	}
}
