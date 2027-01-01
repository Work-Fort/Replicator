package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The print queue (workfort.replicator.v1, queue.proto). This file has what a
// caller can ask for, queuestate.go what is known of a printer and how that
// changes its queue, and queuedispatch.go the start itself.

// Defaults of the print queue.
const (
	// DefaultChallengeTTL is how long a person has to confirm a start.
	DefaultChallengeTTL = 2 * time.Minute
	// DefaultReplyTimeout is how long the printer has to answer a start.
	DefaultReplyTimeout = 30 * time.Second
	// stopTimeout bounds the sending of an emergency stop.
	stopTimeout = 5 * time.Second
	// queueStoreTimeout bounds a change that must not end with its request.
	queueStoreTimeout = 10 * time.Second
	// maxNote is the longest note of a reconciliation, in bytes.
	maxNote = 2000
)

// QueueArtifacts says which stored files a caller may read. It fails with
// domain.ErrArtifactNotFound.
type QueueArtifacts interface {
	Get(ctx context.Context, c domain.Caller, id string) (*domain.Artifact, error)
}

// QueueRecords finds the record of a file that is to be printed.
type QueueRecords interface {
	GetArtifact(ctx context.Context, id string) (*domain.Artifact, error)
}

// QueueConfig is what a QueueService works with. All but the durations, Now,
// NewToken, BeforeMotion and Logger is required.
type QueueConfig struct {
	Store     domain.QueueStore
	Auth      domain.QueueAuthorizer
	Artifacts QueueArtifacts
	Records   QueueRecords
	Objects   domain.ArtifactObjectReader
	// NewJobID and NewAttemptID give new IDs.
	NewJobID, NewAttemptID func() string
	// NewToken gives a new confirmation token (default: 256 random bits).
	NewToken func() string
	// MaxAge is how old an observation may be and still be fresh (default
	// DefaultStatusMaxAge).
	MaxAge time.Duration
	// ChallengeTTL and ReplyTimeout default to the constants above.
	ChallengeTTL, ReplyTimeout time.Duration
	Now                        func() time.Time
	Logger                     *slog.Logger
	// BeforeMotion, if set, is called between the checks of a start or a resume
	// and the last one, which is one step with the command (tests).
	BeforeMotion func(action string)
}

// QueueService keeps the print queue of each printer, and is the only thing
// that starts, controls or stops a print.
type QueueService struct {
	cfg    QueueConfig
	log    *slog.Logger
	tokens pageTokens

	mu       sync.RWMutex // of the two below, and never held while anything waits
	printers map[string]*queuePrinter
	follow   func(*queuePrinter) // starts the work of one printer, nil unless Run runs
}

// NewQueueService returns the service without printers. Register adds them,
// then Recover runs, then Run. A bridged printer that the store did not know can
// be added later, too.
func NewQueueService(cfg QueueConfig) *QueueService {
	if cfg.NewToken == nil {
		cfg.NewToken = func() string {
			var b [32]byte
			_, _ = rand.Read(b[:]) // it never fails
			return "cft_" + base64.RawURLEncoding.EncodeToString(b[:])
		}
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultStatusMaxAge
	}
	if cfg.ChallengeTTL <= 0 {
		cfg.ChallengeTTL = DefaultChallengeTTL
	}
	if cfg.ReplyTimeout <= 0 {
		cfg.ReplyTimeout = DefaultReplyTimeout
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &QueueService{cfg: cfg, log: cfg.Logger, tokens: newPageTokens(), printers: map[string]*queuePrinter{}}
}

// Register adds a printer. Without a driver nothing can move it: it has a
// queue, but is never ready and cannot be stopped from here.
func (q *QueueService) Register(ctx context.Context, info domain.PrinterInfo, driver domain.QueueDriver) error {
	return q.register(ctx, newQueuePrinter(info, driver))
}

// RegisterBridged adds a printer that is reached through a bridge. It cannot be
// moved until SetControl allows it. Losing the link counts as a change of its
// connection too, not only getting it.
func (q *QueueService) RegisterBridged(ctx context.Context, info domain.PrinterInfo, driver domain.QueueDriver) error {
	p := newQueuePrinter(info, driver)
	p.bridged, p.control = true, false
	return q.register(ctx, p)
}

func (q *QueueService) register(ctx context.Context, p *queuePrinter) error {
	info, driver := p.info, p.driver
	if driver != nil && domain.ParsePrinterDriver(info.Driver.String()) == 0 {
		return domain.Invalidf("printer %s: the queue cannot move a printer of this kind", info.ID)
	}
	twice := domain.Invalidf("printer ID %q is given twice", info.ID)
	if q.printer(info.ID) != nil {
		return twice
	}
	if err := q.cfg.Store.RegisterPrinter(ctx, info); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.printers[info.ID] != nil {
		return twice
	}
	q.printers[info.ID] = p
	if q.follow != nil {
		q.follow(p)
	}
	return nil
}

// printer returns the printer with that ID, or nil.
func (q *QueueService) printer(id string) *queuePrinter {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.printers[id]
}

// all returns every printer.
func (q *QueueService) all() []*queuePrinter {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return slices.Collect(maps.Values(q.printers))
}

// JobView is a job as a caller sees it.
type JobView struct {
	domain.PrintJob
	QueueVersion int64
	// Pause is the pause that a person can ask to resume, nil where that is
	// known to be refused.
	Pause *JobPause
}

// JobPause names one pause.
type JobPause struct{ PauseGeneration, ConnectionGeneration uint64 }

// JobPage is one page of a printer's jobs.
type JobPage struct {
	Jobs      []JobView
	NextToken string
}

// NewJob is a job to add.
type NewJob struct {
	// SourceArtifactID nil: not known.
	SourceArtifactID    *string
	PrintableArtifactID string
	// Options nil: none were given, which is refused.
	Options *domain.PrintOptions
}

// NewOrder is a new order of the jobs that wait.
type NewOrder struct {
	ExpectedVersion int64
	JobIDs          []string
}

// Confirmation is a person's word that the bed is clear, for one start.
type Confirmation struct {
	Token                   string
	BedClear                bool
	ExpectedVersion         int64
	ExpectedConnection      uint64
	ExpectedPrintableSHA256 string
	ExpectedOptionsHash     string
}

// Challenge is what a person is asked to confirm. Token is a secret.
type Challenge struct {
	Token string
	domain.ConfirmationChallenge
}

// Reconciliation is what a person found at the printer.
type Reconciliation struct {
	PrinterID string
	// Running: the job is what the printer runs. Else it does not run there.
	Running bool
	Note    string
	// ObservedUUID is the ID the printer shows, nil if none was given.
	ObservedUUID *string
}

// Resume names the pause to resume.
type Resume struct{ PauseGeneration, ConnectionGeneration uint64 }

// call is what a request needs, and its name in the audit log.
type call struct {
	action, permission string
	human              bool
}

var (
	callEnqueue   = call{"enqueue", domain.PermQueueEnqueue, false}
	callReorder   = call{"reorder", domain.PermQueueReorder, false}
	callChallenge = call{"confirmation_challenge", domain.PermQueueConfirmStart, true}
	callConfirm   = call{"confirm_start", domain.PermQueueConfirmStart, true}
	callReconcile = call{"reconcile_dispatch", domain.PermQueueReconcile, true}
	callPause     = call{"pause", domain.PermQueueControl, false}
	callCancel    = call{"cancel", domain.PermQueueControl, false}
	callResume    = call{"resume", domain.PermQueueControl, true}
	callStop      = call{"emergency_stop", domain.PermQueueEmergencyStop, false}
)

// allowed checks what c needs for a call beyond reading the queue: first the
// permission, then that a person makes it. It is asked again when a start or a
// resume is used up.
func (q *QueueService) allowed(ctx context.Context, c domain.Caller, need call, printerID string) error {
	if !q.cfg.Auth.MayUseQueue(ctx, c, need.permission, printerID) || need.human && !c.InteractiveHuman() {
		return domain.ErrAccessDenied
	}
	return nil
}

func (q *QueueService) mayRead(ctx context.Context, c domain.Caller, printerID string) bool {
	return q.cfg.Auth.MayUseQueue(ctx, c, domain.PermQueueRead, printerID)
}

// onPrinter runs a call about a printer: access first, then run. A refusal is
// audited.
func (q *QueueService) onPrinter(ctx context.Context, c domain.Caller, id string, need call, run func(p *queuePrinter) error) (err error) {
	p := q.printer(id)
	if p == nil {
		return domain.ErrPrinterNotFound
	}
	defer func() { q.refused(ctx, p, domain.AuditPrinter, id, need, c, err) }()
	if !q.mayRead(ctx, c, id) {
		return domain.ErrPrinterNotFound
	}
	if err := q.allowed(ctx, c, need, id); err != nil {
		return err
	}
	return run(p)
}

// onJob is onPrinter for a job.
func (q *QueueService) onJob(ctx context.Context, c domain.Caller, id string, need call, run func(p *queuePrinter) error) (err error) {
	j, _, err := q.cfg.Store.GetPrintJob(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrJobNotFound
	}
	if err != nil {
		return err
	}
	p := q.printer(j.PrinterID)
	if p == nil {
		return domain.ErrJobNotFound
	}
	defer func() { q.refused(ctx, p, domain.AuditJob, id, need, c, err) }()
	if !q.mayRead(ctx, c, p.info.ID) {
		return domain.ErrJobNotFound
	}
	if err := q.allowed(ctx, c, need, p.info.ID); err != nil {
		return err
	}
	return run(p)
}

// refusal is an error with what only the audit log says about it.
type refusal struct {
	error
	why string
}

func (r refusal) Unwrap() error { return r.error }

func refusalEvent(kind, id string, need call, c domain.Caller, err error) domain.AuditEvent {
	meta := map[string]string{"result": "refused", "code": "error"}
	var conflict *domain.QueueConflict
	switch {
	case errors.As(err, &conflict):
		meta["code"] = conflict.Code
	case errors.Is(err, domain.ErrAccessDenied):
		meta["code"] = "access_denied"
	case errors.Is(err, domain.ErrPrinterNotFound), errors.Is(err, domain.ErrJobNotFound):
		meta["code"] = "not_readable"
	case errors.Is(err, domain.ErrBadRequest):
		meta["code"] = "bad_request"
	case errors.Is(err, domain.ErrArtifactNotFound):
		meta["code"] = "artifact_not_found"
	}
	var r refusal
	if errors.As(err, &r) {
		meta["why"] = r.why
	}
	return domain.AuditEvent{EntityType: kind, EntityID: id, Action: need.action, Actor: c.Actor(), Metadata: meta}
}

func (q *QueueService) refused(ctx context.Context, p *queuePrinter, kind, id string, need call, c domain.Caller, err error) {
	if err == nil {
		return
	}
	ctx, cancel := lasting(ctx)
	defer cancel()
	if aerr := q.cfg.Store.AppendAudit(ctx, p.info.ID, refusalEvent(kind, id, need, c, err)); aerr != nil {
		q.log.Error("auditing a refused request failed", "printer_id", p.info.ID, "action", need.action, "error", aerr)
	}
}

// lasting is a context for a change that must not be cut off with its request:
// it would not be known whether it was stored.
func lasting(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), queueStoreTimeout)
}

// view returns a job as it is now.
func (q *QueueService) view(ctx context.Context, p *queuePrinter, id string) (*JobView, error) {
	var out *JobView
	err := q.locked(ctx, p, func(sight) error {
		j, version, err := q.cfg.Store.GetPrintJob(ctx, id)
		if err == nil {
			out = p.view(j, version, q.cfg.Now(), q.cfg.MaxAge)
		}
		return err
	})
	return out, err
}

// Get returns a job. It fails with domain.ErrJobNotFound, whether there is
// none or c may not read it.
func (q *QueueService) Get(ctx context.Context, c domain.Caller, id string) (*JobView, error) {
	j, _, err := q.cfg.Store.GetPrintJob(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	if err != nil || q.printer(j.PrinterID) == nil || !q.mayRead(ctx, c, j.PrinterID) {
		return nil, domain.ErrJobNotFound
	}
	return q.view(ctx, q.printer(j.PrinterID), id)
}

// List returns a page of a printer's jobs. It fails with
// domain.ErrPrinterNotFound or domain.ErrBadPage.
func (q *QueueService) List(ctx context.Context, c domain.Caller, printerID string, size func() (int, error), token string) (JobPage, error) {
	p := q.printer(printerID)
	if p == nil || !q.mayRead(ctx, c, printerID) {
		return JobPage{}, domain.ErrPrinterNotFound
	}
	n, err := size()
	if err == nil {
		n, err = pageSize(n)
	}
	if err != nil {
		return JobPage{}, err
	}
	var after *domain.JobCursor
	if token != "" {
		cursor, ok := q.tokens.open(c, token)
		if after = parseJobCursor(cursor, printerID); !ok || after == nil {
			return JobPage{}, domain.ErrBadPage
		}
	}
	return q.page(ctx, c, p, after, n)
}

func (q *QueueService) page(ctx context.Context, c domain.Caller, p *queuePrinter, after *domain.JobCursor, size int) (JobPage, error) {
	var out JobPage
	err := q.locked(ctx, p, func(sight) error {
		jobs, version, err := q.cfg.Store.ListPrintJobs(ctx, p.info.ID, after, size+1)
		if err != nil {
			return err
		}
		if len(jobs) > size {
			jobs = jobs[:size]
			out.NextToken = q.tokens.seal(c, jobCursor(jobs[size-1]))
		}
		for _, j := range jobs {
			out.Jobs = append(out.Jobs, *p.view(j, version, q.cfg.Now(), q.cfg.MaxAge))
		}
		return nil
	})
	return out, err
}

func jobCursor(j *domain.PrintJob) string {
	return strings.Join([]string{j.PrinterID, strconv.Itoa(j.Position), strconv.FormatInt(j.UpdatedAt.UnixMicro(), 10), j.ID}, "|")
}

func parseJobCursor(s, printerID string) *domain.JobCursor {
	f := strings.SplitN(s, "|", 4)
	if len(f) != 4 || f[0] != printerID {
		return nil
	}
	pos, err := strconv.Atoi(f[1])
	us, err2 := strconv.ParseInt(f[2], 10, 64)
	if err != nil || err2 != nil {
		return nil
	}
	return &domain.JobCursor{Position: pos, UpdatedAt: time.UnixMicro(us), ID: f[3]}
}

// Enqueue adds a job at the end of a printer's queue. That moves nothing. read
// gives the request, and is asked only once the caller is known to have access,
// as in all methods here.
func (q *QueueService) Enqueue(ctx context.Context, c domain.Caller, printerID string, read func() (NewJob, error)) (*JobView, error) {
	var out *JobView
	err := q.onPrinter(ctx, c, printerID, callEnqueue, func(p *queuePrinter) error {
		in, err := read()
		if err != nil {
			return err
		}
		if in.PrintableArtifactID == "" || in.Options == nil {
			return domain.BadRequestf("printable_artifact_id and options are required")
		}
		if in.SourceArtifactID != nil && *in.SourceArtifactID == "" {
			return domain.BadRequestf("source_artifact_id is empty")
		}
		if err := in.Options.Check(p.info.Driver); err != nil {
			return err
		}
		file, err := q.cfg.Artifacts.Get(ctx, c, in.PrintableArtifactID)
		if err != nil {
			return err
		}
		source := ""
		if in.SourceArtifactID != nil {
			source = *in.SourceArtifactID
			if _, err := q.cfg.Artifacts.Get(ctx, c, source); err != nil {
				return err
			}
		}
		if file.Kind != domain.ArtifactGCode || file.PrinterID != "" && file.PrinterID != printerID {
			return domain.BadRequestf("printable_artifact_id is not G-code for this printer")
		}
		now := q.cfg.Now()
		j := &domain.PrintJob{
			ID: q.cfg.NewJobID(), PrinterID: printerID, SourceArtifactID: source,
			PrintableArtifactID: file.ID, PrintableSHA256: file.SHA256,
			Options: *in.Options, OptionsHash: in.Options.Hash(),
			CreatedBy: c.Subject, CreatedAt: now.UTC().Truncate(time.Microsecond),
			JobState: domain.JobState{Status: domain.JobQueued, Person: c.Person()},
		}
		err = q.locked(ctx, p, func(sight) error {
			return q.update(ctx, p, change{action: callEnqueue.action, actor: c.Actor(), job: j.ID}, func(tx *domain.QueueTx) error {
				tx.Jobs = append(tx.Jobs, j)
				return nil
			})
		})
		if err == nil {
			out, err = q.view(ctx, p, j.ID)
		}
		return err
	})
	return out, err
}

// Reorder puts the jobs that wait into a new order, and returns the first page
// of the queue.
func (q *QueueService) Reorder(ctx context.Context, c domain.Caller, printerID string, read func() (NewOrder, error)) (JobPage, error) {
	var out JobPage
	err := q.onPrinter(ctx, c, printerID, callReorder, func(p *queuePrinter) error {
		in, err := read()
		if err != nil {
			return err
		}
		if in.ExpectedVersion < 1 {
			return domain.BadRequestf("expected_queue_version is required")
		}
		err = q.locked(ctx, p, func(sight) error {
			return q.update(ctx, p, change{action: callReorder.action, actor: c.Actor(), printer: true}, func(tx *domain.QueueTx) error {
				switch {
				case tx.Fenced():
					return domain.ErrDispatchUnknown
				case tx.Version != in.ExpectedVersion:
					return domain.ErrQueueChanged
				}
				var order, waiting []*domain.PrintJob
				for _, j := range tx.Jobs {
					if j.Status.Waiting() {
						waiting = append(waiting, j)
					} else {
						order = append(order, j) // it stays the head
					}
				}
				seen := map[string]bool{}
				for _, id := range in.JobIDs {
					j := tx.Job(id)
					if j == nil || !j.Status.Waiting() || seen[id] {
						return domain.BadRequestf("job_ids must have every job that waits, each once")
					}
					seen[id] = true
					order = append(order, j)
				}
				if len(seen) != len(waiting) {
					return domain.BadRequestf("job_ids must have every job that waits, each once")
				}
				tx.Jobs = order
				return nil
			})
		})
		if err == nil {
			out, err = q.page(ctx, c, p, nil, DefaultPageSize)
		}
		return err
	})
	return out, err
}

// Challenge gives a person what to confirm for the head of the queue.
func (q *QueueService) Challenge(ctx context.Context, c domain.Caller, jobID string, read func() error) (*Challenge, error) {
	var out *Challenge
	err := q.onJob(ctx, c, jobID, callChallenge, func(p *queuePrinter) error {
		if err := read(); err != nil {
			return err
		}
		return q.locked(ctx, p, func(seen sight) error {
			token := q.cfg.NewToken()
			ch := domain.ConfirmationChallenge{
				TokenSHA256: domain.SHA256Hex([]byte(token)), PrinterID: p.info.ID, JobID: jobID, ConnectionGeneration: seen.conn,
				HumanIssuer: c.Issuer, HumanSubject: c.Subject, State: domain.ChallengeActive,
			}
			err := q.update(ctx, p, change{action: callChallenge.action, actor: c.Actor(), job: jobID}, func(tx *domain.QueueTx) error {
				j := tx.Job(jobID)
				switch {
				case tx.Fenced():
					return domain.ErrDispatchUnknown
				case j == nil || j != tx.Head() || !j.Status.Waiting():
					return domain.ErrJobState
				case !seen.startReady():
					return domain.ErrPrinterNotReady
				}
				now := q.cfg.Now() // the transaction may have waited
				if same, fresh := p.still(seen, now, q.cfg.MaxAge); !same || !fresh {
					return domain.ErrPrinterNotReady
				}
				ch.ExpiresAt = now.Add(q.cfg.ChallengeTTL).UTC().Truncate(time.Microsecond)
				if tx.Challenge != nil {
					tx.Challenge.State = domain.ChallengeReplaced
				}
				j.SetStatus(domain.JobAwaitingConfirmation)
				ch.PrintableSHA256, ch.OptionsHash = j.PrintableSHA256, j.OptionsHash
				tx.NewChallenge = &ch
				return nil
			})
			if err != nil {
				return err
			}
			if !p.watchChallenge(ch, seen) {
				_, err := q.settle(ctx, p)
				return errors.Join(domain.ErrPrinterNotReady, err)
			}
			out = &Challenge{Token: token, ConfirmationChallenge: ch}
			return nil
		})
	})
	return out, err
}

// ConfirmStart uses up a challenge and reserves the printer for its start,
// which Run then makes. Nothing is written to the printer before that is
// stored.
func (q *QueueService) ConfirmStart(ctx context.Context, c domain.Caller, jobID string, read func() (Confirmation, error)) (*JobView, error) {
	var out *JobView
	err := q.onJob(ctx, c, jobID, callConfirm, func(p *queuePrinter) error {
		in, err := read()
		if err != nil {
			return err
		}
		if in.Token == "" || !in.BedClear || in.ExpectedVersion < 1 || in.ExpectedConnection < 1 ||
			!domain.CheckSHA256(in.ExpectedPrintableSHA256) || !domain.CheckSHA256(in.ExpectedOptionsHash) {
			return domain.BadRequestf("a person must confirm that the bed is clear, with the token and every expected value")
		}
		if err := q.locked(ctx, p, func(seen sight) error { return q.confirm(ctx, c, p, seen, jobID, in) }); err != nil {
			return err
		}
		out, err = q.view(ctx, p, jobID)
		return err
	})
	return out, err
}

func (q *QueueService) confirm(ctx context.Context, c domain.Caller, p *queuePrinter, seen sight, jobID string, in Confirmation) error {
	digest := domain.SHA256Hex([]byte(in.Token))
	known, err := q.cfg.Store.FindChallenge(ctx, digest)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	invalid := func(why string) error { return refusal{domain.ErrConfirmationInvalid, why} }
	// ended is the answer for a challenge that something ended just now: the
	// printer, which is still not ready, or anything else.
	ended := func() error {
		if at := p.look(q.cfg.Now(), q.cfg.MaxAge); at.endedByPrinter == digest && !at.startReady() {
			return domain.ErrPrinterNotReady
		}
		return invalid(string(domain.ChallengeInvalidated))
	}
	d := &dispatch{attemptID: q.cfg.NewAttemptID(), conn: seen.conn, link: seen.link, breaks: seen.breaks}
	err = q.update(ctx, p, change{action: callConfirm.action, actor: c.Actor(), job: jobID, meta: map[string]string{
		"attempt_id": d.attemptID, "bed_clear_confirmed": "true", "printable_sha256": in.ExpectedPrintableSHA256, "options_hash": in.ExpectedOptionsHash,
		"connection_generation": strconv.FormatUint(in.ExpectedConnection, 10), "queue_version": strconv.FormatInt(in.ExpectedVersion, 10),
	}}, func(tx *domain.QueueTx) error {
		j, ch := tx.Job(jobID), tx.Challenge
		switch {
		case tx.Fenced():
			return domain.ErrDispatchUnknown
		case j == nil || !j.Status.Waiting():
			return domain.ErrJobState
		case known == nil:
			return invalid("unknown")
		case known.HumanIssuer != c.Issuer || known.HumanSubject != c.Subject:
			return invalid("other_person")
		case known.JobID != jobID || known.PrinterID != tx.PrinterID:
			return invalid("other_job")
		case known.State == domain.ChallengeInvalidated && seen.endedByPrinter == digest && !seen.startReady():
			// It ended because the printer is no longer ready, and it still is not.
			return domain.ErrPrinterNotReady
		case known.State != domain.ChallengeActive || ch == nil || ch.TokenSHA256 != digest:
			return invalid(string(known.State))
		case !q.cfg.Now().Before(ch.ExpiresAt):
			return invalid(string(domain.ChallengeExpired))
		case !p.challengeHolds(digest):
			return ended()
		case j != tx.Head(), j.Status != domain.JobAwaitingConfirmation, ch.QueueVersion != tx.Version,
			seen.conn != 0 && ch.ConnectionGeneration != seen.conn, ch.PrintableSHA256 != j.PrintableSHA256, ch.OptionsHash != j.OptionsHash:
			return invalid(string(domain.ChallengeInvalidated))
		case in.ExpectedVersion != ch.QueueVersion, in.ExpectedConnection != ch.ConnectionGeneration,
			in.ExpectedPrintableSHA256 != ch.PrintableSHA256, in.ExpectedOptionsHash != ch.OptionsHash:
			return domain.ErrConfirmationStale
		case !seen.startReady():
			return domain.ErrPrinterNotReady
		}
		// Access is checked again where the token is used up.
		if !q.mayRead(ctx, c, tx.PrinterID) {
			return domain.ErrJobNotFound
		}
		if err := q.allowed(ctx, c, callConfirm, tx.PrinterID); err != nil {
			return err
		}
		// So are the time and the printer: the transaction may have waited, and an
		// emergency stop waits for nothing.
		now := q.cfg.Now()
		switch {
		case !now.Before(ch.ExpiresAt):
			return invalid(string(domain.ChallengeExpired))
		case !p.challengeHolds(digest):
			return ended()
		case !p.look(now, q.cfg.MaxAge).startReady(), !p.unbroken(d):
			return domain.ErrPrinterNotReady
		}
		ch.State = domain.ChallengeUsed
		j.SetStatus(domain.JobDispatching)
		j.AttemptID, j.PrinterJobUUID, j.ReconciledNoID = d.attemptID, "", false
		j.PauseGen, j.PauseConn, j.PauseConsumed = 0, 0, false
		// The print counts for the person who added it. Where that was none, an agent
		// say, it counts for the one who has it started.
		if who := c.Person(); j.Person.Subject == "" {
			j.Person = who
		} else if j.Person.Issuer == who.Issuer && j.Person.Subject == who.Subject && who.Name != "" {
			j.Person.Name = who.Name
		}
		j.StartedAt, j.EndedAt, j.LastLayer = time.Time{}, time.Time{}, 0
		d.job = *j
		return nil
	})
	if err != nil {
		var conflict *domain.QueueConflict
		if !errors.As(err, &conflict) {
			// It may have been stored all the same: then nothing will start it.
			p.push(queueEvent{kind: eventOrphan})
		}
		return err
	}
	p.reserve(d)
	return nil
}

// Reconcile ends the fence with what a person found at the printer. It sends
// nothing to it.
func (q *QueueService) Reconcile(ctx context.Context, c domain.Caller, jobID string, read func() (Reconciliation, error)) (*JobView, error) {
	var out *JobView
	err := q.onJob(ctx, c, jobID, callReconcile, func(p *queuePrinter) error {
		in, err := read()
		if err != nil {
			return err
		}
		switch {
		case in.PrinterID != p.info.ID:
			return domain.BadRequestf("printer_id is not the printer of the job")
		case len(in.Note) > maxNote:
			return domain.BadRequestf("the note is longer than %d bytes", maxNote)
		case in.ObservedUUID != nil && *in.ObservedUUID == "":
			return domain.BadRequestf("observed_printer_job_uuid is empty")
		}
		meta := map[string]string{"outcome": "not_running", "note": in.Note}
		if in.Running {
			meta["outcome"] = "running"
		}
		if in.ObservedUUID != nil {
			meta["observed_printer_job_uuid"] = *in.ObservedUUID
		}
		err = q.locked(ctx, p, func(seen sight) error {
			paused := false
			err := q.update(ctx, p, change{action: callReconcile.action, actor: c.Actor(), job: jobID, meta: meta}, func(tx *domain.QueueTx) error {
				j := tx.Job(jobID)
				if j == nil || j.Status != domain.JobDispatchUnknown {
					return domain.ErrJobState
				}
				if err := q.allowed(ctx, c, callReconcile, tx.PrinterID); err != nil {
					return err
				}
				if !in.Running {
					if in.ObservedUUID != nil && *in.ObservedUUID == j.PrinterJobUUID {
						return domain.ErrAttemptMismatch
					}
					j.SetStatus(domain.JobFailed)
					return nil
				}
				if !seen.fresh || !seen.obs.Running() {
					return domain.ErrPrinterNotReady
				}
				match, conflict, err := correlate(tx, seen.obs, j)
				if err != nil {
					return err
				}
				given := ""
				if in.ObservedUUID != nil {
					given = *in.ObservedUUID
				}
				if conflict || given != seen.obs.PrinterJobUUID {
					return domain.ErrAttemptMismatch
				}
				if same, fresh := p.still(seen, q.cfg.Now(), q.cfg.MaxAge); !same || !fresh {
					return domain.ErrPrinterNotReady
				}
				if given != "" {
					j.PrinterJobUUID = given
				}
				j.ReconciledNoID = !match && given == ""
				if paused = seen.obs.Paused(); paused {
					j.SetStatus(domain.JobPaused)
					p.notePause(tx, j)
				} else {
					j.SetStatus(domain.JobPrinting)
				}
				return nil
			})
			if err == nil {
				p.pauseSeen = paused
			}
			return err
		})
		if err == nil {
			out, err = q.view(ctx, p, jobID)
		}
		return err
	})
	return out, err
}

// Pause asks the printer to pause a print.
func (q *QueueService) Pause(ctx context.Context, c domain.Caller, jobID string, read func() error) (*JobView, error) {
	return q.control(ctx, c, jobID, callPause, func() (Resume, error) { return Resume{}, read() })
}

// Cancel takes a job that waits out of the queue, or asks the printer to stop
// a print.
func (q *QueueService) Cancel(ctx context.Context, c domain.Caller, jobID string, read func() error) (*JobView, error) {
	return q.control(ctx, c, jobID, callCancel, func() (Resume, error) { return Resume{}, read() })
}

// Resume lets a print go on from the pause that a person was shown.
func (q *QueueService) Resume(ctx context.Context, c domain.Caller, jobID string, read func() (Resume, error)) (*JobView, error) {
	return q.control(ctx, c, jobID, callResume, func() (Resume, error) {
		in, err := read()
		if err == nil && (in.PauseGeneration == 0 || in.ConnectionGeneration == 0) {
			err = domain.BadRequestf("expected_pause_generation and expected_connection_generation are required")
		}
		return in, err
	})
}

func (q *QueueService) control(ctx context.Context, c domain.Caller, jobID string, need call, read func() (Resume, error)) (*JobView, error) {
	var out *JobView
	err := q.onJob(ctx, c, jobID, need, func(p *queuePrinter) error {
		in, err := read()
		if err != nil {
			return err
		}
		if err := q.locked(ctx, p, func(seen sight) error { return q.command(ctx, c, p, seen, jobID, need, in) }); err != nil {
			return err
		}
		out, err = q.view(ctx, p, jobID)
		return err
	})
	return out, err
}

var controlFrom = map[string][]domain.JobStatus{
	callPause.action:  {domain.JobPrinting},
	callResume.action: {domain.JobPaused},
	callCancel.action: {domain.JobPrinting, domain.JobPaused},
}

// command checks a control, audits it, and sends it once. It holds the
// printer's lock throughout, so of requests that overlap one gets through.
func (q *QueueService) command(ctx context.Context, c domain.Caller, p *queuePrinter, seen sight, jobID string, need call, in Resume) error {
	send, resume, gone := true, need == callResume, domain.ErrPrinterNotReady
	if resume {
		gone = domain.ErrResumeStale
	}
	err := q.update(ctx, p, change{action: need.action, actor: c.Actor(), job: jobID}, func(tx *domain.QueueTx) error {
		j := tx.Job(jobID)
		switch {
		case j == nil:
			return domain.ErrJobState
		case j.Status == domain.JobDispatchUnknown:
			return domain.ErrDispatchUnknown
		case need == callCancel && j.Status.Waiting():
			j.SetStatus(domain.JobCancelled)
			send = false
			return nil
		case !slices.Contains(controlFrom[need.action], j.Status):
			return domain.ErrJobState
		case resume && (j.PauseConsumed || in.PauseGeneration != j.PauseGen || in.ConnectionGeneration != j.PauseConn || j.PauseConn != tx.ConnGen):
			return domain.ErrResumeStale
		case !seen.fresh, !seen.control, resume && !seen.obs.Resumable():
			return domain.ErrPrinterNotReady
		}
		match, _, err := correlate(tx, seen.obs, j)
		if err != nil {
			return err
		}
		if !match {
			return domain.ErrAttemptMismatch
		}
		if resume {
			// Access is checked again where the pause is used up.
			if !q.mayRead(ctx, c, tx.PrinterID) {
				return domain.ErrJobNotFound
			}
			if err := q.allowed(ctx, c, need, tx.PrinterID); err != nil {
				return err
			}
		}
		// The transaction may have waited, and an emergency stop waits for nothing.
		switch same, fresh := p.still(seen, q.cfg.Now(), q.cfg.MaxAge); {
		case !same:
			return gone
		case !fresh:
			return domain.ErrPrinterNotReady
		}
		if resume {
			j.PauseConsumed = true
		}
		return nil
	})
	if err != nil || !send {
		return err
	}
	if resume {
		p.pauseSeen = false // one that is still there is a new pause
		if q.cfg.BeforeMotion != nil {
			q.cfg.BeforeMotion(need.action)
		}
	}
	sent, err := p.sendIf(seen, q.cfg.Now(), q.cfg.MaxAge, func(d domain.QueueDriver) error {
		switch need {
		case callPause:
			return d.SendPause(seen.link)
		case callResume:
			return d.SendResume(seen.link)
		}
		return d.SendCancel(seen.link)
	})
	switch {
	case !sent, errors.Is(err, domain.ErrNotSent):
		return gone
	case err != nil:
		return &domain.Error{Kind: domain.ErrConnectionLost, Msg: "it is not known whether the printer got the command", Cause: err}
	}
	return nil
}

// EmergencyStop stops a printer. It waits for nothing but the sending: no
// upload, no start, no lock that they hold, and no database. Everything it ends
// is over from the moment it is authorized, whether or not it can be sent. It
// fails with domain.ErrStopNotSent, and is then not kept for later.
func (q *QueueService) EmergencyStop(ctx context.Context, c domain.Caller, printerID string, read func() error) error {
	p := q.printer(printerID)
	if p == nil {
		return domain.ErrPrinterNotFound
	}
	err := q.allowed(ctx, c, callStop, printerID)
	if err != nil && !q.mayRead(ctx, c, printerID) {
		err = domain.ErrPrinterNotFound
	}
	if err == nil {
		err = read()
	}
	if err != nil {
		p.push(queueEvent{kind: eventAudit, audit: refusalEvent(domain.AuditPrinter, printerID, callStop, c, err)})
		return err
	}
	p.stop(c.Actor())
	result := "sent"
	if p.driver == nil {
		err = domain.ErrStopNotSent
	} else {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
		defer cancel()
		if serr := p.driver.SendEmergencyStop(sctx); serr != nil {
			q.log.Error("the emergency stop could not be sent", "printer_id", printerID, "error", serr)
			err = domain.ErrStopNotSent
		}
	}
	if err != nil {
		result = "not_sent"
	}
	p.push(queueEvent{kind: eventAudit, audit: domain.AuditEvent{
		EntityType: domain.AuditPrinter, EntityID: printerID, Action: "emergency_stop_result", Actor: c.Actor(), Metadata: map[string]string{"result": result},
	}})
	return err
}
