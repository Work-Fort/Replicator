package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func testMaintenance(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if _, err := s.LatestMaintenanceRecord(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LatestMaintenanceRecord on an empty store: %v, want ErrNotFound", err)
	}
	if list, err := s.ListMaintenanceRecords(ctx, PrinterID); err != nil || len(list) != 0 {
		t.Fatalf("ListMaintenanceRecords on an empty store: %v, %v", list, err)
	}
	if _, err := s.LatestMaintenanceInterval(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LatestMaintenanceInterval on an empty store: %v, want ErrNotFound", err)
	}
	for _, h := range []int{100, 0, 80} {
		i := domain.MaintenanceInterval{Hours: h}
		if err := s.SetMaintenanceInterval(ctx, PrinterID, &i); err != nil || i.SetAt.IsZero() {
			t.Fatalf("SetMaintenanceInterval %d: %v, %+v", h, err, i)
		}
	}
	if i, err := s.LatestMaintenanceInterval(ctx, PrinterID); err != nil || i.Hours != 80 || i.SetAt.IsZero() {
		t.Fatalf("LatestMaintenanceInterval: %+v, %v; want 80", i, err)
	}

	at := time.Date(2025, 6, 1, 10, 0, 0, 0, time.UTC)
	first := domain.MaintenanceRecord{DoneAt: at, LifetimeS: 100 * 3600, Basis: domain.MaintenanceBasisLive, Note: "greased the rods"}
	if err := s.AddMaintenanceRecord(ctx, PrinterID, &first); err != nil || first.ID == 0 || first.CreatedAt.IsZero() {
		t.Fatalf("AddMaintenanceRecord: %v, %+v", err, first)
	}
	got, err := s.LatestMaintenanceRecord(ctx, PrinterID)
	if err != nil || got.ID != first.ID || !got.DoneAt.Equal(at) || got.LifetimeS != 100*3600 || got.Basis != "live" || got.Note != "greased the rods" {
		t.Fatalf("LatestMaintenanceRecord: %+v, %v; want the first", got, err)
	}
	// A correction, recorded later though done earlier: it is the one in use.
	earlier := domain.MaintenanceRecord{DoneAt: at.Add(-48 * time.Hour), LifetimeS: 90 * 3600, Basis: domain.MaintenanceBasisGiven}
	if err := s.AddMaintenanceRecord(ctx, PrinterID, &earlier); err != nil {
		t.Fatalf("AddMaintenanceRecord: %v", err)
	}
	if got, err := s.LatestMaintenanceRecord(ctx, PrinterID); err != nil || got.ID != earlier.ID || got.Basis != "given" || got.LifetimeS != 90*3600 {
		t.Fatalf("LatestMaintenanceRecord after a correction: %+v, %v", got, err)
	}
	list, err := s.ListMaintenanceRecords(ctx, PrinterID)
	if err != nil || len(list) != 2 || list[0].ID != earlier.ID || list[1].ID != first.ID {
		t.Fatalf("ListMaintenanceRecords: %+v, %v", list, err)
	}

	if _, _, err := s.MaintenanceReminders(ctx, PrinterID, 0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("MaintenanceReminders before any: %v, want ErrNotFound", err)
	}
	m := domain.MaintenanceReminder{MarkH: 300, LifetimeS: 310 * 3600}
	if ok, err := s.AddMaintenanceReminder(ctx, PrinterID, &m); err != nil || !ok || m.PostedAt.IsZero() {
		t.Fatalf("AddMaintenanceReminder: %v, %v, %+v", ok, err, m)
	}
	if ok, err := s.AddMaintenanceReminder(ctx, PrinterID, &domain.MaintenanceReminder{MarkH: 300, LifetimeS: 1, Notified: true}); err != nil || ok {
		t.Fatalf("AddMaintenanceReminder again: %v, %v; want false", ok, err)
	}
	if ok, err := s.AddMaintenanceReminder(ctx, PrinterID, &domain.MaintenanceReminder{MarkH: 400, LifetimeS: 400*3600 + 5, Notified: true}); err != nil || !ok {
		t.Fatalf("AddMaintenanceReminder 400: %v, %v", ok, err)
	}
	// The same mark for a service: a record of its own.
	if ok, err := s.AddMaintenanceReminder(ctx, PrinterID, &domain.MaintenanceReminder{MarkH: 300, RecordID: first.ID, LifetimeS: 320 * 3600, Notified: true}); err != nil || !ok {
		t.Fatalf("AddMaintenanceReminder 300 of a service: %v, %v", ok, err)
	}
	lo, hi, err := s.MaintenanceReminders(ctx, PrinterID, 0)
	if err != nil || lo.MarkH != 300 || lo.Notified || lo.RecordID != 0 || lo.LifetimeS != 310*3600 ||
		hi.MarkH != 400 || !hi.Notified || hi.LifetimeS != 400*3600+5 {
		t.Errorf("MaintenanceReminders(0): %+v, %+v, %v", lo, hi, err)
	}
	lo, hi, err = s.MaintenanceReminders(ctx, PrinterID, first.ID)
	if err != nil || lo.MarkH != 300 || hi.MarkH != 300 || hi.RecordID != first.ID || hi.LifetimeS != 320*3600 {
		t.Errorf("MaintenanceReminders(first): %+v, %+v, %v", lo, hi, err)
	}
	if _, _, err := s.MaintenanceReminders(ctx, PrinterID, earlier.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("MaintenanceReminders of another service: %v, want ErrNotFound", err)
	}

	// The routine log: separate from the services.
	if list, err := s.ListMaintenanceLog(ctx, PrinterID); err != nil || len(list) != 0 {
		t.Fatalf("ListMaintenanceLog on an empty log: %v, %v", list, err)
	}
	a := domain.MaintenanceLogEntry{At: at, LifetimeS: 100 * 3600, Basis: domain.MaintenanceBasisLive, Task: "grease rods", Note: "lithium"}
	if err := s.AddMaintenanceLogEntry(ctx, PrinterID, &a); err != nil || a.ID == 0 || a.CreatedAt.IsZero() {
		t.Fatalf("AddMaintenanceLogEntry: %v, %+v", err, a)
	}
	b := domain.MaintenanceLogEntry{At: at.Add(24 * time.Hour), LifetimeS: 110 * 3600, Basis: domain.MaintenanceBasisGiven, Task: "tension belts"}
	c := domain.MaintenanceLogEntry{At: at.Add(-24 * time.Hour), LifetimeS: 90 * 3600, Basis: domain.MaintenanceBasisPrints, Task: "grease rods"}
	for _, e := range []*domain.MaintenanceLogEntry{&b, &c} {
		if err := s.AddMaintenanceLogEntry(ctx, PrinterID, e); err != nil {
			t.Fatalf("AddMaintenanceLogEntry: %v", err)
		}
	}
	logged, err := s.ListMaintenanceLog(ctx, PrinterID)
	if err != nil || len(logged) != 3 || logged[0].ID != b.ID || logged[1].ID != a.ID || logged[2].ID != c.ID {
		t.Fatalf("ListMaintenanceLog: %+v, %v; want newest done first (b, a, c)", logged, err)
	}
	if g := logged[1]; !g.At.Equal(at) || g.LifetimeS != 100*3600 || g.Basis != "live" || g.Task != "grease rods" || g.Note != "lithium" || g.CreatedAt.IsZero() {
		t.Errorf("ListMaintenanceLog entry: %+v", g)
	}
	// An entry does not touch the services.
	if got, err := s.LatestMaintenanceRecord(ctx, PrinterID); err != nil || got.ID != earlier.ID {
		t.Errorf("LatestMaintenanceRecord after log entries: %+v, %v", got, err)
	}
	if err := s.DeleteMaintenanceLogEntry(ctx, PrinterID, a.ID); err != nil {
		t.Fatalf("DeleteMaintenanceLogEntry: %v", err)
	}
	if err := s.DeleteMaintenanceLogEntry(ctx, PrinterID, a.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("DeleteMaintenanceLogEntry again: %v, want ErrNotFound", err)
	}
	if logged, err := s.ListMaintenanceLog(ctx, PrinterID); err != nil || len(logged) != 2 {
		t.Errorf("ListMaintenanceLog after a delete: %+v, %v", logged, err)
	}
}
