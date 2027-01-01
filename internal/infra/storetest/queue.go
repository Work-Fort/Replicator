package storetest

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

var queueSHA = strings.Repeat("a", 64)

func queueJob(id string, status domain.JobStatus, position int, at time.Time) *domain.PrintJob {
	off := false
	o := domain.PrintOptions{BedType: "Smooth Plate", SlotMap: []domain.SlotMapping{{Tool: 1, UnitID: 2, SlotID: 3}}, AutoRefill: &off}
	return &domain.PrintJob{
		ID: id, PrinterID: printerA, SourceArtifactID: "art_model", PrintableArtifactID: "art_gcode", PrintableSHA256: queueSHA,
		Options: o, OptionsHash: o.Hash(), CreatedBy: "agent-7", CreatedAt: at,
		JobState: domain.JobState{Status: status, Position: position, UpdatedAt: at},
	}
}

// queueStore is a store with printer A, and its database.
func queueStore(t *testing.T, b Backend) (domain.Store, *sql.DB) {
	t.Helper()
	s, db := pair(t, b)
	if err := s.RegisterPrinter(t.Context(), domain.PrinterInfo{ID: printerA, DisplayName: "A", Driver: domain.DriverFake}); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func updateQueue(t *testing.T, s domain.Store, f func(tx *domain.QueueTx) error) {
	t.Helper()
	if err := s.UpdateQueue(t.Context(), printerA, f); err != nil {
		t.Fatal(err)
	}
}

// testQueue: what a change stores comes back as it was, together with its
// audit entries.
func testQueue(t *testing.T, b Backend) {
	s, db := queueStore(t, b)
	at := time.Date(2026, 12, 30, 5, 0, 0, 123000, time.UTC)
	one, two := queueJob("pjob_1", domain.JobAwaitingConfirmation, 1, at), queueJob("pjob_2", domain.JobQueued, 2, at)
	two.Options.AutoRefill, two.SourceArtifactID = nil, ""
	ch := &domain.ConfirmationChallenge{
		TokenSHA256: strings.Repeat("b", 64), PrinterID: printerA, JobID: "pjob_1", QueueVersion: 2, ConnectionGeneration: 5, PrintableSHA256: queueSHA,
		OptionsHash: one.OptionsHash, HumanIssuer: "https://id.example.com", HumanSubject: "usr_kim", ExpiresAt: at.Add(time.Minute), State: domain.ChallengeActive,
	}
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		if tx.Version != 1 || tx.ConnGen != 0 || tx.PauseGen != 0 || len(tx.Jobs) != 0 || tx.Challenge != nil || tx.PrinterID != printerA {
			t.Errorf("a new queue: %+v", tx)
		}
		tx.Version, tx.ConnGen, tx.PauseGen = 2, 5, 3
		tx.Jobs = []*domain.PrintJob{one, two}
		tx.NewChallenge = ch
		tx.Audit = []domain.AuditEvent{{
			EntityType: domain.AuditJob, EntityID: "pjob_1", From: "queued", To: "awaiting_confirmation", Action: "confirmation_challenge",
			Actor: domain.Actor{Issuer: "https://id.example.com", Subject: "usr_kim", Type: domain.ActorHuman}, Metadata: map[string]string{"k": "v"},
		}}
		return nil
	})
	for _, want := range []*domain.PrintJob{one, two} {
		got, version, err := s.GetPrintJob(t.Context(), want.ID)
		if err != nil || version != 2 || !reflect.DeepEqual(got, want) {
			t.Errorf("job %+v (version %d, %v), want %+v", got, version, err, want)
		}
	}
	if got, err := s.FindChallenge(t.Context(), ch.TokenSHA256); err != nil || !reflect.DeepEqual(got, ch) {
		t.Errorf("challenge %+v (%v), want %+v", got, err, ch)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions WHERE actor_issuer = 'https://id.example.com' AND actor_subject = 'usr_kim' AND actor_type = 'human' AND entity_id = 'pjob_1'`); n != 1 {
		t.Errorf("%d audit entries, want 1", n)
	}

	// All of it together, or nothing.
	broken := errors.New("no")
	err := s.UpdateQueue(t.Context(), printerA, func(tx *domain.QueueTx) error {
		tx.Version, tx.Jobs[0].Status, tx.Challenge.State = 9, domain.JobQueued, domain.ChallengeUsed
		tx.Audit = append(tx.Audit, domain.AuditEvent{EntityType: domain.AuditPrinter, EntityID: printerA, Action: "x", Actor: domain.DaemonActor})
		return broken
	})
	if !errors.Is(err, broken) {
		t.Errorf("error %v", err)
	}
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		if tx.Version != 2 || tx.ConnGen != 5 || tx.PauseGen != 3 || len(tx.Jobs) != 2 || tx.Jobs[0].Status != domain.JobAwaitingConfirmation || tx.Challenge == nil {
			t.Errorf("after a change that failed: %+v", tx)
		}
		j := tx.Job("pjob_1")
		j.SetStatus(domain.JobDispatching)
		j.AttemptID, j.PrinterJobUUID, j.ReconciledNoID, j.PauseGen, j.PauseConn, j.PauseConsumed = "attempt_1", "uuid-1", true, 3, 5, true
		j.Person, j.StartedAt, j.LastLayer = domain.Person{Issuer: "https://id.example.com", Subject: "usr_kim", Name: "Kim"}, at, 4
		*one = *j
		tx.Challenge.State = domain.ChallengeUsed
		return nil
	})
	if got, _, err := s.GetPrintJob(t.Context(), "pjob_1"); err != nil || !reflect.DeepEqual(got, one) {
		t.Errorf("job %+v (%v), want %+v", got, err, one)
	}
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		if tx.Challenge != nil {
			t.Errorf("a used challenge is active: %+v", tx.Challenge)
		}
		for id, want := range map[string]bool{"pjob_1": false, "pjob_2": true} {
			if other, err := tx.UUIDOfOther(id, "uuid-1"); err != nil || other != want {
				t.Errorf("UUID of another job than %s: %v (%v)", id, other, err)
			}
		}
		j := tx.Job("pjob_1")
		j.SetStatus(domain.JobFailed)
		j.Position, tx.Jobs[1].Position = 0, 1
		return nil
	})
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		if len(tx.Jobs) != 1 || tx.Head().ID != "pjob_2" {
			t.Errorf("jobs %+v", tx.Jobs)
		}
		j, err := tx.LoadJob("pjob_1")
		if err != nil || j.Status != domain.JobFailed {
			t.Errorf("ended job %+v (%v)", j, err)
			return nil
		}
		j.PrinterJobUUID = "uuid-2"
		if _, err := tx.LoadJob("pjob_none"); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("no such job: %v", err)
		}
		return nil
	})
	if got, _, err := s.GetPrintJob(t.Context(), "pjob_1"); err != nil || got.PrinterJobUUID != "uuid-2" {
		t.Errorf("a change of an ended job: %+v (%v)", got, err)
	}
	if _, _, err := s.GetPrintJob(t.Context(), "pjob_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no such job: %v", err)
	}
	if _, err := s.FindChallenge(t.Context(), queueSHA); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("no such challenge: %v", err)
	}
	if err := s.AppendAudit(t.Context(), printerA, domain.AuditEvent{EntityType: domain.AuditPrinter, EntityID: printerA, Action: "refused", Actor: domain.DaemonActor}); err != nil {
		t.Error(err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions`); n != 2 {
		t.Errorf("%d audit entries, want 2", n)
	}
}

// testQueueInvariants: the database itself refuses two running jobs, two
// active challenges, a fence without a reason, and an ended job with a place.
func testQueueInvariants(t *testing.T, b Backend) {
	s, _ := queueStore(t, b)
	at := time.Now().UTC().Truncate(time.Microsecond)
	noReason := queueJob("pjob_f", domain.JobDispatchUnknown, 1, at)
	for name, jobs := range map[string][]*domain.PrintJob{
		"two running":        {queueJob("pjob_a", domain.JobPrinting, 1, at), queueJob("pjob_b", domain.JobDispatching, 2, at)},
		"fence and running":  {queueJob("pjob_a", domain.JobPrinting, 1, at), func() *domain.PrintJob { j := queueJob("pjob_b", "", 2, at); j.Fence("x"); return j }()},
		"no reason":          {noReason},
		"ended with a place": {queueJob("pjob_a", domain.JobCompleted, 1, at)},
		"no place":           {queueJob("pjob_a", domain.JobQueued, 0, at)},
	} {
		if err := s.UpdateQueue(t.Context(), printerA, func(tx *domain.QueueTx) error { tx.Jobs = append(tx.Jobs, jobs...); return nil }); err == nil {
			t.Errorf("%s: stored", name)
		}
	}
	challenge := func(c string) *domain.ConfirmationChallenge {
		return &domain.ConfirmationChallenge{
			TokenSHA256: strings.Repeat(c, 64), PrinterID: printerA, JobID: "pjob_1", QueueVersion: 1, ConnectionGeneration: 1, PrintableSHA256: queueSHA, OptionsHash: queueSHA,
			HumanIssuer: "i", HumanSubject: "s", ExpiresAt: at, State: domain.ChallengeActive,
		}
	}
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		tx.Jobs, tx.NewChallenge = append(tx.Jobs, queueJob("pjob_1", domain.JobAwaitingConfirmation, 1, at)), challenge("1")
		return nil
	})
	if err := s.UpdateQueue(t.Context(), printerA, func(tx *domain.QueueTx) error { tx.NewChallenge = challenge("2"); return nil }); err == nil {
		t.Error("two active challenges")
	}
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		tx.Challenge.State, tx.NewChallenge = domain.ChallengeReplaced, challenge("2")
		return nil
	})
	if ch, err := s.FindChallenge(t.Context(), strings.Repeat("1", 64)); err != nil || ch.State != domain.ChallengeReplaced {
		t.Errorf("replaced challenge %+v (%v)", ch, err)
	}
	if err := s.UpdateQueue(t.Context(), "prt_none", func(*domain.QueueTx) error { return nil }); err == nil {
		t.Error("a queue of a printer that is not registered")
	}
}

// testQueueList: the queue by position, then what ended, newest first and by
// ID, page by page.
func testQueueList(t *testing.T, b Backend) {
	s, _ := queueStore(t, b)
	at := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		tx.Jobs = append(tx.Jobs,
			queueJob("pjob_c", domain.JobCancelled, 0, at), queueJob("pjob_q1", domain.JobPrinting, 1, at), queueJob("pjob_b", domain.JobFailed, 0, at),
			queueJob("pjob_new", domain.JobCompleted, 0, at.Add(time.Microsecond)), queueJob("pjob_q2", domain.JobQueued, 2, at.Add(time.Hour)))
		return nil
	})
	want := []string{"pjob_q1", "pjob_q2", "pjob_new", "pjob_b", "pjob_c"}
	for size := 1; size <= 6; size++ {
		var got []string
		var after *domain.JobCursor
		for range 6 {
			page, version, err := s.ListPrintJobs(t.Context(), printerA, after, size)
			if err != nil || version != 1 {
				t.Fatalf("version %d, %v", version, err)
			}
			for _, j := range page {
				got = append(got, j.ID)
				after = &domain.JobCursor{Position: j.Position, UpdatedAt: j.UpdatedAt, ID: j.ID}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("pages of %d: %v, want %v", size, got, want)
		}
	}
}

// testQueueConcurrent: changes of one queue come one after the other, also
// from two processes.
func testQueueConcurrent(t *testing.T, b Backend) {
	dsn := b.New(t)
	stores := []domain.Store{open(t, b, dsn), open(t, b, dsn)}
	for _, s := range stores {
		if err := s.RegisterPrinter(t.Context(), domain.PrinterInfo{ID: printerA, DisplayName: "A", Driver: domain.DriverFake}); err != nil {
			t.Fatal(err)
		}
	}
	const each = 10
	var wg sync.WaitGroup
	for n, s := range stores {
		for i := range each {
			wg.Go(func() {
				if err := s.UpdateQueue(t.Context(), printerA, func(tx *domain.QueueTx) error {
					tx.Version++
					tx.Jobs = append(tx.Jobs, queueJob(fmt.Sprintf("pjob_%d_%d", n, i), domain.JobQueued, len(tx.Jobs)+1, time.Now().UTC()))
					return nil
				}); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	jobs, version, err := stores[0].ListPrintJobs(t.Context(), printerA, nil, 100)
	if err != nil || version != 1+2*each || len(jobs) != 2*each {
		t.Fatalf("version %d with %d jobs (%v)", version, len(jobs), err)
	}
	for i, j := range jobs {
		if j.Position != i+1 {
			t.Errorf("place %d is given as %d", i+1, j.Position)
		}
	}
}

// testQueueMigration: the queue's tables come and go, and nothing else
// changes with them.
func testQueueMigration(t *testing.T, b Backend) {
	dsn, db, _ := old005(t, b, history005)
	if err := b.migrate(db, 7); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, db, "")
	s := open(t, b, dsn)
	Register(t, s, printerA)
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		tx.Jobs = append(tx.Jobs, queueJob("pjob_1", domain.JobQueued, 1, time.Now().UTC()))
		return nil
	})
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions WHERE actor_issuer <> ''`); n != 0 {
		t.Errorf("%d old entries have an issuer", n)
	}
	if err := errors.Join(s.Close(), b.migrate(db, 7)); err != nil {
		t.Fatal(err)
	}
	wantSame(t, "down", snapshot(t, db, ""), before)
	for _, table := range []string{"print_jobs", "confirmation_challenges", "printer_queue_state"} {
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table).Scan(&n); err == nil {
			t.Errorf("the table %s is still there after the rollback", table)
		}
	}
	s = open(t, b, dsn) // and up again
	if jobs, _, err := s.ListPrintJobs(t.Context(), printerA, nil, 10); err != nil || len(jobs) != 0 {
		t.Errorf("jobs %v (%v)", jobs, err)
	}
}
