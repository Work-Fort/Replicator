package admin_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

// TestStorageUsage: a count that is absent is unknown, never 0, and a 0 that
// was sent is one.
func TestStorageUsage(t *testing.T) {
	d := newArtifactDaemon(t)
	const head = `{"service":"replicator","as_of":"2026-01-02T03:04:05Z"`
	asOf := regexp.MustCompile(`(as of +)\S+`)
	for _, tc := range []struct{ name, body, want string }{
		{"all of it", head + `,"fort_totals":{"live_bytes":"3072","estimated_reclaimable_bytes":"1024","pending_gc_bytes":"0"},"visible_live_bytes":"3072",` +
			`"buckets":[{"kind":"printer","id":"prt_a","name":"Workshop","live_bytes":"3072","estimated_reclaimable_bytes":"0"},{"kind":"unassigned","id":"none","live_bytes":"0"}],"next_page_token":"more"}`,
			`service        replicator
as of          {time}
fort totals
  live         3.0 kB
  reclaimable  1.0 kB
  pending gc   0 B
  backups      unknown
visible live   3.0 kB

KIND        ID     LIVE    RECLAIMABLE  NAME
printer     prt_a  3.0 kB  0 B          Workshop
unassigned  none   0 B     unknown      -
next page: --page-token more
`},
		{"withheld", head + `,"fort_totals_withheld":true}`, `service        replicator
as of          {time}
fort totals    withheld
visible live   unknown

no buckets
`},
		{"counting", head + `,"incomplete":true,"incomplete_reason":"STORAGE_INCOMPLETE_REASON_COUNTING","buckets":[{"kind":"printer","id":"prt_a"}]}`,
			`service        replicator
as of          {time}
incomplete     counting
fort totals    unknown
visible live   unknown

KIND     ID     LIVE     RECLAIMABLE  NAME
printer  prt_a  unknown  unknown      -
`},
		{"a new reason", head + `,"incomplete":true,"incomplete_reason":77,"fort_totals":{}}`, `service        replicator
as of          {time}
incomplete     reason unknown
fort totals
  live         unknown
  reclaimable  unknown
  pending gc   unknown
  backups      unknown
visible live   unknown

no buckets
`},
	} {
		d.answers["GET /v1/storage/usage"] = tc.body
		r := run(t, admin.NewStorageUsageCmd(), "--url", d.url, "--bucket-kind", "printer", "--page-size", "3", "--page-token", "t")
		if d.query != "bucket_kind=printer&page_size=3&page_token=t" {
			t.Errorf("%s: query %q", tc.name, d.query)
		}
		got := asOf.ReplaceAllString(r.stdout, "$1{time}")
		if r.code() != exit.OK || r.stderr != "" || got != tc.want {
			t.Errorf("%s: %v %q\ngot:\n%s\nwant:\n%s", tc.name, r.err, r.stderr, got, tc.want)
		}
	}
	d.answers["GET /v1/storage/usage"] = head + `,"fort_totals_withheld":true}`
	r := run(t, admin.NewStorageUsageCmd(), "--url", d.url, "--json")
	if r.code() != exit.OK || !strings.Contains(r.stdout, `"fort_totals_withheld": true`) || strings.Contains(r.stdout, "live_bytes") {
		t.Errorf("--json: %v\n%s", r.err, r.stdout)
	}
	if r := run(t, admin.NewStorageUsageCmd(), "--url", d.url, "--page-size", "-2"); r.code() != -1 {
		t.Errorf("a negative page size: %v", r.err)
	}
}
