package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Backend is a database implementation, for the tests that need more of it
// than the store's ports.
type Backend struct {
	// New returns the DSN of a new, empty database.
	New func(t *testing.T) string
	// Open opens a store, which runs the migrations.
	Open func(dsn string) (domain.Store, error)
	// Connect opens the database as the store does, without migrating it.
	Connect func(dsn string) (*sql.DB, error)
	// Migrator is the store's migrations.
	Migrator func(db *sql.DB) (*goose.Provider, error)
}

// migrate runs the migrations up or down to a version.
func (b Backend) migrate(db *sql.DB, version int64) error {
	m, err := b.Migrator(db)
	if err != nil {
		return err
	}
	ctx := context.Background()
	now, err := m.GetDBVersion(ctx)
	if err != nil {
		return err
	}
	if now > version {
		_, err = m.DownTo(ctx, version)
	} else {
		_, err = m.UpTo(ctx, version)
	}
	return err
}

// The printers of these tests, which have records with the same keys.
const (
	printerA = "prt_a"
	printerB = "prt_b"
)

// tables are the tables that hold records, with the order that makes a
// snapshot comparable.
var tables = map[string]string{
	"spools":                "canvas_id, tray_id",
	"print_tally":           "job",
	"spool_changes":         "seq",
	"state_transitions":     "id",
	"lifetime_baselines":    "id",
	"lifetime_jobs":         "task_id",
	"lifetime_milestones":   "hours",
	"maintenance_intervals": "id",
	"maintenance_records":   "id",
	"maintenance_reminders": "record_id, mark_h",
	"maintenance_log":       "id",
}

// numbered are the tables that number their rows, by that column.
var numbered = map[string]string{
	"spool_changes": "seq", "state_transitions": "id", "lifetime_baselines": "id",
	"maintenance_intervals": "id", "maintenance_records": "id", "maintenance_log": "id",
}

// kept005 is a database as version 005 left it: records in every table, none
// of them of a real printer. Every INSERT is as the code of then wrote it.
var kept005 = []string{
	`INSERT INTO spools (canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at)
	 VALUES (0, 1, TRUE, 'PETG', '#000000', 'PETG Basic', 'ACME', 750, 123.456, 23.456, FALSE, TRUE, '2025-01-02T03:04:05.123456Z')`,
	`INSERT INTO spools (canvas_id, tray_id, present, material, color, name, brand, capacity_g, used_g, estimated_g, finished, low_notified, updated_at)
	 VALUES (0, 3, FALSE, 'PLA', '#FF0000', 'PLA Basic', 'ACME', 0, 999.5, 0, TRUE, FALSE, '2025-01-03T03:04:05Z')`,
	`INSERT INTO print_tally (id, job, filename, total_g, filaments, progress, canvas_id, tray_id, ended, updated_at)
	 VALUES (1, 'job-7', 'bracket.gcode', 412.5, 2, 37, 0, 1, FALSE, '2025-01-04T03:04:05Z')`,
	`INSERT INTO spool_changes (id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at)
	 VALUES ('chg_1', 'job-5', 1263, 0, 1, 2, 4, '', 987.5, 1000, '2025-01-05T03:04:05Z', '2025-01-05T03:05:05Z')`,
	`INSERT INTO spool_changes (id, job, exception, canvas_id, from_tray, to_tray, state, reason, used_g, capacity_g, created_at, updated_at)
	 VALUES ('chg_2', 'job-6', 1263, 0, -1, -1, 5, 'why', 0, 0, '2025-01-06T03:04:05Z', '2025-01-06T03:05:05Z')`,
	`INSERT INTO state_transitions (entity_type, entity_id, from_state, to_state, trigger, created_at)
	 VALUES ('spool_change', 'chg_1', 'idle', 'paused', 'paused', '2025-01-05T03:04:06Z')`,
	`INSERT INTO state_transitions (entity_type, entity_id, from_state, to_state, trigger, created_at)
	 VALUES ('spool_change', 'chg_1', 'paused', 'failed', 'fail', '2025-01-05T03:04:07Z')`,
	`INSERT INTO lifetime_baselines (baseline_s, verified_at, created_at) VALUES (360000, '2025-01-01T00:00:00Z', '2025-01-01T00:01:00Z')`,
	`INSERT INTO lifetime_baselines (baseline_s, verified_at, created_at) VALUES (434400, '2025-02-01T00:00:00Z', '2025-02-01T00:01:00Z')`,
	`INSERT INTO lifetime_jobs (task_id, name, begin_time, end_time, duration_s, status, recorded_at)
	 VALUES ('task-1', 'bracket.gcode', 1738400000, 1738403600, 3600, 1, '2025-02-01T12:00:00Z')`,
	`INSERT INTO lifetime_jobs (task_id, name, begin_time, end_time, duration_s, status, recorded_at)
	 VALUES ('task-2', 'clip.gcode', 1738500000, 1738500600, 600, 3, '2025-02-02T12:00:00Z')`,
	`INSERT INTO lifetime_milestones (hours, total_s, notified, reached_at) VALUES (100, 360005, FALSE, '2025-01-01T00:02:00Z')`,
	`INSERT INTO lifetime_milestones (hours, total_s, notified, reached_at) VALUES (150, 540005, TRUE, '2025-02-09T00:02:00Z')`,
	`INSERT INTO maintenance_intervals (hours, set_at) VALUES (100, '2025-01-01T00:03:00Z')`,
	`INSERT INTO maintenance_intervals (hours, set_at) VALUES (80, '2025-01-02T00:03:00Z')`,
	`INSERT INTO maintenance_records (done_at, lifetime_s, basis, note, created_at) VALUES ('2025-01-03T00:00:00Z', 361000, 'live', 'greased the rods', '2025-01-03T00:00:01Z')`,
	`INSERT INTO maintenance_records (done_at, lifetime_s, basis, note, created_at) VALUES ('2025-01-02T00:00:00Z', 360500, 'given', '', '2025-01-04T00:00:01Z')`,
	`INSERT INTO maintenance_reminders (mark_h, record_id, lifetime_s, notified, posted_at) VALUES (100, 0, 360005, FALSE, '2025-01-01T00:04:00Z')`,
	`INSERT INTO maintenance_reminders (mark_h, record_id, lifetime_s, notified, posted_at) VALUES (100, 2, 360600, TRUE, '2025-01-04T00:04:00Z')`,
	`INSERT INTO maintenance_log (done_at, lifetime_s, basis, task, note, created_at) VALUES ('2025-01-05T00:00:00Z', 362000, 'prints', 'grease rods', 'lithium', '2025-01-05T00:00:01Z')`,
	`INSERT INTO maintenance_log (done_at, lifetime_s, basis, task, note, created_at) VALUES ('2025-01-06T00:00:00Z', 363000, 'live', 'tension belts', '', '2025-01-06T00:00:01Z')`,
}

// deleted005 adds one more row to each numbered table, which old005 deletes:
// its number must not be given again.
var deleted005 = []string{
	`INSERT INTO spool_changes (id, created_at, updated_at) VALUES ('chg_deleted', '2025-01-06T03:04:05Z', '2025-01-06T03:05:05Z')`,
	`INSERT INTO state_transitions (entity_type, entity_id, from_state, to_state, trigger, created_at)
	 VALUES ('spool_change', 'chg_deleted', 'idle', 'failed', 'fail', '2025-01-05T03:04:07Z')`,
	`INSERT INTO lifetime_baselines (baseline_s, verified_at, created_at) VALUES (1, '2025-02-01T00:00:00Z', '2025-02-01T00:01:00Z')`,
	`INSERT INTO maintenance_intervals (hours, set_at) VALUES (1, '2025-01-02T00:03:00Z')`,
	`INSERT INTO maintenance_records (done_at, lifetime_s, created_at) VALUES ('2025-01-02T00:00:00Z', 1, '2025-01-04T00:00:01Z')`,
	`INSERT INTO maintenance_log (done_at, lifetime_s, task, created_at) VALUES ('2025-01-06T00:00:00Z', 1, 'wrong', '2025-01-06T00:00:01Z')`,
}

var history005 = slices.Concat(kept005, deleted005)

// RunBackend runs the tests of the migration to printers, of the printer's
// identity and of the separation of two printers' records.
func RunBackend(t *testing.T, b Backend) {
	t.Helper()
	for name, test := range map[string]func(*testing.T, Backend){
		"MigrateKeepsHistory":       testMigrateKeepsHistory,
		"MigrateEmpty":              testMigrateEmpty,
		"MigrateDown":               testMigrateDown,
		"MigrateDownSeveral":        testMigrateDownSeveral,
		"IdentityConflicts":         testIdentityConflicts,
		"IdentityConcurrent":        testIdentityConcurrent,
		"IdentityConcurrentClashes": testIdentityConcurrentClashes,
		"PrintersShareKeys":         testPrintersShareKeys,
		"PrintersAreSeparate":       testPrintersAreSeparate,
		"UnknownPrinter":            testUnknownPrinter,
		"Actor":                     testActor,
		"Artifacts":                 testArtifacts,
		"ArtifactPrinters":          testArtifactPrinters,
		"ArtifactLimits":            testArtifactLimits,
		"ArtifactMigration":         testArtifactMigration,
		"ArtifactBlobs":             testArtifactBlobs,
		"ArtifactLinkKey":           testArtifactLinkKey,
		"ArtifactBlobMigration":     testArtifactBlobMigration,
		"Queue":                     testQueue,
		"QueueInvariants":           testQueueInvariants,
		"QueueList":                 testQueueList,
		"QueueConcurrent":           testQueueConcurrent,
		"QueueMigration":            testQueueMigration,
		"BridgedPrinters":           testBridgedPrinters,
		"BridgeMigration":           testBridgeMigration,
		"Credentials":               testCredentials,
		"CredentialMigration":       testCredentialMigration,
		"Stats":                     testStats,
		"StatsMigration":            testStatsMigration,
		"MaintenanceAudit":          testMaintenanceAudit,
		"CADDesigns":                testCADDesigns,
		"CADConcurrent":             testCADConcurrent,
		"CADMigration":              testCADMigration,
	} {
		// Each has a database of its own.
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, b)
		})
	}
}

func connect(t *testing.T, b Backend, dsn string) *sql.DB {
	t.Helper()
	db, err := b.Connect(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func open(t *testing.T, b Backend, dsn string) domain.Store {
	t.Helper()
	s, err := b.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func exec(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func number(t *testing.T, db *sql.DB, query string) int64 {
	t.Helper()
	var n sql.NullInt64
	if err := db.QueryRowContext(t.Context(), query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n.Int64
}

// old005 makes a database at version 005 and runs the statements in it. The
// highest number each table gave a row comes back with it.
func old005(t *testing.T, b Backend, statements []string) (string, *sql.DB, map[string]int64) {
	t.Helper()
	dsn := b.New(t)
	db := connect(t, b, dsn)
	if err := b.migrate(db, 5); err != nil {
		t.Fatal(err)
	}
	for _, q := range statements {
		exec(t, db, q)
	}
	given := map[string]int64{}
	for table, col := range numbered {
		given[table] = number(t, db, `SELECT MAX(`+col+`) FROM `+table)
		exec(t, db, fmt.Sprintf(`DELETE FROM %s WHERE %s = %d`, table, col, given[table]))
	}
	return dsn, db, given
}

// snapshot is the content of every table, one text per row, without the
// columns that only one of the versions 005 and 006 has.
func snapshot(t *testing.T, db *sql.DB, where string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for table, order := range tables {
		rows, err := db.QueryContext(t.Context(), `SELECT * FROM `+table+` `+where+` ORDER BY `+order)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		out[table] = []string{}
		for rows.Next() {
			vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var row []string
			for i, c := range cols {
				switch {
				case c == "printer_id", c == "actor_subject", c == "actor_type", c == "actor_issuer", c == "metadata_json", table == "print_tally" && c == "id":
					continue
				}
				if at, ok := vals[i].(time.Time); ok {
					vals[i] = at.UTC().Format(time.RFC3339Nano)
				}
				row = append(row, fmt.Sprintf("%s=%v", c, vals[i]))
			}
			slices.Sort(row)
			out[table] = append(out[table], strings.Join(row, " "))
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func wantSame(t *testing.T, what string, got, want map[string][]string) {
	t.Helper()
	for table := range tables {
		if !slices.Equal(got[table], want[table]) {
			t.Errorf("%s: %s:\n got %s\nwant %s", what, table, strings.Join(got[table], "\n     "), strings.Join(want[table], "\n     "))
		}
	}
}

// ids are the printers in the database, and the daemon's own.
func ids(t *testing.T, db *sql.DB) (printers []string, primary string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT printer_id FROM printers ORDER BY printer_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		printers = append(printers, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	err = db.QueryRowContext(t.Context(), `SELECT primary_printer_id FROM daemon_identity`).Scan(&primary)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	return printers, primary
}

func wantIDs(t *testing.T, db *sql.DB, primary string, printers ...string) {
	t.Helper()
	if got, p := ids(t, db); p != primary || !slices.Equal(got, printers) {
		t.Errorf("printers %v, the daemon's own %q; want %v and %q", got, p, printers, primary)
	}
}

func candidate(id string) func() (string, error) {
	return func() (string, error) { return id, nil }
}

// uncalled is for a database that has its printer: nothing else may be asked.
func uncalled(t *testing.T) func() (string, error) {
	return func() (string, error) {
		t.Error("a candidate was asked for, though the database has its printer")
		return "", errors.New("not to be called")
	}
}

// addRows adds a row to every numbered table through the store.
func addRows(t *testing.T, s domain.Store, id string) {
	t.Helper()
	ctx, at := t.Context(), time.Date(2025, 6, 1, 10, 0, 0, 0, time.UTC)
	c := &domain.JamFallback{Job: "job-new", FromTray: -1, ToTray: -1}
	if err := errors.Join(
		s.CreateJamFallback(ctx, id, c),
		s.LogTransition(ctx, id, "spool_change", "chg_new", domain.FallbackIdle, domain.FallbackFailed, domain.TriggerFail, domain.DaemonActor),
		s.AddLifetimeBaseline(ctx, id, &domain.LifetimeBaseline{Seconds: 7200, VerifiedAt: at}),
		s.SetMaintenanceInterval(ctx, id, &domain.MaintenanceInterval{Hours: 70}),
		s.AddMaintenanceRecord(ctx, id, &domain.MaintenanceRecord{DoneAt: at, LifetimeS: 7200, Basis: "live"}),
		s.AddMaintenanceLogEntry(ctx, id, &domain.MaintenanceLogEntry{At: at, LifetimeS: 7200, Basis: "live", Task: "new"}),
	); err != nil {
		t.Fatal(err)
	}
}

func wantNewNumbers(t *testing.T, db *sql.DB, given map[string]int64) {
	t.Helper()
	for table, col := range numbered {
		if n := number(t, db, `SELECT MAX(`+col+`) FROM `+table); n <= given[table] {
			t.Errorf("%s: the new row is number %d, but %d was given before", table, n, given[table])
		}
	}
}

func testMigrateKeepsHistory(t *testing.T, b Backend) {
	dsn, db, given := old005(t, b, history005)
	before := snapshot(t, db, "")
	for table, rows := range before {
		if len(rows) == 0 {
			t.Fatalf("no history in %s", table)
		}
	}
	s := open(t, b, dsn)
	wantIDs(t, db, "", domain.LegacyPrinterID)
	wantSame(t, "after 006", snapshot(t, db, ""), before)

	// Nobody can use the records before they have their printer.
	ctx := t.Context()
	if _, err := s.ListSpools(ctx, domain.LegacyPrinterID); !errors.Is(err, domain.ErrInvalidInput) {
		t.Errorf("reading as %s: %v, want ErrInvalidInput", domain.LegacyPrinterID, err)
	}

	req := domain.PrinterIdentityRequest{Candidate: candidate(printerA), DisplayName: "Workshop", Driver: domain.DriverElegooCC2}
	p, err := s.ResolvePrimaryPrinter(ctx, req)
	if err != nil || p != (domain.PrimaryPrinter{ID: printerA, New: true, Adopted: true}) {
		t.Fatalf("ResolvePrimaryPrinter: %+v, %v", p, err)
	}
	wantIDs(t, db, printerA, printerA)
	wantSame(t, "after the rebind", snapshot(t, db, `WHERE printer_id = 'prt_a'`), before)
	wantSame(t, "all rows after the rebind", snapshot(t, db, ""), before)
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions WHERE actor_subject <> '' OR actor_type <> '' OR metadata_json <> ''`); n != 0 {
		t.Errorf("%d old transitions were given an actor", n)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM printers WHERE display_name = 'Workshop' AND driver = 'elegoo_cc2'`); n != 1 {
		t.Errorf("the printer's name and driver are not stored")
	}

	// And through the ports, with the reminder from before the first service.
	if lo, hi, err := s.MaintenanceReminders(ctx, printerA, 0); err != nil || lo.MarkH != 100 || hi.MarkH != 100 || lo.RecordID != 0 || lo.LifetimeS != 360005 {
		t.Errorf("MaintenanceReminders(0): %+v, %+v, %v", lo, hi, err)
	}
	if u, err := s.GetSpool(ctx, printerA, 0, 1); err != nil || u.UsedG != 123.456 || !u.LowNotified || u.UpdatedAt.IsZero() {
		t.Errorf("GetSpool: %+v, %v", u, err)
	}
	if c, err := s.LatestJamFallback(ctx, printerA); err != nil || c.ID != "chg_2" || c.Reason != "why" {
		t.Errorf("LatestJamFallback: %+v, %v", c, err)
	}

	// A restart changes nothing, whether the ID is configured or not.
	again := open(t, b, dsn)
	for _, id := range []string{"", printerA} {
		req.PrinterID, req.Candidate = id, uncalled(t)
		if p, err := again.ResolvePrimaryPrinter(ctx, req); err != nil || p != (domain.PrimaryPrinter{ID: printerA}) {
			t.Errorf("after a restart with printer.id %q: %+v, %v", id, p, err)
		}
	}
	wantIDs(t, db, printerA, printerA)
	wantSame(t, "after a restart", snapshot(t, db, ""), before)

	addRows(t, s, printerA)
	wantNewNumbers(t, db, given)

	// What wrote to 005 names no printer, and no default stands in for it.
	for _, q := range history005 {
		if _, err := db.ExecContext(ctx, q); err == nil {
			t.Errorf("a row without a printer was taken: %s", q)
		}
	}
}

// A database that never had a record gets no legacy printer. One whose
// records were all deleted has none either, but goes on counting.
func testMigrateEmpty(t *testing.T, b Backend) {
	for name, statements := range map[string][]string{"never used": nil, "all deleted": deleted005} {
		t.Run(name, func(t *testing.T) {
			dsn := b.New(t)
			db := connect(t, b, dsn)
			var given map[string]int64
			if statements == nil {
				if err := b.migrate(db, 5); err != nil {
					t.Fatal(err)
				}
			} else {
				dsn, db, given = old005(t, b, statements)
			}
			s := open(t, b, dsn)
			wantIDs(t, db, "")
			p, err := s.ResolvePrimaryPrinter(t.Context(), domain.PrinterIdentityRequest{Candidate: candidate(printerA), Driver: domain.DriverElegooCC2})
			if err != nil || p != (domain.PrimaryPrinter{ID: printerA, New: true}) {
				t.Fatalf("ResolvePrimaryPrinter: %+v, %v", p, err)
			}
			wantIDs(t, db, printerA, printerA)
			if p, err := s.ResolvePrimaryPrinter(t.Context(), domain.PrinterIdentityRequest{Candidate: uncalled(t)}); err != nil || p.ID != printerA || p.New {
				t.Errorf("the second start: %+v, %v", p, err)
			}
			addRows(t, s, printerA)
			wantNewNumbers(t, db, given)
		})
	}
}

func testMigrateDown(t *testing.T, b Backend) {
	for name, statements := range map[string][]string{"history": history005, "empty": nil} {
		t.Run(name, func(t *testing.T) {
			dsn, db, given := old005(t, b, statements)
			before := snapshot(t, db, "")
			s := open(t, b, dsn)
			Register(t, s, printerA)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if err := b.migrate(db, 5); err != nil {
				t.Fatalf("down: %v", err)
			}
			wantSame(t, "after the rollback", snapshot(t, db, ""), before)
			// It is the schema of 005 again: its code can write, and its keys
			// and counters hold.
			if statements != nil {
				for _, q := range history005[:3] {
					if _, err := db.ExecContext(t.Context(), q); err == nil {
						t.Errorf("a second row with the same key was taken: %s", q)
					}
				}
			}
			for _, q := range deleted005 {
				exec(t, db, q)
			}
			wantNewNumbers(t, db, given)
			// And up again.
			after := snapshot(t, db, "")
			s = open(t, b, dsn)
			Register(t, s, printerA)
			wantIDs(t, db, printerA, printerA)
			wantSame(t, "up again", snapshot(t, db, ""), after)
		})
	}
}

// pair is a store with the printers prt_a, the daemon's own, and prt_b.
func pair(t *testing.T, b Backend) (domain.Store, *sql.DB) {
	t.Helper()
	dsn := b.New(t)
	s, db := open(t, b, dsn), connect(t, b, dsn)
	Register(t, s, printerA)
	exec(t, db, `INSERT INTO printers (printer_id, created_at, updated_at) VALUES ('prt_b', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z')`)
	return s, db
}

// Version 005 cannot hold two printers' records, so nothing is thrown away.
func testMigrateDownSeveral(t *testing.T, b Backend) {
	s, db := pair(t, b)
	addRows(t, s, printerA)
	addRows(t, s, printerB)
	before := snapshot(t, db, "")
	if err := b.migrate(db, 5); err == nil || !strings.Contains(err.Error(), "rollback_needs_records_of_one_printer_only") {
		t.Errorf("down with two printers: %v, want the constraint's failure", err)
	}
	wantSame(t, "after the refused rollback", snapshot(t, db, ""), before)
	wantIDs(t, db, printerA, printerA, printerB)
}

func testIdentityConflicts(t *testing.T, b Backend) {
	ctx := t.Context()
	resolve := func(s domain.Store, id string, c func() (string, error)) error {
		_, err := s.ResolvePrimaryPrinter(ctx, domain.PrinterIdentityRequest{PrinterID: id, Candidate: c, Driver: domain.DriverElegooCC2})
		return err
	}
	t.Run("printer.id is another", func(t *testing.T) {
		s, db := pair(t, b)
		addRows(t, s, printerA)
		before := snapshot(t, db, `WHERE printer_id = 'prt_a'`)
		// Also where the other one is registered.
		for _, id := range []string{"prt_c", printerB} {
			if err := resolve(s, id, uncalled(t)); !errors.Is(err, domain.ErrPrinterIdentity) {
				t.Errorf("printer.id %s: %v, want ErrPrinterIdentity", id, err)
			}
		}
		wantIDs(t, db, printerA, printerA, printerB)
		wantSame(t, "after the conflicts", snapshot(t, db, `WHERE printer_id = 'prt_a'`), before)
	})
	t.Run("the target exists", func(t *testing.T) {
		dsn, db, _ := old005(t, b, history005)
		before := snapshot(t, db, "")
		s := open(t, b, dsn)
		exec(t, db, `INSERT INTO printers (printer_id, created_at, updated_at) VALUES ('prt_b', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z')`)
		for name, err := range map[string]error{
			"configured": resolve(s, printerB, uncalled(t)),
			"candidate":  resolve(s, "", candidate(printerB)),
			// Which of the two the daemon's is, is not guessed.
			"another": resolve(s, "", candidate(printerA)),
		} {
			if !errors.Is(err, domain.ErrPrinterIdentity) {
				t.Errorf("%s: %v, want ErrPrinterIdentity", name, err)
			}
		}
		wantIDs(t, db, "", printerB, domain.LegacyPrinterID)
		wantSame(t, "after the conflicts", snapshot(t, db, `WHERE printer_id = 'prt_legacy_default'`), before)
	})
	t.Run("no printer ID", func(t *testing.T) {
		dsn, db, _ := old005(t, b, history005)
		s := open(t, b, dsn)
		broken := errors.New("unreadable")
		if err := resolve(s, "", func() (string, error) { return "", broken }); !errors.Is(err, broken) {
			t.Errorf("a failing candidate: %v", err)
		}
		for _, id := range []string{domain.LegacyPrinterID, "192.0.2.10", "prt_"} {
			if err := resolve(s, id, uncalled(t)); !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("printer.id %q: %v, want ErrInvalidInput", id, err)
			}
			if err := resolve(s, "", candidate(id)); !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("candidate %q: %v, want ErrInvalidInput", id, err)
			}
		}
		wantIDs(t, db, "", domain.LegacyPrinterID)
	})
}

// resolveAtOnce starts one daemon per request on the same database.
func resolveAtOnce(t *testing.T, b Backend, dsn string, reqs []domain.PrinterIdentityRequest) ([]domain.PrimaryPrinter, []error) {
	t.Helper()
	got, errs := make([]domain.PrimaryPrinter, len(reqs)), make([]error, len(reqs))
	stores := make([]domain.Store, len(reqs))
	for i := range reqs {
		stores[i] = open(t, b, dsn)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, req := range reqs {
		wg.Go(func() {
			<-start
			got[i], errs[i] = stores[i].ResolvePrimaryPrinter(t.Context(), req)
		})
	}
	close(start)
	wg.Wait()
	return got, errs
}

func testIdentityConcurrent(t *testing.T, b Backend) {
	for name, statements := range map[string][]string{"history": history005, "empty": nil} {
		t.Run(name, func(t *testing.T) {
			dsn, db, _ := old005(t, b, statements)
			before := snapshot(t, db, "")
			reqs := make([]domain.PrinterIdentityRequest, 8)
			for i := range reqs {
				reqs[i] = domain.PrinterIdentityRequest{Candidate: candidate(fmt.Sprintf("prt_%d", i)), Driver: domain.DriverElegooCC2}
			}
			got, errs := resolveAtOnce(t, b, dsn, reqs)
			made := 0
			for i, p := range got {
				if errs[i] != nil || p.ID != got[0].ID {
					t.Errorf("daemon %d: %+v, %v; the first has %+v", i, p, errs[i], got[0])
				}
				if p.New {
					made++
				}
			}
			if made != 1 {
				t.Errorf("%d daemons made the printer, want 1", made)
			}
			wantIDs(t, db, got[0].ID, got[0].ID)
			wantSame(t, "the records", snapshot(t, db, `WHERE printer_id = '`+got[0].ID+`'`), before)
		})
	}
}

func testIdentityConcurrentClashes(t *testing.T, b Backend) {
	dsn, db, _ := old005(t, b, history005)
	before := snapshot(t, db, "")
	reqs := make([]domain.PrinterIdentityRequest, 6)
	for i := range reqs {
		reqs[i] = domain.PrinterIdentityRequest{PrinterID: fmt.Sprintf("prt_%d", i), Driver: domain.DriverElegooCC2}
	}
	got, errs := resolveAtOnce(t, b, dsn, reqs)
	winner := ""
	for i, err := range errs {
		switch {
		case err == nil && winner == "":
			winner = got[i].ID
		case !errors.Is(err, domain.ErrPrinterIdentity):
			t.Errorf("daemon %d: %+v, %v; want ErrPrinterIdentity, or to be the only one", i, got[i], err)
		}
	}
	wantIDs(t, db, winner, winner)
	wantSame(t, "the records", snapshot(t, db, `WHERE printer_id = '`+winner+`'`), before)
}

// fill gives a printer a record under the same key in every table that has
// one of its own. grams tells the printers apart.
func fill(t *testing.T, s domain.Store, id string, grams float64) {
	t.Helper()
	ctx := t.Context()
	addRows(t, s, id)
	if err := errors.Join(
		s.SaveSpool(ctx, id, &domain.SpoolUsage{TrayID: 1, Present: true, UsedG: grams}),
		s.SavePrintTally(ctx, id, &domain.PrintTally{Job: "job-1", TotalG: grams}),
	); err != nil {
		t.Fatal(err)
	}
	if isNew, err := s.SaveLifetimeJob(ctx, id, &domain.LifetimeJob{TaskID: "task-1", BeginTime: 100, EndTime: 200, DurationS: int64(grams)}); err != nil || !isNew {
		t.Errorf("%s: SaveLifetimeJob: %v, %v; want new", id, isNew, err)
	}
	if ok, err := s.AddLifetimeMilestone(ctx, id, &domain.LifetimeMilestone{Hours: 100, TotalS: int64(grams)}); err != nil || !ok {
		t.Errorf("%s: AddLifetimeMilestone: %v, %v; want new", id, ok, err)
	}
	if ok, err := s.AddMaintenanceReminder(ctx, id, &domain.MaintenanceReminder{MarkH: 100, LifetimeS: int64(grams)}); err != nil || !ok {
		t.Errorf("%s: AddMaintenanceReminder: %v, %v; want new", id, ok, err)
	}
}

// shareChange gives prt_b a jam fallback with the ID of prt_a's, and returns
// that.
func shareChange(t *testing.T, s domain.Store, db *sql.DB) string {
	t.Helper()
	c, err := s.LatestJamFallback(t.Context(), printerA)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE spool_changes SET id = '`+c.ID+`', reason = 'of b' WHERE printer_id = 'prt_b'`)
	return c.ID
}

func testPrintersShareKeys(t *testing.T, b Backend) {
	s, db := pair(t, b)
	ctx := t.Context()
	var wg sync.WaitGroup // both at once, as two printers print
	for id, grams := range map[string]float64{printerA: 10, printerB: 20} {
		wg.Go(func() { fill(t, s, id, grams) })
	}
	wg.Wait()
	shared := shareChange(t, s, db)
	for id, grams := range map[string]float64{printerA: 10, printerB: 20} {
		if l, err := s.ListSpools(ctx, id); err != nil || len(l) != 1 || l[0].UsedG != grams {
			t.Errorf("%s: spools %+v, %v", id, l, err)
		}
		if p, err := s.GetPrintTally(ctx, id); err != nil || p.TotalG != grams {
			t.Errorf("%s: tally %+v, %v", id, p, err)
		}
		if c, err := s.LatestJamFallback(ctx, id); err != nil || c.ID != shared || (c.Reason == "of b") != (id == printerB) {
			t.Errorf("%s: jam fallback %+v, %v", id, c, err)
		}
		if j, err := s.LifetimeJobsEndedAfter(ctx, id, 0); err != nil || len(j) != 1 || j[0].DurationS != int64(grams) {
			t.Errorf("%s: jobs %+v, %v", id, j, err)
		}
		if m, err := s.LatestLifetimeMilestone(ctx, id); err != nil || m.TotalS != int64(grams) {
			t.Errorf("%s: milestone %+v, %v", id, m, err)
		}
		if lo, _, err := s.MaintenanceReminders(ctx, id, 0); err != nil || lo.LifetimeS != int64(grams) {
			t.Errorf("%s: reminder %+v, %v", id, lo, err)
		}
	}
}

func testPrintersAreSeparate(t *testing.T, b Backend) {
	s, db := pair(t, b)
	ctx := t.Context()

	// Everything prt_b has is invisible to prt_a.
	fill(t, s, printerB, 20)
	if err := s.SaveSpool(ctx, printerB, &domain.SpoolUsage{TrayID: 2}); err != nil {
		t.Fatal(err)
	}
	theirs, err := s.LatestJamFallback(ctx, printerB)
	if err != nil {
		t.Fatal(err)
	}
	theirLog, err := s.ListMaintenanceLog(ctx, printerB)
	if err != nil || len(theirLog) != 1 {
		t.Fatalf("prt_b's log: %v, %v", theirLog, err)
	}
	reads := map[string]func() (int, error){
		"ListSpools":             func() (int, error) { l, err := s.ListSpools(ctx, printerA); return len(l), err },
		"ListLifetimeBaselines":  func() (int, error) { l, err := s.ListLifetimeBaselines(ctx, printerA); return len(l), err },
		"LifetimeJobsEndedAfter": func() (int, error) { l, err := s.LifetimeJobsEndedAfter(ctx, printerA, 0); return len(l), err },
		"ListMaintenanceRecords": func() (int, error) { l, err := s.ListMaintenanceRecords(ctx, printerA); return len(l), err },
		"ListMaintenanceLog":     func() (int, error) { l, err := s.ListMaintenanceLog(ctx, printerA); return len(l), err },
		"Transitions": func() (int, error) {
			l, err := s.(Transitions).Transitions(ctx, printerA, "spool_change", "chg_new")
			return len(l), err
		},
	}
	for name, read := range reads {
		if n, err := read(); err != nil || n != 0 {
			t.Errorf("%s shows prt_a %d records of prt_b, %v", name, n, err)
		}
	}
	one := func(_ any, err error) error { return err }
	_, _, reminders := s.MaintenanceReminders(ctx, printerA, 0)
	for name, err := range map[string]error{
		"GetSpool":                  one(s.GetSpool(ctx, printerA, 0, 1)),
		"GetPrintTally":             one(s.GetPrintTally(ctx, printerA)),
		"LatestJamFallback":         one(s.LatestJamFallback(ctx, printerA)),
		"JamFallbackStateAccessor":  one(s.JamFallbackStateAccessor(printerA, theirs.ID)(ctx)),
		"LatestLifetimeBaseline":    one(s.LatestLifetimeBaseline(ctx, printerA)),
		"LatestLifetimeMilestone":   one(s.LatestLifetimeMilestone(ctx, printerA)),
		"LatestMaintenanceInterval": one(s.LatestMaintenanceInterval(ctx, printerA)),
		"LatestMaintenanceRecord":   one(s.LatestMaintenanceRecord(ctx, printerA)),
		"MaintenanceReminders":      reminders,
		// Nor can prt_a change it by its ID.
		"UpdateJamFallback":         s.UpdateJamFallback(ctx, printerA, theirs),
		"JamFallbackStateMutator":   s.JamFallbackStateMutator(printerA, theirs.ID)(ctx, domain.FallbackDone),
		"DeleteMaintenanceLogEntry": s.DeleteMaintenanceLogEntry(ctx, printerA, theirLog[0].ID),
	} {
		if !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s of prt_a finds what is prt_b's: %v, want ErrNotFound", name, err)
		}
	}

	// Everything prt_a then does under the same keys leaves prt_b's as it is.
	fill(t, s, printerA, 10)
	shared := shareChange(t, s, db)
	before := snapshot(t, db, `WHERE printer_id = 'prt_b'`)
	mine, err := s.LatestJamFallback(ctx, printerA)
	if err != nil || mine.ID != shared {
		t.Fatalf("prt_a's jam fallback: %+v, %v", mine, err)
	}
	mine.Reason = "of a"
	log, err := s.ListMaintenanceLog(ctx, printerA)
	if err != nil || len(log) != 1 {
		t.Fatalf("prt_a's log: %v, %v", log, err)
	}
	again := &domain.LifetimeJob{TaskID: "task-1", BeginTime: 100, EndTime: 300, DurationS: 200}
	isNew, jobErr := s.SaveLifetimeJob(ctx, printerA, again)
	if err := errors.Join(
		jobErr,
		s.SaveSpool(ctx, printerA, &domain.SpoolUsage{TrayID: 1, UsedG: 11}),
		s.SavePrintTally(ctx, printerA, &domain.PrintTally{Job: "job-2"}),
		s.UpdateJamFallback(ctx, printerA, mine),
		s.JamFallbackStateMutator(printerA, shared)(ctx, domain.FallbackDone),
		s.DeleteMaintenanceLogEntry(ctx, printerA, log[0].ID),
	); err != nil || isNew {
		t.Fatalf("prt_a's changes: %v, job new %v", err, isNew)
	}
	addRows(t, s, printerA)
	wantSame(t, "prt_b's records", snapshot(t, db, `WHERE printer_id = 'prt_b'`), before)
	if c, err := s.LatestJamFallback(ctx, printerB); err != nil || c.Reason != "of b" || c.State != domain.FallbackIdle {
		t.Errorf("prt_b's jam fallback: %+v, %v", c, err)
	}
}

// Nothing is written for a printer that is not registered, and nothing is
// read or written for what is no printer ID.
func testUnknownPrinter(t *testing.T, b Backend) {
	s, db := pair(t, b)
	fill(t, s, printerA, 10)
	ctx, before := t.Context(), snapshot(t, db, "")
	c, err := s.LatestJamFallback(ctx, printerA)
	if err != nil {
		t.Fatal(err)
	}
	log, err := s.ListMaintenanceLog(ctx, printerA)
	if err != nil {
		t.Fatal(err)
	}
	one := func(_ any, err error) error { return err }
	writes := func(id string) map[string]error {
		return map[string]error{
			"SaveSpool":                 s.SaveSpool(ctx, id, &domain.SpoolUsage{TrayID: 1}),
			"SavePrintTally":            s.SavePrintTally(ctx, id, &domain.PrintTally{}),
			"CreateJamFallback":         s.CreateJamFallback(ctx, id, &domain.JamFallback{}),
			"UpdateJamFallback":         s.UpdateJamFallback(ctx, id, c),
			"JamFallbackStateMutator":   s.JamFallbackStateMutator(id, c.ID)(ctx, domain.FallbackDone),
			"LogTransition":             s.LogTransition(ctx, id, "spool_change", c.ID, domain.FallbackIdle, domain.FallbackFailed, domain.TriggerFail, domain.DaemonActor),
			"AddLifetimeBaseline":       s.AddLifetimeBaseline(ctx, id, &domain.LifetimeBaseline{}),
			"SaveLifetimeJob":           one(s.SaveLifetimeJob(ctx, id, &domain.LifetimeJob{TaskID: "task-1"})),
			"AddLifetimeMilestone":      one(s.AddLifetimeMilestone(ctx, id, &domain.LifetimeMilestone{Hours: 100})),
			"SetMaintenanceInterval":    s.SetMaintenanceInterval(ctx, id, &domain.MaintenanceInterval{}),
			"AddMaintenanceRecord":      s.AddMaintenanceRecord(ctx, id, &domain.MaintenanceRecord{}),
			"AddMaintenanceReminder":    one(s.AddMaintenanceReminder(ctx, id, &domain.MaintenanceReminder{MarkH: 100})),
			"AddMaintenanceLogEntry":    s.AddMaintenanceLogEntry(ctx, id, &domain.MaintenanceLogEntry{}),
			"DeleteMaintenanceLogEntry": s.DeleteMaintenanceLogEntry(ctx, id, log[0].ID),
		}
	}
	for name, err := range writes("prt_unknown") {
		if err == nil {
			t.Errorf("%s for a printer that is not registered succeeded", name)
		}
	}
	for _, id := range []string{"", domain.LegacyPrinterID, "PRT_A"} {
		all := writes(id)
		_, _, reminders := s.MaintenanceReminders(ctx, id, 0)
		maps.Copy(all, map[string]error{
			"ListSpools":                one(s.ListSpools(ctx, id)),
			"GetSpool":                  one(s.GetSpool(ctx, id, 0, 1)),
			"GetPrintTally":             one(s.GetPrintTally(ctx, id)),
			"LatestJamFallback":         one(s.LatestJamFallback(ctx, id)),
			"JamFallbackStateAccessor":  one(s.JamFallbackStateAccessor(id, c.ID)(ctx)),
			"LatestLifetimeBaseline":    one(s.LatestLifetimeBaseline(ctx, id)),
			"ListLifetimeBaselines":     one(s.ListLifetimeBaselines(ctx, id)),
			"LifetimeJobsEndedAfter":    one(s.LifetimeJobsEndedAfter(ctx, id, 0)),
			"LatestLifetimeMilestone":   one(s.LatestLifetimeMilestone(ctx, id)),
			"LatestMaintenanceInterval": one(s.LatestMaintenanceInterval(ctx, id)),
			"LatestMaintenanceRecord":   one(s.LatestMaintenanceRecord(ctx, id)),
			"ListMaintenanceRecords":    one(s.ListMaintenanceRecords(ctx, id)),
			"ListMaintenanceLog":        one(s.ListMaintenanceLog(ctx, id)),
			"MaintenanceReminders":      reminders,
			"Transitions":               one(s.(Transitions).Transitions(ctx, id, "spool_change", c.ID)),
		})
		for name, err := range all {
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Errorf("%s for %q: %v, want ErrInvalidInput", name, id, err)
			}
		}
	}
	wantSame(t, "after the refused writes", snapshot(t, db, ""), before)
}

// A transition is logged with who caused it, or not at all.
func testActor(t *testing.T, b Backend) {
	s, db := pair(t, b)
	log := func(a domain.Actor) error {
		return s.LogTransition(t.Context(), printerA, "spool_change", "chg_1", domain.FallbackIdle, domain.FallbackFailed, domain.TriggerFail, a)
	}
	for _, a := range []domain.Actor{{}, {Subject: "someone"}, {Type: domain.ActorHuman}, {Subject: "someone", Type: "ghost"}} {
		if err := log(a); !errors.Is(err, domain.ErrInvalidInput) {
			t.Errorf("actor %+v: %v, want ErrInvalidInput", a, err)
		}
	}
	if err := log(domain.Actor{Subject: "agent-7", Type: domain.ActorAgent}); err != nil {
		t.Fatal(err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions`); n != 1 {
		t.Errorf("%d transitions, want 1", n)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions WHERE actor_subject = 'agent-7' AND actor_type = 'agent' AND printer_id = 'prt_a'`); n != 1 {
		t.Error("the actor was not logged")
	}
}
