//go:build linux

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// TestArtifactCommands: the binary stores a file on a daemon with tokens, and
// lists, downloads, links and deletes it, with what the caller may not do
// refused. The link shows only where it is asked for, and the printer is only
// read.
func TestArtifactCommands(t *testing.T) {
	t.Parallel()
	fp := newPrinter(t, statusIdle)
	sb := newSandbox(t).usePrinter(fp).set("REPLICATOR_PRINTER_ID", "prt_real", "REPLICATOR_LOG_LEVEL", "debug")
	sb.writeSecrets(fmt.Sprintf(`operator:
  token: %s
artifact:
  clients:
    maker:
      token: %s
      permissions: [replicator:artifacts:create, replicator:artifacts:read, replicator:artifacts:delete]
      printers: [prt_real, unassigned]
    viewer:
      token: %s
      permissions: [replicator:artifacts:read]
      printers: [prt_real]
`, operatorToken, makerToken, viewerToken))
	d := startDaemon(t, sb)
	client := func(token string) *sandbox {
		return newSandbox(t).set("REPLICATOR_URL", d.url, "REPLICATOR_TOKEN", token)
	}
	operator, maker, viewer := client(operatorToken), client(makerToken), client(viewerToken)
	var quiet strings.Builder // the output of all commands but link
	run := func(sb *sandbox, code int, args ...string) result {
		t.Helper()
		r := sb.run(args...)
		r.wantExit(t, code)
		quiet.WriteString(r.stdout + r.stderr)
		return r
	}
	decode := func(r result, out proto.Message) {
		t.Helper()
		if err := protojson.Unmarshal([]byte(r.stdout), out); err != nil {
			t.Fatalf("%v in %s", err, r.stdout)
		}
	}

	gcode := strings.Repeat("G1 X1 ; a part\n", 200_000)
	dir := t.TempDir()
	in, out := filepath.Join(dir, "local.gcode"), filepath.Join(dir, "back.gcode")
	if err := os.WriteFile(in, []byte(gcode), 0o600); err != nil {
		t.Fatal(err)
	}
	var stored, got replicatorv1.ArtifactResponse
	decode(run(maker, 0, "artifacts", "upload", in, "--kind", "gcode", "--printer", "prt_real", "--name", "part.gcode", "--json"), &stored)
	a := stored.GetArtifact()
	id := a.GetArtifactId()
	if a.GetFilename() != "part.gcode" || a.GetPrinterId() != "prt_real" || a.GetSizeBytes() != int64(len(gcode)) || a.GetCreatedBy() != "client:maker" {
		t.Errorf("stored %v", a)
	}
	run(maker, 0, "artifacts", "upload", in, "--kind", "step")
	run(maker, 1, "artifacts", "upload", in, "--kind", "gcode", "--printer", "prt_other")
	run(viewer, 1, "artifacts", "upload", in, "--kind", "gcode")
	run(maker, 2, "artifacts", "upload", in)

	decode(run(viewer, 0, "artifacts", "get", id, "--json"), &got)
	if !proto.Equal(&got, &stored) {
		t.Errorf("get: %v, want %v", &got, &stored)
	}
	if l := lines(run(viewer, 0, "artifacts", "list").stdout); len(l) != 2 || !strings.HasPrefix(l[1], id) {
		t.Errorf("the viewer's list: %q", l)
	}
	first := lines(run(maker, 0, "artifacts", "list", "--page-size", "1").stdout)
	token, ok := strings.CutPrefix(first[len(first)-1], "next page: --page-token ")
	if !ok || len(first) != 3 {
		t.Fatalf("the first page: %q", first)
	}
	if l := lines(run(maker, 0, "artifacts", "list", "--page-size", "1", "--page-token", token).stdout); len(l) != 2 || !strings.HasPrefix(l[1], id) {
		t.Errorf("the second page: %q", l)
	}

	run(viewer, 0, "artifacts", "download", id, "-o", out).wantStdout(t, "saved    "+out+" (2.9 MB)")
	if b, err := os.ReadFile(out); err != nil || string(b) != gcode {
		t.Errorf("downloaded %d bytes, %v", len(b), err)
	}
	if r := viewer.run("artifacts", "download", id); r.code != 0 || r.stdout != gcode || r.stderr != "" {
		t.Errorf("to stdout: exit %d, %d bytes, %q", r.code, len(r.stdout), r.stderr)
	}

	link := viewer.run("artifacts", "link", id)
	link.wantExit(t, 0)
	path, ok := strings.CutPrefix(strings.TrimSpace(link.stdout), d.url)
	if r := d.get(path); !ok || r.body != gcode {
		t.Errorf("the link: HTTP %d, %d bytes", r.status, len(r.body))
	}
	run(viewer, 1, "artifacts", "link", id, "--disposition", "inline")

	if r := run(viewer, 0, "storage-usage"); !strings.Contains(r.stdout, "fort totals    withheld\n") || !strings.Contains(r.stdout, "visible live   2.9 MB\n") {
		t.Errorf("the viewer's usage:\n%s", r.stdout)
	}
	if r := run(operator, 0, "storage-usage"); !strings.Contains(r.stdout, "  live         5.7 MB\n") || !strings.Contains(r.stdout, "  backups      unknown\n") {
		t.Errorf("the operator's usage:\n%s", r.stdout)
	}
	var u commonv1.StorageUsage
	decode(run(operator, 0, "storage-usage", "--bucket-kind", "printer", "--json"), &u)
	if len(u.GetBuckets()) != 1 || u.GetBuckets()[0].GetId() != "prt_real" || u.GetFortTotals().LockedBackupBytes != nil {
		t.Errorf("usage: %v", &u)
	}

	run(viewer, 1, "artifacts", "delete", id)
	run(maker, 0, "artifacts", "delete", id).wantStdout(t, "deleted  "+id)
	run(maker, 1, "artifacts", "get", id)
	d.stopClean()
	run(maker, 2, "artifacts", "list")
	all := quiet.String() + d.stdoutText() + d.stderrText()
	for _, secret := range []string{operatorToken, makerToken, viewerToken, "signature=", strings.TrimSpace(link.stdout)} {
		if strings.Contains(all, secret) {
			t.Error("a token or a link is in the output or the log")
		}
	}
	fp.wantOnlyReads()
}
