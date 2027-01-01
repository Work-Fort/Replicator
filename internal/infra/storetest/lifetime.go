package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func testLifetime(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if _, err := s.LatestLifetimeBaseline(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LatestLifetimeBaseline on an empty store: %v, want ErrNotFound", err)
	}
	if list, err := s.ListLifetimeBaselines(ctx, PrinterID); err != nil || len(list) != 0 {
		t.Fatalf("ListLifetimeBaselines on an empty store: %v, %v", list, err)
	}
	at := time.Date(2025, 1, 2, 3, 4, 0, 0, time.UTC)
	first := domain.LifetimeBaseline{Seconds: 100 * 3600, VerifiedAt: at}
	if err := s.AddLifetimeBaseline(ctx, PrinterID, &first); err != nil {
		t.Fatalf("AddLifetimeBaseline: %v", err)
	}
	if first.ID == 0 || first.CreatedAt.IsZero() {
		t.Errorf("AddLifetimeBaseline did not set ID and CreatedAt: %+v", first)
	}
	second := domain.LifetimeBaseline{Seconds: 101 * 3600, VerifiedAt: at.Add(time.Hour)}
	if err := s.AddLifetimeBaseline(ctx, PrinterID, &second); err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestLifetimeBaseline(ctx, PrinterID)
	if err != nil || got.ID != second.ID || got.Seconds != second.Seconds || !got.VerifiedAt.Equal(second.VerifiedAt) {
		t.Errorf("LatestLifetimeBaseline: %+v, %v; want %+v", got, err, second)
	}
	list, err := s.ListLifetimeBaselines(ctx, PrinterID)
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[1].ID != first.ID {
		t.Errorf("ListLifetimeBaselines: %v, %v; want the second, then the first", list, err)
	}

	end := at.Unix()
	for _, j := range []domain.LifetimeJob{
		{TaskID: "t-before", Name: "a.gcode", BeginTime: end - 600, EndTime: end - 60, DurationS: 540, Status: 1},
		{TaskID: "t-at", Name: "b.gcode", BeginTime: end - 300, EndTime: end, DurationS: 300, Status: 1},
		{TaskID: "t-after", Name: "c.gcode", BeginTime: end, EndTime: end + 3600, DurationS: 3600, Status: 3},
	} {
		isNew, err := s.SaveLifetimeJob(ctx, PrinterID, &j)
		if err != nil || !isNew {
			t.Fatalf("SaveLifetimeJob %s: %v, %v; want new", j.TaskID, isNew, err)
		}
	}
	// Saving a job again updates it and is not new.
	again := domain.LifetimeJob{TaskID: "t-after", Name: "c.gcode", BeginTime: end, EndTime: end + 7200, DurationS: 7200, Status: 1}
	if isNew, err := s.SaveLifetimeJob(ctx, PrinterID, &again); err != nil || isNew {
		t.Fatalf("SaveLifetimeJob again: %v, %v; want not new", isNew, err)
	}
	jobs, err := s.LifetimeJobsEndedAfter(ctx, PrinterID, end)
	if err != nil || len(jobs) != 1 || jobs[0].TaskID != "t-after" || jobs[0].DurationS != 7200 || jobs[0].Status != 1 || jobs[0].RecordedAt.IsZero() {
		t.Fatalf("LifetimeJobsEndedAfter(end): %+v, %v; want t-after, updated", jobs, err)
	}
	jobs, err = s.LifetimeJobsEndedAfter(ctx, PrinterID, end-30)
	if err != nil || len(jobs) != 2 || jobs[0].TaskID != "t-at" || jobs[1].TaskID != "t-after" {
		t.Errorf("LifetimeJobsEndedAfter(end-30): %+v, %v; want t-at, t-after", jobs, err)
	}
}

func testMilestones(t *testing.T, s domain.Store) {
	ctx := t.Context()
	if _, err := s.LatestLifetimeMilestone(ctx, PrinterID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LatestLifetimeMilestone on an empty store: %v, want ErrNotFound", err)
	}
	m := domain.LifetimeMilestone{Hours: 100, TotalS: 100*3600 + 5, Notified: false}
	if ok, err := s.AddLifetimeMilestone(ctx, PrinterID, &m); err != nil || !ok || m.ReachedAt.IsZero() {
		t.Fatalf("AddLifetimeMilestone: %v, %v, %+v", ok, err, m)
	}
	if ok, err := s.AddLifetimeMilestone(ctx, PrinterID, &domain.LifetimeMilestone{Hours: 100, TotalS: 1, Notified: true}); err != nil || ok {
		t.Fatalf("AddLifetimeMilestone again: %v, %v; want false", ok, err)
	}
	if ok, err := s.AddLifetimeMilestone(ctx, PrinterID, &domain.LifetimeMilestone{Hours: 150, TotalS: 150 * 3600, Notified: true}); err != nil || !ok {
		t.Fatalf("AddLifetimeMilestone 150: %v, %v", ok, err)
	}
	got, err := s.LatestLifetimeMilestone(ctx, PrinterID)
	if err != nil || got.Hours != 150 || !got.Notified || got.TotalS != 150*3600 {
		t.Errorf("LatestLifetimeMilestone: %+v, %v; want 150 h, notified", got, err)
	}
}
