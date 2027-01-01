package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/fakeprinter"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/service"
)

const (
	qPrinter  = "prt_0c6a4f0e-6d0f-4f0a-9d53-2b7c1e8a9f10"
	qPrinter2 = "prt_5b8e2d71-93ac-4c17-b6d4-7f1e0a2c3d54"
	qJob      = "pjob_1d2f3a4b-5c6d-4e7f-8a9b-0c1d2e3f4a5b"
	qJob2     = "pjob_2e3a4b5c-6d7e-4f80-9bac-1d2e3f4a5b6c"
	qJob3     = "pjob_3f4b5c6d-7e8f-4091-acbd-2e3f4a5b6c7d"
	qGCode    = "art_7a90d4e6-21cf-4b38-8f5e-0c6b1d3e4f21"
	qModel    = "art_3f1b7c52-8e0d-4a6b-9c41-5d2e7f8a9b10"
	qSHA      = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" // of "test"
	qOptHash  = "fd61a03af4f77d870fc21e05e7e80678095c92d808cfb3b5c279ee04c74aca13" // as in the vectors: only Replicator computes it
	qToken    = "cft_dGVzdC1vbmx5"
	qAttempt  = "attempt_01"
	qUUID     = "8c1d2e3f-0000-4000-8000-000000000001"
	qOther    = "8c1d2e3f-0000-4000-8000-0000000000ff"
	qIssuer   = "https://id.example.com"
)

var qOptions = domain.PrintOptions{
	BedType: "Textured PEI Plate", BedLeveling: true, Timelapse: true,
	SlotMap: []domain.SlotMapping{{Tool: 0, UnitID: 0, SlotID: 2}, {Tool: 1, UnitID: 1, SlotID: 0}}, AutoRefill: new(bool),
}

// queueWho is a caller as a test authenticator vouches for it. Nothing but a
// test can make a direct human session.
type queueWho struct {
	domain.Caller
	grants map[string][]string // printer to permissions
}

func newWho(kind, issuer, subject string, grants map[string][]string) queueWho {
	c := domain.Caller{Issuer: issuer, Subject: subject}
	switch kind {
	case "interactive_human":
		c.Type, c.DirectHumanSession = domain.ActorHuman, true
	case "agent":
		c.Type = domain.ActorAgent
	case "service":
		c.Type = domain.ActorService
	case "delegated", "api_key": // it names the person, and is not them
		c.Type = domain.ActorHuman
	default:
		panic("caller kind " + kind)
	}
	return queueWho{c, grants}
}

// queueAccess is the test authenticator and authorizer, by token.
type queueAccess struct {
	mu  sync.Mutex
	who map[string]queueWho
}

func (a *queueAccess) set(token string, w queueWho) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.who[token] = w
}

func (a *queueAccess) Authenticate(_ context.Context, token string) (domain.Caller, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w, ok := a.who[token]
	if !ok {
		return domain.Caller{}, domain.ErrUnauthenticated
	}
	return w.Caller, nil
}

func (a *queueAccess) MayUseQueue(_ context.Context, c domain.Caller, permission, printer string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.who {
		if w.Caller == c && slices.Contains(w.grants[printer], permission) {
			return true
		}
	}
	return false
}

// queueAuth tells the callers apart and what they may do.
type queueAuth interface {
	Authenticator
	domain.QueueAuthorizer
}

// queueFiles are the stored files, which every caller may read.
type queueFiles struct {
	files map[string]*domain.Artifact
	bytes string
}

func (f *queueFiles) Get(ctx context.Context, _ domain.Caller, id string) (*domain.Artifact, error) {
	return f.GetArtifact(ctx, id)
}

func (f *queueFiles) GetArtifact(_ context.Context, id string) (*domain.Artifact, error) {
	if a := f.files[id]; a != nil {
		return a, nil
	}
	return nil, domain.ErrArtifactNotFound
}

func (f *queueFiles) OpenObject(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.bytes)), nil
}

// queueRig is the real HTTP layer, service and store with a fake printer that
// can be moved.
type queueRig struct {
	t       *testing.T
	dsn     string
	db      *sql.DB // the same database, to set up what no request can
	access  *queueAccess
	auth    queueAuth // what the server asks; access, unless a test puts another in place
	me      string    // the token of the person who uses the queue
	files   *queueFiles
	machine *fakeprinter.Machine
	log     *lockedBuffer
	tokens  []string // the next confirmation tokens

	mu     sync.Mutex
	now    time.Time
	motion func(action string)
	// onNow and onTx run when the service asks for the time, and when a
	// transaction on the queue has begun.
	onNow, onTx func()
	nJobs       int
	nTry        int

	store *sqlite.Store
	queue *service.QueueService
	srv   *httptest.Server
	kill  func() // ends the service as it stands
	ended context.Context
	link  uint64
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// emptyDatabase is a migrated database. Every rig starts from a copy: the
// migrations take longer than most of the tests.
var emptyDatabase = sync.OnceValue(func() []byte {
	dir, err := os.MkdirTemp("", "replicator-queue")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	dsn := filepath.Join(dir, "empty.db")
	store, err := sqlite.Open(dsn)
	if err == nil {
		err = store.Close() // and nothing is left in the log
	}
	if err != nil {
		panic(err)
	}
	b, err := os.ReadFile(dsn)
	if err != nil {
		panic(err)
	}
	return b
})

func newQueueRig(t *testing.T, mods ...func(*queueRig)) *queueRig {
	t.Helper()
	r := &queueRig{
		t: t, dsn: filepath.Join(t.TempDir(), "replicator.db"), log: &lockedBuffer{}, machine: fakeprinter.NewMachine(),
		access: &queueAccess{who: map[string]queueWho{}}, now: time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC),
		tokens: []string{qToken},
		files: &queueFiles{bytes: "test", files: map[string]*domain.Artifact{
			qGCode: {ID: qGCode, Kind: domain.ArtifactGCode, SHA256: qSHA, SizeBytes: 4, Version: "v1"},
			qModel: {ID: qModel, Kind: domain.ArtifactModelSTL, SHA256: strings.Repeat("1", 64), SizeBytes: 4, Version: "v2"},
		}},
	}
	r.person(domain.QueuePermissions...)
	r.auth, r.me = r.access, "kim"
	for _, mod := range mods {
		mod(r)
	}
	if err := os.WriteFile(r.dsn, emptyDatabase(), 0o600); err != nil {
		t.Fatal(err)
	}
	r.boot()
	t.Cleanup(func() { r.kill() })
	db, err := sql.Open("sqlite", r.dsn+"?_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	r.db = db
	t.Cleanup(func() { _ = db.Close() })
	return r
}

// person gives usr_kim, who is the caller "kim", exactly these permissions.
func (r *queueRig) person(perms ...string) {
	r.access.set("kim", newWho("interactive_human", qIssuer, "usr_kim", map[string][]string{qPrinter: perms, qPrinter2: perms}))
}

func (r *queueRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// serviceClock is the clock as the service reads it.
func (r *queueRig) serviceClock() time.Time {
	r.mu.Lock()
	f := r.onNow
	r.mu.Unlock()
	if f != nil {
		f()
	}
	return r.clock()
}

// hook sets onNow or onTx.
func (r *queueRig) hook(at *func(), f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*at = f
}

// hookedStore is the store, with onTx.
type hookedStore struct {
	domain.QueueStore
	r *queueRig
}

func (s hookedStore) UpdateQueue(ctx context.Context, printerID string, change func(tx *domain.QueueTx) error) error {
	return s.QueueStore.UpdateQueue(ctx, printerID, func(tx *domain.QueueTx) error {
		s.r.mu.Lock()
		f := s.r.onTx
		s.r.mu.Unlock()
		if f != nil {
			f()
		}
		return change(tx)
	})
}

func (r *queueRig) setClock(t time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = t
}

func (r *queueRig) onMotion(f func(action string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.motion = f
}

// boot starts the daemon's part on the database: Recover, then Run and the
// HTTP server.
func (r *queueRig) boot() {
	r.t.Helper()
	store, err := sqlite.Open(r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	r.store = store
	r.queue = service.NewQueueService(service.QueueConfig{
		Store: hookedStore{store, r}, Auth: r.auth, Artifacts: r.files, Records: r.files, Objects: r.files,
		NewJobID: func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.nJobs++
			return fmt.Sprintf("pjob_new%d", r.nJobs)
		},
		NewAttemptID: func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.nTry++
			return fmt.Sprintf("attempt_%02d", r.nTry)
		},
		NewToken: func() string {
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.tokens) == 0 {
				return fmt.Sprintf("cft_more%d", time.Now().UnixNano())
			}
			token := r.tokens[0]
			r.tokens = r.tokens[1:]
			return token
		},
		MaxAge: 30 * time.Second, Now: r.serviceClock, Logger: slog.New(slog.NewTextHandler(r.log, nil)),
		BeforeMotion: func(action string) {
			r.mu.Lock()
			f := r.motion
			r.mu.Unlock()
			if f != nil {
				f(action)
			}
		},
	})
	for _, id := range []string{qPrinter, qPrinter2} {
		var d domain.QueueDriver
		if id == qPrinter {
			d = r.machine
		}
		if err := r.queue.Register(r.t.Context(), domain.PrinterInfo{ID: id, DisplayName: "Test", Driver: domain.DriverFake}, d); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := r.queue.Recover(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.ended = ctx
	done := make(chan struct{})
	queue := r.queue
	go func() { defer close(done); queue.Run(ctx) }()
	mux := http.NewServeMux()
	Register(mux, Config{Version: "v-test", Feed: service.NewStatusFeed(), Queue: r.queue})
	srv := httptest.NewServer(WithMiddleware(WithAccess(r.auth, mux)))
	r.srv = srv
	r.kill = sync.OnceFunc(func() {
		cancel()
		r.onMotion(nil)
		<-done
		srv.Close()
		_ = store.Close()
	})
}

// stopped reports whether kill was called.
func (r *queueRig) stopped() bool { return r.ended.Err() != nil }

func (r *queueRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.ExecContext(r.t.Context(), query, args...); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

// counters sets the last numbers that were given out.
func (r *queueRig) counters(version, conn, pause int) {
	r.t.Helper()
	r.exec(`UPDATE printer_queue_state SET queue_version = ?, connection_generation = ?, pause_generation = ? WHERE printer_id = ?`, version, conn, pause, qPrinter)
}

// job stores a job as it is.
func (r *queueRig) job(id string, status domain.JobStatus, position int) {
	r.t.Helper()
	fence := ""
	if status == domain.JobDispatchUnknown {
		fence = "reply_lost"
	}
	opts, _ := json.Marshal(qOptions)
	at := r.clock().UnixMicro()
	r.exec(`INSERT INTO print_jobs (job_id, printer_id, position, status, printable_artifact_id, printable_sha256, options_json, options_hash, created_by, created_us, updated_us, dispatch_fence_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'usr_kim', ?, ?, ?)`, id, qPrinter, position, string(status), qGCode, qSHA, string(opts), qOptHash, at, at, fence)
}

func (r *queueRig) connect() {
	r.link++
	r.machine.Connect(r.link)
	r.queue.SetLink(qPrinter, domain.LinkState{Phase: domain.LinkUp, Gen: r.link})
}

func (r *queueRig) drop() {
	r.machine.Connect(0)
	r.queue.SetLink(qPrinter, domain.LinkState{Phase: domain.LinkDown, Gen: r.link})
}

func (r *queueRig) observe(o fakeprinter.Report) { r.queue.ObserveFrom(qPrinter, r.link, o.Status()) }

// reports are what the fake printer reports for the driver states of the
// contract.
var reports = map[string]fakeprinter.Report{
	"idle":        {},
	"completed":   {SubStatus: domain.SubCompleted},
	"stopped":     {SubStatus: domain.SubStopped},
	"stopping":    {State: domain.StatePrinting, SubStatus: domain.SubStopping},
	"printing":    {State: domain.StatePrinting, SubStatus: 2075},
	"preparing":   {State: domain.StatePrinting, SubStatus: 1045},
	"pausing":     {State: domain.StatePrinting, SubStatus: 2501},
	"paused":      {State: domain.StatePrinting, SubStatus: domain.SubPaused, Cause: domain.PauseCauseRequested},
	"interrupted": {State: domain.StatePrinting, SubStatus: domain.SubInterruption},
	"recovering":  {State: domain.StatePowerLossRecovery},
	"error":       {State: domain.StateEmergencyStop},
	"unknown":     {SubStatus: 9999},
}

func report(t *testing.T, state, attempt, uuid, file string) fakeprinter.Report {
	t.Helper()
	o, ok := reports[state]
	if !ok {
		t.Fatalf("driver state %q", state)
	}
	o.AttemptID, o.UUID, o.File = attempt, uuid, file
	return o
}

type answer struct {
	status int
	code   string
	body   []byte
}

// call sends a request. Every answer of the queue has the headers and, for a
// refusal, the form of the contract.
func (r *queueRig) call(as, method, path string, body any) answer {
	r.t.Helper()
	b, ok := body.([]byte)
	if !ok && body != nil {
		b, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.srv.URL+path, bytes.NewReader(b))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+as)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		r.t.Error(err)
		return answer{}
	}
	defer func() { _ = resp.Body.Close() }()
	a := answer{status: resp.StatusCode}
	a.body, _ = io.ReadAll(resp.Body)
	if resp.Header.Get("Cache-Control") != "private, no-store" {
		r.t.Errorf("%s %s: Cache-Control %q", method, path, resp.Header.Get("Cache-Control"))
	}
	if a.status == http.StatusNoContent && len(a.body) != 0 {
		r.t.Errorf("%s: 204 with a body", path)
	}
	if a.status >= 400 {
		var p struct {
			Type, Title, Code string
			Status            int
		}
		if err := json.Unmarshal(a.body, &p); err != nil || p.Status != a.status || p.Type == "" || p.Title == "" ||
			resp.Header.Get("Content-Type") != "application/problem+json" {
			r.t.Errorf("%s %s: problem %s (%v), Content-Type %q", method, path, a.body, err, resp.Header.Get("Content-Type"))
		}
		a.code = p.Code
	}
	return a
}

func (r *queueRig) want(a answer, status int, code string) {
	r.t.Helper()
	if a.status != status || a.code != code {
		r.t.Fatalf("answer %d %q, want %d %q: %s", a.status, a.code, status, code, a.body)
	}
}

func parseAs[M proto.Message](t *testing.T, a answer, out M) M {
	t.Helper()
	if err := protojson.Unmarshal(a.body, out); err != nil {
		t.Fatalf("%v in %s", err, a.body)
	}
	return out
}

func (r *queueRig) get(id string) *replicatorv1.PrintJob {
	r.t.Helper()
	a := r.call(r.me, http.MethodGet, "/v1/jobs/"+id, nil)
	r.want(a, 200, "")
	return parseAs(r.t, a, &replicatorv1.PrintJobResponse{}).Job
}

// settle returns once everything that happened before is stored.
func (r *queueRig) settle() {
	r.t.Helper()
	me, err := r.auth.Authenticate(r.t.Context(), r.me)
	if err != nil {
		r.t.Fatalf("settling: %v", err)
	}
	if _, err := r.queue.List(r.t.Context(), me, qPrinter, func() (int, error) { return 1, nil }, ""); err != nil {
		r.t.Fatalf("settling: %v", err)
	}
}

func (r *queueRig) wantStatus(id, status string) {
	r.t.Helper()
	r.settle()
	if got := r.get(id).Status.String(); got != status {
		r.t.Fatalf("job is %s, want %s", got, status)
	}
}

// within fails unless f gets true in a few seconds.
func (r *queueRig) within(what string, f func() bool) {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); !f(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("%s: not in time (sent %v)\n%s", what, r.machine.Sent(), r.log)
		}
	}
}

func (r *queueRig) await(command string, n int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	if err := r.machine.Await(ctx, command, n); err != nil {
		r.t.Fatalf("command %q: %v, got %v\n%s", command, err, r.machine.Sent(), r.log)
	}
}

func (r *queueRig) challenge(id string) *replicatorv1.ConfirmationChallenge {
	r.t.Helper()
	a := r.call(r.me, http.MethodPost, "/v1/jobs/"+id+"/confirmation-challenge", nil)
	r.want(a, 200, "")
	return parseAs(r.t, a, &replicatorv1.ConfirmationChallengeResponse{}).Challenge
}

func confirmBody(ch *replicatorv1.ConfirmationChallenge) map[string]any {
	return map[string]any{
		"confirmation_token": ch.ConfirmationToken, "bed_clear_confirmed": true, "expected_queue_version": fmt.Sprint(ch.QueueVersion),
		"expected_connection_generation": fmt.Sprint(ch.ConnectionGeneration), "expected_printable_sha256": ch.PrintableSha256, "expected_options_hash": ch.OptionsHash,
	}
}

func resumeBody(p *replicatorv1.JobPause) map[string]any {
	return map[string]any{"expected_pause_generation": fmt.Sprint(p.GetPauseGeneration()), "expected_connection_generation": fmt.Sprint(p.GetConnectionGeneration())}
}

// ready is a rig with one job at the head, a printer that is idle on
// connection 42, and the queue at version 7.
func ready(t *testing.T, mods ...func(*queueRig)) *queueRig {
	t.Helper()
	r := newQueueRig(t, mods...)
	r.counters(7, 41, 0)
	r.job(qJob, domain.JobQueued, 1)
	r.connect()
	r.observe(reports["idle"])
	r.settle()
	return r
}

// gate stops an action between its checks and the last one. arrived gets a
// value when it is there, and release lets it go on.
func (r *queueRig) gate(action string) (arrived <-chan struct{}, release func()) {
	in, out := make(chan struct{}, 1), make(chan struct{})
	r.onMotion(func(a string) {
		if a == action {
			select {
			case in <- struct{}{}:
			default:
			}
			<-out
		}
	})
	release = sync.OnceFunc(func() { close(out) })
	r.t.Cleanup(release)
	return in, release
}

// reachStart lets a start go up to the gate: the printer reports that it is
// ready after the upload.
func (r *queueRig) reachStart(arrived <-chan struct{}, o fakeprinter.Report) {
	r.t.Helper()
	r.await("uploaded", 1)
	r.within("last check", func() bool {
		r.observe(o)
		select {
		case <-arrived:
			return true
		default:
			return false
		}
	})
}

// running is a rig whose job runs as attempt_01, at the printer as qUUID,
// started like any other.
func running(t *testing.T, mods ...func(*queueRig)) *queueRig {
	t.Helper()
	r := ready(t, mods...)
	r.start(qJob, 1)
	r.machine.Reply(domain.StartReply{Accepted: true, PrinterJobUUID: qUUID})
	r.within("printing", func() bool { return r.get(qJob).Status == replicatorv1.JobStatus_JOB_STATUS_PRINTING })
	r.observe(report(t, "printing", "", qUUID, "bracket.gcode"))
	r.settle()
	return r
}

// start confirms a job, and returns once start number n is sent.
func (r *queueRig) start(id string, n int) {
	r.t.Helper()
	r.want(r.call(r.me, http.MethodPost, "/v1/jobs/"+id+"/confirm-start", confirmBody(r.challenge(id))), 200, "")
	r.await("uploaded", n)
	r.within("start", func() bool { r.observe(reports["idle"]); return r.machine.Count("start") == n })
}

// blockDatabase makes every write wait until release.
func (r *queueRig) blockDatabase() (release func()) {
	r.t.Helper()
	tx, err := r.db.BeginTx(context.Background(), nil)
	if err != nil {
		r.t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback() })
	r.t.Cleanup(release)
	return release
}

func (r *queueRig) auditText() string {
	r.t.Helper()
	rows, err := r.db.QueryContext(r.t.Context(), `SELECT entity_type || '|' || entity_id || '|' || from_state || '|' || to_state || '|' || trigger || '|' || actor_issuer || '|' || actor_subject || '|' || actor_type || '|' || metadata_json FROM state_transitions ORDER BY id`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

var errStop = errors.New("the stop cannot be sent")
