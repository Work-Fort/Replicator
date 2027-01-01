package sqlite

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
)

// newTestStore returns an in-memory store as the port it implements.
func newTestStore(t *testing.T) domain.Store {
	t.Helper()
	s, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStore(t *testing.T) { storetest.Run(t, newTestStore) }

func TestStorePrinters(t *testing.T) {
	storetest.RunBackend(t, storetest.Backend{
		New:      func(t *testing.T) string { return filepath.Join(t.TempDir(), "replicator.db") },
		Open:     func(dsn string) (domain.Store, error) { return Open(dsn) },
		Connect:  connect,
		Migrator: migrator,
	})
}

// A database file keeps its content across a close: what a restart of the
// daemon relies on. The migrations run again on the second open and change
// nothing.
func TestStoreFileSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "replicator.db")
	if _, err := Open(path); err == nil {
		t.Fatal("Open in a directory that does not exist succeeded")
	}
	path = filepath.Join(t.TempDir(), "replicator.db")
	open := func() domain.Store {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ctx := t.Context()
	s := open()
	storetest.Register(t, s, storetest.PrinterID)
	if err := s.SaveSpool(ctx, storetest.PrinterID, &domain.SpoolUsage{TrayID: 2, Present: true, Material: "PETG", UsedG: 640}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePrintTally(ctx, storetest.PrinterID, &domain.PrintTally{Job: "job-1", Progress: 37, TrayID: 2}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open()
	defer func() { _ = s.Close() }()
	u, err := s.GetSpool(ctx, storetest.PrinterID, 0, 2)
	if err != nil || u.UsedG != 640 || u.Material != "PETG" || !u.Present {
		t.Errorf("after reopening: %+v, %v", u, err)
	}
	p, err := s.GetPrintTally(ctx, storetest.PrinterID)
	if err != nil || p.Job != "job-1" || p.Progress != 37 {
		t.Errorf("after reopening: %+v, %v", p, err)
	}
}
