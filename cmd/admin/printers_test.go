package admin_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/cmd/admin"
	"github.com/Work-Fort/Replicator/internal/cli/exit"
)

const printersJSON = `{"printers":[` +
	`{"printer_id":"prt_a","display_name":"Workshop","driver":"PRINTER_DRIVER_ELEGOO_CC2","link":{"phase":"LINK_PHASE_UP"}},` +
	`{"printer_id":"prt_long","display_name":"","driver":"PRINTER_DRIVER_FAKE"},` +
	`{"printer_id":"prt_c","display_name":"Later","driver":99}],"next_page_token":"more"}`

// runPrinters runs the printers command against d, which also checks that the
// token is sent.
func runPrinters(t *testing.T, d *queueDaemon, args ...string) result {
	t.Helper()
	d.requests, d.body = nil, ""
	return run(t, admin.NewPrintersCmd(), append(args, "--url", d.url)...)
}

func TestPrintersListTableAndPagination(t *testing.T) {
	d := newQueueDaemon(t)
	d.answer = printersJSON
	r := runPrinters(t, d, "list", "--page-size", "3", "--page-token", "t&1")
	d.asked(t, "GET /v1/printers?page_size=3&page_token=t%261", "")
	r.check(t, exit.OK, ""+
		"ID        NAME      DRIVER\n"+
		"prt_a     Workshop  Elegoo Centauri Carbon 2\n"+
		"prt_long  -         Simulated printer\n"+
		"prt_c     Later     Unknown driver\n"+
		"Next page token: more\n", "")

	// The last page names no next one, and without flags the daemon decides.
	d.answer = `{"printers":[{"printer_id":"prt_a","display_name":"Workshop","driver":"PRINTER_DRIVER_FAKE"}]}`
	r = runPrinters(t, d, "list")
	d.asked(t, "GET /v1/printers", "")
	r.check(t, exit.OK, "ID     NAME      DRIVER\nprt_a  Workshop  Simulated printer\n", "")
}

func TestPrintersListJSON(t *testing.T) {
	d := newQueueDaemon(t)
	d.answer = printersJSON
	r := runPrinters(t, d, "list", "--json")
	if r.code() != exit.OK || r.stderr != "" {
		t.Fatalf("%v, stderr %q", r.err, r.stderr)
	}
	var got, want replicatorv1.ListPrintersResponse
	if err := protojson.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatalf("not a ListPrintersResponse: %v\n%s", err, r.stdout)
	}
	if err := protojson.Unmarshal([]byte(printersJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(&got, &want) {
		t.Errorf("got %v, want %v", &got, &want)
	}
	// The contract's own field names, indented.
	for _, line := range []string{"\n  \"printers\": [\n", "\n      \"printer_id\": \"prt_a\",\n", "\n  \"next_page_token\": \"more\"\n"} {
		if !strings.Contains(r.stdout, line) {
			t.Errorf("lacks %q:\n%s", line, r.stdout)
		}
	}
}

func TestPrintersListEmpty(t *testing.T) {
	d := newQueueDaemon(t)
	d.answer = `{}`
	runPrinters(t, d, "list").check(t, exit.OK, "No printers found.\n", "")
	runPrinters(t, d, "list", "--json").check(t, exit.OK, "{\n  \"printers\": [],\n  \"next_page_token\": \"\"\n}\n", "")
}

func TestPrintersListFailures(t *testing.T) {
	d := newQueueDaemon(t)
	if r := runPrinters(t, d, "list", "--page-size", "-1"); r.err == nil || !strings.Contains(r.err.Error(), "--page-size -1") || len(d.requests) != 0 {
		t.Errorf("a negative page size: %v, asked %q", r.err, d.requests)
	}
	d.status, d.answer = http.StatusUnauthorized, `{"code":"unauthenticated","detail":"no valid token"}`
	r := runPrinters(t, d, "list")
	if r.code() != exit.Failure || r.stdout != "" || !strings.HasPrefix(r.stderr, "replicator printers list: ") || strings.Contains(r.stderr, clientToken) {
		t.Errorf("refused: exit %d, stdout %q, stderr %q", r.code(), r.stdout, r.stderr)
	}
}

// Without a subcommand it shows the help, as artifacts and queue do.
func TestPrintersWithoutSubcommand(t *testing.T) {
	d := newQueueDaemon(t)
	r := run(t, admin.NewPrintersCmd())
	if r.code() != exit.OK || !slices.Contains(strings.Fields(r.stdout), "list") || len(d.requests) != 0 {
		t.Errorf("%v, asked %q:\n%s", r.err, d.requests, r.stdout)
	}
}
