//go:build linux

package sql

import (
	"context"
	"errors"
	"testing"
	"time"
)

// flaggedDelete begins a delete of notes (every row under it), with a hold on notes/held.md,
// and flags it, as recovery would.
func flaggedDelete(t *testing.T) (*DB, map[string]File) {
	t.Helper()
	db, _ := assigned(t)
	ctx := context.Background()
	must(t, holdUnderNotes(ctx, db))
	rows := rowsByPath(t, db)
	must(t, db.BeginDelete(ctx, stamp, folderPayload(ctx, db), folderItem, t0))
	must(t, db.Flag(ctx, stamp))
	return db, rows
}

// TestResolveADeleteFoundInTheTrash: ResolveDelete applied (ADR-0047) trashes the record,
// restarting its 7-day clock, tombstones each row under the item still as the intent recorded it, leaves a row that isn't
// to the scan, releases the holds under the item, and ends the intent, in one transaction.
func TestResolveADeleteFoundInTheTrash(t *testing.T) {
	db, rows := flaggedDelete(t)
	ctx := context.Background()
	b := rows["notes/b.md"]
	// A writer ignoring the instance lock bumped b.md: no longer as the intent recorded it.
	must(t, applyAll(ctx, db, []Change{UpdateFile{Row: rowOf(b), NewPath: b.Path, SHA256: sum(9), Stat: b.Stat, Bump: true}}))
	later := t0.Add(9 * 24 * time.Hour) // flagged for longer than the purge's 7 days
	must(t, db.ResolveDelete(ctx, stamp, true, later))
	recs, err := db.TrashRecords(ctx)
	must(t, err)
	for _, r := range recs {
		if r.OpID == stamp && (r.State != "trashed" || !r.Clock.Equal(later) || !r.DeletedAt.Equal(t0)) {
			t.Fatalf("record %+v; want it trashed, its clock restarted at %v, its delete still at %v", r, later, t0)
		}
	}
	for p, f := range rows {
		if !Under(p, "notes") {
			continue
		}
		got, err := db.FileByPath(ctx, p)
		ts, tErr := db.TombstoneByID(ctx, f.ID)
		switch {
		case p == "notes/b.md" && (err != nil || got.ID != b.ID || tErr == nil):
			t.Fatalf("b.md's row %+v (%v), tombstone %v; want the bumped row left to the scan", got, err, tErr)
		case p != "notes/b.md" && (!errors.Is(err, ErrNoFile) || tErr != nil || ts.Reason != "trashed"):
			t.Fatalf("%q's row %v, tombstone %+v (%v); want it tombstoned trashed", p, err, ts, tErr)
		}
	}
	if holds, err := db.Holds(ctx); err != nil || len(holds) != 0 {
		t.Fatalf("holds %v (%v); want the one under notes released", holds, err)
	}
	if ins, err := db.Intents(ctx); err != nil || len(ins) != 0 {
		t.Fatalf("intents %v (%v); want none", ins, err)
	}
}

// TestResolveADeleteNotInTheTrash: ResolveDelete not applied removes the moving record, as a
// drop does, and leaves every row and hold as they were: the completion never ran.
func TestResolveADeleteNotInTheTrash(t *testing.T) {
	db, rows := flaggedDelete(t)
	ctx := context.Background()
	must(t, db.ResolveDelete(ctx, stamp, false, t0))
	if s := recordState(t, db, stamp); s != "" {
		t.Fatalf("record %q, want none", s)
	}
	for p, f := range rows {
		if got := rowAt(ctx, db, p); got.ID != f.ID || got.Generation != f.Generation || got.Suspect != f.Suspect {
			t.Fatalf("%q's row %+v, was %+v", p, got, f)
		}
	}
	if holds, err := db.Holds(ctx); err != nil || len(holds) != 1 {
		t.Fatalf("holds %v (%v); want the one under notes kept", holds, err)
	}
	if ins, err := db.Intents(ctx); err != nil || len(ins) != 0 {
		t.Fatalf("intents %v (%v); want none", ins, err)
	}
}

// TestResolveDeleteRefuses: an open delete (recovery's), another kind, a record no longer
// moving and no intent are refused, changing nothing.
func TestResolveDeleteRefuses(t *testing.T) {
	ctx := context.Background()
	db, _ := assigned(t)
	must(t, db.BeginDelete(ctx, stamp, folderPayload(ctx, db), folderItem, t0))
	if err := db.ResolveDelete(ctx, stamp, true, t0); !errors.Is(err, ErrIntentOpen) {
		t.Fatalf("an open delete = %v, want ErrIntentOpen", err)
	}
	must(t, db.Begin(ctx, opA, aSave(rowAt(ctx, db, "a.md")), t0))
	must(t, db.Flag(ctx, opA))
	if err := db.ResolveDelete(ctx, opA, false, t0); !errors.Is(err, ErrResolveKind) {
		t.Fatalf("a save = %v, want ErrResolveKind", err)
	}
	if err := db.ResolveDelete(ctx, "20200101T000000.000000000Z", false, t0); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("no intent = %v, want ErrNoIntent", err)
	}
	must(t, db.Flag(ctx, stamp))
	if _, err := db.w.ExecContext(ctx, "UPDATE trash_records SET state = 'trashed' WHERE op_id = ?", stamp); err != nil {
		t.Fatal(err)
	}
	for _, applied := range []bool{true, false} {
		if err := db.ResolveDelete(ctx, stamp, applied, t0); !errors.Is(err, ErrTrashState) {
			t.Fatalf("applied %v, a record not moving = %v, want ErrTrashState", applied, err)
		}
	}
	if ins, err := db.Intents(ctx); err != nil || len(ins) != 2 {
		t.Fatalf("intents %v (%v); want both kept", ins, err)
	}
}
