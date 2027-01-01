package storetest

import (
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func bridgedPrinter(id, name, subject string) domain.BridgedPrinter {
	return domain.BridgedPrinter{
		PrinterInfo: domain.PrinterInfo{ID: id, DisplayName: name, Driver: domain.DriverElegooCC2},
		Owner:       domain.BridgeOwner{Issuer: "https://issuer.example", Subject: subject},
	}
}

func testBridgedPrinters(t *testing.T, b Backend) {
	dsn := b.New(t)
	s := open(t, b, dsn)
	Register(t, s, printerA)
	ctx := t.Context()
	claim := func(want error, p domain.BridgedPrinter) {
		t.Helper()
		if err := s.ClaimBridgedPrinter(ctx, p); !errors.Is(err, want) {
			t.Errorf("claiming %s for %v: %v, want %v", p.ID, p.Owner, err, want)
		}
	}
	first, renamed := bridgedPrinter("prt_c", "Workshop", "usr_kim"), bridgedPrinter("prt_c", "Garage", "usr_kim")
	claim(nil, first)
	claim(nil, renamed)
	claim(nil, renamed)
	bambu := bridgedPrinter(printerB, "", "usr_eve")
	bambu.Driver = domain.DriverBambuLAN
	claim(nil, bambu)
	claim(domain.ErrPrinterTaken, bridgedPrinter("prt_c", "Mine", "usr_eve"))
	claim(domain.ErrPrinterTaken, bridgedPrinter(printerA, "Mine", "usr_kim")) // the daemon's own
	// The same subject of another issuer is somebody else.
	other := bridgedPrinter("prt_c", "Mine", "usr_kim")
	other.Owner.Issuer = "https://other.example"
	claim(domain.ErrPrinterTaken, other)
	changed := renamed
	changed.Driver = domain.DriverFake
	claim(domain.ErrInvalidInput, changed)
	claim(domain.ErrInvalidInput, bridgedPrinter("prt_d", "", ""))
	claim(domain.ErrInvalidInput, bridgedPrinter("no ID", "", "usr_kim"))

	// Of claims at the same time one wins.
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			errs[i] = s.ClaimBridgedPrinter(ctx, bridgedPrinter("prt_race", "", "usr_"+string(rune('a'+i))))
		})
	}
	wg.Wait()
	won := ""
	for i, err := range errs {
		switch {
		case err == nil && won == "":
			won = "usr_" + string(rune('a'+i))
		case err == nil:
			t.Error("two claims won")
		case !errors.Is(err, domain.ErrPrinterTaken):
			t.Errorf("claim %d: %v", i, err)
		}
	}
	want := []domain.BridgedPrinter{bambu, renamed, bridgedPrinter("prt_race", "", won)}
	for _, st := range []domain.Store{s, open(t, b, dsn)} { // also after a restart
		if got, err := st.ListBridgedPrinters(ctx); err != nil || !slices.Equal(got, want) {
			t.Errorf("the bridged printers are %v, %v; want %v", got, err, want)
		}
	}
}

func testBridgeMigration(t *testing.T, b Backend) {
	db := connect(t, b, b.New(t))
	insert := func(id, issuer string) error {
		_, err := db.ExecContext(t.Context(), `INSERT INTO bridged_printers (printer_id, owner_issuer, owner_subject) VALUES ('`+id+`', '`+issuer+`', 'usr_kim')`)
		return err
	}
	if err := b.migrate(db, 9); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO printers (printer_id, display_name, driver, created_at, updated_at) VALUES ('prt_c', '', 'elegoo_cc2', '2027-01-01T00:00:00Z', '2027-01-01T00:00:00Z')`)
	if insert("prt_none", "https://issuer.example") == nil || insert("prt_c", "") == nil {
		t.Error("a bridged printer without a printer or an owner is stored")
	}
	if err := insert("prt_c", "https://issuer.example"); err != nil {
		t.Error(err)
	}
	if err := b.migrate(db, 8); err != nil {
		t.Fatal(err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM printers WHERE printer_id = 'prt_c'`); n != 1 {
		t.Errorf("%d printers are left, want 1", n)
	}
	if err := b.migrate(db, 9); err != nil {
		t.Fatal(err)
	}
	if n := number(t, db, `SELECT COUNT(*) FROM bridged_printers`); n != 0 {
		t.Errorf("%d owners, want none", n)
	}
}
