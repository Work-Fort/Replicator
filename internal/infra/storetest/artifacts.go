package storetest

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func artifact(n int, printer string, kind domain.ArtifactKind, size int64, at time.Time) *domain.Artifact {
	return &domain.Artifact{
		ID: fmt.Sprintf("art_%d", n), PrinterID: printer, Kind: kind, Filename: "größe " + fmt.Sprint(n) + ".stl",
		ContentType: "model/stl", SizeBytes: size, SHA256: fmt.Sprintf("%064d", n), Version: fmt.Sprintf("ver_%d", n),
		CreatedBy: "client:one", CreatedAt: at,
	}
}

func publish(t *testing.T, s domain.Store, list ...*domain.Artifact) {
	t.Helper()
	for _, a := range list {
		if err := errors.Join(s.AddArtifact(t.Context(), a), s.PublishArtifact(t.Context(), a.ID)); err != nil {
			t.Fatal(err)
		}
	}
}

func artifactIDs(list []*domain.Artifact) []string {
	out := []string{}
	for _, a := range list {
		out = append(out, a.ID)
	}
	return out
}

// testArtifacts: a record is readable only between its publication and its
// retirement, and the list is by scope, newest first.
func testArtifacts(t *testing.T, b Backend) {
	s, db := pair(t, b)
	ctx, at := t.Context(), time.Date(2026, 12, 30, 5, 10, 0, 0, time.UTC)
	one := artifact(1, printerA, domain.ArtifactModelSTL, 10, at.Add(250*time.Millisecond+time.Microsecond))
	if err := s.AddArtifact(ctx, one); err != nil {
		t.Fatal(err)
	}
	hidden := func(when string) {
		t.Helper()
		_, byID := s.GetArtifact(ctx, one.ID)
		_, byVersion := s.GetArtifactVersion(ctx, one.Version)
		list, err := s.ListArtifacts(ctx, domain.ArtifactScope{All: true}, nil, 10)
		if !errors.Is(byID, domain.ErrNotFound) || !errors.Is(byVersion, domain.ErrNotFound) || err != nil || len(list) != 0 {
			t.Errorf("%s: %v, %v, list %v, %v", when, byID, byVersion, list, err)
		}
	}
	hidden("before the publication")
	if err := s.RetireArtifact(ctx, one.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("retiring an unpublished artifact: %v", err)
	}
	if err := s.PublishArtifact(ctx, one.ID); err != nil {
		t.Fatal(err)
	}
	for what, get := range map[string]func() (*domain.Artifact, error){
		"ID":      func() (*domain.Artifact, error) { return s.GetArtifact(ctx, one.ID) },
		"version": func() (*domain.Artifact, error) { return s.GetArtifactVersion(ctx, one.Version) },
	} {
		if got, err := get(); err != nil || *got != *one {
			t.Errorf("by %s:\n got %+v, %v\nwant %+v", what, got, err, one)
		}
	}

	// The same whole second as 1, and as each other; a later one; and one of
	// no printer.
	publish(t, s, artifact(3, printerB, domain.ArtifactGCode, 20, at), artifact(2, printerA, domain.ArtifactGCode, 30, at),
		artifact(4, "", domain.ArtifactModelSTL, 40, at.Add(time.Hour)))
	for _, tc := range []struct {
		scope domain.ArtifactScope
		want  []string
	}{
		{domain.ArtifactScope{}, []string{}},
		{domain.ArtifactScope{All: true}, []string{"art_4", "art_1", "art_2", "art_3"}},
		{domain.ArtifactScope{Unassigned: true}, []string{"art_4"}},
		{domain.ArtifactScope{Printers: []string{printerB}}, []string{"art_3"}},
		{domain.ArtifactScope{Printers: []string{printerA, printerB, "prt_none"}}, []string{"art_1", "art_2", "art_3"}},
		{domain.ArtifactScope{AllPrinters: true}, []string{"art_1", "art_2", "art_3"}},
		{domain.ArtifactScope{AllPrinters: true, Printers: []string{printerB}}, []string{"art_1", "art_2", "art_3"}},
		{domain.ArtifactScope{AllPrinters: true, Unassigned: true}, []string{"art_4", "art_1", "art_2", "art_3"}},
		{domain.ArtifactScope{Unassigned: true, Printers: []string{printerA}}, []string{"art_4", "art_1", "art_2"}},
	} {
		got := []string{}
		var after *domain.ArtifactCursor
		for { // one at a time: the cursor must neither skip nor repeat
			list, err := s.ListArtifacts(ctx, tc.scope, after, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) == 0 {
				break
			}
			got = append(got, artifactIDs(list)...)
			after = &domain.ArtifactCursor{CreatedAt: list[0].CreatedAt, ID: list[0].ID}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.scope, got, tc.want)
		}
	}

	exec(t, db, `UPDATE printers SET display_name = 'Left' WHERE printer_id = 'prt_a'`)
	if err := s.RetireArtifact(ctx, "art_3"); err != nil {
		t.Fatal(err)
	}
	u, err := s.ArtifactUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(u.Printers, func(a, b domain.PrinterArtifactUsage) int { return int(a.Bytes - b.Bytes) })
	if want := []domain.PrinterArtifactUsage{{PrinterID: "", Bytes: 40}, {PrinterID: printerA, DisplayName: "Left", Bytes: 40}}; u.RetiredBytes != 20 ||
		len(u.Printers) != 2 || !slices.Contains(want, u.Printers[0]) || !slices.Contains(want, u.Printers[1]) || u.Printers[0] == u.Printers[1] {
		t.Errorf("usage %+v", u)
	}
	if list, err := s.RetiredArtifacts(ctx, 10); err != nil || !slices.Equal(artifactIDs(list), []string{"art_3"}) {
		t.Errorf("retired: %v, %v", list, err)
	}
	if err := s.ForgetArtifact(ctx, one.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("forgetting a published artifact: %v", err)
	}
	if err := s.ForgetArtifact(ctx, "art_3"); err != nil {
		t.Error(err)
	}

	// What an earlier run did not finish.
	if err := errors.Join(s.AddArtifact(ctx, artifact(5, "", domain.ArtifactGCode, 1, at)), s.RetireUnpublishedArtifacts(ctx)); err != nil {
		t.Fatal(err)
	}
	if list, err := s.RetiredArtifacts(ctx, 10); err != nil || !slices.Equal(artifactIDs(list), []string{"art_5"}) {
		t.Errorf("retired after a restart: %v, %v", list, err)
	}
}

func testArtifactPrinters(t *testing.T, b Backend) {
	s, _ := pair(t, b)
	for id, want := range map[string]bool{printerA: true, printerB: true, "prt_none": false, "": false, domain.LegacyPrinterID: false} {
		if got, err := s.HasPrinter(t.Context(), id); err != nil || got != want {
			t.Errorf("HasPrinter(%q) = %v, %v", id, got, err)
		}
	}
	for n, id := range []string{"prt_none", domain.LegacyPrinterID} {
		if err := s.AddArtifact(t.Context(), artifact(n, id, domain.ArtifactGCode, 1, time.Now())); err == nil {
			t.Errorf("an artifact of %s was taken", id)
		}
	}
}

func testArtifactLimits(t *testing.T, b Backend) {
	now := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		limit domain.ArtifactLimit
		want  []string
	}{
		"none":     {domain.ArtifactLimit{}, []string{"art_1", "art_2", "art_3", "art_4", "art_9"}},
		"age":      {domain.ArtifactLimit{MaxAge: 48 * time.Hour}, []string{"art_1", "art_2", "art_9"}},
		"size":     {domain.ArtifactLimit{MaxBytes: 30}, []string{"art_1", "art_2", "art_3", "art_9"}},
		"in half":  {domain.ArtifactLimit{MaxBytes: 29}, []string{"art_1", "art_2", "art_9"}},
		"both":     {domain.ArtifactLimit{MaxAge: 24 * time.Hour, MaxBytes: 10}, []string{"art_1", "art_9"}},
		"too much": {domain.ArtifactLimit{MaxBytes: 9}, []string{"art_9"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := pair(t, b)
			for n := 1; n <= 4; n++ { // 1 is the newest
				publish(t, s, artifact(n, "", domain.ArtifactTimelapse, 10, now.Add(-time.Duration(n)*24*time.Hour)))
			}
			// The oldest and largest of all, of another kind.
			publish(t, s, artifact(9, printerA, domain.ArtifactModelSTL, 1000, now.Add(-1000*time.Hour)))
			if err := s.RetireExcessArtifacts(t.Context(), domain.ArtifactTimelapse, tc.limit, now); err != nil {
				t.Fatal(err)
			}
			list, err := s.ListArtifacts(t.Context(), domain.ArtifactScope{All: true}, nil, 10)
			if got := artifactIDs(list); err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("left: %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// testArtifactMigration: 007 changes nothing of the version before, up or
// down.
func testArtifactMigration(t *testing.T, b Backend) {
	dsn, db, _ := old005(t, b, history005)
	if err := b.migrate(db, 6); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, db, "")
	s := open(t, b, dsn)
	Register(t, s, printerA)
	publish(t, s, artifact(1, printerA, domain.ArtifactGCode, 1, time.Now()))
	wantSame(t, "up", snapshot(t, db, ""), before)
	if err := errors.Join(s.Close(), b.migrate(db, 6)); err != nil {
		t.Fatal(err)
	}
	wantSame(t, "down", snapshot(t, db, ""), before)
	wantIDs(t, db, printerA, printerA)
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM artifacts`).Scan(&n); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Error("the table is still there after the rollback")
	}
}
