package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/oidcauth/oidctest"
	"github.com/Work-Fort/Replicator/internal/infra/printer"
)

const (
	gcode      = "G28\nG1 X1 Y1\n"
	notRunning = "DISPATCH_RECONCILIATION_OUTCOME_NOT_RUNNING_CLEAR_FENCE"
)

// cc2State is a status of the fake CC2, which names a file and a UUID only
// where it prints one.
func cc2State(state domain.MachineState, sub int, file string) string {
	uuid := ""
	if file != "" {
		uuid = "print-of-" + file
	}
	return fmt.Sprintf(`{"machine_status":{"status":%d,"sub_status":%d,"progress":1,"exception_status":[]},"print_status":{"filename":%q,"uuid":%q}}`, state, sub, file, uuid)
}

// cc2Rig is the daemon with its queue, a fake CC2 with its HTTP service, and a
// person who is signed in at an OIDC issuer.
type cc2Rig struct {
	*testDaemon
	iss    *oidctest.Issuer
	person string

	mu    sync.Mutex
	files map[string]string // what was uploaded
}

func startCC2(t *testing.T, mod func(*ServerConfig)) *cc2Rig {
	t.Helper()
	return startCC2At(t, oidctest.New(t), mod)
}

// startCC2At is startCC2 with an issuer that there is already.
func startCC2At(t *testing.T, iss *oidctest.Issuer, mod func(*ServerConfig)) *cc2Rig {
	t.Helper()
	r := &cc2Rig{files: map[string]string{}}
	uploads := &httpService{upload: func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.files[req.Header.Get("X-File-Name")] += string(b)
		r.mu.Unlock()
		_, _ = io.WriteString(w, `{"error_code":0}`)
	}}
	port := uploads.start(t)
	r.iss = iss
	r.testDaemon = startDaemonWith(t, cc2State(domain.StateIdle, 0, ""), nil, func(cfg *ServerConfig) {
		cfg.PrinterID, cfg.PrinterHTTPPort = "prt_real", port
		cfg.StatusMaxAge = 4 * time.Second // the status is read again every 1.3 s
		cfg.Artifacts = config.ArtifactSettings{Dir: t.TempDir()}
		cfg.OIDC = config.OIDCSettings{Issuer: iss.URL, Grants: []config.OIDCGrant{
			{Subject: "usr_kim", Printers: []string{"*", "unassigned"}, Permissions: []string{"*"}},
		}}
		mod(cfg)
	})
	r.person = iss.Sign("ed", oidctest.Claims{"sub": "usr_kim", "type": "user"})
	r.within("the printer's status", func() bool {
		out := &replicatorv1.PrinterStatusResponse{}
		return r.do(http.MethodGet, "/v1/printers/prt_real/status", nil, out) == 200 &&
			out.GetStatus().GetFreshness() == replicatorv1.ObservationFreshness_OBSERVATION_FRESHNESS_FRESH
	})
	return r
}

func (r *cc2Rig) within(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(testTimeout); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s\n%s", what, r.log)
		}
	}
}

// do sends a request as the person and returns the HTTP status.
func (r *cc2Rig) do(method, path string, body any, out proto.Message) int {
	r.t.Helper()
	b, _ := json.Marshal(body)
	if body == nil {
		b = nil
	}
	return r.send(method, path, "application/json", string(b), out)
}

func (r *cc2Rig) send(method, path, contentType, body string, out proto.Message) int {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.url+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.person)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 300 && out != nil {
		if err := protojson.Unmarshal(b, out); err != nil {
			r.t.Fatalf("%s: %v in %s", path, err, b)
		}
	}
	return resp.StatusCode
}

func (r *cc2Rig) want(status, want int) {
	r.t.Helper()
	if status != want {
		r.t.Fatalf("HTTP %d, want %d\n%s", status, want, r.log)
	}
}

// enqueue uploads a G-code file and adds a job for it.
func (r *cc2Rig) enqueue() string { return r.enqueueOn("prt_real") }

func (r *cc2Rig) enqueueOn(printerID string) string {
	r.t.Helper()
	const boundary = "xxBOUNDARYxx"
	form := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"kind\"\r\n\r\nARTIFACT_KIND_GCODE\r\n" +
		"--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"part.gcode\"\r\n\r\n" + gcode + "\r\n--" + boundary + "--\r\n"
	r.want(r.send(http.MethodPost, "/v1/artifacts", "multipart/form-data; boundary="+boundary, form, nil), 201)
	files := &replicatorv1.ListArtifactsResponse{}
	r.want(r.do(http.MethodGet, "/v1/artifacts", nil, files), 200)
	out := &replicatorv1.PrintJobResponse{}
	r.want(r.do(http.MethodPost, "/v1/printers/"+printerID+"/jobs", map[string]any{
		"printable_artifact_id": files.GetArtifacts()[0].GetArtifactId(),
		"options": map[string]any{
			"bed_type": "Smooth Plate", "bed_leveling": true, "timelapse": true,
			"slot_map": []any{map[string]any{"tool": 0, "unit_id": 0, "slot_id": 2}},
		},
	}, out), 201)
	return out.GetJob().GetJobId()
}

func (r *cc2Rig) job(id string) *replicatorv1.PrintJob {
	r.t.Helper()
	out := &replicatorv1.PrintJobResponse{}
	r.want(r.do(http.MethodGet, "/v1/jobs/"+id, nil, out), 200)
	return out.GetJob()
}

func (r *cc2Rig) awaitJob(id, status string) {
	r.t.Helper()
	r.within(status, func() bool { return r.job(id).GetStatus().String() == "JOB_STATUS_"+status })
}

func (r *cc2Rig) post(id, call string, body any) int {
	r.t.Helper()
	return r.do(http.MethodPost, "/v1/jobs/"+id+"/"+call, body, nil)
}

// report has the printer show a status, pushed and when asked.
func (r *cc2Rig) report(status string) {
	r.setStatus(status)
	r.fp.Push(0, status)
}

// commands are the methods the printer was sent that do not only read.
func (r *cc2Rig) commands() []printer.Method {
	var out []printer.Method
	for _, q := range r.fp.Requests() {
		if m := printer.Method(q.Method); !slices.Contains(readMethods, m) {
			out = append(out, m)
		}
	}
	return out
}

func (r *cc2Rig) wantCommands(want ...printer.Method) {
	r.t.Helper()
	r.within(fmt.Sprint(want), func() bool { return len(r.commands()) >= len(want) })
	if got := r.commands(); !slices.Equal(got, want) {
		r.t.Fatalf("the printer was sent %v, want %v", got, want)
	}
}

func (r *cc2Rig) confirmBody(id string) map[string]any {
	r.t.Helper()
	out := &replicatorv1.ConfirmationChallengeResponse{}
	// The queue hears of a state a moment after the printer reports it.
	r.within("a confirmation challenge", func() bool {
		return r.do(http.MethodPost, "/v1/jobs/"+id+"/confirmation-challenge", nil, out) == 200
	})
	ch := out.GetChallenge()
	return map[string]any{
		"confirmation_token": ch.GetConfirmationToken(), "bed_clear_confirmed": true, "expected_queue_version": strconv.FormatInt(ch.GetQueueVersion(), 10),
		"expected_connection_generation": strconv.FormatUint(ch.GetConnectionGeneration(), 10),
		"expected_printable_sha256":      ch.GetPrintableSha256(), "expected_options_hash": ch.GetOptionsHash(),
	}
}

// print has the person confirm a job, checks its start, and has the printer
// report it. It returns the file's name on the printer.
func (r *cc2Rig) print(id string) string {
	r.t.Helper()
	starts := len(r.fp.RequestsFor(int(printer.MethodStartPrint)))
	r.want(r.post(id, "confirm-start", r.confirmBody(id)), 200)
	r.within("the start", func() bool { return len(r.fp.RequestsFor(int(printer.MethodStartPrint))) == starts+1 })
	req, _ := r.fp.LastRequest(int(printer.MethodStartPrint))
	var p struct {
		Filename string         `json:"filename"`
		Storage  string         `json:"storage_media"`
		Config   map[string]any `json:"config"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		r.t.Fatal(err)
	}
	want := `{"bedlevel_force":false,"delay_video":true,"print_layout":"B","printer_check":true,"slot_map":[{"canvas_id":0,"t":0,"tray_id":2}]}`
	if cfg, _ := json.Marshal(p.Config); string(cfg) != want || p.Storage != "local" {
		r.t.Errorf("start %s, want the options as confirmed: %s", req.Params, want)
	}
	r.mu.Lock()
	uploaded := r.files[p.Filename]
	r.mu.Unlock()
	if uploaded != gcode || domain.AttemptOfFilename(p.Filename) == "" {
		r.t.Errorf("started %q with %q", p.Filename, uploaded)
	}
	r.awaitJob(id, "PRINTING")
	r.report(cc2State(domain.StatePrinting, domain.SubPrinting, p.Filename))
	return p.Filename
}

// pause pauses a job that prints, once the queue knows that it does.
func (r *cc2Rig) pause(id, file string) *replicatorv1.JobPause {
	r.t.Helper()
	r.within("the pause", func() bool { return r.post(id, "pause", nil) == 200 })
	r.within("the pause command", func() bool { return len(r.fp.RequestsFor(int(printer.MethodPausePrint))) == 1 })
	r.report(cc2State(domain.StatePrinting, domain.SubPausing, file))
	r.report(cc2State(domain.StatePrinting, domain.SubPaused, file))
	r.awaitJob(id, "PAUSED")
	var p *replicatorv1.JobPause
	r.within("a pause that can be resumed", func() bool {
		p = r.job(id).GetPause()
		return p != nil
	})
	return p
}

// Unless the configuration turns actuation on, a person with every permission
// cannot start or stop anything on the live printer.
func TestCC2ActuationOptInDefaultStatusOnly(t *testing.T) {
	t.Parallel()
	r := startCC2(t, func(cfg *ServerConfig) {
		if cfg.Actuation {
			t.Error("actuation is on by default")
		}
	})
	id := r.enqueue()
	// No confirmation is ever given out, so there is nothing to start with.
	r.want(r.post(id, "confirmation-challenge", nil), 409)
	r.want(r.post(id, "pause", nil), 409)
	r.want(r.do(http.MethodPost, "/v1/printers/prt_real/emergency-stop", nil, nil), 503)
	r.want(r.post(id, "cancel", nil), 200) // it only waits
	if err := r.stop(); err != nil {
		t.Errorf("RunServer = %v", err)
	}
	r.wantOnlyReads()
	if len(r.files) != 0 {
		t.Errorf("uploaded %v", r.files)
	}
}

// With actuation on, a person takes a job from the queue to its end on a CC2,
// and every command goes out once.
func TestCC2HumanBedClearPrintLifecycle(t *testing.T) {
	t.Parallel()
	on := func(cfg *ServerConfig) { cfg.Actuation, cfg.SpoolDir = true, t.TempDir() }
	const start, pause, resume, cancel, stop = printer.MethodStartPrint, printer.MethodPausePrint, printer.MethodResumePrint, printer.MethodCancelPrint, printer.MethodUrgentStop

	t.Run("pause, resume, completed", func(t *testing.T) {
		t.Parallel()
		r := startCC2(t, on)
		id, next := r.enqueue(), r.enqueue()
		body := r.confirmBody(id)
		body["bed_clear_confirmed"] = false
		r.want(r.post(id, "confirm-start", body), 400)
		r.wantCommands() // nothing without the person's word
		file := r.print(id)
		p := r.pause(id, file)
		r.want(r.post(id, "resume", map[string]any{
			"expected_pause_generation":      strconv.FormatUint(p.GetPauseGeneration(), 10),
			"expected_connection_generation": strconv.FormatUint(p.GetConnectionGeneration(), 10),
		}), 200)
		r.wantCommands(start, pause, resume)
		r.report(cc2State(domain.StatePrinting, domain.SubPrinting, file))
		r.awaitJob(id, "PRINTING")
		r.report(cc2State(domain.StatePrinting, domain.SubCompleted, file))
		r.awaitJob(id, "COMPLETED")
		// The next one waits for a confirmation of its own.
		r.report(cc2State(domain.StateIdle, 0, ""))
		r.confirmBody(next)
		r.wantCommands(start, pause, resume)
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		r := startCC2(t, on)
		id := r.enqueue()
		file := r.print(id)
		r.within("the cancel", func() bool { return r.post(id, "cancel", nil) == 200 })
		r.wantCommands(start, cancel)
		r.report(cc2State(domain.StatePrinting, domain.SubStopping, file))
		r.report(cc2State(domain.StateIdle, 0, ""))
		// The printer does not say how the print ended: a person does.
		r.awaitJob(id, "DISPATCH_UNKNOWN")
		r.want(r.post(id, "reconcile-dispatch", map[string]any{"printer_id": "prt_real", "outcome": notRunning}), 200)
		r.awaitJob(id, "FAILED")
		r.wantCommands(start, cancel)
	})

	t.Run("emergency stop", func(t *testing.T) {
		t.Parallel()
		r := startCC2(t, on)
		id := r.enqueue()
		file := r.print(id)
		r.want(r.do(http.MethodPost, "/v1/printers/prt_real/emergency-stop", nil, nil), 204)
		r.wantCommands(start, stop)
		r.report(cc2State(domain.StateEmergencyStop, 0, file))
		r.awaitJob(id, "FAILED")
	})
}

// A print that ends at the printer without a word (it was cancelled on the
// touchscreen, or the printer was switched off and on) is not taken for a
// completed one, and nothing starts until a person has looked.
func TestCC2ActiveJobIdlessIdleEntersDispatchUnknown(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"PRINTING", "PAUSED"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			r := startCC2(t, func(cfg *ServerConfig) { cfg.Actuation, cfg.SpoolDir = true, t.TempDir() })
			id, next := r.enqueue(), r.enqueue()
			file := r.print(id)
			if status == "PAUSED" {
				r.pause(id, file)
			}
			r.awaitJob(id, status)
			sent := r.commands()
			r.report(cc2State(domain.StateIdle, 0, ""))
			r.awaitJob(id, "DISPATCH_UNKNOWN")
			if why := r.job(id).GetDispatchFenceReason(); why != "printer_idle_without_job_id" {
				t.Errorf("the reason is %q", why)
			}
			time.Sleep(2 * time.Second) // more of the same status comes in here
			r.awaitJob(id, "DISPATCH_UNKNOWN")
			r.awaitJob(next, "QUEUED")
			r.want(r.post(next, "confirmation-challenge", nil), 409)
			r.want(r.post(id, "cancel", nil), 409)

			r.want(r.post(id, "reconcile-dispatch", map[string]any{"printer_id": "prt_real", "outcome": notRunning, "note": "cancelled at the printer"}), 200)
			r.awaitJob(id, "FAILED")
			r.awaitJob(next, "QUEUED")
			r.wantCommands(sent...) // none of it sent the printer anything
			r.print(next)
		})
	}
}
