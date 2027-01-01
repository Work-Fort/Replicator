package storetest

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/sealbox"
)

func testCredentials(t *testing.T, b Backend) {
	dsn := b.New(t)
	s := open(t, b, dsn)
	Register(t, s, printerA)
	ctx := t.Context()
	if err := s.RegisterPrinter(ctx, domain.PrinterInfo{ID: printerB, Driver: domain.DriverElegooCC2}); err != nil {
		t.Fatal(err)
	}
	box, err := sealbox.New(bytes.Repeat([]byte{7}, sealbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(id, code string) domain.SealedCredential {
		t.Helper()
		c, err := box.Seal(id, domain.PrinterCredential{AccessCode: code, SerialNumber: "serial-of-" + id})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	event := domain.AuditEvent{
		EntityType: domain.AuditPrinter, EntityID: printerA, Action: "credentials_updated",
		Actor:    domain.Actor{Issuer: "https://issuer.example", Subject: "usr_kim", Type: domain.ActorHuman},
		Metadata: map[string]string{"verified": "true", "forced": "false"},
	}
	opened := func(s domain.CredentialStore, id, want string) {
		t.Helper()
		c, err := s.GetPrinterCredential(ctx, id)
		if err != nil || c.UpdatedAt.IsZero() || c.PrinterID != id {
			t.Fatalf("the credential of %s is %+v, %v", id, c, err)
		}
		if got, err := box.Open(c); err != nil || got.AccessCode != want || got.SerialNumber != "serial-of-"+id {
			t.Errorf("the credential of %s has changed in the database: %v", id, err)
		}
	}
	if _, err := s.GetPrinterCredential(ctx, printerA); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("before the first one: %v, want ErrNotFound", err)
	}
	for _, code := range []string{"first-code", "second-code"} {
		if err := s.SavePrinterCredential(ctx, seal(printerA, code), event); err != nil {
			t.Fatal(err)
		}
		opened(s, printerA, code)
	}
	if _, err := s.GetPrinterCredential(ctx, printerB); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("of another printer: %v, want ErrNotFound", err)
	}

	// Without its event, or a printer, nothing is saved.
	nobody := event
	nobody.Actor = domain.Actor{}
	if s.SavePrinterCredential(ctx, seal(printerA, "third-code"), nobody) == nil {
		t.Error("saved without an actor")
	}
	for _, id := range []string{"prt_none", domain.LegacyPrinterID, "no ID"} {
		if s.SavePrinterCredential(ctx, seal(id, "code"), event) == nil {
			t.Errorf("saved for %s", id)
		}
	}
	opened(s, printerA, "second-code")
	opened(open(t, b, dsn), printerA, "second-code") // also after a restart

	db := connect(t, b, dsn)
	if n := number(t, db, `SELECT COUNT(*) FROM state_transitions WHERE trigger = 'credentials_updated' AND printer_id = 'prt_a' AND created_at IS NOT NULL`); n != 2 {
		t.Errorf("%d events, want 2", n)
	}
	var raw []byte
	var meta string
	if err := db.QueryRowContext(ctx, `SELECT ciphertext FROM printer_credentials`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT metadata_json FROM state_transitions WHERE trigger = 'credentials_updated' ORDER BY id DESC`).Scan(&meta); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "code") || strings.Contains(string(raw), "serial") || meta != `{"forced":"false","verified":"true"}` {
		t.Errorf("stored %q with %s, want ciphertext and the two flags", raw, meta)
	}
	// A row that is moved to another printer does not open there.
	exec(t, db, `UPDATE printer_credentials SET printer_id = 'prt_b'`)
	moved, err := s.GetPrinterCredential(ctx, printerB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.Open(moved); err == nil {
		t.Error("the credential of one printer opens for another")
	}
}

func testCredentialMigration(t *testing.T, b Backend) {
	db := connect(t, b, b.New(t))
	if err := b.migrate(db, 9); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO printers (printer_id, display_name, driver, created_at, updated_at) VALUES ('prt_c', '', 'elegoo_cc2', '2027-01-01T00:00:00Z', '2027-01-01T00:00:00Z')`)
	if err := b.migrate(db, 10); err != nil {
		t.Fatal(err)
	}
	insert := func(id, kid string, nonce, ciphertext int) error {
		// Only PostgreSQL has this function, and its own way to write bytes.
		literal := func(n int) string { return "X'" + strings.Repeat("ab", n) + "'" }
		if _, err := db.ExecContext(t.Context(), `SELECT pg_backend_pid()`); err == nil {
			literal = func(n int) string { return `'\x` + strings.Repeat("ab", n) + "'" }
		}
		_, err := db.ExecContext(t.Context(), `INSERT INTO printer_credentials (printer_id, kid, nonce, ciphertext, updated_at)
			VALUES ('`+id+`', '`+kid+`', `+literal(nonce)+`, `+literal(ciphertext)+`, '2027-01-01T00:00:00Z')`)
		return err
	}
	if insert("prt_none", "k", 12, 20) == nil || insert("prt_c", "", 12, 20) == nil || insert("prt_c", "k", 11, 20) == nil || insert("prt_c", "k", 12, 16) == nil {
		t.Error("a row that is no sealed credential is stored")
	}
	if err := insert("prt_c", "k", 12, 20); err != nil {
		t.Error(err)
	}
	if err := errors.Join(b.migrate(db, 9), b.migrate(db, 10)); err != nil {
		t.Fatal(err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM printer_credentials`); n != 0 {
		t.Errorf("%d credentials, want none", n)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM printers WHERE printer_id = 'prt_c'`); n != 1 {
		t.Errorf("%d printers are left, want 1", n)
	}
}
