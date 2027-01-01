package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
	"github.com/Work-Fort/Replicator/internal/service"
)

// fixedLifetime is a lifetime counter standing at live seconds.
type fixedLifetime struct{ live int64 }

func (f fixedLifetime) Report(context.Context) (*service.LifetimeReport, error) {
	return &service.LifetimeReport{Set: true, TotalS: f.live, LiveS: f.live}, nil
}

func (f fixedLifetime) FigureAt(context.Context, time.Time) (int64, error) { return f.live, nil }

// The routine log over the real routes and the real service: recorded,
// listed (filtered, limited), corrected by delete, and kept apart from the
// services and the reminder.
func TestMaintenanceLogRoutes(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, storetest.PrinterID)
	m := service.NewMaintenanceService(service.MaintenanceConfig{Store: store, PrinterID: storetest.PrinterID, Lifetime: fixedLifetime{live: 230 * 3600}})
	srv := newAPI(t, Config{PrinterID: storetest.PrinterID, Maintenance: m}, nil)
	c := NewClient(srv.URL)
	ctx := t.Context()

	empty, err := c.MaintenanceLog(ctx, "", 0)
	if err != nil || empty.Entries == nil || len(empty.Entries) != 0 {
		t.Fatalf("empty log: %+v, %v", empty, err)
	}
	rods, err := c.LogMaintenance(ctx, MaintenanceLogRequest{Task: "grease rods", Note: "lithium"})
	if err != nil || rods.ID == 0 || rods.Task != "grease rods" || rods.Basis != "live" || rods.LifetimeS != 230*3600 || rods.Lifetime != "230 h 00 min" || rods.Note != "lithium" {
		t.Fatalf("log: %+v, %v", rods, err)
	}
	fig := int64(200 * 3600)
	belts, err := c.LogMaintenance(ctx, MaintenanceLogRequest{Task: "tension belts", At: "2025-06-01T10:00:00Z", LifetimeS: &fig})
	if err != nil || belts.Basis != "given" || belts.At != "2025-06-01T10:00:00Z" || belts.LifetimeS != 200*3600 {
		t.Fatalf("log given: %+v, %v", belts, err)
	}

	l, err := c.MaintenanceLog(ctx, "", 0)
	if err != nil || len(l.Entries) != 2 || l.Entries[0].ID != rods.ID || l.Entries[1].ID != belts.ID {
		t.Fatalf("list: %+v, %v", l, err)
	}
	if l, err = c.MaintenanceLog(ctx, "TENSION BELTS", 0); err != nil || len(l.Entries) != 1 || l.Entries[0].ID != belts.ID {
		t.Errorf("list by task: %+v, %v", l, err)
	}
	if l, err = c.MaintenanceLog(ctx, "", 1); err != nil || len(l.Entries) != 1 || l.Entries[0].ID != rods.ID {
		t.Errorf("list limit: %+v, %v", l, err)
	}

	// The reminder shows the latest of each task and is otherwise untouched.
	r, err := c.Maintenance(ctx)
	if err != nil || r.Recorded || len(r.Services) != 0 || len(r.Routine) != 2 || r.Routine[0].Task != "grease rods" || r.Routine[1].SinceS != 30*3600 || r.Routine[1].Since != "30 h 00 min" {
		t.Errorf("maintenance: %+v, %v", r, err)
	}

	for name, req := range map[string]MaintenanceLogRequest{
		"empty task": {Task: "  "},
		"bad time":   {Task: "x", At: "yesterday"},
		"future":     {Task: "x", At: time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)},
	} {
		_, err := c.LogMaintenance(ctx, req)
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity && ae.Status != http.StatusBadRequest {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}

	gone, err := c.DeleteMaintenanceLogEntry(ctx, rods.ID)
	if err != nil || gone.ID != rods.ID {
		t.Fatalf("delete: %+v, %v", gone, err)
	}
	_, err = c.DeleteMaintenanceLogEntry(ctx, rods.ID)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnprocessableEntity {
		t.Errorf("delete again: %v, want 422", err)
	}
	if l, err = c.MaintenanceLog(ctx, "", 0); err != nil || len(l.Entries) != 1 || l.Entries[0].ID != belts.ID {
		t.Errorf("list after a delete: %+v, %v", l, err)
	}
}
