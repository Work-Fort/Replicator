package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
)

const plannerToken = "e2e-planner-0123456789-0123456789-0"

// awaitPrinter waits until a daemon that wants a token has its printer.
func awaitPrinter(d *daemon) {
	d.t.Helper()
	for end := time.Now().Add(eventTimeout); ; time.Sleep(20 * time.Millisecond) {
		var r apiReading
		if err := json.Unmarshal([]byte(d.get("/v1/status", "Authorization", "Bearer "+operatorToken).body), &r); err == nil && r.Link.Connected && r.Status != nil {
			return
		}
		if time.Now().After(end) {
			d.t.Fatal("the daemon has no printer connection")
		}
	}
}

// TestPrintQueue: jobs can be added and cancelled, and survive a restart. What
// only a person may do is denied to every token, with every permission. No
// printer is ready, and nothing of it all reaches the printer.
func TestPrintQueue(t *testing.T) {
	t.Parallel()
	fp, web := newPrinter(t, statusIdle), newPrinterHTTP(t)
	sb := web.use(newSandbox(t).usePrinter(fp)).set("REPLICATOR_PRINTER_ID", "prt_real", "REPLICATOR_FAKE_PRINTERS", "prt_a", "REPLICATOR_LOG_LEVEL", "debug")
	sb.writeSecrets(fmt.Sprintf(`operator:
  token: %s
queue:
  clients:
    planner:
      token: %s
      permissions: [queue:read, queue:enqueue, queue:reorder, queue:control, queue:confirm_start, queue:reconcile, queue:emergency_stop]
      printers: [prt_real, prt_a]
`, operatorToken, plannerToken))
	d := startDaemon(t, sb)
	awaitPrinter(d)
	file := d.upload(operatorToken, "GCODE", "", "part.gcode", "G28\n", http.StatusCreated)
	body := fmt.Sprintf(`{"printable_artifact_id":%q,"options":{"bed_type":"Smooth Plate"}}`, file.GetArtifactId())
	const js = "application/json"
	var jobs []*replicatorv1.PrintJob
	for _, id := range []string{"prt_real", "prt_a"} {
		out := &replicatorv1.PrintJobResponse{}
		d.sendAs(operatorToken, http.MethodPost, "/v1/printers/"+id+"/jobs", js, body, http.StatusCreated, out)
		job := out.GetJob()
		jobs = append(jobs, job)
		if job.GetPrintableSha256() != file.GetSha256() || job.GetStatus() != replicatorv1.JobStatus_JOB_STATUS_QUEUED {
			t.Errorf("job %v of file %v", job, file)
		}
		// A queue client cannot read the file, so it cannot add it.
		d.sendAs(plannerToken, http.MethodPost, "/v1/printers/"+id+"/jobs", js, body, http.StatusNotFound, nil)
		for _, token := range []string{operatorToken, plannerToken} {
			for _, call := range []string{"confirmation-challenge", "confirm-start", "reconcile-dispatch", "resume"} {
				d.sendAs(token, http.MethodPost, "/v1/jobs/"+job.GetJobId()+"/"+call, js, `{}`, http.StatusForbidden, nil)
			}
			d.sendAs(token, http.MethodPost, "/v1/jobs/"+job.GetJobId()+"/pause", js, `{}`, http.StatusConflict, nil)
			d.sendAs(token, http.MethodPost, "/v1/printers/"+id+"/emergency-stop", js, `{}`, http.StatusServiceUnavailable, nil)
		}
		d.sendAs("nobody", http.MethodGet, "/v1/jobs/"+job.GetJobId(), "", "", http.StatusUnauthorized, nil)
	}
	d.sendAs(plannerToken, http.MethodGet, "/v1/printers/prt_real/status", "", "", http.StatusNotFound, nil)
	d.stopClean()

	d = startDaemon(t, sb)
	awaitPrinter(d)
	for _, job := range jobs {
		out := &replicatorv1.PrintJobResponse{}
		d.sendAs(plannerToken, http.MethodGet, "/v1/jobs/"+job.GetJobId(), "", "", http.StatusOK, out)
		if out.GetJob().GetStatus() != replicatorv1.JobStatus_JOB_STATUS_QUEUED {
			t.Errorf("after a restart: %v", out)
		}
		d.sendAs(plannerToken, http.MethodPost, "/v1/jobs/"+job.GetJobId()+"/cancel", js, "", http.StatusOK, out)
		if out.GetJob().GetStatus() != replicatorv1.JobStatus_JOB_STATUS_CANCELLED {
			t.Errorf("cancelled: %v", out)
		}
	}
	d.stopClean()
	fp.wantOnlyReads()
	web.wantNoWrites(t)
}
