//go:build linux

package sql

import (
	"context"
	"errors"
	"fmt"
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

// TestResolveADeleteTakesTheRecordAsItIs: a delete flagged because its record wasn't moving
// (ErrTrashState on the roll forward: a writer ignoring the instance lock) still ends
// (ADR-0047). Applied, a trashed record is trashed again with its clock restarted; not
// applied, a trashed record is removed, and a record already gone is fine. Applied with no
// record, the record is recreated from the intent (name, path, kind, the intent's time), as
// BeginDelete wrote it. A record another operation holds (purging, restoring) is
// ErrTrashState, changing nothing.
func TestResolveADeleteTakesTheRecordAsItIs(t *testing.T) {
	later := t0.Add(time.Hour)
	for _, c := range []struct {
		record  string // the record's state before resolve; "" for none
		applied bool
		want    string // the record's state after; "refused" for ErrTrashState
	}{
		{"trashed", true, "trashed"},
		{"trashed", false, ""},
		{"", false, ""},
		{"", true, "trashed"},
		{"purging", true, "refused"},
		{"purging", false, "refused"},
		{"restoring", false, "refused"},
	} {
		t.Run(fmt.Sprintf("%s/applied %v", c.record, c.applied), func(t *testing.T) {
			db, _ := flaggedDelete(t)
			ctx := context.Background()
			q, args := "UPDATE trash_records SET state = ? WHERE op_id = ?", []any{c.record, stamp}
			if c.record == "" {
				q, args = "DELETE FROM trash_records WHERE op_id = ?", []any{stamp}
			}
			if _, err := db.w.ExecContext(ctx, q, args...); err != nil {
				t.Fatal(err)
			}
			err := db.ResolveDelete(ctx, stamp, c.applied, later)
			ins, iErr := db.Intents(ctx)
			must(t, iErr)
			if c.want == "refused" {
				if !errors.Is(err, ErrTrashState) || len(ins) != 1 || recordState(t, db, stamp) != c.record {
					t.Fatalf("resolve = %v, intents %d, record %q; want ErrTrashState, nothing changed", err, len(ins), recordState(t, db, stamp))
				}
				return
			}
			must(t, err)
			if len(ins) != 0 || recordState(t, db, stamp) != c.want {
				t.Fatalf("intents %d, record %q; want none, %q", len(ins), recordState(t, db, stamp), c.want)
			}
			recs, err := db.TrashRecords(ctx)
			must(t, err)
			for _, r := range recs {
				if r.OpID == stamp && !r.Clock.Equal(later) {
					t.Fatalf("record %+v; want its clock restarted at %v", r, later)
				}
				// A record recreated from the intent (none was found) is the one BeginDelete wrote.
				if r.OpID == stamp && (r.Name != folderItem.Name || r.OriginalPath == nil || *r.OriginalPath != folderItem.OriginalPath ||
					r.Kind != folderItem.Kind || !r.DeletedAt.Equal(t0)) {
					t.Fatalf("record %+v; want %+v, deleted at the intent's time %v", r, folderItem, t0)
				}
			}
		})
	}
}

// TestResolveRecreatesAFilesRecord: the record an applied resolve recreates for a file delete
// is a file's, as BeginDelete wrote it (TestResolveADeleteTakesTheRecordAsItIs covers a folder).
func TestResolveRecreatesAFilesRecord(t *testing.T) {
	db, rows := assigned(t)
	ctx := context.Background()
	p := DeleteIntent{Path: "a.md", Device: 2049, Inode: 11, Files: []Affected{affected(rows["a.md"])}, Mechanism: MechanismNoReplace}
	must(t, db.BeginDelete(ctx, stamp, p, NewTrashItem{Name: "a.md", OriginalPath: "a.md", Kind: "file"}, t0))
	must(t, db.Flag(ctx, stamp))
	if _, err := db.w.ExecContext(ctx, "DELETE FROM trash_records WHERE op_id = ?", stamp); err != nil {
		t.Fatal(err)
	}
	must(t, db.ResolveDelete(ctx, stamp, true, t0.Add(time.Hour)))
	recs, err := db.TrashRecords(ctx)
	must(t, err)
	for _, r := range recs {
		if r.OpID == stamp && (r.Kind != "file" || r.Name != "a.md" || r.State != "trashed") {
			t.Fatalf("record %+v; want a.md's, a file, trashed", r)
		}
	}
	if recordState(t, db, stamp) != "trashed" {
		t.Fatal("no record recreated for the file delete")
	}
}

// TestResolveDeleteRefuses: an open delete (recovery's), another kind and no intent are
// refused, changing nothing.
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
	if ins, err := db.Intents(ctx); err != nil || len(ins) != 2 {
		t.Fatalf("intents %v (%v); want both kept", ins, err)
	}
}
