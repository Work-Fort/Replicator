package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/artifactfs/linktest"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
	"github.com/Work-Fort/Replicator/internal/service"
)

// The contract vectors, against the real HTTP layer, service and store and a
// fake printer.

type flat = map[string]any

type queueCase struct {
	ID     string
	Set    flat
	Remove []string
	Status int
	Code   string
	Writes bool `json:"printer_write"`
}

type queueStep struct {
	Type, Code   string
	JobStatus    string `json:"job_status"`
	Status       int
	DriverState  string `json:"driver_state"`
	Passed, Sent bool
	Deliverable  bool
	FileName     string `json:"file_name"`
	AttemptID    string `json:"attempt_id"`
	UUID         string `json:"printer_job_uuid"`
	CallerKind   string `json:"caller_kind"`
	MayReconcile bool   `json:"may_reconcile"`
	Outcome      string
	ObservedUUID *string `json:"observed_printer_job_uuid"`
}

type queueVectors struct {
	Jobs, Lists, Challenges []struct {
		ID        string
		Body      json.RawMessage
		BinaryHex string `json:"binary_hex"`
	}
	Statuses []struct {
		Status  int32
		MayRun  bool `json:"may_run"`
		Fences  bool
		InQueue bool `json:"in_queue"`
	}
	PageSizes []struct {
		PageSize int `json:"page_size"`
		Limit    *int
	} `json:"page_sizes"`
	PageTokens []struct {
		ID       string
		IssuedTo *struct {
			Caller    string
			PrinterID string `json:"printer_id"`
		} `json:"issued_to"`
		SentBy struct {
			Caller    string
			PrinterID string `json:"printer_id"`
		} `json:"sent_by"`
		Status int
	} `json:"page_tokens"`
	Access struct {
		Callers map[string]struct {
			Kind   string
			Grants map[string][]string
		}
		Calls []struct {
			Caller, Call string
			PrinterID    string `json:"printer_id"`
			Status       int
		}
		Jobs []struct {
			JobID     string `json:"job_id"`
			Position  int
			UpdatedAt time.Time `json:"updated_at"`
			PrinterID string    `json:"printer_id"`
		}
		Lists []struct {
			Caller    string
			PrinterID string `json:"printer_id"`
			PageSize  int    `json:"page_size"`
			Pages     [][]string
		}
	}
	Enqueues []struct {
		ID        string
		PrinterID string `json:"path_printer_id"`
		Artifacts map[string]struct {
			Kind      string
			PrinterID string `json:"printer_id"`
		}
		Body   json.RawMessage
		Status int
	}
	Reorders []struct {
		ID      string
		Version int `json:"queue_version"`
		Waiting []string
		Fenced  bool
		Body    json.RawMessage
		Status  int
		Code    string
	}
	Confirmations struct {
		Base  flat
		Cases []queueCase
	}
	Dispatches []struct {
		ID         string
		StartsSent int `json:"starts_sent"`
		Steps      []queueStep
	}
	ReconcileRequests []struct {
		ID        string
		JobID     string `json:"path_job_id"`
		PrinterID string `json:"printer_id"`
		Body      json.RawMessage
		Status    int
	} `json:"reconcile_requests"`
	Controls []struct {
		Call, Code string
		JobStatus  string `json:"job_status"`
		Status     int
		Writes     bool `json:"printer_write"`
	}
	RunningControls struct {
		Base  flat
		Cases []queueCase
	} `json:"running_controls"`
	PathIDs []struct {
		Message string
		PathID  string `json:"path_id"`
		Body    json.RawMessage
		Status  int
	} `json:"path_ids"`
	EmergencyStops []struct {
		ID          string
		CallerKind  string `json:"caller_kind"`
		MayStop     bool   `json:"may_stop"`
		Link        string
		SendFails   bool   `json:"send_fails"`
		BlockedBy   string `json:"blocked_by"`
		JobStatus   string `json:"job_status"`
		Pending     string `json:"pending_write"`
		Status      int
		Sent        bool
		StatusAfter string `json:"job_status_after"`
		PendingSent bool   `json:"pending_write_sent"`
	} `json:"emergency_stops"`
	Fields map[string][]string
}

func loadQueueVectors(t *testing.T) *queueVectors {
	t.Helper()
	v := &queueVectors{}
	linktest.Load(t, "replicator_queue_v1.json", v)
	return v
}

// grantsOf turns the grants of the vectors into permissions.
func grantsOf(in map[string][]string) map[string][]string {
	names := map[string]string{
		"read": domain.PermQueueRead, "enqueue": domain.PermQueueEnqueue, "reorder": domain.PermQueueReorder, "control": domain.PermQueueControl,
		"confirm": domain.PermQueueConfirmStart, "reconcile": domain.PermQueueReconcile, "emergency_stop": domain.PermQueueEmergencyStop,
	}
	out := map[string][]string{}
	for printer, list := range in {
		for _, g := range list {
			out[printer] = append(out[printer], names[g])
		}
	}
	return out
}

func jobStatusOf(s string) domain.JobStatus {
	return domain.JobStatus(strings.ToLower(strings.TrimPrefix(s, "JOB_STATUS_")))
}

// applied returns the base of a vector with a case's changes.
func applied(t *testing.T, base flat, c queueCase) flat {
	t.Helper()
	b, _ := json.Marshal(base)
	var out flat
	_ = json.Unmarshal(b, &out)
	at := func(path string) (flat, string) {
		keys, m := strings.Split(path, "."), out
		for _, k := range keys[:len(keys)-1] {
			m = m[k].(flat)
		}
		return m, keys[len(keys)-1]
	}
	for _, path := range slices.Sorted(maps.Keys(c.Set)) {
		m, k := at(path)
		m[k] = c.Set[path]
	}
	for _, path := range c.Remove {
		m, k := at(path)
		delete(m, k)
	}
	return out
}

func text(m flat, key string) string { s, _ := m[key].(string); return s }
func count(m flat, key string) int   { f, _ := m[key].(float64); return int(f) }
func truth(m flat, key string) bool  { b, _ := m[key].(bool); return b }

// reportOf is the printer of a vector as the fake reports it.
func reportOf(t *testing.T, p flat) fakeprinter.Report {
	t.Helper()
	o := report(t, text(p, "driver_state"), text(p, "attempt_id"), text(p, "printer_job_uuid"), text(p, "file_name"))
	o.Fault = truth(p, "unresolved_fault")
	if cause := text(p, "pause_cause"); cause != "" {
		o.Cause = domain.PauseCause(cause)
	}
	for _, code := range p["exception_codes"].([]any) {
		o.Exceptions = append(o.Exceptions, int(code.(float64)))
	}
	return o
}

func TestQueueVectorMessages(t *testing.T) {
	v := loadQueueVectors(t)
	for _, c := range v.Jobs {
		in := &replicatorv1.PrintJobResponse{}
		if err := protojson.Unmarshal(c.Body, in); err != nil {
			t.Fatal(err)
		}
		j := in.Job
		view := &service.JobView{QueueVersion: j.QueueVersion, PrintJob: domain.PrintJob{
			ID: j.JobId, PrinterID: j.PrinterId, SourceArtifactID: j.GetSourceArtifactId(), PrintableArtifactID: j.PrintableArtifactId, PrintableSHA256: j.PrintableSha256,
			Options: *optionsFromProto(j.Options), OptionsHash: j.OptionsHash, CreatedBy: j.CreatedBy, CreatedAt: j.CreatedAt.AsTime(),
			JobState: domain.JobState{Status: jobStatusOf(j.Status.String()), Position: int(j.Position), FenceReason: j.DispatchFenceReason, UpdatedAt: j.UpdatedAt.AsTime()},
		}}
		if j.Pause != nil {
			view.Pause = &service.JobPause{PauseGeneration: j.Pause.PauseGeneration, ConnectionGeneration: j.Pause.ConnectionGeneration}
		}
		out := &replicatorv1.PrintJobResponse{Job: jobToProto(view)}
		b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(out)
		if hex.EncodeToString(b) != c.BinaryHex {
			t.Errorf("%s: %v, want %v", c.ID, out, in)
		}
	}
	for _, c := range v.Statuses {
		var s domain.JobStatus
		for k, p := range jobStatusToProto {
			if int32(p) == c.Status {
				s = k
			}
		}
		if s == "" {
			continue // no status this daemon can store
		}
		waits, ended := s.Waiting(), s.Ended()
		if c.MayRun != (!waits && !ended) || c.InQueue == ended || c.Fences != (s == domain.JobDispatchUnknown) {
			t.Errorf("status %s: %+v", s, c)
		}
	}
	for name, fields := range v.Fields {
		m := replicatorv1.File_workfort_replicator_v1_queue_proto.Messages().ByName(protoreflect.Name(name))
		for i, f := range fields {
			if m == nil || string(m.Fields().Get(i).Name()) != f {
				t.Errorf("message %s has no field %s", name, f)
			}
		}
	}
}

func TestQueueVectorEnqueues(t *testing.T) {
	kinds := map[string]domain.ArtifactKind{"ARTIFACT_KIND_GCODE": domain.ArtifactGCode, "ARTIFACT_KIND_MODEL_STL": domain.ArtifactModelSTL}
	r := newQueueRig(t)
	for _, c := range loadQueueVectors(t).Enqueues {
		r.files.files = map[string]*domain.Artifact{}
		for id, a := range c.Artifacts {
			r.files.files[id] = &domain.Artifact{ID: id, Kind: kinds[a.Kind], PrinterID: a.PrinterID, SHA256: qSHA, SizeBytes: 4}
		}
		a := r.call("kim", http.MethodPost, "/v1/printers/"+c.PrinterID+"/jobs", []byte(c.Body))
		if a.status != c.Status {
			t.Errorf("%s: %d, want %d: %s", c.ID, a.status, c.Status, a.body)
		}
		if a.status == http.StatusCreated {
			j := parseAs(t, a, &replicatorv1.PrintJobResponse{}).Job
			if j.Status != replicatorv1.JobStatus_JOB_STATUS_QUEUED || j.Position == 0 || j.PrintableSha256 != qSHA || j.CreatedBy != "usr_kim" || len(j.OptionsHash) != 64 {
				t.Errorf("%s: %v", c.ID, j)
			}
		}
	}
}

func TestQueueVectorReorders(t *testing.T) {
	for _, c := range loadQueueVectors(t).Reorders {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			r := newQueueRig(t)
			r.counters(c.Version, 0, 0)
			head := domain.JobPrinting
			if c.Fenced {
				head = domain.JobDispatchUnknown
			}
			r.job(qJob, head, 1)
			for i, id := range c.Waiting {
				r.job(id, domain.JobQueued, i+2)
			}
			a := r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/queue/reorder", []byte(c.Body))
			r.want(a, c.Status, c.Code)
			if c.Status == 200 {
				list := parseAs(t, a, &replicatorv1.ListJobsResponse{}).Jobs
				if len(list) != 3 || list[0].JobId != qJob || list[1].JobId != c.Waiting[1] || list[1].QueueVersion <= int64(c.Version) {
					t.Errorf("new order %v", list)
				}
			}
		})
	}
}

func TestQueueVectorConfirmations(t *testing.T) {
	v := loadQueueVectors(t).Confirmations
	for _, c := range v.Cases {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			want := applied(t, v.Base, c)
			r := ready(t)
			r.job(qJob2, domain.JobQueued, 2)
			if ch := r.challenge(qJob); ch.QueueVersion != 8 || ch.ConnectionGeneration != 42 || ch.ConfirmationToken != qToken || ch.OptionsHash != text(want["challenge"].(flat), "options_hash") {
				t.Fatalf("challenge %v", ch)
			}
			cur, now := want["current"].(flat), time.Time{}
			if err := now.UnmarshalText([]byte(text(want, "now"))); err != nil {
				t.Fatal(err)
			}

			// What happened since the challenge.
			switch state := text(want["challenge"].(flat), "state"); {
			case state == "used":
				r.exec(`UPDATE confirmation_challenges SET state = 'used'`)
			case state == "replaced":
				r.challenge(qJob)
			case state == "invalidated" && count(cur, "position") == 2:
				r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/queue/reorder", flat{"expected_queue_version": "8", "job_ids": []string{qJob2, qJob}}), 200, "")
			case strings.Contains(c.ID, "emergency stop"):
				r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/emergency-stop", nil), 204, "")
			case state == "invalidated":
				r.observe(reports["printing"])
				r.observe(reports["idle"])
			}
			if c.Set["current.queue_version"] != nil && c.Set["challenge.state"] == nil {
				r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/jobs", flat{"printable_artifact_id": qGCode, "options": flat{"bed_type": "Smooth Plate"}}), 201, "")
			}
			if count(cur, "connection_generation") == 43 {
				r.drop()
				r.connect()
			}
			r.settle()
			for _, column := range []string{"printable_sha256", "options_hash", "printer_id"} {
				if x := c.Set["current."+column]; x != nil {
					r.exec(`UPDATE print_jobs SET `+column+` = ? WHERE job_id = ?`, x, qJob)
				}
			}
			if truth(cur, "fenced") {
				r.exec(`UPDATE print_jobs SET position = position + 1`)
				r.job("pjob_fenced", domain.JobDispatchUnknown, 1)
			}
			if s := c.Set["current.job_status"]; s != nil && c.Set["challenge.state"] == nil {
				r.exec(`UPDATE print_jobs SET status = ?, position = ? WHERE job_id = ?`, string(jobStatusOf(s.(string))), count(cur, "position"), qJob)
			}

			// What the printer reports.
			p := cur["printer"].(flat)
			switch {
			case text(p, "link") == "LINK_PHASE_DOWN", text(p, "freshness") == "OBSERVATION_FRESHNESS_UNAVAILABLE":
				r.setClock(now)
				r.drop()
			case text(p, "freshness") == "OBSERVATION_FRESHNESS_STALE":
				r.observe(reportOf(t, p))
				r.setClock(now)
			case count(p, "observed_generation") < count(cur, "connection_generation"):
				r.setClock(now)
				r.queue.ObserveFrom(qPrinter, r.link-1, reportOf(t, p).Status()) // is dropped
			default:
				r.setClock(now)
				if s := text(p, "driver_state"); s == "completed" || s == "stopped" {
					// It was that way when the challenge was made.
					r.tokens = []string{qToken + "2"}
					r.observe(reportOf(t, p))
					body := confirmBody(r.challenge(qJob))
					maps.Copy(want["body"].(flat), flat{
						"confirmation_token": body["confirmation_token"], "expected_queue_version": body["expected_queue_version"],
					})
				} else {
					r.observe(reportOf(t, p))
				}
			}

			who := want["caller"].(flat)
			var perms []string
			if truth(who, "may_read") {
				perms = append(perms, domain.PermQueueRead)
			}
			if truth(who, "may_confirm") {
				perms = append(perms, domain.PermQueueConfirmStart)
			}
			r.access.set("caller", newWho(text(who, "kind"), text(who, "issuer"), text(who, "subject"), map[string][]string{qPrinter: perms, qPrinter2: perms}))
			if text(who, "subject") == "usr_kim" && text(who, "issuer") == qIssuer && text(who, "kind") == "interactive_human" {
				r.person(perms...) // the same person has the same grants
			}
			a := r.call("caller", http.MethodPost, "/v1/jobs/"+text(want, "path_job_id")+"/confirm-start", want["body"])
			r.want(a, c.Status, c.Code)
			if c.Status == 200 {
				if j := parseAs(t, a, &replicatorv1.ConfirmStartResponse{}).Job; j.Status != replicatorv1.JobStatus_JOB_STATUS_DISPATCHING {
					t.Errorf("job %v", j)
				}
				r.await("upload", 1)
			} else if n := len(r.machine.Sent()); n != 0 && !strings.Contains(c.ID, "emergency stop") {
				t.Errorf("a refused confirmation wrote to the printer: %v", r.machine.Sent())
			}
		})
	}
}

func TestQueueVectorDispatches(t *testing.T) {
	for _, c := range loadQueueVectors(t).Dispatches {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			r := ready(t)
			body := confirmBody(r.challenge(qJob))
			release := r.machine.BlockUploads()
			t.Cleanup(release)
			arrived, goOn := r.gate("start")
			confirmed, atGate := false, false
			for i, s := range c.Steps {
				step := fmt.Sprintf("step %d, %s", i+1, s.Type)
				switch s.Type {
				case "confirm":
					a := r.call("kim", http.MethodPost, "/v1/jobs/"+qJob+"/confirm-start", body)
					if a.status != s.Status || a.code != s.Code {
						t.Fatalf("%s: %d %q %s", step, a.status, a.code, a.body)
					}
					if !confirmed {
						r.await("upload", 1)
						confirmed = true
					}
				case "upload_done":
					// The last check follows the upload at once. Where it fails, there
					// is no moment between the two to look at, so they are one step.
					if next := c.Steps[i+1]; next.Passed || s.JobStatus != "JOB_STATUS_DISPATCHING" {
						release()
					}
				case "last_check":
					release()
					if s.Passed {
						r.reachStart(arrived, reports[s.DriverState])
						atGate = true
						break
					}
					r.observe(reports[s.DriverState])
				case "start":
					goOn()
					if s.Sent {
						r.await("start", 1)
					}
				case "accepted":
					r.machine.Reply(domain.StartReply{Accepted: true, PrinterJobUUID: s.UUID})
				case "refused":
					r.machine.Reply(domain.StartReply{})
				case "reply_lost":
					r.machine.Reply(domain.StartReply{Lost: true})
				case "restart":
					old := r.kill
					done := make(chan struct{})
					go func() { defer close(done); old() }()
					if atGate {
						// The old process is gone: what it waited for never comes.
						r.within("the end", func() bool { return r.stopped() })
						goOn()
					}
					<-done
					r.boot()
					r.connect()
				case "link_lost":
					r.drop()
				case "reconnected":
					r.connect()
				case "observe":
					o := report(t, s.DriverState, s.AttemptID, s.UUID, s.FileName)
					r.observe(o)
				case "emergency_stop":
					r.machine.FailStops(nil)
					if !s.Deliverable {
						r.machine.FailStops(errStop)
					}
					r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/emergency-stop", nil), s.Status, s.Code)
				case "reconcile":
					perms := []string{domain.PermQueueRead}
					if s.MayReconcile {
						perms = append(perms, domain.PermQueueReconcile)
					}
					r.access.set("finder", newWho(s.CallerKind, qIssuer, "usr_finder", map[string][]string{qPrinter: perms}))
					in := flat{"printer_id": qPrinter, "outcome": s.Outcome}
					if s.ObservedUUID != nil {
						in["observed_printer_job_uuid"] = *s.ObservedUUID
					}
					if a := r.call("finder", http.MethodPost, "/v1/jobs/"+qJob+"/reconcile-dispatch", in); a.status != s.Status || a.code != s.Code {
						t.Fatalf("%s: %d %q %s", step, a.status, a.code, a.body)
					}
				case "tail_job_added":
					r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/jobs", flat{"printable_artifact_id": qGCode, "options": flat{"bed_type": "Smooth Plate"}}), 201, "")
				default:
					t.Fatalf("%s: not known", step)
				}
				r.within(step+": "+s.JobStatus, func() bool { r.settle(); return r.get(qJob).Status.String() == s.JobStatus })
				time.Sleep(2 * time.Millisecond)
				r.wantStatus(qJob, s.JobStatus) // and it stays
				if fence := r.get(qJob).DispatchFenceReason; (fence != "") != (s.JobStatus == "JOB_STATUS_DISPATCH_UNKNOWN") {
					t.Errorf("%s: fence reason %q", step, fence)
				}
			}
			if n := r.machine.Count("start"); n != c.StartsSent {
				t.Errorf("%d starts, want %d", n, c.StartsSent)
			}
			for _, s := range r.machine.Starts() {
				if s.AttemptID != qAttempt || !reflect.DeepEqual(s.Options, qOptions) || string(r.machine.File(s.Filename)) != "test" {
					t.Errorf("start %+v", s)
				}
			}
			if r.machine.Count("resume") != 0 || r.machine.Count("upload") > 1 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

// control sends a control with the body it needs.
func (r *queueRig) control(as, call string, body any) answer {
	r.t.Helper()
	return r.call(as, http.MethodPost, "/v1/jobs/"+qJob+"/"+call, body)
}

// seeded is a rig whose job has a status, at a printer that shows it.
func seeded(t *testing.T, status string) *queueRig {
	t.Helper()
	r := newQueueRig(t)
	r.counters(7, 41, 2)
	s := jobStatusOf(status)
	switch {
	case s == domain.JobAwaitingConfirmation:
		r.job(qJob, domain.JobQueued, 1)
	case s.Ended():
		r.job(qJob, s, 0)
	case s != "":
		r.job(qJob, s, 1)
	}
	if !s.Waiting() {
		r.exec(`UPDATE print_jobs SET attempt_id = ?, printer_job_uuid = ?`, qAttempt, qUUID)
	}
	r.connect()
	switch s {
	case domain.JobPrinting:
		r.observe(report(t, "printing", "", qUUID, "bracket.gcode"))
	case domain.JobPaused:
		r.observe(report(t, "paused", "", qUUID, "bracket.gcode"))
	default:
		r.observe(reports["idle"])
	}
	r.settle()
	if s == domain.JobAwaitingConfirmation {
		r.challenge(qJob)
	}
	return r
}

func TestQueueVectorControls(t *testing.T) {
	for _, c := range loadQueueVectors(t).Controls {
		t.Run(c.Call+" "+c.JobStatus, func(t *testing.T) {
			t.Parallel()
			r := seeded(t, c.JobStatus)
			var body any
			if c.Call == "resume" {
				body = flat{"expected_pause_generation": "3", "expected_connection_generation": "42"}
			}
			r.want(r.control("kim", c.Call, body), c.Status, c.Code)
			if n := r.machine.Count(c.Call); (n == 1) != c.Writes || len(r.machine.Sent()) != n {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

func TestQueueVectorRunningControls(t *testing.T) {
	v := loadQueueVectors(t).RunningControls
	for _, c := range v.Cases {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			want := applied(t, v.Base, c)
			call, status := text(want, "call"), text(want, "job_status")
			p, pause := want["printer"].(flat), want["pause"].(flat)
			r := newQueueRig(t)
			r.counters(7, 41, 2)
			first := "paused"
			seed := domain.JobPaused
			if call == "pause" {
				first, seed = "printing", domain.JobPrinting
			}
			r.job(qJob, seed, 1)
			attempt := want["attempt"].(flat)
			stored := text(attempt, "printer_job_uuid")
			r.exec(`UPDATE print_jobs SET attempt_id = ?, printer_job_uuid = ?`, text(attempt, "attempt_id"), stored)
			r.connect()
			own := func(state string) fakeprinter.Report {
				if stored == "" {
					return report(t, state, qAttempt, "", "bracket.gcode")
				}
				return report(t, state, "", stored, "bracket.gcode")
			}
			r.observe(own(first))
			r.settle()
			if seed == domain.JobPaused {
				if got := r.get(qJob).Pause; got.GetPauseGeneration() != 3 || got.GetConnectionGeneration() != 42 {
					t.Fatalf("pause %v", got)
				}
			}
			switch {
			case truth(pause, "used_up"):
				r.want(r.control("kim", "resume", flat{"expected_pause_generation": "3", "expected_connection_generation": "42"}), 200, "")
			case count(want, "connection_generation") == 43:
				r.drop()
				r.connect()
				if count(pause, "connection_generation") == 43 {
					r.observe(own("paused"))
				}
			case count(pause, "pause_generation") == 4:
				r.observe(own("printing"))
				r.observe(own("paused"))
			}
			r.settle()
			if got := r.get(qJob).Pause; count(pause, "pause_generation") == 4 && got.GetPauseGeneration() != 4 {
				t.Fatalf("pause %v", got)
			}

			o := reportOf(t, p)
			switch {
			case count(want, "connection_generation") == 43: // as above
			case text(p, "link") == "LINK_PHASE_DOWN":
				r.drop()
			case text(p, "freshness") == "OBSERVATION_FRESHNESS_STALE":
				r.setClock(r.clock().Add(time.Hour))
			case count(p, "observed_generation") == 41:
				r.setClock(r.clock().Add(time.Hour))
				r.queue.ObserveFrom(qPrinter, r.link-1, o.Status())
			case call == "resume" && status == "JOB_STATUS_PRINTING":
				r.observe(own("printing"))
			default:
				r.observe(o)
			}
			r.settle()
			switch s := jobStatusOf(status); s {
			case domain.JobDispatchUnknown:
				r.exec(`UPDATE print_jobs SET status = 'dispatch_unknown', dispatch_fence_reason = 'reply_lost'`)
			case domain.JobQueued:
				r.exec(`UPDATE print_jobs SET status = 'queued'`)
			}
			var before []string
			for _, x := range want["before_write"].([]any) {
				before = append(before, x.(string))
			}
			r.onMotion(func(action string) {
				if action != "resume" {
					return
				}
				for _, x := range before {
					switch x {
					case "emergency_stop":
						r.want(r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/emergency-stop", nil), 204, "")
					case "link_lost":
						r.drop()
					case "pause_ended":
						r.observe(own("printing"))
					case "other_print":
						r.observe(report(t, "paused", "", qOther, "bracket.gcode"))
					case "fault":
						f := own("paused")
						f.Fault = true
						r.observe(f)
					default:
						t.Errorf("before_write %q", x)
					}
				}
			})

			who := want["caller"].(flat)
			var perms []string
			if truth(who, "may_read") {
				perms = append(perms, domain.PermQueueRead)
			}
			if truth(who, "may_control") {
				perms = append(perms, domain.PermQueueControl)
			}
			r.access.set("caller", newWho(text(who, "kind"), qIssuer, "usr_lee", map[string][]string{qPrinter: perms}))
			sent := r.machine.Count(call)
			r.want(r.control("caller", call, want["body"]), c.Status, c.Code)
			if n := r.machine.Count(call) - sent; (n == 1) != c.Writes || n > 1 {
				t.Errorf("%d commands sent: %v", n, r.machine.Sent())
			}
		})
	}
}

func TestQueueVectorReconcileRequests(t *testing.T) {
	for _, c := range loadQueueVectors(t).ReconcileRequests {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			r := seeded(t, "JOB_STATUS_DISPATCH_UNKNOWN")
			r.exec(`UPDATE print_jobs SET printer_job_uuid = ''`)
			r.observe(report(t, "printing", "", qUUID, "bracket.gcode"))
			a := r.call("kim", http.MethodPost, "/v1/jobs/"+c.JobID+"/reconcile-dispatch", []byte(c.Body))
			if a.status != c.Status {
				t.Errorf("%d, want %d: %s", a.status, c.Status, a.body)
			}
			if a.status == 200 && !strings.Contains(r.auditText(), "reconcile_dispatch|"+qIssuer+"|usr_kim|") {
				t.Errorf("audit log:\n%s", r.auditText())
			}
			if len(r.machine.Sent()) != 0 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

func TestQueueVectorPathIDs(t *testing.T) {
	for i, c := range loadQueueVectors(t).PathIDs {
		t.Run(fmt.Sprint(i, " ", c.Message), func(t *testing.T) {
			t.Parallel()
			status, path := "JOB_STATUS_PAUSED", "/v1/jobs/"+c.PathID+"/"
			switch c.Message {
			case "CreateConfirmationChallengeRequest":
				status, path = "JOB_STATUS_QUEUED", path+"confirmation-challenge"
			case "JobControlRequest":
				path += "cancel"
			case "ResumeJobRequest":
				path += "resume"
			case "EmergencyStopRequest":
				path = "/v1/printers/" + c.PathID + "/emergency-stop"
			default:
				t.Fatal(c.Message)
			}
			r := seeded(t, status)
			if a := r.call("kim", http.MethodPost, path, []byte(c.Body)); a.status != c.Status {
				t.Errorf("%d, want %d: %s", a.status, c.Status, a.body)
			}
			if c.Status == 400 && len(r.machine.Sent()) != 0 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

func TestQueueVectorEmergencyStops(t *testing.T) {
	for _, c := range loadQueueVectors(t).EmergencyStops {
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			var r *queueRig
			perms := []string{domain.PermQueueRead}
			if c.MayStop {
				perms = append(perms, domain.PermQueueEmergencyStop)
			}
			release, goOn := func() {}, func() {}
			resumed := make(chan answer, 1)
			if c.Pending == "start" {
				r = ready(t)
				if c.BlockedBy == "upload" {
					release = r.machine.BlockUploads()
				}
				var arrived <-chan struct{}
				arrived, goOn = r.gate("start")
				r.want(r.control("kim", "confirm-start", confirmBody(r.challenge(qJob))), 200, "")
				if c.BlockedBy == "upload" {
					r.await("upload", 1)
				} else {
					r.reachStart(arrived, reports["idle"])
				}
			} else {
				r = seeded(t, c.JobStatus)
			}
			if c.Pending == "resume" {
				var arrived <-chan struct{}
				arrived, goOn = r.gate("resume")
				go func() {
					resumed <- r.control("kim", "resume", flat{"expected_pause_generation": "3", "expected_connection_generation": "42"})
				}()
				<-arrived
			}
			if c.Link == "LINK_PHASE_DOWN" {
				r.drop()
			}
			if c.SendFails {
				r.machine.FailStops(errStop)
			}
			unblock := func() {}
			if c.BlockedBy == "dispatch_lock" {
				// A change that waits for the database holds the lock that the start
				// needs.
				unblock = r.blockDatabase()
				added := make(chan struct{})
				go func() {
					defer close(added)
					r.call("kim", http.MethodPost, "/v1/printers/"+qPrinter+"/jobs", flat{"printable_artifact_id": qGCode, "options": flat{"bed_type": "Smooth Plate"}})
				}()
				defer func() { <-added }()
				time.Sleep(100 * time.Millisecond)
				goOn()
				time.Sleep(20 * time.Millisecond)
			}
			r.access.set("stopper", newWho(c.CallerKind, qIssuer, "usr_lee", map[string][]string{qPrinter: perms}))
			begin := time.Now()
			a := r.call("stopper", http.MethodPost, "/v1/printers/"+qPrinter+"/emergency-stop", nil)
			if took := time.Since(begin); took > time.Second {
				t.Errorf("the stop took %v", took)
			}
			r.want(a, c.Status, "")
			if n := r.machine.Count("emergency_stop"); (n == 1) != c.Sent || n > 1 {
				t.Errorf("%d stops sent", n)
			}
			unblock()
			release()
			goOn()
			if c.Pending == "resume" {
				if a := <-resumed; a.status != 409 || a.code != "resume_stale" {
					t.Errorf("the resume: %d %q", a.status, a.code)
				}
			}
			if c.PendingSent {
				r.await(c.Pending, 1)
			}
			if c.JobStatus != "" {
				r.wantStatus(qJob, c.StatusAfter)
				time.Sleep(2 * time.Millisecond)
				r.wantStatus(qJob, c.StatusAfter)
			}
			if c.Pending != "" && !c.PendingSent && r.machine.Count(c.Pending) != 0 {
				t.Errorf("commands %v", r.machine.Sent())
			}
		})
	}
}

func (r *queueRig) vectorCallers(v *queueVectors) {
	for name, c := range v.Access.Callers {
		r.access.set(name, newWho(c.Kind, qIssuer, "usr_"+name, grantsOf(c.Grants)))
	}
}

func TestQueueVectorAccess(t *testing.T) {
	v := loadQueueVectors(t)
	states := map[string]string{
		"pause": "JOB_STATUS_PRINTING", "resume": "JOB_STATUS_PAUSED", "cancel": "JOB_STATUS_PAUSED",
		"reconcile-dispatch": "JOB_STATUS_DISPATCH_UNKNOWN",
	}
	for _, c := range v.Access.Calls {
		t.Run(c.Caller+" "+c.Call+" "+c.PrinterID, func(t *testing.T) {
			t.Parallel()
			state := states[c.Call]
			if state == "" {
				state = "JOB_STATUS_QUEUED"
			}
			r := seeded(t, state)
			r.vectorCallers(v)
			if c.PrinterID != qPrinter {
				r.exec(`UPDATE print_jobs SET printer_id = ?`, c.PrinterID)
			}
			method, path := http.MethodPost, "/v1/jobs/"+qJob+"/"+c.Call
			var body any
			switch c.Call {
			case "list":
				method, path = http.MethodGet, "/v1/printers/"+c.PrinterID+"/jobs"
			case "get":
				method, path = http.MethodGet, "/v1/jobs/"+qJob
			case "enqueue":
				path, body = "/v1/printers/"+c.PrinterID+"/jobs", flat{"printable_artifact_id": qGCode, "options": flat{"bed_type": "Smooth Plate"}}
			case "reorder":
				path, body = "/v1/printers/"+c.PrinterID+"/queue/reorder", flat{"expected_queue_version": "7", "job_ids": []string{qJob}}
			case "emergency-stop":
				path = "/v1/printers/" + c.PrinterID + "/emergency-stop"
			case "resume":
				body = flat{"expected_pause_generation": "3", "expected_connection_generation": "42"}
			case "reconcile-dispatch":
				body = flat{"printer_id": c.PrinterID, "outcome": "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"}
			case "confirm-start":
				// The challenge is one the caller made, where they can.
				as := "kim"
				if c.Status == 200 {
					as = c.Caller
				}
				a := r.call(as, http.MethodPost, "/v1/jobs/"+qJob+"/confirmation-challenge", nil)
				if c.PrinterID == qPrinter {
					r.want(a, 200, "")
				}
				body = confirmBody(&replicatorv1.ConfirmationChallenge{})
				if a.status == 200 {
					body = confirmBody(parseAs(t, a, &replicatorv1.ConfirmationChallengeResponse{}).Challenge)
				}
			}
			a := r.call(c.Caller, method, path, body)
			if a.status != c.Status {
				t.Errorf("%d, want %d: %s", a.status, c.Status, a.body)
			}
			if c.Status == 403 || c.Status == 404 {
				if len(r.machine.Sent()) != 0 {
					t.Errorf("commands %v", r.machine.Sent())
				}
				if method == http.MethodPost { // access comes before the body
					if a := r.call(c.Caller, method, path, []byte(`{"unknown_field": 1`)); a.status != c.Status {
						t.Errorf("with a bad body: %d, want %d", a.status, c.Status)
					}
				}
			}
		})
	}
}

func TestQueueVectorLists(t *testing.T) {
	v := loadQueueVectors(t)
	r := newQueueRig(t)
	r.vectorCallers(v)
	for _, j := range v.Access.Jobs {
		s := domain.JobQueued
		if j.Position == 0 {
			s = domain.JobCompleted
		}
		r.job(j.JobID, s, j.Position)
		r.exec(`UPDATE print_jobs SET printer_id = ?, updated_us = ? WHERE job_id = ?`, j.PrinterID, j.UpdatedAt.UnixMicro(), j.JobID)
	}
	list := func(as, printer, query string) (answer, *replicatorv1.ListJobsResponse) {
		a := r.call(as, http.MethodGet, "/v1/printers/"+printer+"/jobs?"+query, nil)
		out := &replicatorv1.ListJobsResponse{}
		if a.status == 200 {
			parseAs(t, a, out)
		}
		return a, out
	}
	for _, c := range v.Access.Lists {
		token := ""
		for i, page := range c.Pages {
			a, out := list(c.Caller, c.PrinterID, fmt.Sprintf("page_size=%d&page_token=%s", c.PageSize, token))
			var ids []string
			for _, j := range out.Jobs {
				ids = append(ids, j.JobId)
			}
			token = out.NextPageToken
			if a.status != 200 || !slices.Equal(ids, page) || (token == "") != (i == len(c.Pages)-1) {
				t.Errorf("%s, page %d: %d %v, want %v", c.Caller, i+1, a.status, ids, page)
			}
		}
	}
	for _, c := range v.PageTokens {
		token := "bm9ib2R5"
		if c.IssuedTo != nil {
			_, out := list(c.IssuedTo.Caller, c.IssuedTo.PrinterID, "page_size=1")
			token = out.NextPageToken
		}
		if a, _ := list(c.SentBy.Caller, c.SentBy.PrinterID, "page_size=1&page_token="+token); a.status != c.Status {
			t.Errorf("%s: %d, want %d", c.ID, a.status, c.Status)
		}
	}
	for i := range 210 {
		r.job(fmt.Sprintf("pjob_x%03d", i), domain.JobCancelled, 0)
	}
	for _, c := range v.PageSizes {
		a, out := list("kim", qPrinter, fmt.Sprintf("page_size=%d", c.PageSize))
		if c.Limit == nil {
			if a.status != 400 {
				t.Errorf("page_size %d: %d", c.PageSize, a.status)
			}
		} else if len(out.Jobs) != *c.Limit {
			t.Errorf("page_size %d: %d jobs, want %d", c.PageSize, len(out.Jobs), *c.Limit)
		}
	}
}
