//go:build linux

package sql

import (
	"context"
	"errors"
	"testing"
)

// TestDropCreate (ADR-0050): the create's drop ends the intent and frees its destination as
// CompleteCreate does: the row on it is vacated (its ID and generation kept, suspect, off the
// path) and a hold there released, in the same transaction.
func TestDropCreate(t *testing.T) {
	db, rows := assigned(t)
	ctx := context.Background()
	a := rows["a.md"]
	must(t, db.Begin(ctx, opA, CreateIntent{Path: "a.md", NewSHA256: sum(5)}, t0))
	must(t, db.DropCreate(ctx, opA, t0))
	if in, err := db.Intents(ctx); err != nil || len(in) != 0 {
		t.Fatalf("intents %v (%v); want the create ended", in, err)
	}
	got, err := db.FileByID(ctx, a.ID)
	must(t, err)
	if !got.Displaced() || !got.Suspect || got.Generation != a.Generation || got.DisplacedFrom != "a.md" {
		t.Fatalf("a.md's row %+v; want it vacated, its generation kept", got)
	}
}

// TestDropCreateVacatesUnderTheDestination: rows under the destination go too, as freeTree
// frees a whole subtree: a.md's row on drafts/old.md (its file gone) is vacated, suspect, its
// ID and generation kept, when a create of drafts is dropped.
func TestDropCreateVacatesUnderTheDestination(t *testing.T) {
	db, rows := assigned(t)
	ctx := context.Background()
	a := rows["a.md"]
	must(t, staleIn("drafts")(ctx, db))
	before, err := db.FileByID(ctx, a.ID)
	must(t, err)
	if before.Path != "drafts/old.md" {
		t.Fatalf("setup: a.md's row on %q, want drafts/old.md", before.Path)
	}
	must(t, db.Begin(ctx, opA, CreateIntent{Path: "drafts", NewSHA256: sum(5)}, t0))
	must(t, db.DropCreate(ctx, opA, t0))
	got, err := db.FileByID(ctx, a.ID)
	must(t, err)
	if !got.Displaced() || !got.Suspect || got.Generation != before.Generation || got.DisplacedFrom != "drafts/old.md" {
		t.Fatalf("drafts/old.md's row %+v; want it vacated, suspect, its generation %d kept", got, before.Generation)
	}
}

// TestDropCreateReleasesAHold: a hold on the destination goes with the drop, as with the
// completion (freeTree).
func TestDropCreateReleasesAHold(t *testing.T) {
	db, _ := assigned(t)
	ctx := context.Background()
	must(t, staleIn("drafts")(ctx, db))
	must(t, db.Begin(ctx, opA, CreateIntent{Path: "drafts/held.md", NewSHA256: sum(5)}, t0))
	must(t, db.DropCreate(ctx, opA, t0))
	var n int
	must(t, db.r.QueryRowContext(ctx, "SELECT count(*) FROM pending WHERE path = ?", []byte("drafts/held.md")).Scan(&n))
	if n != 0 {
		t.Fatal("the hold on the destination is still there")
	}
}

// TestDropCreateRefusesAnotherKind: DropCreate ends only an open create; a save's intent is
// ErrNoIntent, and nothing changes.
func TestDropCreateRefusesAnotherKind(t *testing.T) {
	db, rows := assigned(t)
	ctx := context.Background()
	a := rows["a.md"]
	must(t, db.Begin(ctx, opA, aSave(a), t0))
	if err := db.DropCreate(ctx, opA, t0); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("DropCreate of a save = %v, want ErrNoIntent", err)
	}
	if in, _ := db.Intents(ctx); len(in) != 1 {
		t.Fatal("the save's intent went")
	}
	if got, _ := db.FileByID(ctx, a.ID); got.Displaced() {
		t.Fatal("a refused DropCreate vacated a row")
	}
}
