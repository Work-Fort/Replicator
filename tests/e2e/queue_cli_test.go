//go:build linux

package e2e_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// TestQueueCommands: the binary adds, lists, reorders and cancels jobs on a
// daemon with tokens. No printer has a driver, so a pause and an emergency stop
// fail, and nothing reaches the printer.
func TestQueueCommands(t *testing.T) {
	t.Parallel()
	fp, web := newPrinter(t, statusIdle), newPrinterHTTP(t)
	sb := web.use(newSandbox(t).usePrinter(fp)).set("REPLICATOR_PRINTER_ID", "prt_real", "REPLICATOR_LOG_LEVEL", "debug")
	sb.set("REPLICATOR_ARTIFACT_DIR", filepath.Join(t.TempDir(), "artifacts"))
	sb.writeSecrets(fmt.Sprintf(`operator:
  token: %s
queue:
  clients:
    planner:
      token: %s
      permissions: [queue:read, queue:reorder, queue:control, queue:emergency_stop]
      printers: [prt_real]
    viewer:
      token: %s
      permissions: [queue:read]
      printers: [prt_real]
`, operatorToken, plannerToken, viewerToken))
	d := startDaemon(t, sb)
	awaitPrinter(d)
	client := func(token string) *sandbox {
		return newSandbox(t).set("REPLICATOR_URL", d.url, "REPLICATOR_TOKEN", token)
	}
	operator, planner, viewer := client(operatorToken), client(plannerToken), client(viewerToken)
	var output strings.Builder
	run := func(sb *sandbox, code int, args ...string) result {
		t.Helper()
		r := sb.run(append([]string{"queue"}, args...)...)
		r.wantExit(t, code)
		output.WriteString(r.stdout + r.stderr)
		return r
	}
	decode := func(r result, out proto.Message) {
		t.Helper()
		if err := protojson.Unmarshal([]byte(r.stdout), out); err != nil {
			t.Fatalf("%v in %s", err, r.stdout)
		}
	}
	run(viewer, 0, "list", "prt_real").wantStdout(t, "no print jobs")

	file := d.upload(operatorToken, "GCODE", "", "part.gcode", "G28\n", http.StatusCreated).GetArtifactId()
	enqueue := func(sb *sandbox, code int, more ...string) *replicatorv1.PrintJob {
		t.Helper()
		out := &replicatorv1.PrintJobResponse{}
		r := run(sb, code, append([]string{"enqueue", "prt_real", "--printable", file, "--bed-type", "Smooth Plate", "--json"}, more...)...)
		if code == 0 {
			decode(r, out)
		}
		return out.GetJob()
	}
	a, b := enqueue(operator, 0), enqueue(operator, 0, "--auto-refill=false", "--slot", "0=0:2", "--timelapse")
	if a.GetOptions().AutoRefill != nil || b.GetOptions().AutoRefill == nil || b.GetOptions().GetAutoRefill() || a.GetOptionsHash() == b.GetOptionsHash() ||
		len(b.GetOptions().GetSlotMap()) != 1 || b.GetOptions().GetSlotMap()[0].GetSlotId() != 2 || !b.GetOptions().GetTimelapse() {
		t.Errorf("added %v and %v", a, b)
	}
	enqueue(viewer, 1)
	enqueue(operator, 2, "--slot", "0=x")
	run(operator, 1, "enqueue", "prt_real", "--printable", file, "--bed-type", "Glass")

	var got replicatorv1.PrintJobResponse
	decode(run(viewer, 0, "get", b.GetJobId(), "--json"), &got)
	if !proto.Equal(got.GetJob(), b) {
		t.Errorf("get: %v, want %v", got.GetJob(), b)
	}
	order := func(want ...string) {
		t.Helper()
		var l replicatorv1.ListJobsResponse
		decode(run(viewer, 0, "list", "prt_real", "--json"), &l)
		var ids []string
		for _, j := range l.GetJobs() {
			ids = append(ids, j.GetJobId())
		}
		if !equal(ids, want) {
			t.Errorf("jobs %q, want %q", ids, want)
		}
	}
	order(a.GetJobId(), b.GetJobId())
	version := fmt.Sprint(b.GetQueueVersion())
	reorder := []string{"reorder", "prt_real", "--expected-version", version, b.GetJobId(), a.GetJobId()}
	run(viewer, 1, reorder...)
	run(planner, 0, reorder...)
	if r := run(planner, 1, reorder...); !strings.Contains(r.stderr, "(queue_changed)") {
		t.Errorf("an old version: %q", r.stderr)
	}
	run(planner, 2, "reorder", "prt_real", b.GetJobId())
	order(b.GetJobId(), a.GetJobId())

	if r := run(planner, 1, "pause", b.GetJobId()); !strings.Contains(r.stderr, "(job_state)") {
		t.Errorf("pause: %q", r.stderr)
	}
	if r := run(planner, 0, "cancel", b.GetJobId()); !strings.Contains(r.stdout, "status    cancelled\n") {
		t.Errorf("cancel: %q", r.stdout)
	}
	order(a.GetJobId(), b.GetJobId())
	if r := run(planner, 1, "emergency-stop", "prt_real"); r.stdout != "" || !strings.Contains(r.stderr, "the printer may still be moving") {
		t.Errorf("emergency stop: %q %q", r.stdout, r.stderr)
	}
	run(viewer, 1, "emergency-stop", "prt_real")
	run(planner, 1, "list", "prt_other")
	run(planner, 2, "resume", a.GetJobId())

	d.stopClean()
	run(planner, 2, "list", "prt_real")
	all := output.String() + d.stdoutText() + d.stderrText()
	for _, secret := range []string{operatorToken, plannerToken, viewerToken} {
		if strings.Contains(all, secret) {
			t.Error("a token is in the output or the log")
		}
	}
	fp.wantOnlyReads()
	web.wantNoWrites(t)
}
