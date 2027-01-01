//go:build linux

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestAPIRequestID: every response carries an X-Request-ID of its own, and
// the daemon's log line for the request carries the same ID.
func TestAPIRequestID(t *testing.T) {
	t.Parallel()
	d := startDaemon(t, newSandbox(t))

	seen := map[string]string{}
	for _, path := range []string{"/v1/info", "/v1/info", "/v1/files", "/v1/health", "/openapi.json", "/no-such-path"} {
		r := d.get(path)
		id := r.header.Get("X-Request-ID")
		if !strings.HasPrefix(id, "req_") || len(id) < len("req_")+8 {
			t.Errorf("GET %s: X-Request-ID %q, want req_ and an ID", path, id)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("GET %s has the request ID of GET %s: %q", path, other, id)
		}
		seen[id] = path
	}

	// Each request is logged with its ID once it is answered.
	logged := func() map[string]string {
		out := map[string]string{}
		for _, l := range d.logged("request") {
			out[l.str("request_id")] = l.str("path")
		}
		return out
	}
	eventually(t, "the requests to show in the daemon's log", func() bool {
		got := logged()
		for id, path := range seen {
			if got[id] != path {
				return false
			}
		}
		return true
	})
}

// TestAPILoopbackGuard: the API has no authentication, so a listener on
// loopback serves only requests that were meant for loopback. A request
// with a foreign Host header (DNS rebinding) or from a page of a foreign
// origin is answered 403.
func TestAPILoopbackGuard(t *testing.T) {
	t.Parallel()
	d := startDaemon(t, newSandbox(t))
	for _, tc := range []struct {
		name   string
		path   string
		header []string
		want   int
	}{
		{"the daemon's own address", "/v1/info", nil, http.StatusOK},
		{"localhost", "/v1/info", []string{"Host", "localhost:1"}, http.StatusOK},
		{"a loopback origin", "/v1/info", []string{"Origin", "http://localhost:8080"}, http.StatusOK},
		{"a foreign host", "/v1/info", []string{"Host", "printer.example"}, http.StatusForbidden},
		{"a foreign host with the daemon's port", "/v1/info", []string{"Host", "printer.example:" + strings.TrimPrefix(d.url, "http://127.0.0.1:")}, http.StatusForbidden},
		{"a foreign address", "/v1/status", []string{"Host", "192.0.2.7"}, http.StatusForbidden},
		{"a foreign origin", "/v1/info", []string{"Origin", "https://printer.example"}, http.StatusForbidden},
		{"a foreign host on the health check", "/v1/health", []string{"Host", "printer.example"}, http.StatusForbidden},
		{"a foreign host on an unknown path", "/no-such-path", []string{"Host", "printer.example"}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := d.get(tc.path, tc.header...)
			if r.status != tc.want {
				t.Errorf("HTTP %d, want %d: %s", r.status, tc.want, r.body)
			}
			if r.header.Get("X-Request-ID") == "" {
				t.Error("no X-Request-ID")
			}
			if tc.want == http.StatusForbidden && strings.Contains(r.body, "version") {
				t.Errorf("the refusal answers the request: %s", r.body)
			}
		})
	}
}

// TestAPIStatusAndFiles: GET /v1/status and GET /v1/files show what the
// printer reports, and the long poll of the status answers when the status
// changes.
func TestAPIStatusAndFiles(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, statusPrinting)
	d := startDaemon(t, newSandbox(t).usePrinter(fp))
	r := d.awaitConnected()
	if st := r.Status; r.Link.State != "up" || r.Link.Host != fp.Host || r.Link.Reason != "" ||
		st.State != "printing" || st.File != "bracket.gcode" || st.JobID != "job-1" || st.CurrentLayer != 2 || st.Progress != 37 || st.Bed.Current != 80 {
		t.Errorf("reading: link %+v, status %+v", r.Link, r.Status)
	}

	var files struct {
		Files []struct {
			Name   string `json:"name"`
			Layers int    `json:"layers"`
		} `json:"files"`
		Total int `json:"total"`
	}
	d.getJSON("/v1/files", &files)
	if files.Total != 2 || len(files.Files) != 2 || files.Files[0].Name != "bracket.gcode" || files.Files[0].Layers != 50 {
		t.Errorf("/v1/files: %+v", files)
	}

	// A long poll is held until the printer says something new.
	answer := make(chan apiReading, 1)
	go func() {
		var out apiReading
		resp, err := d.request("/v1/status?after=" + jsonNumber(r.Seq) + "&wait=10")
		if err == nil && resp.status == http.StatusOK {
			_ = json.Unmarshal([]byte(resp.body), &out)
		}
		answer <- out
	}()
	// The same push again and again until the poll answers: the first may
	// arrive before the request does, and is then no change for it.
	fp.pushUntil("the long poll to answer", pushLayer4, func() bool { return len(answer) > 0 })
	if got := <-answer; got.Seq == r.Seq || got.Status == nil || got.Status.CurrentLayer != 4 {
		t.Errorf("the long poll answered %+v, want a new reading at layer 4", got)
	}

	// A bad query is refused as a problem document.
	if bad := d.get("/v1/status?wait=11"); bad.status != http.StatusUnprocessableEntity || !strings.HasPrefix(bad.header.Get("Content-Type"), "application/problem+json") {
		t.Errorf("wait=11: HTTP %d %s: %s", bad.status, bad.header.Get("Content-Type"), bad.body)
	}
}

// jsonNumber formats a sequence number for a query.
func jsonNumber(n uint64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
