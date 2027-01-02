// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// testArtifactBlobs: a blob has a length only once it is committed, its chunks are found
// by any byte in them, and it goes with them.
func testArtifactBlobs(t *testing.T, b Backend) {
	s, db := pair(t, b)
	ctx, at := t.Context(), time.Date(2026, 12, 30, 5, 10, 0, 0, time.UTC)
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM artifact_blob_chunks`).Scan(&n); err != nil || n != want {
			t.Errorf("%d chunks, %v; want %d", n, err, want)
		}
	}
	if err := s.AppendArtifactBlob(ctx, "ver_1", 0, []byte("x")); err == nil {
		t.Error("a chunk of no blob was taken")
	}
	// Every byte there is, as the database must not take them for text.
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	if err := errors.Join(s.AddArtifactBlob(ctx, "gcode", "ver_1", at), s.AppendArtifactBlob(ctx, "ver_1", 0, all), s.AppendArtifactBlob(ctx, "ver_1", 256, []byte("end"))); err != nil {
		t.Fatal(err)
	}
	if s.AddArtifactBlob(ctx, "gcode", "ver_1", at) == nil || s.AppendArtifactBlob(ctx, "ver_1", 256, []byte("END")) == nil || s.AddArtifactBlob(ctx, "elsewhere", "ver_2", at) == nil {
		t.Error("a second blob or chunk in the same place, or one of no area, was taken")
	}
	for _, tc := range []struct {
		at, start int64
		want      []byte
	}{{0, 0, all}, {255, 0, all}, {256, 256, []byte("end")}, {1000, 256, []byte("end")}} {
		if got, start, err := s.ArtifactBlobChunk(ctx, "ver_1", tc.at); err != nil || start != tc.start || !bytes.Equal(got, tc.want) {
			t.Errorf("the chunk at %d: %q from %d, %v", tc.at, got, start, err)
		}
	}
	if _, _, err := s.ArtifactBlobChunk(ctx, "ver_2", 0); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a chunk of no blob: %v", err)
	}
	if _, err := s.ArtifactBlobSize(ctx, "gcode", "ver_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("before it is committed: %v", err)
	}
	if err := s.CommitArtifactBlob(ctx, "ver_1", 259, "digest"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ArtifactBlobSize(ctx, "gcode", "ver_1"); err != nil || n != 259 {
		t.Errorf("committed: %d bytes, %v", n, err)
	}
	if _, err := s.ArtifactBlobSize(ctx, "models", "ver_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("in another area: %v", err)
	}
	for _, version := range []string{"ver_1", "ver_2"} {
		if err := s.CommitArtifactBlob(ctx, version, 1, ""); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("committing %s, which is committed or is none: %v", version, err)
		}
	}

	// Only what is old and not committed is unfinished.
	for version, age := range map[string]time.Duration{"ver_old": time.Hour, "ver_new": 0} {
		if err := errors.Join(s.AddArtifactBlob(ctx, "models", version, at.Add(-age)), s.AppendArtifactBlob(ctx, version, 0, []byte("x"))); err != nil {
			t.Fatal(err)
		}
	}
	count(4)
	if err := s.RemoveUnfinishedArtifactBlobs(ctx, at); err != nil {
		t.Fatal(err)
	}
	count(3)
	if err := s.AppendArtifactBlob(ctx, "ver_old", 1, []byte("x")); err == nil {
		t.Error("a chunk of a removed blob was taken")
	}
	if err := errors.Join(s.RemoveArtifactBlob(ctx, "gcode", "ver_new"), s.RemoveArtifactBlob(ctx, "gcode", "ver_none")); err != nil {
		t.Error(err)
	}
	count(3) // it is in another area
	if err := errors.Join(s.RemoveArtifactBlob(ctx, "models", "ver_new"), s.RemoveArtifactBlob(ctx, "gcode", "ver_1")); err != nil {
		t.Error(err)
	}
	count(0)
}

// testArtifactLinkKey: whoever comes first, all get the same key, also later.
func testArtifactLinkKey(t *testing.T, b Backend) {
	dsn := b.New(t)
	stores := []domain.Store{open(t, b, dsn), open(t, b, dsn)}
	if _, err := stores[0].ArtifactLinkKey(t.Context(), []byte("short")); err == nil || bytes.Contains([]byte(err.Error()), []byte("short")) {
		t.Errorf("a key that is too short: %v", err)
	}
	const each = 5
	keys := make([][]byte, len(stores)*each)
	var wait sync.WaitGroup
	for i := range keys {
		wait.Go(func() {
			key, err := stores[i%len(stores)].ArtifactLinkKey(context.WithoutCancel(t.Context()), bytes.Repeat([]byte{byte(i)}, 32))
			if err != nil {
				t.Error(err)
			}
			keys[i] = key
		})
	}
	wait.Wait()
	again, err := open(t, b, dsn).ArtifactLinkKey(t.Context(), bytes.Repeat([]byte{99}, 32))
	if err != nil || len(again) != 32 || again[0] == 99 {
		t.Errorf("after a restart: %x, %v", again, err)
	}
	for i, key := range keys {
		if !bytes.Equal(key, again) {
			t.Errorf("caller %d has another key", i)
		}
	}
}

// testArtifactBlobMigration: 013 changes nothing of the version before, up or down.
func testArtifactBlobMigration(t *testing.T, b Backend) {
	dsn, db, _ := old005(t, b, history005)
	if err := b.migrate(db, 12); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, db, "")
	s := open(t, b, dsn)
	Register(t, s, printerA)
	one := artifact(1, printerA, domain.ArtifactGCode, 1, time.Now())
	publish(t, s, one)
	if err := errors.Join(s.AddArtifactBlob(t.Context(), "gcode", one.Version, time.Now()), s.AppendArtifactBlob(t.Context(), one.Version, 0, []byte("x"))); err != nil {
		t.Fatal(err)
	}
	wantSame(t, "up", snapshot(t, db, ""), before)
	if err := errors.Join(s.Close(), b.migrate(db, 12)); err != nil {
		t.Fatal(err)
	}
	wantSame(t, "down", snapshot(t, db, ""), before)
	for _, table := range []string{"artifact_blobs", "artifact_blob_chunks", "artifact_link_keys"} {
		if _, err := db.ExecContext(t.Context(), `SELECT 1 FROM `+table); err == nil {
			t.Errorf("%s is still there after the rollback", table)
		}
	}
	if got, err := open(t, b, dsn).GetArtifact(t.Context(), one.ID); err != nil || got.Version != one.Version {
		t.Errorf("the record after the way down and up: %+v, %v", got, err)
	}
}
