// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

func testCADDesigns(t *testing.T, b Backend) {
	dsn := b.New(t)
	s := open(t, b, dsn)
	ctx := t.Context()
	since := time.Date(2026, 5, 4, 3, 2, 1, 1000, time.UTC)
	d := &domain.CADDesign{
		ID: "cad_1", Title: "Bracket", Address: domain.CADAddress{Host: "127.0.0.1", Port: 4000},
		OwnerIssuer: "https://issuer.example", OwnerSubject: "agent", Live: true,
		Writer: domain.CADWriter{Generation: 1, Type: domain.ActorAgent, Issuer: "https://issuer.example", Subject: "agent", Since: since},
		State:  domain.CADState{Document: domain.EmptyCADDocument("Bracket")},
	}
	if err := s.CreateCADDesign(ctx, d); err != nil {
		t.Fatal(err)
	}
	if s.CreateCADDesign(ctx, d) == nil {
		t.Error("a second design of the same ID is stored")
	}
	same := func(s domain.CADStore, want *domain.CADDesign) {
		t.Helper()
		got, err := s.GetCADDesign(ctx, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
		}
	}
	same(s, d)
	if _, err := s.GetCADDesign(ctx, "cad_2"); !errors.Is(err, domain.ErrCADNotFound) {
		t.Errorf("no design: %v, want ErrCADNotFound", err)
	}

	// A change that fails changes nothing.
	failure := errors.New("no")
	if _, err := s.ChangeCADDesign(ctx, d.ID, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) { d.Step = 9; return nil, failure }); !errors.Is(err, failure) {
		t.Errorf("a change that fails: %v", err)
	}
	same(s, d)
	changed, err := s.ChangeCADDesign(ctx, d.ID, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) {
		d.ChannelID, d.LiveDesignID, d.MessageID = "channel", "ld_1", 7
		d.Preview = domain.CADPreview{EndpointID: "ep_1", Ref: "pvref_1"}
		d.Writer = domain.CADWriter{Generation: 2, Type: domain.ActorHuman, Issuer: "https://issuer.example", Subject: "kim", Since: since}
		d.Step, d.StepDigest, d.StepResult = 1, "digest", json.RawMessage(`{"count":1}`)
		d.State = domain.CADState{Document: domain.EmptyCADDocument("Edited"), Resume: domain.CADResume{
			Sketch: 3, Selection: &domain.CADSelectFace{Body: "Body1", Point: [3]float64{1, 2.5, -3}}, Cursor: &domain.CADCursor{Show: true, Speed: 2},
		}}
		return &domain.CADCheckpoint{ID: "cadcp_1", Step: 1, Document: d.State.Document, SavedBy: domain.Actor{Issuer: "https://issuer.example", Subject: "kim", Type: domain.ActorHuman}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	same(s, changed)
	db := connect(t, b, dsn)
	var subject, document string
	if err := db.QueryRowContext(ctx, `SELECT saved_by_subject, document FROM cad_checkpoints WHERE design_id = 'cad_1' AND step = 1`).Scan(&subject, &document); err != nil ||
		subject != "kim" || document != changed.State.Document.Text {
		t.Errorf("the checkpoint: %q, %q, %v", subject, document, err)
	}
	// A checkpoint is a person's, and goes with its change.
	if _, err := s.ChangeCADDesign(ctx, d.ID, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) {
		d.Step = 2
		return &domain.CADCheckpoint{ID: "cadcp_2", Step: 2, Document: d.State.Document, SavedBy: domain.Actor{Subject: "agent", Type: domain.ActorAgent}}, nil
	}); err == nil {
		t.Error("an agent's checkpoint is stored")
	}
	same(s, changed)

	// It is open until it has ended and has no address.
	open := func(want int) {
		t.Helper()
		if list, err := s.ListOpenCADDesigns(ctx); err != nil || len(list) != want {
			t.Errorf("open: %d, %v, want %d", len(list), err, want)
		}
	}
	for _, step := range []struct {
		change func(*domain.CADDesign)
		want   int
	}{
		{func(d *domain.CADDesign) { d.Live = false }, 1},
		{func(d *domain.CADDesign) { d.Address = domain.CADAddress{} }, 0},
	} {
		if _, err := s.ChangeCADDesign(ctx, d.ID, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) { step.change(d); return nil, nil }); err != nil {
			t.Fatal(err)
		}
		open(step.want)
	}
}

// Changes of one design do not overtake each other.
func testCADConcurrent(t *testing.T, b Backend) {
	dsn := b.New(t)
	stores := []domain.Store{open(t, b, dsn), open(t, b, dsn)}
	d := &domain.CADDesign{ID: "cad_1", OwnerIssuer: "i", OwnerSubject: "s", Live: true, Writer: domain.CADWriter{Generation: 1}, State: domain.CADState{Document: domain.EmptyCADDocument("a")}}
	if err := stores[0].CreateCADDesign(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	const each = 10
	var wait sync.WaitGroup
	for _, s := range stores {
		for range each {
			wait.Go(func() {
				if _, err := s.ChangeCADDesign(context.WithoutCancel(t.Context()), d.ID, func(d *domain.CADDesign) (*domain.CADCheckpoint, error) { d.Step++; return nil, nil }); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wait.Wait()
	if got, err := stores[0].GetCADDesign(t.Context(), d.ID); err != nil || got.Step != int64(len(stores)*each) {
		t.Errorf("after %d changes: %+v, %v", len(stores)*each, got, err)
	}
}

func testCADMigration(t *testing.T, b Backend) {
	dsn := b.New(t)
	s := open(t, b, dsn)
	Register(t, s, printerA)
	_ = s.Close()
	db := connect(t, b, dsn)
	if err := b.migrate(db, 11); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `SELECT 1 FROM cad_designs`); err == nil {
		t.Error("the designs are still there in version 011")
	}
	var printers int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM printers`).Scan(&printers); err != nil || printers == 0 {
		t.Errorf("%d printers are left, %v", printers, err)
	}
	if err := b.migrate(db, 12); err != nil {
		t.Fatal(err)
	}
}
