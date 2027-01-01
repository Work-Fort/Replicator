package admin_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

const jobJSON = `{"job_id":"pjob_1","printer_id":"prt_a","queue_version":"7","position":1,"status":"JOB_STATUS_QUEUED",` +
	`"printable_artifact_id":"art_1","printable_sha256":"ab","options":{"bed_type":"Smooth Plate","bed_leveling":true,"bed_level_force":false,` +
	`"timelapse":false,"slot_map":[{"tool":0,"unit_id":0,"slot_id":2},{"tool":1,"unit_id":1,"slot_id":0}],"auto_refill":false},"options_hash":"cd",` +
	`"created_by":"client:me","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","dispatch_fence_reason":""}`

// queueDaemon gives every request the same answer, and keeps what it was sent.
type queueDaemon struct {
	url, answer string
	status      int
	requests    []string // "METHOD path?query"
	body        string   // of the last request
}

func newQueueDaemon(t *testing.T) *queueDaemon {
	t.Helper()
	isolate(t)
	t.Setenv("REPLICATOR_TOKEN", clientToken)
	loadConfig(t)
	d := &queueDaemon{status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+clientToken {
			t.Errorf("%s %s without the token", r.Method, r.URL)
		}
		b, _ := io.ReadAll(r.Body)
		d.requests, d.body = append(d.requests, r.Method+" "+r.URL.String()), string(b)
		w.WriteHeader(d.status)
		_, _ = io.WriteString(w, d.answer)
	}))
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

func (d *queueDaemon) run(t *testing.T, args ...string) result {
	t.Helper()
	d.requests, d.body = nil, ""
	return run(t, admin.NewQueueCmd(), append(args, "--url", d.url)...)
}

// asked checks the only request that was made, and its body.
func (d *queueDaemon) asked(t *testing.T, request, body string) {
	t.Helper()
	if len(d.requests) != 1 || d.requests[0] != request || !sameJSON(d.body, body) {
		t.Errorf("asked %q with %s, want %q with %s", d.requests, d.body, request, body)
	}
}

func sameJSON(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// Only a person may confirm, reconcile or resume, so no command can.
func TestQueueCommandsAreNotForPeople(t *testing.T) {
	var names []string
	for _, c := range admin.NewQueueCmd().Commands() {
		names = append(names, c.Name())
	}
	if got := strings.Join(names, " "); got != "cancel emergency-stop enqueue get list pause reorder" {
		t.Errorf("subcommands %s", got)
	}
}

func TestQueueList(t *testing.T) {
	d := newQueueDaemon(t)
	other := func(id, status string) string {
		return strings.NewReplacer("pjob_1", id, `"JOB_STATUS_QUEUED"`, status, `"position":1`, `"position":0`).Replace(jobJSON)
	}
	d.answer = `{"jobs":[` + strings.Join([]string{jobJSON, other("pjob_2", `"JOB_STATUS_DISPATCH_UNKNOWN"`), other("pjob_3", "99"),
		other("pjob_4", `"JOB_STATUS_FROM_LATER"`)}, ",") + `],"next_page_token":"more"}`
	r := d.run(t, "list", "prt_a", "--page-size", "4", "--page-token", "t&1")
	d.asked(t, "GET /v1/printers/prt_a/jobs?page_size=4&page_token=t%261", "")
	l := strings.Split(r.stdout, "\n")
	if r.code() != exit.OK || len(l) != 8 {
		t.Fatalf("%v\n%s", r.err, r.stdout)
	}
	for i, want := range []string{
		"POS ID STATUS PRINTABLE CREATED BY", "1 pjob_1 queued art_1 ", "- pjob_2 dispatch unknown (may be printing) art_1 ",
		"- pjob_3 unknown status 99 (may be printing) art_1 ", "- pjob_4 unknown status 0 (may be printing) art_1 ", "queue version: 7",
		"next page: --page-token more",
	} {
		if got := strings.Join(strings.Fields(l[i]), " "); !strings.HasPrefix(got, want) {
			t.Errorf("line %d: %q, want %q", i, got, want)
		}
	}
	if r = d.run(t, "list", "prt_a", "--json"); !strings.Contains(r.stdout, `"status": 99`) {
		t.Errorf("--json lost a status:\n%s", r.stdout)
	}
	d.answer = `{}`
	d.run(t, "list", "prt_a").check(t, exit.OK, "no print jobs\n", "")
	d.run(t, "list", "prt_a", "--json").check(t, exit.OK, "{\n  \"jobs\": [],\n  \"next_page_token\": \"\"\n}\n", "")
}

func TestQueueJobCommands(t *testing.T) {
	d := newQueueDaemon(t)
	d.answer = `{"job":` + jobJSON + `}`
	for name, tc := range map[string]struct{ request, body string }{
		"get":    {"GET /v1/jobs/pjob_1", ""},
		"pause":  {"POST /v1/jobs/pjob_1/pause", `{"job_id":"pjob_1"}`},
		"cancel": {"POST /v1/jobs/pjob_1/cancel", `{"job_id":"pjob_1"}`},
	} {
		r := d.run(t, name, "pjob_1")
		d.asked(t, tc.request, tc.body)
		for _, line := range []string{
			"id        pjob_1\n", "printer   prt_a\n", "status    queued\n", "position  1\n", "version   7 (of the queue)\n", "source    -\n",
			"plate     Smooth Plate\n", "leveling  yes\n", "slots     0=0:2 1=1:0\n", "refill    no\n", "by        client:me\n",
		} {
			if r.code() != exit.OK || !strings.Contains(r.stdout, line) {
				t.Errorf("%s: %v, lacks %q:\n%s", name, r.err, line, r.stdout)
			}
		}
		if r = d.run(t, name, "pjob_1", "--json"); r.code() != exit.OK || !sameJSON(r.stdout, d.answer) {
			t.Errorf("%s --json: %v %s", name, r.err, r.stdout)
		}
	}
	d.answer = `{"job":{"job_id":"pjob_1","status":"JOB_STATUS_DISPATCH_UNKNOWN","options":{},"dispatch_fence_reason":"reply_lost"}}`
	r := d.run(t, "get", "pjob_1")
	for _, line := range []string{"status    dispatch unknown (may be printing)\n", "refill    as the printer is set\n", "reason    reply_lost\n"} {
		if !strings.Contains(r.stdout, line) {
			t.Errorf("lacks %q:\n%s", line, r.stdout)
		}
	}
}

func TestQueueEnqueue(t *testing.T) {
	d := newQueueDaemon(t)
	d.status, d.answer = http.StatusCreated, `{"job":`+jobJSON+`}`
	need := []string{"enqueue", "prt_a", "--printable", "art_1", "--bed-type", "Smooth Plate"}
	for _, tc := range []struct {
		args          []string
		more, options string
	}{
		{nil, "", ""},
		{[]string{"--auto-refill=false"}, "", `,"auto_refill":false`},
		{[]string{"--auto-refill=true"}, "", `,"auto_refill":true`},
		{[]string{"--auto-refill"}, "", `,"auto_refill":true`},
		{
			[]string{"--source", "art_2", "--bed-leveling", "--bed-level-force", "--timelapse", "--slot", "0=0:2", "--slot", "1=1:0"}, `,"source_artifact_id":"art_2"`,
			`,"bed_leveling":true,"bed_level_force":true,"timelapse":true,"slot_map":[{"tool":0,"unit_id":0,"slot_id":2},{"tool":1,"unit_id":1,"slot_id":0}]`,
		},
	} {
		// protojson leaves out what is zero, but not an optional field.
		r := d.run(t, append(need[:len(need):len(need)], tc.args...)...)
		var sent map[string]any
		_ = json.Unmarshal([]byte(d.body), &sent)
		d.asked(t, "POST /v1/printers/prt_a/jobs", normalSlots(fmt.Sprintf(`{"printer_id":"prt_a","printable_artifact_id":"art_1"%s,"options":{"bed_type":"Smooth Plate"%s}}`, tc.more, tc.options)))
		if r.code() != exit.OK || !strings.Contains(r.stdout, "id        pjob_1\n") {
			t.Errorf("%q: %v %q", tc.args, r.err, r.stdout)
		}
	}
	if r := d.run(t, append(need, "--json")...); r.code() != exit.OK || !sameJSON(r.stdout, d.answer) {
		t.Errorf("--json: %v %s", r.err, r.stdout)
	}
}

// normalSlots leaves the zeros out of slot mappings, as protojson does.
func normalSlots(s string) string {
	return strings.NewReplacer(`"tool":0,`, "", `"unit_id":0,`, "", `,"slot_id":0`, "").Replace(s)
}

func TestQueueReorder(t *testing.T) {
	d := newQueueDaemon(t)
	d.answer = `{"jobs":[` + jobJSON + `]}`
	r := d.run(t, "reorder", "prt_a", "--expected-version", "7", "pjob_2", "pjob_1")
	d.asked(t, "POST /v1/printers/prt_a/queue/reorder", `{"printer_id":"prt_a","expected_queue_version":"7","job_ids":["pjob_2","pjob_1"]}`)
	if r.code() != exit.OK || !strings.Contains(r.stdout, "pjob_1") {
		t.Errorf("%v %q", r.err, r.stdout)
	}
	r = d.run(t, "reorder", "prt_a", "--expected-version", "1", "--json")
	d.asked(t, "POST /v1/printers/prt_a/queue/reorder", `{"printer_id":"prt_a","expected_queue_version":"1"}`)
	if r.code() != exit.OK || !json.Valid([]byte(r.stdout)) {
		t.Errorf("no jobs: %v %q", r.err, r.stdout)
	}
}

func TestQueueUsage(t *testing.T) {
	d := newQueueDaemon(t)
	need := []string{"enqueue", "prt_a", "--printable", "art_1", "--bed-type", "Smooth Plate"}
	bad := [][]string{
		{"list"}, {"list", ""}, {"list", "a", "b"}, {"list", "prt_a", "--page-size", "-1"}, {"get"}, {"pause"}, {"cancel", "a", "b"},
		{"emergency-stop"}, {"emergency-stop", ""}, {"enqueue"}, {"enqueue", "prt_a", "--bed-type", "x"}, {"enqueue", "prt_a", "--printable", "art_1"},
		append(need[:6:6], "--source", ""), append(need[:6:6], "--auto-refill", "false"), append(need[:6:6], "--slot", "0=0:1", "--slot", "0=0:2"),
		{"reorder", "--expected-version", "1"}, {"reorder", "prt_a", "pjob_1"}, {"reorder", "prt_a", "--expected-version", "0"},
		{"reorder", "prt_a", "--expected-version", "-3", "pjob_1"}, {"reorder", "prt_a", "--expected-version", "1", "pjob_1", "pjob_1"},
		{"reorder", "prt_a", "--expected-version", "1", ""},
	}
	for _, slot := range []string{"", "0", "0=1", "0:1", "=0:1", "0=:1", "0=1:", "-1=0:0", "0=-1:0", "0=0:-1", "+1=0:0", "a=0:0", "0=0:0:0", "0=0:1,1=0:2", " 0=0:0", "2147483648=0:0"} {
		bad = append(bad, append(need[:6:6], "--slot", slot))
	}
	for _, args := range bad {
		if r := d.run(t, args...); r.err == nil || r.code() != -1 || r.stdout != "" || len(d.requests) != 0 {
			t.Errorf("%q: %v, want a usage error", args, r.err)
		}
	}
	for _, args := range [][]string{{"get", ".."}, {"list", "."}, {"emergency-stop", ".."}} {
		if r := d.run(t, args...); r.code() != exit.Usage || strings.Count(r.stderr, "\n") != 1 || len(d.requests) != 0 {
			t.Errorf("%q: %v %q", args, r.err, r.stderr)
		}
	}
}

func TestQueueFailures(t *testing.T) {
	d := newQueueDaemon(t)
	d.status, d.answer = http.StatusConflict, `{"type":"urn:replicator:error:job_state","code":"job_state","status":409,"detail":"not now"}`
	d.run(t, "pause", "pjob_1").check(t, exit.Failure, "", "replicator queue pause: not now (job_state)\n")
	d.status, d.answer = http.StatusNotFound, `{"type":"urn:replicator:error:job_not_found","detail":"print job not found"}`
	d.run(t, "get", "pjob_1").check(t, exit.Failure, "", "replicator queue get: print job not found\n")
	d.answer = "404 page not found"
	d.run(t, "get", "pjob_1").check(t, exit.Usage, "", "replicator queue get: the replicator daemon at "+d.url+" has no print queues (an older build?)\n")
	d.url = unusedURL(t)
	d.run(t, "get", "pjob_1").check(t, exit.Usage, "", "replicator queue get: the replicator daemon is not reachable at "+d.url+unreachableHint)
}

func TestQueueEmergencyStop(t *testing.T) {
	const hint = "replicator queue emergency-stop: the printer may still be moving: stop it at the printer, or run this again\n"
	d := newQueueDaemon(t)
	d.status = http.StatusNoContent
	d.run(t, "emergency-stop", "prt_a").check(t, exit.OK, "emergency stop sent  prt_a\n", "")
	d.asked(t, "POST /v1/printers/prt_a/emergency-stop", `{"printer_id":"prt_a"}`)
	d.status, d.answer = http.StatusServiceUnavailable, `{"type":"urn:replicator:error:stop_not_sent","detail":"not sent"}`
	d.run(t, "emergency-stop", "prt_a").check(t, exit.Failure, "", "replicator queue emergency-stop: not sent\n"+hint)
	d.asked(t, "POST /v1/printers/prt_a/emergency-stop", `{"printer_id":"prt_a"}`) // once
	d.status, d.answer = http.StatusOK, "<html>"
	if r := d.run(t, "emergency-stop", "prt_a"); r.code() != exit.Failure || r.stdout != "" || !strings.HasSuffix(r.stderr, hint) {
		t.Errorf("200: %v %q %q", r.err, r.stdout, r.stderr)
	}
	d.url = unusedURL(t)
	if r := d.run(t, "emergency-stop", "prt_a"); r.code() != exit.Usage || !strings.HasSuffix(r.stderr, hint) {
		t.Errorf("no daemon: %v %q", r.err, r.stderr)
	}
}
