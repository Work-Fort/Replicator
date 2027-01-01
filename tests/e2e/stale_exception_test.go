//go:build linux

package e2e_test

import (
	"strings"
	"testing"
)

// statusResumed is a print that runs again after a pause on an exception:
// the printer goes on listing the exception's code although it is over
// (seen on a Centauri Carbon 2 after a resume from "Toolhead extrusion
// failed").
var statusResumed = strings.Replace(statusPrinting, `"exception_status":[]`, `"exception_status":[1263]`, 1)

// TestWaitIgnoresAListedException: an exception the printer still lists
// when the wait begins is not news. The wait goes on to its target; only an
// exception raised while it waits ends it.
func TestWaitIgnoresAListedException(t *testing.T) {
	t.Parallel()
	t.Run("the target is reached", func(t *testing.T) {
		t.Parallel()
		w := newWaiter(t, statusResumed)
		p := w.start("--layer", "4")
		w.tap.awaitFollowing()
		w.fp.push(pushLayer4)
		r := p.finish()
		r.wantExit(t, 0)
		r.wantStdout(t, "layer 4 of 50 reached (bracket.gcode)")
	})
	t.Run("another exception is raised", func(t *testing.T) {
		t.Parallel()
		w := newWaiter(t, statusResumed)
		p := w.start("--layer", "4")
		w.tap.awaitFollowing()
		w.fp.push(`{"machine_status":{"exception_status":[1263,206]}}`)
		r := p.finish()
		r.wantExit(t, 1)
		r.wantStdout(t, "printer exception Chamber temperature sensor shorted (code 206) at layer 2 (bracket.gcode)")
	})
}
