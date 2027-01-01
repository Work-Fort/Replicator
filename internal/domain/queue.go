package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

// The print queue: one per printer. Its rules are those of the contract
// workfort.replicator.v1 (queue.proto).

// JobStatus is where a print job is between being added and its end.
type JobStatus string

// The statuses, as the store keeps them.
const (
	JobQueued               JobStatus = "queued"
	JobAwaitingConfirmation JobStatus = "awaiting_confirmation"
	JobDispatching          JobStatus = "dispatching"
	JobPrinting             JobStatus = "printing"
	JobPaused               JobStatus = "paused"
	JobCompleted            JobStatus = "completed"
	JobFailed               JobStatus = "failed"
	JobCancelled            JobStatus = "cancelled"
	// JobDispatchUnknown: the print may be running. It fences the printer and
	// its queue until the printer reports the attempt, or a person reconciles.
	JobDispatchUnknown JobStatus = "dispatch_unknown"
)

// Ended reports whether the job has left the queue.
func (s JobStatus) Ended() bool {
	return s == JobCompleted || s == JobFailed || s == JobCancelled
}

// Waiting reports whether nothing was started for the job yet.
func (s JobStatus) Waiting() bool { return s == JobQueued || s == JobAwaitingConfirmation }

// SlotMapping is the material slot one tool of the G-code uses.
type SlotMapping struct {
	Tool   int32 `json:"tool"`
	UnitID int32 `json:"unit_id"`
	SlotID int32 `json:"slot_id"`
}

// PrintOptions are the options of one start. They never change once the job
// is in the queue. The JSON form is the canonical one: every field is there.
type PrintOptions struct {
	BedType       string        `json:"bed_type"`
	BedLeveling   bool          `json:"bed_leveling"`
	BedLevelForce bool          `json:"bed_level_force"`
	Timelapse     bool          `json:"timelapse"`
	SlotMap       []SlotMapping `json:"slot_map"`
	// AutoRefill nil leaves the printer's setting as it is.
	AutoRefill *bool `json:"auto_refill"`
}

// Hash is the SHA-256 of the canonical form in lower-case hex: every field,
// the slots in the order of their tools, and an absent AutoRefill (null)
// apart from false.
func (o PrintOptions) Hash() string {
	o.SlotMap = append([]SlotMapping{}, o.SlotMap...)
	slices.SortStableFunc(o.SlotMap, func(a, b SlotMapping) int { return int(a.Tool) - int(b.Tool) })
	b, _ := json.Marshal(o) // it has nothing that cannot be encoded
	return SHA256Hex(b)
}

// SHA256Hex is the SHA-256 of b in lower-case hex.
func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// queueBedTypes are the plates each driver knows, by the names the contract
// uses.
var queueBedTypes = map[PrinterDriver][]string{
	DriverElegooCC2: {"Textured PEI Plate", "Smooth Plate"},
	DriverFake:      {"Textured PEI Plate", "Smooth Plate"},
	DriverBambuLAN:  {"Textured PEI Plate", "Smooth Plate"},
}

// Check fails with ErrBadRequest unless driver d can print with o.
func (o PrintOptions) Check(d PrinterDriver) error {
	if !slices.Contains(queueBedTypes[d], o.BedType) {
		return BadRequestf("options.bed_type is not a plate of this printer")
	}
	if d == DriverBambuLAN && (o.BedLevelForce || o.AutoRefill != nil) {
		return BadRequestf("options.bed_level_force and options.auto_refill are not for this printer")
	}
	tools := map[int32]bool{}
	for _, m := range o.SlotMap {
		if m.Tool < 0 || m.UnitID < 0 || m.SlotID < 0 {
			return BadRequestf("options.slot_map has a negative number")
		}
		if tools[m.Tool] {
			return BadRequestf("options.slot_map has a tool twice")
		}
		tools[m.Tool] = true
	}
	return nil
}

// JobState is what changes of a job.
type JobState struct {
	Status JobStatus
	// Position is the place in the queue from 1, 0 once the job has ended.
	Position int
	// FenceReason is a code, set exactly while Status is JobDispatchUnknown.
	FenceReason string
	// AttemptID names the last start that was confirmed, and PrinterJobUUID
	// is the printer's own ID of it, "" while it is not known.
	AttemptID, PrinterJobUUID string
	// ReconciledNoID: only the word of a person ties the print to the job.
	ReconciledNoID bool
	// PauseGen and PauseConn name the last pause that was observed, 0 for
	// none. PauseConsumed: it was resumed, or an emergency stop ended it.
	PauseGen, PauseConn uint64
	PauseConsumed       bool
	// Person is whom the print counts for, nobody where no person asked for it or
	// confirmed it.
	Person Person
	// StartedAt and EndedAt are when the printer began and ended the print. Zero:
	// it did not, or that is not known.
	StartedAt, EndedAt time.Time
	// LastLayer is the last one that the printer reported, 0 where it is not known.
	LastLayer int
	UpdatedAt time.Time
}

// Duration is how long the print took, and whether that is known.
func (s JobState) Duration() (time.Duration, bool) {
	if s.StartedAt.IsZero() || s.EndedAt.IsZero() {
		return 0, false
	}
	return max(s.EndedAt.Sub(s.StartedAt), 0), true
}

// PrintJob is one print of one file on one printer.
type PrintJob struct {
	ID, PrinterID string
	// SourceArtifactID is "" when it is not known.
	SourceArtifactID    string
	PrintableArtifactID string
	// PrintableSHA256 is the digest of the exact bytes the printer gets.
	PrintableSHA256 string
	Options         PrintOptions
	OptionsHash     string
	CreatedBy       string
	CreatedAt       time.Time
	JobState
}

// Fence makes it unknown whether the job's print runs.
func (j *PrintJob) Fence(reason string) {
	j.Status, j.FenceReason = JobDispatchUnknown, reason
}

// SetStatus moves the job to a status other than JobDispatchUnknown.
func (j *PrintJob) SetStatus(s JobStatus) { j.Status, j.FenceReason = s, "" }

// ChallengeState is what became of a confirmation challenge.
type ChallengeState string

// The states. Only an active challenge can be confirmed, and there is one per
// printer at most.
const (
	ChallengeActive      ChallengeState = "active"
	ChallengeUsed        ChallengeState = "used"
	ChallengeReplaced    ChallengeState = "replaced"
	ChallengeInvalidated ChallengeState = "invalidated"
	ChallengeExpired     ChallengeState = "expired"
)

// ConfirmationChallenge is what one person can confirm, once.
type ConfirmationChallenge struct {
	// TokenSHA256 is the digest of the token. The token itself is only in the
	// answer to the person.
	TokenSHA256               string
	PrinterID, JobID          string
	QueueVersion              int64
	ConnectionGeneration      uint64
	PrintableSHA256           string
	OptionsHash               string
	HumanIssuer, HumanSubject string
	ExpiresAt                 time.Time
	State                     ChallengeState
}

// AuditEvent is one entry of the audit log about the queue.
type AuditEvent struct {
	// EntityType is AuditJob or AuditPrinter, and EntityID its ID.
	EntityType, EntityID string
	From, To             string
	Action               string
	Actor                Actor
	// Metadata has details. It never holds a confirmation token or the text of
	// an error.
	Metadata map[string]string
}

// The kinds of entities in the audit log.
const (
	AuditJob     = "print_job"
	AuditPrinter = "printer"
)

// QueueTx is one printer's queue inside a transaction. Changes to it are
// stored together when the function that got it succeeds, and not at all
// otherwise.
type QueueTx struct {
	PrinterID string
	// Version, ConnGen and PauseGen only ever grow.
	Version           int64
	ConnGen, PauseGen uint64
	// Jobs are those in the queue, by position. A new one is appended.
	Jobs []*PrintJob
	// Challenge is the active challenge, nil without one.
	Challenge *ConfirmationChallenge
	// NewChallenge, if set, is stored after Challenge.
	NewChallenge *ConfirmationChallenge
	// Audit are the events to store.
	Audit []AuditEvent
	// LoadJob reads a job of this printer that has ended; changes to it are
	// stored too. It fails with ErrNotFound.
	LoadJob func(id string) (*PrintJob, error)
	// UUIDOfOther reports whether another job of this printer has the
	// printer's job UUID.
	UUIDOfOther func(jobID, uuid string) (bool, error)
}

// Job returns a job that is in the queue, or nil.
func (tx *QueueTx) Job(id string) *PrintJob {
	for _, j := range tx.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// Head returns the head of the queue, or nil.
func (tx *QueueTx) Head() *PrintJob {
	for _, j := range tx.Jobs {
		if !j.Status.Ended() {
			return j
		}
	}
	return nil
}

// Fenced reports whether it is not known what the printer does.
func (tx *QueueTx) Fenced() bool {
	h := tx.Head()
	return h != nil && h.Status == JobDispatchUnknown
}

// JobCursor is a place in the list of jobs, just after the one it names.
type JobCursor struct {
	// Position is that of a job in the queue; 0: one that has ended.
	Position  int
	UpdatedAt time.Time
	ID        string
}

// QueueStore keeps the print queues.
type QueueStore interface {
	// RegisterPrinter makes the printer known, if it is not yet. It does not
	// make it the daemon's own.
	RegisterPrinter(ctx context.Context, p PrinterInfo) error
	// UpdateQueue runs change on the printer's queue in one transaction, one at
	// a time per printer. change must not call the store.
	UpdateQueue(ctx context.Context, printerID string, change func(tx *QueueTx) error) error
	// GetPrintJob returns a job and the version of its queue, or ErrNotFound.
	GetPrintJob(ctx context.Context, id string) (*PrintJob, int64, error)
	// ListPrintJobs returns up to limit jobs after the cursor (nil: from the
	// start) and the queue's version: those in the queue by position, then those
	// that ended, newest first, then by ID.
	ListPrintJobs(ctx context.Context, printerID string, after *JobCursor, limit int) ([]*PrintJob, int64, error)
	// FindChallenge returns the challenge with a token digest, in whatever state
	// it is, or ErrNotFound.
	FindChallenge(ctx context.Context, tokenSHA256 string) (*ConfirmationChallenge, error)
	// AppendAudit stores events that go with no change of the queue.
	AppendAudit(ctx context.Context, printerID string, events ...AuditEvent) error
}

// The permissions of the queue, each for one printer. None includes another,
// and none comes with a permission for the status or the artifacts.
const (
	PermQueueRead          = "queue:read"
	PermQueueEnqueue       = "queue:enqueue"
	PermQueueReorder       = "queue:reorder"
	PermQueueControl       = "queue:control"
	PermQueueConfirmStart  = "queue:confirm_start"
	PermQueueReconcile     = "queue:reconcile"
	PermQueueEmergencyStop = "queue:emergency_stop"
)

// QueuePermissions are all of them.
var QueuePermissions = []string{
	PermQueueRead, PermQueueEnqueue, PermQueueReorder, PermQueueControl,
	PermQueueConfirmStart, PermQueueReconcile, PermQueueEmergencyStop,
}

// QueueAuthorizer decides what a caller may do with a printer's queue. It
// answers from memory: the emergency stop asks it, too.
type QueueAuthorizer interface {
	MayUseQueue(ctx context.Context, c Caller, permission, printerID string) bool
}

// ArtifactObjectReader reads the bytes of a stored file, for the printer.
type ArtifactObjectReader interface {
	// OpenObject fails with ErrArtifactNotFound if there is no such object.
	OpenObject(ctx context.Context, area, version string) (io.ReadCloser, error)
}

// QueueConflict is a request that does not fit the state now. Its code is
// part of the contract.
type QueueConflict struct {
	Code string
	Msg  string
}

func (e *QueueConflict) Error() string { return "queue conflict: " + e.Code }

// Public implements PublicError.
func (e *QueueConflict) Public() string { return e.Msg }

// The conflicts of the queue.
var (
	ErrQueueChanged        = &QueueConflict{"queue_changed", "the queue has changed"}
	ErrJobState            = &QueueConflict{"job_state", "the job is not in a status that allows this"}
	ErrPrinterNotReady     = &QueueConflict{"printer_not_ready", "the printer is not known to be ready for this"}
	ErrDispatchUnknown     = &QueueConflict{"dispatch_unknown", "it is not known whether the last start took effect: a person has to look at the printer"}
	ErrConfirmationInvalid = &QueueConflict{"confirmation_invalid", "the confirmation is not valid, or no longer"}
	ErrConfirmationStale   = &QueueConflict{"confirmation_stale", "the confirmation is for other values than those expected"}
	ErrResumeStale         = &QueueConflict{"resume_stale", "that pause is over, or was already resumed"}
	ErrAttemptMismatch     = &QueueConflict{"attempt_mismatch", "what the printer reports is not known to be this print"}
)

var (
	// ErrJobNotFound: there is no such job, or the caller may not read it. The
	// two are never told apart.
	ErrJobNotFound = errors.New("print job not found")
	// ErrStopNotSent: the emergency stop could not be sent, and will not be.
	ErrStopNotSent = errors.New("emergency stop not sent")
)

// CheckSHA256 reports whether s is a SHA-256 in lower-case hex.
func CheckSHA256(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }
