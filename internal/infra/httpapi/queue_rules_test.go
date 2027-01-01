package httpapi

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
	"github.com/Work-Fort/Replicator/internal/service"
)

const (
	stPrinting = "JOB_STATUS_PRINTING"
	stPaused   = "JOB_STATUS_PAUSED"
	stUnknown  = "JOB_STATUS_DISPATCH_UNKNOWN"
)

func (r *queueRig) stop(status int) {
	r.t.Helper()
	r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/emergency-stop", nil), status, "")
}

func (r *queueRig) restart() {
	r.t.Helper()
	r.kill()
	r.boot()
	r.connect()
}

func (r *queueRig) add(id string) string {
	r.t.Helper()
	a := r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/jobs", flat{"printable_artifact_id": id, "options": flat{"bed_type": "Smooth Plate"}})
	r.want(a, 201, "")
	return parseAs(r.t, a, &replicatorv1.PrintJobResponse{}).Job.JobId
}

// A field that the printer left out reads as 0, and one from before a
// reconnect may still be there: neither makes a printer ready.
func TestQueueNeedsReportedState(t *testing.T) {
	t.Parallel()
	r := ready(t)
	post := func() answer { return r.call("kim", http.MethodPost, "/v1/jobs/"+qJob+"/confirmation-challenge", nil) }
	for _, omit := range []string{"status", "sub_status"} {
		o := reports["idle"]
		o.Omit = []string{omit}
		r.observe(o)
		r.want(post(), 409, "printer_not_ready")
	}
	stale := reports["idle"].Status()
	stale.MachineStatus.SubStatus = domain.SubCompleted // merged from before, and not what is reported
	r.queue.ObserveFrom(qPrinter, r.link, stale)
	r.want(post(), 409, "printer_not_ready")

	r.observe(reports["idle"])
	r.drop()
	r.want(post(), 409, "printer_not_ready")
	r.connect()
	r.want(post(), 409, "printer_not_ready") // nothing of this connection yet
	r.queue.ObserveFrom(qPrinter, r.link-1, reports["idle"].Status())
	r.want(post(), 409, "printer_not_ready")
	r.observe(reports["idle"])
	if ch := r.challenge(qJob); ch.ConnectionGeneration != 43 {
		t.Errorf("connection %d, want 43", ch.ConnectionGeneration)
	}
}

// A pause (2502) that is not proven to have been asked for is not resumed.
func TestQueueResumeNeedsKnownCause(t *testing.T) {
	t.Parallel()
	r := running(t)
	o := report(t, "paused", "", qUUID, "bracket.gcode")
	o.Cause = domain.PauseCauseUnknown
	r.observe(o)
	r.wantStatus(qJob, stPaused)
	if p := r.get(qJob).Pause; p != nil {
		t.Errorf("a pause to resume is offered: %v", p)
	}
	r.want(r.control("kim", "resume", flat{"expected_pause_generation": "1", "expected_connection_generation": "42"}), 409, "printer_not_ready")
	if n := r.machine.Count("resume"); n != 0 {
		t.Errorf("%d resumes sent", n)
	}
}

// The stop goes out while the database is blocked, and the process ends before
// anything of it is stored: nothing from before works afterwards.
func TestQueueStopThenCrashBeforeStored(t *testing.T) {
	t.Parallel()
	t.Run("start under way", func(t *testing.T) {
		t.Parallel()
		r := ready(t)
		body := confirmBody(r.challenge(qJob))
		arrived, goOn := r.gate("start")
		r.want(r.control("kim", "confirm-start", body), 200, "")
		r.reachStart(arrived, reports["idle"])
		unblock := r.blockDatabase()
		begin := time.Now()
		r.stop(204)
		if took := time.Since(begin); took > time.Second {
			t.Errorf("the stop took %v with the database blocked", took)
		}
		var stored string
		if err := r.store.Ping(t.Context()); err != nil {
			t.Fatal(err)
		}
		go r.kill()
		r.within("the end", r.stopped)
		goOn()
		r.kill()
		unblock()
		if err := r.db.QueryRowContext(t.Context(), `SELECT status FROM print_jobs`).Scan(&stored); err != nil || stored != string(domain.JobDispatching) {
			t.Fatalf("stored status %q (%v): the stop was stored", stored, err)
		}
		if n := strings.Count(r.auditText(), "|emergency_stop"); n != 0 {
			t.Fatalf("%d stops in the audit log", n)
		}

		r.boot()
		r.wantStatus(qJob, stUnknown)
		r.connect()
		r.observe(reports["idle"])
		r.want(r.control("kim", "confirm-start", body), 409, "dispatch_unknown")
		r.wantStatus(qJob, stUnknown)
		r.want(r.control("kim", "reconcile-dispatch", flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"}), 200, "")
		next := r.add(qGCode)
		if ch := r.challenge(next); ch.ConnectionGeneration != 43 {
			t.Errorf("connection %d after the restart, want 43", ch.ConnectionGeneration)
		}
		if n := r.machine.Count("start") + r.machine.Count("resume"); n != 0 || r.machine.Count("emergency_stop") != 1 {
			t.Errorf("commands %v", r.machine.Sent())
		}
	})
	t.Run("challenge", func(t *testing.T) {
		t.Parallel()
		r := ready(t)
		body := confirmBody(r.challenge(qJob))
		unblock := r.blockDatabase()
		r.stop(204)
		r.kill()
		unblock()
		r.boot()
		r.connect()
		r.observe(reports["idle"])
		r.want(r.control("kim", "confirm-start", body), 409, "confirmation_invalid")
		body["expected_connection_generation"] = "43"
		r.want(r.control("kim", "confirm-start", body), 409, "confirmation_invalid")
		if !slices.Equal(r.machine.Sent(), []string{"emergency_stop"}) {
			t.Errorf("commands %v", r.machine.Sent())
		}
	})
	t.Run("pause", func(t *testing.T) {
		t.Parallel()
		r := running(t)
		paused := report(t, "paused", "", qUUID, "bracket.gcode")
		r.observe(paused)
		r.settle()
		body := resumeBody(r.get(qJob).Pause)
		unblock := r.blockDatabase()
		r.stop(204)
		r.kill()
		unblock()
		r.boot()
		r.connect()
		r.want(r.control("kim", "resume", body), 409, "resume_stale")
		r.observe(paused)
		r.want(r.control("kim", "resume", body), 409, "resume_stale")
		body["expected_connection_generation"] = "43"
		r.want(r.control("kim", "resume", body), 409, "resume_stale")
		if r.machine.Count("resume") != 0 {
			t.Errorf("commands %v", r.machine.Sent())
		}
		// Only the pause as it is seen now can be resumed.
		r.want(r.control("kim", "resume", resumeBody(r.get(qJob).Pause)), 200, "")
	})
}

// Nothing the daemon's configuration can name is a person: with every
// permission, and as the operator, too. Nor is anything a request says.
func TestQueueTokensAreNoPersons(t *testing.T) {
	t.Parallel()
	const opToken, clientToken, readerToken, fileToken = "operator-0123456789-0123456789-0123", "client-0123456789-0123456789-012345", "reader-0123456789-0123456789-012345", "files-0123456789-0123456789-0123456"
	access, err := service.NewAccessControl(opToken, []service.StatusReader{{Name: "r", Token: readerToken, Printers: []string{qPrinter}}},
		service.ArtifactClient{Name: "f", Token: fileToken, Permissions: []string{domain.PermArtifactsRead}, Printers: []string{qPrinter}})
	if err != nil {
		t.Fatal(err)
	}
	if err := access.AddQueueClients(service.QueueClient{Name: "c", Token: clientToken, Permissions: domain.QueuePermissions, Printers: []string{qPrinter}}); err != nil {
		t.Fatal(err)
	}
	open, err := service.NewAccessControl("", nil) // no token configured: everyone who reaches it is the operator
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, token string
		access      *service.AccessControl
		status      int
	}{
		{"operator", opToken, access, 403},
		{"queue client", clientToken, access, 403},
		{"no token needed", "", open, 403},
		{"status reader", readerToken, access, 404},
		{"artifact client", fileToken, access, 404},
		{"unknown token", "nobody", access, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := ready(t)
			body := confirmBody(r.challenge(qJob))
			// The real access control in place of the test's, on the same queue.
			q := service.NewQueueService(service.QueueConfig{
				Store: r.store, Auth: tc.access, Artifacts: r.files, Records: r.files, Objects: r.files,
				NewJobID: func() string { return "pjob_x" }, NewAttemptID: func() string { return "attempt_x" }, Now: r.clock,
			})
			if err := q.Register(t.Context(), domain.PrinterInfo{ID: qPrinter, DisplayName: "Test", Driver: domain.DriverFake}, r.machine); err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			Register(mux, Config{Version: "v-test", Feed: service.NewStatusFeed(), Queue: q})
			h := WithAccess(tc.access, mux)
			r.srv.Config.Handler = WithMiddleware(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				for _, k := range []string{"X-Actor-Type", "X-Human", "X-Forwarded-User", "X-Interactive-Human"} {
					req.Header.Set(k, "HUMAN")
				}
				h.ServeHTTP(w, req)
			}))
			for path, in := range map[string]any{
				"confirmation-challenge": nil, "confirm-start": body,
				"resume":             flat{"expected_pause_generation": "1", "expected_connection_generation": "42"},
				"reconcile-dispatch": flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"},
			} {
				if a := r.call(tc.token, http.MethodPost, "/v1/jobs/"+qJob+"/"+path+"?human=true&direct_human_session=true", in); a.status != tc.status {
					t.Errorf("%s: %d, want %d", path, a.status, tc.status)
				}
			}
			if len(r.machine.Sent()) != 0 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

// The other callers get to the queue only, as far as they may.
func TestQueueRoutesOpenNothingElse(t *testing.T) {
	t.Parallel()
	r := ready(t)
	r.access.set("agent", newWho("agent", qIssuer, "agent-7", map[string][]string{qPrinter: domain.QueuePermissions}))
	for path, want := range map[string]int{
		"/v1/status": 403, "/v1/files": 403, "/v1/spools": 403, "/v1/jobs": 403, "/v1/jobs/": 403,
		"/v1/jobs/" + qJob + "/pause": 403, "/v1/printers/" + qPrinter + "/queue": 403, "/v1/jobs/" + qJob: 200,
	} {
		if a := r.callAny("agent", http.MethodGet, path); a != want {
			t.Errorf("GET %s: %d, want %d", path, a, want)
		}
	}
	for _, path := range []string{"/v1/start", "/v1/jobs/" + qJob, "/v1/jobs/" + qJob + "/start", "/v1/jobs/" + qJob + "/pause/", "/v1/jobs/../jobs/" + qJob + "/pause", "/v1/printers/" + qPrinter + "/start", "/v1/printers/" + qPrinter + "/jobs/start"} {
		for _, as := range []string{"agent", "kim"} {
			if a := r.callAny(as, http.MethodPost, path); a != 403 && a != 307 && a != 404 {
				t.Errorf("POST %s as %s: %d", path, as, a)
			}
		}
	}
	if len(r.machine.Sent()) != 0 {
		t.Errorf("commands %v", r.machine.Sent())
	}
}

func (r *queueRig) callAny(as, method, path string) int {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.srv.URL+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+as)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// The same file printed twice is two jobs with two attempts, and what the
// printer says of the first ends only the first.
func TestQueueSameNameReprint(t *testing.T) {
	t.Parallel()
	r := running(t)
	next := r.add(qGCode)
	r.observe(report(t, "completed", "", qUUID, "bracket.gcode"))
	r.wantStatus(qJob, "JOB_STATUS_COMPLETED")
	r.observe(reports["idle"])
	r.settle()
	r.start(next, 2)
	r.machine.Reply(domain.StartReply{Lost: true})
	r.within("the fence", func() bool { return r.get(next).Status.String() == stUnknown })
	for _, state := range []string{"printing", "completed", "error"} { // the first print once more, under the same name
		r.observe(report(t, state, "", qUUID, "bracket.gcode"))
		r.wantStatus(next, stUnknown)
	}
	// Its identifier is that of another job, also where this one has none yet.
	r.observe(report(t, "printing", "", qUUID, "bracket.gcode"))
	r.want(r.call("kim", http.MethodPost, "/v1/jobs/"+next+"/reconcile-dispatch", flat{
		"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_RUNNING_ON_PRINTER", "observed_printer_job_uuid": qUUID,
	}), 409, "attempt_mismatch")
	r.observe(report(t, "printing", "attempt_02", qOther, "bracket.gcode"))
	r.wantStatus(next, stPrinting)
	r.wantStatus(qJob, "JOB_STATUS_COMPLETED")
}

// A print that nobody started from here keeps the queue waiting, and is not
// paused, cancelled or taken for a job.
func TestQueueUnrelatedPrint(t *testing.T) {
	t.Parallel()
	r := ready(t)
	r.observe(report(t, "printing", "", qOther, "other.gcode"))
	r.want(r.control("kim", "confirmation-challenge", nil), 409, "printer_not_ready")
	r.want(r.control("kim", "pause", nil), 409, "job_state")
	r.wantStatus(qJob, "JOB_STATUS_QUEUED")
	r.want(r.control("kim", "cancel", nil), 200, "")
	if len(r.machine.Sent()) != 0 {
		t.Errorf("commands %v", r.machine.Sent())
	}
}

// An idle printer after a lost reply proves nothing: no second start, by
// itself or on request.
func TestQueueIdleAfterLostReply(t *testing.T) {
	t.Parallel()
	r := ready(t)
	next := r.add(qGCode)
	r.start(qJob, 1)
	r.machine.Reply(domain.StartReply{Lost: true})
	r.within("the fence", func() bool { return r.get(qJob).Status.String() == stUnknown })
	for range 3 {
		r.observe(reports["idle"])
		r.setClock(r.clock().Add(10 * time.Second))
		r.wantStatus(qJob, stUnknown)
	}
	r.want(r.control("kim", "confirmation-challenge", nil), 409, "dispatch_unknown")
	r.want(r.call("kim", http.MethodPost, "/v1/jobs/"+next+"/confirmation-challenge", nil), 409, "dispatch_unknown")
	r.want(r.control("kim", "cancel", nil), 409, "dispatch_unknown")
	if n := r.machine.Count("start"); n != 1 {
		t.Errorf("%d starts", n)
	}
}

// An identifier that names another print vetoes the one that matches, in both
// directions, whatever the call.
func TestQueueIdentifierConflicts(t *testing.T) {
	t.Parallel()
	for name, ids := range map[string][2]string{"other attempt": {"attempt_00", qUUID}, "other UUID": {qAttempt, qOther}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := running(t)
			r.observe(report(t, "printing", ids[0], ids[1], "bracket.gcode"))
			r.want(r.control("kim", "pause", nil), 409, "attempt_mismatch")
			r.want(r.control("kim", "cancel", nil), 409, "attempt_mismatch")
			for _, state := range []string{"completed", "error", "paused", "stopped"} {
				r.observe(report(t, state, ids[0], ids[1], "bracket.gcode"))
				r.wantStatus(qJob, stPrinting)
			}
			if slices.ContainsFunc(r.machine.Sent(), func(c string) bool { return c == "pause" || c == "cancel" }) {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

// A print that only a person's word ties to its job is followed on this
// connection, and unknown again once that or the process ends. It cannot be
// controlled.
func TestQueueReconciledWithoutID(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(r *queueRig){
		"link drop": func(r *queueRig) { r.drop() },
		"restart":   func(r *queueRig) { r.restart() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ready(t)
			r.start(qJob, 1)
			r.machine.Reply(domain.StartReply{Lost: true})
			r.within("the fence", func() bool { return r.get(qJob).Status.String() == stUnknown })
			r.observe(report(t, "printing", "", "", "bracket.gcode"))
			r.want(r.control("kim", "reconcile-dispatch", flat{"printer_id": qPrinter, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_RUNNING_ON_PRINTER"}), 200, "")
			r.want(r.control("kim", "pause", nil), 409, "attempt_mismatch")
			r.observe(report(t, "paused", "", "", "bracket.gcode"))
			r.wantStatus(qJob, stPaused)
			if p := r.get(qJob).Pause; p != nil {
				t.Errorf("a pause to resume is offered: %v", p)
			}
			end(r)
			r.wantStatus(qJob, stUnknown)
			if r.get(qJob).DispatchFenceReason == "" {
				t.Error("no reason for the fence")
			}
		})
	}
}

// Nothing goes to the printer after a stop or a reconnect during the upload,
// and the printer never gets a half-sent start later.
func TestQueueUploadInterrupted(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		do   func(r *queueRig)
		want string
	}{
		"stop":                  {func(r *queueRig) { r.stop(204) }, stUnknown},
		"stop that is not sent": {func(r *queueRig) { r.machine.FailStops(errStop); r.stop(503) }, stUnknown},
		"reconnect":             {func(r *queueRig) { r.drop(); r.connect() }, "JOB_STATUS_QUEUED"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ready(t)
			release := r.machine.BlockUploads()
			body := confirmBody(r.challenge(qJob))
			r.want(r.control("kim", "confirm-start", body), 200, "")
			r.await("upload", 1)
			tc.do(r)
			r.observe(reports["idle"])
			release()
			r.within(tc.want, func() bool { r.observe(reports["idle"]); r.settle(); return r.get(qJob).Status.String() == tc.want })
			if a := r.control("kim", "confirm-start", body); a.status != 409 {
				t.Errorf("the same confirmation again: %d", a.status)
			}
			time.Sleep(5 * time.Millisecond)
			if r.machine.Count("start") != 0 || r.machine.Count("auto_refill") != 0 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

// Of requests that come at the same time one gets through, once.
func TestQueueConcurrentRequests(t *testing.T) {
	t.Parallel()
	at := func(r *queueRig, call string, body any) map[string]int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		got := map[string]int{}
		for range 12 {
			wg.Go(func() {
				a := r.control("kim", call, body)
				mu.Lock()
				defer mu.Unlock()
				if a.status == 200 {
					a.code = "ok"
				}
				got[a.code]++
			})
		}
		wg.Wait()
		return got
	}
	t.Run("confirm", func(t *testing.T) {
		t.Parallel()
		r := ready(t)
		if got := at(r, "confirm-start", confirmBody(r.challenge(qJob))); got["ok"] != 1 || got["job_state"] != 11 {
			t.Errorf("answers %v", got)
		}
		r.within("start", func() bool { r.observe(reports["idle"]); return r.machine.Count("start") > 0 })
		time.Sleep(5 * time.Millisecond)
		if r.machine.Count("start") != 1 || r.machine.Count("upload") != 1 {
			t.Errorf("commands %v", r.machine.Sent())
		}
	})
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		r := running(t)
		r.observe(report(t, "paused", "", qUUID, "bracket.gcode"))
		r.settle()
		if got := at(r, "resume", resumeBody(r.get(qJob).Pause)); got["ok"] != 1 || got["resume_stale"] != 11 {
			t.Errorf("answers %v", got)
		}
		if r.machine.Count("resume") != 1 {
			t.Errorf("commands %v", r.machine.Sent())
		}
	})
}

// The token is only in the answer: not in the database, the audit log or the
// log. Every step has an entry with who made it.
func TestQueueTokenStaysSecret(t *testing.T) {
	t.Parallel()
	r := running(t)
	r.want(r.control("kim", "confirm-start", flat{"confirmation_token": qToken, "bogus": qToken}), 400, "")
	r.settle()
	audit := r.auditText()
	var stored int
	if err := r.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM confirmation_challenges WHERE token_sha256 = ?`, domain.SHA256Hex([]byte(qToken))).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("%d digests (%v)", stored, err)
	}
	for what, s := range map[string]string{"the audit log": audit, "the log": r.log.String()} {
		if strings.Contains(s, strings.TrimPrefix(qToken, "cft_")) {
			t.Errorf("the token is in %s", what)
		}
	}
	for _, want := range []string{
		"print_job|" + qJob + "|queued|awaiting_confirmation|confirmation_challenge|" + qIssuer + "|usr_kim|human|",
		"print_job|" + qJob + "|awaiting_confirmation|dispatching|confirm_start|" + qIssuer + "|usr_kim|human|",
		"print_job|" + qJob + "|dispatching|printing|start_accepted||replicator|",
		`"result":"refused"`,
	} {
		if !strings.Contains(audit, want) {
			t.Errorf("no %q in the audit log:\n%s", want, audit)
		}
	}
}

// The options go to the printer as they were confirmed, in one start. A refused
// one is not tried again with others.
func TestQueueRefusedStartIsNotRepeated(t *testing.T) {
	t.Parallel()
	r := ready(t)
	r.start(qJob, 1)
	r.machine.Reply(domain.StartReply{})
	r.within("failed", func() bool { return r.get(qJob).Status == replicatorv1.JobStatus_JOB_STATUS_FAILED })
	for range 3 {
		r.observe(reports["idle"])
		r.settle()
	}
	if starts := r.machine.Starts(); len(starts) != 1 || starts[0].Options.BedLevelForce {
		t.Errorf("starts %+v", starts)
	}
}

// A paused print waits for a person, whatever filament there is: nothing else
// resumes it.
func TestQueueNothingResumesByItself(t *testing.T) {
	t.Parallel()
	r := running(t)
	for _, state := range []string{"paused", "interrupted", "paused"} {
		r.observe(report(t, state, "", qUUID, "bracket.gcode"))
		r.settle()
	}
	o := report(t, "paused", "", qUUID, "bracket.gcode")
	o.Exceptions = []int{1210}
	r.observe(o)
	r.settle()
	if n := r.machine.Count("resume") + r.machine.Count("auto_refill") - 1; n != 0 { // one setting came with the start
		t.Errorf("commands %v", r.machine.Sent())
	}
}

// Another file under the same ID, or changed bytes, never get to the printer.
func TestQueueFileChangedSinceConfirmation(t *testing.T) {
	t.Parallel()
	r := ready(t)
	body := confirmBody(r.challenge(qJob))
	r.files.bytes = "tesu"
	r.want(r.control("kim", "confirm-start", body), 200, "")
	r.within("queued again", func() bool { return r.get(qJob).Status == replicatorv1.JobStatus_JOB_STATUS_QUEUED })
	if len(r.machine.Sent()) != 0 {
		t.Errorf("commands %v", r.machine.Sent())
	}
}

// The queue takes a driver only for the kinds of printer it knows how to move.
// (Whether the live CC2 gets one is the daemon's actuation.enable, which is off
// by default: see cmd/daemon/actuation_test.go.)
func TestQueueRefusesADriverForAnUnknownKind(t *testing.T) {
	t.Parallel()
	r := newQueueRig(t)
	if err := r.queue.Register(t.Context(), domain.PrinterInfo{ID: "prt_other", DisplayName: "Other"}, fakeprinter.NewMachine()); err == nil {
		t.Error("the queue took a driver for a printer of no known kind")
	}
}

// A printer that accepted a start may show for a moment that it is idle. Only
// if it goes on doing so is it unknown what became of the print.
func TestQueueIdleRightAfterTheStart(t *testing.T) {
	t.Parallel()
	r := ready(t)
	r.start(qJob, 1)
	r.machine.Reply(domain.StartReply{Accepted: true, PrinterJobUUID: qUUID})
	r.within("printing", func() bool { return r.get(qJob).Status.String() == stPrinting })
	for range 2 {
		r.observe(reports["idle"])
		r.wantStatus(qJob, stPrinting)
	}
	r.setClock(r.clock().Add(31 * time.Second))
	r.observe(reports["idle"])
	r.wantStatus(qJob, stUnknown)
}

// A print that was over when the daemon came back, or the connection did, is
// not taken for one that still runs or that was completed.
func TestQueueIdleAfterAnAbsence(t *testing.T) {
	t.Parallel()
	for name, away := range map[string]func(r *queueRig){
		"link drop": func(r *queueRig) { r.drop() },
		"restart":   func(r *queueRig) { r.restart() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := running(t)
			away(r)
			r.wantStatus(qJob, stPrinting)
			r.connect()
			r.observe(reports["idle"])
			r.wantStatus(qJob, stUnknown)
			if why := r.get(qJob).DispatchFenceReason; why != "printer_idle_without_job_id" {
				t.Errorf("the reason is %q", why)
			}
		})
	}
}

// Nor is one that the printer still names while it stands still.
func TestQueueIdleWithTheJobsID(t *testing.T) {
	t.Parallel()
	r := running(t)
	r.observe(report(t, "idle", "", qUUID, "bracket.gcode"))
	r.wantStatus(qJob, stUnknown)
	if why := r.get(qJob).DispatchFenceReason; why != "printer_idle" {
		t.Errorf("the reason is %q", why)
	}
}
