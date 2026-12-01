//go:build linux

package sql

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// restoreFile is a restore of the imported file old.md to back.md.
func restoreFile() RestoreIntent {
	op := anAssignment(t0).Trash[0].OpID
	return RestoreIntent{TrashOpID: op, Entry: BytePath(".postelmd-trash/" + op + "/old.md"), To: "back.md", Device: 2049,
		Inode: 70, Mechanism: MechanismNoReplace}
}

// restoreCase is a flagged restore the tests resolve: of a folder (drafts, with a stale row
// and a hold under it, as a completion must clear) or of a file (back.md).
type restoreCase struct {
	name  string
	p     RestoreIntent
	files []NewFile // what an applied ending finds at the destination
	stale string    // a row's path the destination's freeing vacates
}

func restoreCases() []restoreCase {
	return []restoreCase{
		{"folder", restoreFolder(), []NewFile{{Path: "drafts/x.md", SHA256: sum(6), Stat: FileStat{Inode: 60}},
			{Path: "drafts/sub/y.md", SHA256: sum(7), Stat: FileStat{Inode: 61}}}, "drafts/old.md"},
		{"file", restoreFile(), []NewFile{{Path: "back.md", SHA256: sum(6), Stat: FileStat{Inode: 70}}}, "back.md/old.md"},
	}
}

// flaggedRestore begins c's restore on an assigned database whose destination has a stale row
// and a hold (staleIn), and flags it, as recovery would.
func flaggedRestore(t *testing.T, c restoreCase) *DB {
	t.Helper()
	db, _ := assigned(t)
	ctx := context.Background()
	must(t, staleIn(string(c.p.To))(ctx, db))
	must(t, db.BeginRestore(ctx, opA, c.p, t0))
	must(t, db.Flag(ctx, opA))
	return db
}

// trashRecord returns the record opID, or ok false.
func trashRecord(t *testing.T, db *DB, opID string) (TrashRecord, bool) {
	t.Helper()
	recs, err := db.TrashRecords(context.Background())
	must(t, err)
	for _, r := range recs {
		if r.OpID == opID {
			return r, true
		}
	}
	return TrashRecord{}, false
}

// TestResolveARestoreAtItsDestination: ResolveRestore applied (ADR-0048) gives every file at
// the destination a new ID at generation 1, after vacating the rows and releasing the holds
// there (as CompleteRestore does), removes the record, and ends the intent, in one transaction.
func TestResolveARestoreAtItsDestination(t *testing.T) {
	for _, c := range restoreCases() {
		t.Run(c.name, func(t *testing.T) {
			db := flaggedRestore(t, c)
			ctx := context.Background()
			old := rowAt(ctx, db, c.stale)
			must(t, db.ResolveRestore(ctx, opA, RestoreResolution{Ending: RestoreApplied, Files: c.files}, t0.Add(time.Hour)))
			for _, f := range c.files {
				got, err := db.FileByPath(ctx, f.Path)
				if err != nil || got.Generation != 1 || got.ID == old.ID {
					t.Fatalf("%s: %+v, %v; want a new ID at generation 1", f.Path, got, err)
				}
			}
			if got, err := db.FileByID(ctx, old.ID); err != nil || !got.Suspect || got.Path == c.stale {
				t.Fatalf("the stale row %+v (%v); want it vacated, suspect", got, err)
			}
			if holds, err := db.Holds(ctx); err != nil || len(holds) != 0 {
				t.Fatalf("holds %v (%v); want the destination's released", holds, err)
			}
			if _, ok := trashRecord(t, db, c.p.TrashOpID); ok {
				t.Fatal("the restored item's record is still there")
			}
			noIntent(t, db)
		})
	}
}

// TestResolveARestoreStillInTheTrash: ResolveRestore not applied puts the record back to
// trashed, its clock unchanged, as a drop does, and changes no row or hold.
func TestResolveARestoreStillInTheTrash(t *testing.T) {
	for _, c := range restoreCases() {
		t.Run(c.name, func(t *testing.T) {
			db := flaggedRestore(t, c)
			ctx := context.Background()
			before := rowsByPath(t, db)
			was, _ := trashRecord(t, db, c.p.TrashOpID)
			must(t, db.ResolveRestore(ctx, opA, RestoreResolution{Ending: RestoreNotApplied}, t0.Add(time.Hour)))
			if r, ok := trashRecord(t, db, c.p.TrashOpID); !ok || r.State != "trashed" || !r.Clock.Equal(was.Clock) {
				t.Fatalf("record %+v (there %v); want it trashed, its clock %v", r, ok, was.Clock)
			}
			checkRowsAndHolds(t, db, before, 1)
			noIntent(t, db)
		})
	}
}

// TestResolveARestoreFoundNowhere: ResolveRestore nowhere (the item neither in the trash nor
// at the destination) removes the record and changes no row or hold: the tombstones stay, and
// the scan finds the item wherever it went.
func TestResolveARestoreFoundNowhere(t *testing.T) {
	for _, c := range restoreCases() {
		t.Run(c.name, func(t *testing.T) {
			db := flaggedRestore(t, c)
			ctx := context.Background()
			before := rowsByPath(t, db)
			must(t, db.ResolveRestore(ctx, opA, RestoreResolution{Ending: RestoreNowhere}, t0))
			if r, ok := trashRecord(t, db, c.p.TrashOpID); ok {
				t.Fatalf("record %+v; want it removed", r)
			}
			checkRowsAndHolds(t, db, before, 1)
			noIntent(t, db)
		})
	}
}

// checkRowsAndHolds checks every row is as in before and there are holds holds.
func checkRowsAndHolds(t *testing.T, db *DB, before map[string]File, holds int) {
	t.Helper()
	after := rowsByPath(t, db)
	if len(after) != len(before) {
		t.Fatalf("%d rows, were %d", len(after), len(before))
	}
	for p, f := range before {
		if a := after[p]; a.ID != f.ID || a.Generation != f.Generation || a.Suspect != f.Suspect {
			t.Fatalf("%q's row %+v, was %+v", p, a, f)
		}
	}
	if h, err := db.Holds(context.Background()); err != nil || len(h) != holds {
		t.Fatalf("holds %v (%v); want %d", h, err, holds)
	}
}

// TestResolveARestoreTakesTheRecordAsItIs: the store takes the restore's record as it finds it
// (ADR-0048). restoring or trashed is the restore's: applied and nowhere remove it, not
// applied leaves it trashed. None is fine for applied and nowhere; for not applied it is
// rebuilt from what the caller read of the entry, trashed, its clock started at the resolve,
// no original path, so the item in the trash isn't left unrecorded. purging and moving are
// another operation's: ErrTrashState, nothing changed.
func TestResolveARestoreTakesTheRecordAsItIs(t *testing.T) {
	later := t0.Add(time.Hour)
	for _, c := range restoreCases() {
		for _, k := range []struct {
			record string // the record's state before resolve; "" for none
			ending RestoreEnding
			want   string // the record's state after; "refused" for ErrTrashState
		}{
			{"trashed", RestoreApplied, ""},
			{"trashed", RestoreNotApplied, "trashed"},
			{"trashed", RestoreNowhere, ""},
			{"", RestoreApplied, ""},
			{"", RestoreNotApplied, "trashed"},
			{"", RestoreNowhere, ""},
			{"purging", RestoreApplied, "refused"},
			{"purging", RestoreNotApplied, "refused"},
			{"moving", RestoreNowhere, "refused"},
		} {
			t.Run(fmt.Sprintf("%s/%s/ending %d", c.name, k.record, k.ending), func(t *testing.T) {
				db := flaggedRestore(t, c)
				ctx := context.Background()
				op := c.p.TrashOpID
				was, _ := trashRecord(t, db, op)
				q, args := "UPDATE trash_records SET state = ? WHERE op_id = ?", []any{k.record, op}
				if k.record == "" {
					q, args = "DELETE FROM trash_records WHERE op_id = ?", []any{op}
				}
				if _, err := db.w.ExecContext(ctx, q, args...); err != nil {
					t.Fatal(err)
				}
				rebuilt := TrashImport{OpID: op, Name: was.Name, Kind: was.Kind, DeletedAt: was.DeletedAt}
				err := db.ResolveRestore(ctx, opA, RestoreResolution{Ending: k.ending, Files: c.files, Record: rebuilt}, later)
				ins, iErr := db.Intents(ctx)
				must(t, iErr)
				r, ok := trashRecord(t, db, op)
				if k.want == "refused" {
					if !errors.Is(err, ErrTrashState) || len(ins) != 1 || r.State != k.record {
						t.Fatalf("resolve = %v, intents %d, record %+v; want ErrTrashState, nothing changed", err, len(ins), r)
					}
					return
				}
				must(t, err)
				if len(ins) != 0 || r.State != k.want {
					t.Fatalf("intents %d, record %+v (there %v); want none, %q", len(ins), r, ok, k.want)
				}
				switch {
				case ok && k.record == "" && (r.Name != was.Name || r.Kind != was.Kind || r.OriginalPath != nil ||
					!r.DeletedAt.Equal(was.DeletedAt) || !r.Clock.Equal(later)):
					t.Fatalf("rebuilt record %+v; want %+v's name, kind and deletion, no original path, its clock at %v", r, was, later)
				case ok && k.record != "" && !r.Clock.Equal(was.Clock):
					t.Fatalf("record %+v; want its clock unchanged, %v", r, was.Clock)
				}
			})
		}
	}
}

// TestResolveRestoreRefuses: an open restore (recovery's), another kind, no intent, an op ID
// no restore has, a rebuilt record that isn't the intent's, an unknown ending and an applied
// file outside the destination are refused, changing nothing.
func TestResolveRestoreRefuses(t *testing.T) {
	ctx := context.Background()
	c := restoreCases()[0]
	db, _ := assigned(t)
	must(t, db.BeginRestore(ctx, opA, c.p, t0))
	if err := db.ResolveRestore(ctx, opA, RestoreResolution{Ending: RestoreNowhere}, t0); !errors.Is(err, ErrIntentOpen) {
		t.Fatalf("an open restore = %v, want ErrIntentOpen", err)
	}
	must(t, db.Flag(ctx, opA))
	must(t, db.Begin(ctx, opB, aSave(rowAt(ctx, db, "a.md")), t0))
	must(t, db.Flag(ctx, opB))
	if err := db.ResolveRestore(ctx, opB, RestoreResolution{Ending: RestoreNowhere}, t0); !errors.Is(err, ErrResolveKind) {
		t.Fatalf("a save = %v, want ErrResolveKind", err)
	}
	if err := db.ResolveRestore(ctx, "00000000000000000000000000000009", RestoreResolution{Ending: RestoreNowhere}, t0); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("no intent = %v, want ErrNoIntent", err)
	}
	if err := db.ResolveRestore(ctx, stamp, RestoreResolution{Ending: RestoreNowhere}, t0); !errors.Is(err, ErrBadIntent) {
		t.Fatalf("a stamp = %v, want ErrBadIntent", err)
	}
	if _, err := db.w.ExecContext(ctx, "DELETE FROM trash_records WHERE op_id = ?", c.p.TrashOpID); err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]RestoreResolution{
		"another record's op ID": {Ending: RestoreNotApplied, Record: TrashImport{OpID: stamp, Name: "drafts", Kind: "folder", DeletedAt: t0}},
		"another kind":           {Ending: RestoreNotApplied, Record: TrashImport{OpID: c.p.TrashOpID, Name: "drafts", Kind: "file", DeletedAt: t0}},
		"no name":                {Ending: RestoreNotApplied, Record: TrashImport{OpID: c.p.TrashOpID, Kind: "folder", DeletedAt: t0}},
		"no ending":              {},
		"a file elsewhere":       {Ending: RestoreApplied, Files: []NewFile{{Path: "elsewhere.md", SHA256: sum(3)}}},
	} {
		if err := db.ResolveRestore(ctx, opA, r, t0); !errors.Is(err, ErrBadIntent) {
			t.Fatalf("%s = %v, want ErrBadIntent", name, err)
		}
	}
	if ins, err := db.Intents(ctx); err != nil || len(ins) != 2 {
		t.Fatalf("intents %v (%v); want both kept", ins, err)
	}
	if _, ok := trashRecord(t, db, c.p.TrashOpID); ok {
		t.Fatal("a refused resolve wrote a record")
	}
}
