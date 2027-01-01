//go:build linux

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// TestGracefulShutdown: SIGTERM while a status long poll and a `replicator wait`
// are in flight. The daemon answers the long poll at once instead of holding
// it, closes its printer connection, logs the stop and exits 0.
func TestGracefulShutdown(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)
	d := w.d
	clientID := w.fp.clientIDs()[0]

	// A wait and a long poll, both held by the daemon.
	p := w.start("--layer", "4", "--timeout", "5m")
	w.tap.awaitFollowing()
	held := d.reading(0, 0)
	type answer struct {
		status  int
		reading apiReading
		err     error
	}
	polled := make(chan answer, 1)
	go func() {
		var a answer
		var resp response
		resp, a.err = d.request(fmt.Sprintf("/v1/status?after=%d&wait=10", held.Seq))
		if a.err == nil {
			a.status = resp.status
			a.err = json.Unmarshal([]byte(resp.body), &a.reading)
		}
		polled <- a
	}()
	// Nothing outside the daemon shows that it holds the poll. If the poll
	// reaches it only after the signal it is answered at once or refused:
	// what matters either way is that the daemon does not wait for it.
	start := time.Now()
	d.stopClean()
	stopped := time.Since(start)

	select {
	case a := <-polled:
		// Answered with the reading as it is, or cut off if it arrived
		// after the listener closed.
		if a.err == nil && (a.status != http.StatusOK || a.reading.Seq == 0) {
			t.Errorf("the long poll was answered HTTP %d %+v", a.status, a.reading)
		}
	case <-time.After(eventTimeout):
		t.Fatal("the long poll was not answered")
	}
	// Held, the poll and the wait would have kept the daemon for the 10 s
	// of a long poll.
	if stopped > 5*time.Second {
		t.Errorf("the daemon took %s to stop, want it not to wait for the long polls", stopped)
	}
	var got []string
	for _, l := range d.logLines() {
		switch msg := l.str("msg"); msg {
		case "shutdown signal received", "printer connection closed", "daemon stopped":
			got = append(got, msg)
		}
	}
	if want := []string{"shutdown signal received", "printer connection closed", "daemon stopped"}; !equal(got, want) {
		t.Errorf("the log of the stop:\n got %q\nwant %q\n%s", got, want, d.stdoutText())
	}
	eventually(t, "the daemon's printer connection to close", func() bool { return w.fp.Gone(clientID) })
	// The wait is still there (see TestWaitOutlivesTheDaemon).
	if p.exited() {
		t.Errorf("replicator wait ended with its daemon: exit %d\n%s%s", p.code, p.stdoutText(), p.stderrText())
	}
}

// TestWaitOutlivesTheDaemon: a `replicator wait` does not end when its daemon
// stops. It keeps asking, and completes once a daemon runs again on the same
// address and the printer reaches the layer.
func TestWaitOutlivesTheDaemon(t *testing.T) {
	t.Parallel()
	w := newWaiter(t, statusPrinting)
	p := w.start("--layer", "4", "--timeout", "5m")
	w.tap.awaitFollowing()

	w.d.down()
	// The wait notices: it asks again, and again gets no answer.
	seen := len(w.tap.requests())
	w.tap.awaitRequests(seen + 2)
	if p.exited() {
		t.Fatalf("replicator wait ended with its daemon: exit %d\n%s%s", p.code, p.stdoutText(), p.stderrText())
	}

	d2 := w.d.up()
	d2.awaitConnected()
	if p.exited() {
		t.Fatalf("replicator wait ended before the layer: exit %d\n%s%s", p.code, p.stdoutText(), p.stderrText())
	}
	w.fp.push(pushLayer4)
	r := p.finish()
	r.wantExit(t, 0)
	r.wantStdout(t, "layer 4 of 50 reached (bracket.gcode)")
	if r.stderr != "" {
		t.Errorf("stderr: %q, want none", r.stderr)
	}
	if n := len(w.fp.Connects()); n != 2 {
		t.Errorf("%d connections to the printer, want 2: one of each daemon", n)
	}
}
