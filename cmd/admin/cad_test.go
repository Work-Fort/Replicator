// SPDX-License-Identifier: Apache-2.0

package admin_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

func TestCAD(t *testing.T) {
	d := newQueueDaemon(t)
	cad := func(args ...string) result {
		t.Helper()
		d.requests, d.body = nil, ""
		return run(t, admin.NewCADCmd(), append(args, "--url", d.url)...)
	}
	for _, c := range []struct {
		args                  []string
		request, body, answer string
		want                  string
	}{
		{[]string{"start", "--channel", "cad", "--title", "Part"}, "POST /v1/cad-designs", `{"channel":"cad","title":"Part"}`, `{"id":"cad_1","generation":"1"}`, `"id": "cad_1"`},
		{[]string{"start", "--title", "Part"}, "POST /v1/cad-designs", `{"title":"Part"}`, `{"id":"cad_1","preview_ref":"pvref_1"}`, `"preview_ref": "pvref_1"`},
		{[]string{"bind", "cad_1", "--live-design", "ld_1", "--channel-id", "ch"}, "POST /v1/cad-designs/cad_1/bind", `{"live_design_id":"ld_1","channel_id":"ch"}`,
			`{"id":"cad_1","live_design_id":"ld_1"}`, `"live_design_id": "ld_1"`},
		{[]string{"status", "cad_1"}, "GET /v1/cad-designs/cad_1", ``, `{"id":"cad_1","viewers":2}`, `"viewers": 2`},
		{[]string{"claim", "cad_1"}, "POST /v1/cad-designs/cad_1/claim", `{}`, `{"generation":"3"}`, `"generation": "3"`},
		{[]string{"step", "cad_1", "view", `{"view":"top"}`, "--generation", "1", "--step", "2"}, "POST /v1/cad-designs/cad_1/steps",
			`{"generation":"1","step":"2","op":"view","args":{"view":"top"}}`, `{"step":"2","result":[1,{"ok":true}]}`, `"step": "2"`},
		{[]string{"step", "cad_1", "finish_sketch", "--generation", "1", "--step", "2"}, "POST /v1/cad-designs/cad_1/steps",
			`{"generation":"1","step":"2","op":"finish_sketch","args":{}}`, `{"step":"2"}`, `"step": "2"`},
		{[]string{"document", "cad_1"}, "GET /v1/cad-designs/cad_1/document", ``, `{"name":"Part","text":"{\"format\":\"solidcraft/110\"}"}`, `"format": "solidcraft/110"`},
		{[]string{"end", "cad_1"}, "POST /v1/cad-designs/cad_1/end", `{}`, ``, ``},
	} {
		d.answer, d.status = c.answer, http.StatusOK
		r := cad(c.args...)
		if r.err != nil || !strings.Contains(r.stdout, c.want) {
			t.Errorf("%v: %v\n%s%s", c.args, r.err, r.stdout, r.stderr)
		}
		if c.body == "" {
			if len(d.requests) != 1 || d.requests[0] != c.request || d.body != "" {
				t.Errorf("%v asked %q with %q", c.args, d.requests, d.body)
			}
		} else {
			d.asked(t, c.request, c.body)
		}
	}

	d.status, d.answer = http.StatusConflict, `{"type":"urn:replicator:error:human_editing","status":409,"code":"human_editing","detail":"a person is editing the design"}`
	if r := cad("claim", "cad_1"); r.code() != exit.Failure || !strings.Contains(r.stderr, "a person is editing the design (human_editing)") {
		t.Errorf("a conflict: %v, %q", r.err, r.stderr)
	}
	for _, args := range [][]string{{"step", "cad_1", "view", "{"}, {"step", "cad_1", "view", "[1]", "--generation", "1", "--step", "2"}, {"step", "cad_1"}, {"bind", "cad_1"}, {"bind", "cad_1", "--live-design", "ld_1"}, {"status"}, {"status", ".."}} {
		if r := cad(args...); r.err == nil || len(d.requests) != 0 {
			t.Errorf("%v: %v, asked %q", args, r.err, d.requests)
		}
	}
	d.requests = nil
	for _, args := range [][]string{{"--client-cert", "c.pem"}, {"--client-cert", "none.pem", "--client-key", "none.pem"}, {"--ca-cert", "none.pem"}} {
		if r := run(t, admin.NewCADCmd(), append([]string{"status", "cad_1", "--url", "https://127.0.0.1:1"}, args...)...); r.code() != exit.Usage && !strings.Contains(fmt.Sprint(r.err), "certificate") {
			t.Errorf("%v: %v", args, r.err)
		}
	}
	for _, c := range admin.NewCADCmd().Commands() {
		if name := c.Name(); name == "takeover" || name == "save" || name == "release" {
			t.Errorf("there is a command for %s, which only a person may do", name)
		}
	}
}
