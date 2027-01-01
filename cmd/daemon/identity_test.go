package daemon

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// oldDatabase is a SQLite file at version 005 with the statements run in it.
func oldDatabase(t *testing.T, statements ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "replicator.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m, err := goose.NewProvider(goose.DialectSQLite3, db, os.DirFS("../../internal/infra/sqlite/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpTo(t.Context(), 5); err != nil {
		t.Fatal(err)
	}
	for _, q := range statements {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// printerIDs are the printers the daemon serves.
func (d *testDaemon) printerIDs() []string {
	d.t.Helper()
	d.awaitUp()
	list, err := d.client.Printers(context.Background(), &replicatorv1.ListPrintersRequest{})
	if err != nil {
		d.t.Fatal(err)
	}
	var ids []string
	for _, p := range list.GetPrinters() {
		ids = append(ids, p.GetPrinterId())
	}
	return ids
}

func fromFile(id string) func() (string, error) {
	return func() (string, error) { return id, nil }
}

// refuse runs the daemon, which must not start.
func refuse(t *testing.T, want error, cfg ServerConfig) {
	t.Helper()
	cfg.Bind, cfg.PrinterList = "127.0.0.1", "/nonexistent"
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := RunServer(ctx, cfg); !errors.Is(err, want) || ctx.Err() != nil {
		t.Errorf("RunServer = %v, want %v", err, want)
	}
}

// wantNoIdentity: the database does not say which printer is the daemon's.
func wantNoIdentity(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM daemon_identity`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d identities stored, %v; want none", n, err)
	}
}

// TestIdentityUpgrade: the daemon starts on a database from before printers
// had IDs. The records are its printer's, under the ID the file kept, and
// stay so whatever the file says later; another printer.id is refused.
func TestIdentityUpgrade(t *testing.T) {
	db := oldDatabase(t,
		`INSERT INTO lifetime_baselines (baseline_s, verified_at, created_at) VALUES (434400, '2025-02-01T00:00:00Z', '2025-02-01T00:01:00Z')`,
		`INSERT INTO maintenance_log (done_at, lifetime_s, task, created_at) VALUES ('2025-01-06T00:00:00Z', 1, 'grease rods', '2025-01-06T00:00:01Z')`)
	for i, file := range []string{"prt_kept", "prt_changed", ""} {
		d := startDaemon(t, func(cfg *ServerConfig) { cfg.DSN, cfg.StatePrinterID = db, fromFile(file) })
		if ids := d.printerIDs(); len(ids) != 1 || ids[0] != "prt_kept" {
			t.Errorf("start %d: printers %v, want prt_kept", i, ids)
		}
		ctx := context.Background()
		if l, err := d.client.ForPrinter("prt_kept").Lifetime(ctx); err != nil || l.BaselineS != 434400 {
			t.Errorf("start %d: lifetime %+v, %v", i, l, err)
		}
		if l, err := d.client.MaintenanceLog(ctx, "", 0); err != nil || len(l.Entries) != 1 || l.Entries[0].Task != "grease rods" {
			t.Errorf("start %d: maintenance log %+v, %v", i, l, err)
		}
		for _, id := range []string{domain.LegacyPrinterID, "prt_changed"} {
			if _, err := d.client.PrinterStatus(ctx, &replicatorv1.GetPrinterStatusRequest{PrinterId: id}); !errors.Is(err, domain.ErrPrinterNotFound) {
				t.Errorf("start %d: status of %s: %v, want ErrPrinterNotFound", i, id, err)
			}
		}
		if err := d.stop(); err != nil {
			t.Errorf("start %d: RunServer = %v", i, err)
		}
	}
	refuse(t, domain.ErrPrinterIdentity, ServerConfig{DSN: db, PrinterID: "prt_other"})
}

// TestIdentityChoice: where a new database's printer gets its ID from.
func TestIdentityChoice(t *testing.T) {
	made := func(id string) bool { return strings.HasPrefix(id, "prt_") && len(id) == len("prt_")+36 }
	is := func(want string) func(string) bool { return func(id string) bool { return id == want } }
	for name, tc := range map[string]struct {
		configured string
		file       func() (string, error)
		ok         func(string) bool
	}{
		"printer.id wins over the file": {"prt_mine", fromFile("prt_kept"), is("prt_mine")},
		"the file":                      {"", fromFile("prt_kept"), is("prt_kept")},
		"no file":                       {"", fromFile(""), made},
	} {
		t.Run(name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "replicator.db")
			var first string
			for range 2 {
				d := startDaemon(t, func(cfg *ServerConfig) { cfg.DSN, cfg.PrinterID, cfg.StatePrinterID = db, tc.configured, tc.file })
				ids := d.printerIDs()
				if len(ids) != 1 || !tc.ok(ids[0]) || first != "" && ids[0] != first {
					t.Errorf("printers %v, before %q", ids, first)
				}
				first = ids[0]
				_ = d.stop()
			}
		})
	}
}

// TestIdentityRefused: a start that is refused stores no identity, so the
// corrected settings work.
func TestIdentityRefused(t *testing.T) {
	db := oldDatabase(t, `INSERT INTO maintenance_intervals (hours, set_at) VALUES (100, '2025-01-01T00:03:00Z')`)
	unreadable := errors.New("unreadable")
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, PrinterID: domain.LegacyPrinterID})
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, PrinterID: "prt_a", FakePrinters: []string{"prt_a"}})
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, StatePrinterID: fromFile("prt_a"), FakePrinters: []string{"prt_a"}})
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, PrinterID: "prt_a", FakePrinters: []string{"prt_f", "prt_f"}})
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, PrinterID: "prt_a", FakePrinters: []string{domain.LegacyPrinterID}})
	for _, id := range []string{"garbage", domain.LegacyPrinterID} {
		refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, StatePrinterID: fromFile(id)})
	}
	refuse(t, unreadable, ServerConfig{DSN: db, StatePrinterID: func() (string, error) { return "", unreadable }})
	wantNoIdentity(t, db)
	d := startDaemon(t, func(cfg *ServerConfig) { cfg.DSN, cfg.PrinterID = db, "prt_b" })
	if ids := d.printerIDs(); len(ids) != 1 || ids[0] != "prt_b" {
		t.Errorf("printers %v, want prt_b", ids)
	}
	if m, err := d.client.Maintenance(context.Background()); err != nil || m.IntervalH != 100 {
		t.Errorf("maintenance %+v, %v; want the old interval", m, err)
	}
	if err := d.stop(); err != nil {
		t.Errorf("RunServer = %v", err)
	}
	// The ID the database has now cannot be a simulated printer's as well.
	refuse(t, domain.ErrInvalidInput, ServerConfig{DSN: db, FakePrinters: []string{"prt_b"}})
}
