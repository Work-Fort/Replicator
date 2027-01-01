package httpapi

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/sqlite"
	"github.com/Work-Fort/Replicator/internal/infra/storetest"
	"github.com/Work-Fort/Replicator/internal/service"
)

// Every route of the daemon's records takes the printer they are of, and
// neither reads nor changes anything for another one.
func TestRecordsPrinterScope(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	storetest.Register(t, store, storetest.PrinterID)
	lt := service.NewLifetimeService(service.LifetimeConfig{Store: store, PrinterID: storetest.PrinterID, History: noHistory{}})
	sp := service.NewSpoolService(service.SpoolConfig{Store: store, PrinterID: storetest.PrinterID, Files: &stubFiles{}})
	c := NewClient(newAPI(t, Config{
		PrinterID: storetest.PrinterID, Lifetime: lt, Spools: sp,
		JamFallback: service.NewJamFallbackReport(store, storetest.PrinterID, sp, 10, nil),
		Maintenance: service.NewMaintenanceService(service.MaintenanceConfig{Store: store, PrinterID: storetest.PrinterID, Lifetime: lt}),
	}, nil).URL)
	ctx := t.Context()
	one := func(_ any, err error) error { return err }
	figure, used := int64(3600), 5.0
	calls := func(c *Client) map[string]error {
		out := map[string]error{
			"GET spools":        one(c.SpoolUsage(ctx)),
			"PUT spools":        one(c.SetSpool(ctx, 1, SpoolSet{UsedG: &used})),
			"PUT lifetime":      one(c.SetLifetime(ctx, LifetimeSetRequest{BaselineS: 3600})),
			"GET lifetime":      one(c.Lifetime(ctx)),
			"PUT interval":      one(c.SetMaintenanceInterval(ctx, 100)),
			"POST services":     one(c.MaintenanceDone(ctx, MaintenanceDoneRequest{LifetimeS: &figure})),
			"GET maintenance":   one(c.Maintenance(ctx)),
			"GET maintenance/l": one(c.MaintenanceLog(ctx, "grease", 1)),
			"POST log":          one(c.LogMaintenance(ctx, MaintenanceLogRequest{Task: "grease", LifetimeS: &figure})),
			"DELETE log":        one(c.DeleteMaintenanceLogEntry(ctx, 1)),
		}
		return out
	}
	for id, want := range map[string]error{"prt_other": domain.ErrPrinterNotFound, domain.LegacyPrinterID: domain.ErrInvalidInput, "nonsense": domain.ErrInvalidInput} {
		for name, err := range calls(c.ForPrinter(id)) {
			if !errors.Is(err, want) {
				t.Errorf("%s for %s: %v, want %v", name, id, err, want)
			}
		}
	}
	if l, err := store.ListMaintenanceLog(ctx, storetest.PrinterID); err != nil || len(l) != 0 {
		t.Errorf("the refused requests left %v, %v", l, err)
	}
	if _, err := store.LatestMaintenanceInterval(ctx, storetest.PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("the refused requests set an interval: %v", err)
	}
	// Setting a spool needs a Canvas, which there is none of here; the scope
	// is let through all the same.
	for _, id := range []string{"", storetest.PrinterID} {
		if err := one(c.ForPrinter(id).LogMaintenance(ctx, MaintenanceLogRequest{Task: "grease", LifetimeS: &figure})); err != nil {
			t.Fatal(err)
		}
		for name, err := range calls(c.ForPrinter(id)) {
			var ae *APIError
			if errors.Is(err, domain.ErrPrinterNotFound) || errors.As(err, &ae) && ae.Status == http.StatusInternalServerError ||
				err != nil && name != "PUT spools" && name != "DELETE log" {
				t.Errorf("%s for %q: %v", name, id, err)
			}
		}
	}
}

// noHistory is a printer that has printed nothing.
type noHistory struct{}

func (noHistory) History(context.Context) (*domain.History, error) { return &domain.History{}, nil }
