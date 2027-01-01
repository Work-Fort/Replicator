package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// testStats: what the statistics are made of comes back as it was stored, each
// printer's own only, and what was never stored is not there, which is not 0.
func testStats(t *testing.T, b Backend) {
	s, db := queueStore(t, b)
	ctx := t.Context()
	c, err := s.StatsCoverage(ctx, printerA)
	if err != nil || c.QueueSince.IsZero() || time.Since(c.QueueSince) > time.Minute || !c.PrintsSince.IsZero() || !c.FilamentSince.IsZero() {
		t.Errorf("a new printer: %+v, %v", c, err)
	}
	if b, err := s.StatsCoverage(ctx, printerB); err != nil || b != (domain.StatsCoverage{}) {
		t.Errorf("a printer without a queue: %+v, %v", b, err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM printer_stats WHERE filament_total_g IS NOT NULL OR prints_since_us IS NOT NULL`); n != 0 {
		t.Error("something is counted that nobody counted")
	}

	// It begins once, also when the daemon starts again.
	if err := s.RegisterPrinter(ctx, domain.PrinterInfo{ID: printerA, Driver: domain.DriverFake}); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 6, 1, 0, 0, 0, 5000, time.UTC)
	if err := s.SetPrintsSince(ctx, printerA, since); err != nil {
		t.Fatal(err)
	}
	tally := domain.PrintTally{Job: "a", TrayID: -1, AddedG: 12.5}
	for range 2 {
		if err := s.SavePrintTally(ctx, printerA, &tally); err != nil { // the second adds nothing
			t.Fatal(err)
		}
	}
	tally.AddedG = 7.5
	if err := s.SavePrintTally(ctx, printerA, &tally); err != nil {
		t.Fatal(err)
	}
	got, err := s.StatsCoverage(ctx, printerA)
	if err != nil || !got.QueueSince.Equal(c.QueueSince) || !got.PrintsSince.Equal(since) || got.FilamentTotalG != 20 || got.FilamentSince.IsZero() {
		t.Errorf("coverage %+v, %v", got, err)
	}

	at := time.Date(2026, 12, 30, 5, 0, 0, 123000, time.UTC)
	done := queueJob("pjob_done", domain.JobCompleted, 0, at)
	done.AttemptID, done.PrinterJobUUID = "attempt_1", "uuid-1"
	done.Person = domain.Person{Issuer: "https://id.example.com", Subject: "usr_kim", Name: "Kim"}
	done.StartedAt, done.EndedAt, done.LastLayer = at, at.Add(90*time.Second+time.Microsecond), 7
	never := queueJob("pjob_never", domain.JobCancelled, 0, at)
	lost := queueJob("pjob_lost", domain.JobFailed, 0, at)
	lost.StartedAt = at.Add(-time.Hour)
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		tx.Jobs = []*domain.PrintJob{done, never, lost}
		return nil
	})
	if j, _, err := s.GetPrintJob(ctx, done.ID); err != nil || !reflect.DeepEqual(j, done) {
		t.Errorf("job %+v, %v, want %+v", j, err, done)
	}
	if n := number(t, db, `SELECT duration_s FROM print_jobs WHERE job_id = 'pjob_done'`); n != 90 {
		t.Errorf("duration_s %d, want 90", n)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM print_jobs WHERE duration_s IS NULL`); n != 2 {
		t.Errorf("%d jobs without a duration, want 2", n)
	}
	// What changes of a job later is stored too.
	updateQueue(t, s, func(tx *domain.QueueTx) error {
		j, err := tx.LoadJob(lost.ID)
		if err != nil {
			return err
		}
		j.Person, j.EndedAt, j.LastLayer = done.Person, at, 3
		return nil
	})
	want := []domain.PrintRun{
		{JobID: "pjob_lost", Status: domain.JobFailed, Person: done.Person, StartedAt: lost.StartedAt, EndedAt: at, UpdatedAt: at, LastLayer: 3, PrintableArtifactID: "art_gcode"},
		{JobID: "pjob_done", AttemptID: "attempt_1", PrinterJobUUID: "uuid-1", Status: domain.JobCompleted, Person: done.Person, StartedAt: done.StartedAt, EndedAt: done.EndedAt, UpdatedAt: at, LastLayer: 7, PrintableArtifactID: "art_gcode"},
	}
	if runs, err := s.PrintRuns(ctx, printerA); err != nil || !reflect.DeepEqual(runs, want) {
		t.Errorf("prints %+v, %v, want %+v", runs, err, want)
	}
	if runs, err := s.PrintRuns(ctx, printerB); err != nil || len(runs) != 0 {
		t.Errorf("prints of another printer: %+v, %v", runs, err)
	}

	// The filament, once for each print.
	if f, err := s.FilamentTotals(ctx, printerA); err != nil || f != (domain.FilamentTotals{}) {
		t.Errorf("filament before any: %+v, %v", f, err)
	}
	use := domain.PrintFilament{PartG: 10, SupportsG: 2, FailedG: 0, PurgeG: 1.5}
	for _, f := range []*domain.PrintFilament{&use, {PartG: 99}} {
		if err := s.SavePrintFilament(ctx, printerA, done.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SavePrintFilament(ctx, printerA, lost.ID, nil); err != nil {
		t.Fatal(err)
	}
	if f, err := s.FilamentTotals(ctx, printerA); err != nil || f != (domain.FilamentTotals{PrintFilament: use, Prints: 1, Since: done.StartedAt}) {
		t.Errorf("filament %+v, %v", f, err)
	}
	if runs, err := s.PrintRuns(ctx, printerA); err != nil || !runs[0].Profiled || !runs[1].Profiled {
		t.Errorf("prints %+v, %v, want both profiled", runs, err)
	}
	if err := s.SavePrintFilament(ctx, printerB, never.ID, &use); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("filament of another printer's job: %v, want ErrNotFound", err)
	}
	if f, err := s.FilamentTotals(ctx, printerB); err != nil || f.Prints != 0 {
		t.Errorf("filament of another printer: %+v, %v", f, err)
	}

	for _, id := range []string{"no ID", domain.LegacyPrinterID, "prt_none"} {
		if s.SetPrintsSince(ctx, id, since) == nil {
			t.Errorf("stored for %s", id)
		}
	}
}

// testMaintenanceAudit: a task that is done and its event are stored together, or
// not at all.
func testMaintenanceAudit(t *testing.T, b Backend) {
	s, db := queueStore(t, b)
	ctx, at := t.Context(), time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	event := domain.AuditEvent{
		EntityType: domain.AuditPrinter, EntityID: printerA, Action: "maintenance_done",
		Actor: domain.Actor{Issuer: "https://id.example.com", Subject: "usr_kim", Type: domain.ActorHuman}, Metadata: map[string]string{"task_id": "service"},
	}
	nobody := event
	nobody.Actor = domain.Actor{}
	for i, e := range []domain.AuditEvent{event, nobody} {
		err := s.AddMaintenanceRecord(ctx, printerA, &domain.MaintenanceRecord{DoneAt: at, Basis: domain.MaintenanceBasisLive}, e)
		lerr := s.AddMaintenanceLogEntry(ctx, printerA, &domain.MaintenanceLogEntry{At: at, Basis: domain.MaintenanceBasisLive, Task: "grease"}, e)
		if failed := i == 1; (err != nil) != failed || (lerr != nil) != failed {
			t.Errorf("event %d: %v, %v", i, err, lerr)
		}
	}
	for query, want := range map[string]int64{
		`SELECT COUNT(*) FROM maintenance_records`: 1, `SELECT COUNT(*) FROM maintenance_log`: 1,
		`SELECT COUNT(*) FROM state_transitions WHERE trigger = 'maintenance_done' AND actor_subject = 'usr_kim' AND actor_type = 'human'`: 2,
	} {
		if n := number(t, db, query); n != want {
			t.Errorf("%s: %d, want %d", query, n, want)
		}
	}
}

// testStatsMigration: a database of before keeps its jobs, and nothing of them is
// made up. The way back loses the statistics only.
func testStatsMigration(t *testing.T, b Backend) {
	dsn, db, _ := old005(t, b, history005)
	if err := b.migrate(db, 10); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO printers (printer_id, created_at, updated_at) VALUES ('prt_b', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z')`)
	exec(t, db, `INSERT INTO print_jobs (job_id, printer_id, position, status, printable_artifact_id, printable_sha256, options_json, options_hash, created_by, created_us, updated_us)
		VALUES ('pjob_old', 'prt_b', 0, 'completed', 'art_gcode', '', '{}', '', 'usr_kim', 1000, 2000)`)
	before := snapshot(t, db, "")
	s := open(t, b, dsn)
	j, _, err := s.GetPrintJob(t.Context(), "pjob_old")
	if err != nil || j.CreatedBy != "usr_kim" || j.Person != (domain.Person{}) || !j.StartedAt.IsZero() || !j.EndedAt.IsZero() {
		t.Errorf("an old job: %+v, %v", j, err)
	}
	if runs, err := s.PrintRuns(t.Context(), printerB); err != nil || len(runs) != 0 {
		t.Errorf("an old job counts: %+v, %v", runs, err)
	}
	if c, err := s.StatsCoverage(t.Context(), printerB); err != nil || c != (domain.StatsCoverage{}) {
		t.Errorf("coverage of before: %+v, %v", c, err)
	}
	wantSame(t, "up", snapshot(t, db, ""), before)
	if err := errors.Join(s.Close(), b.migrate(db, 10)); err != nil {
		t.Fatal(err)
	}
	wantSame(t, "down", snapshot(t, db, ""), before)
	if n := number(t, db, `SELECT COUNT(*) FROM print_jobs`); n != 1 {
		t.Errorf("%d jobs after the rollback, want 1", n)
	}
	s = open(t, b, dsn) // and up again
	if _, _, err := s.GetPrintJob(t.Context(), "pjob_old"); err != nil {
		t.Error(err)
	}
}
