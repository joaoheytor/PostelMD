//go:build linux

package intents

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// trashEnv is a move env where keep.md was deleted at t0 and the folder other a second later,
// both under intents, so each has a trashed record. It returns the rows before the deletes.
func trashEnv(t *testing.T) (*env, *Saver, map[string]sqlstore.File) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
	s, _ := e.deleter()
	_, err := s.Delete(ctx, "keep.md")
	must(t, err)
	s.now = func() time.Time { return t0.Add(time.Second) }
	_, err = s.Delete(ctx, "other")
	must(t, err)
	s.now = func() time.Time { return t0 }
	return e, s, before
}

// TestTheTrashListReadsTheRecords: the list is the trashed records, newest delete first (ADR-
// 0033's trash list): each item's entry, name, kind, time of the delete and removal date (the
// record's clock plus 7 days), and a file's size from the disk. An entry with no record, a
// record being deleted (moving), and a record whose entry has gone are not listed; an
// old-layout entry with a record (the upgrade's import) is.
func TestTheTrashListReadsTheRecords(t *testing.T) {
	e, s, _ := trashEnv(t)
	e.write(vault.TrashDir+"/20200101T000000.000000000Z/unrecorded.md", "x") // no record
	old := "20200102T000000.000000000Z-old.md"
	e.write(vault.TrashDir+"/"+old, "old!!")
	must(t, e.db.BeginDelete(ctx, old, sqlstore.DeleteIntent{Path: "old.md", Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "old.md", Kind: "file"}, t0.Add(-time.Hour)))
	must(t, e.db.CompleteDelete(ctx, old, t0.Add(-time.Hour)))
	gone := "20200103T000000.000000000Z"
	must(t, e.db.BeginDelete(ctx, gone, sqlstore.DeleteIntent{Path: "gone.md", Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "gone.md", Kind: "file"}, t0.Add(-2*time.Hour)))
	must(t, e.db.CompleteDelete(ctx, gone, t0.Add(-2*time.Hour))) // its entry was never there
	moving := vault.TrashStamp(t0.Add(time.Minute), 0)
	must(t, e.db.BeginDelete(ctx, moving, sqlstore.DeleteIntent{Path: "notes", Folder: true, Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "notes", Kind: "folder"}, t0.Add(time.Minute)))
	must(t, os.MkdirAll(filepath.Join(e.dir, vault.TrashDir, moving, "notes"), 0o700)) // its entry there

	items, truncated, err := s.ListTrash(ctx, 10)
	must(t, err)
	week := 7 * 24 * time.Hour
	want := []struct {
		id, name string
		kind     vault.Kind
		at       time.Time
		size     int64 // -1: a folder
	}{
		{vault.TrashStamp(t0.Add(time.Second), 0), "other", vault.KindFolder, t0.Add(time.Second), -1},
		{stampA, "keep.md", vault.KindFile, t0, 4},
		{old, "old.md", vault.KindFile, t0.Add(-time.Hour), 5},
	}
	if truncated || len(items) != len(want) {
		t.Fatalf("list %+v (truncated %v); want %d items", items, truncated, len(want))
	}
	for i, w := range want {
		it := items[i]
		if it.ID != w.id || it.Name != w.name || it.Kind != w.kind || !it.DeletedAt.Equal(w.at) || it.RemovesAt == nil ||
			!it.RemovesAt.Equal(w.at.Add(week)) || (w.size < 0) != (it.Size == nil) || it.Size != nil && *it.Size != w.size {
			t.Fatalf("item %d: %+v; want %+v", i, it, w)
		}
	}
	items, truncated, err = s.ListTrash(ctx, 2)
	must(t, err)
	if !truncated || len(items) != 2 || items[1].ID != stampA {
		t.Fatalf("list at most 2: %+v (truncated %v)", items, truncated)
	}
}

// TestTheTrashListCountsFromTheClock: an item's removal date is its record's clock plus 7 days
// (ADR-0033's purge), not its delete time: here a delete resolved as applied, whose clock
// restarted at the resolve (ADR-0047).
func TestTheTrashListCountsFromTheClock(t *testing.T) {
	e := newMoveEnv(t)
	e.flagDelete(t, deleteCases[0], "", "present", "same", sqlstore.ErrIntentStale)
	_, err := e.resolveID(stampA)
	must(t, err)
	rec := e.records()[stampA]
	if rec.Clock.Equal(rec.DeletedAt) {
		t.Fatalf("record %+v; want a clock that isn't its delete time", rec)
	}
	items, _, err := NewSaver(e.db, e.v).ListTrash(ctx, 10)
	must(t, err)
	if len(items) != 1 || items[0].RemovesAt == nil || !items[0].RemovesAt.Equal(rec.Clock.Add(purgeAfter)) {
		t.Fatalf("list %+v; want it removed at %v, 7 days after its clock", items, rec.Clock.Add(purgeAfter))
	}
}

// TestARestoreOfAnEntryRenamedInTheTrashIs410: a restore takes only the entry its record names
// (<stamp>/<record's name>), as the list does: an entry another program renamed inside its
// stamp folder is ErrNotInTrash (410), so its new name, which the hold check never saw, can't
// be where it lands. Renamed back, it restores.
func TestARestoreOfAnEntryRenamedInTheTrashIs410(t *testing.T) {
	e, s, _ := trashEnv(t)
	recorded := filepath.Join(e.dir, vault.TrashDir, stampA, "keep.md")
	renamed := filepath.Join(e.dir, vault.TrashDir, stampA, "held.md")
	must(t, os.Rename(recorded, renamed))
	if _, err := s.RestoreTrashed(ctx, stampA, "", ""); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("restore of a renamed entry = %v, want ErrNotInTrash", err)
	}
	if e.exists("held.md") || e.exists("keep.md") {
		t.Fatal("a refused restore moved the item")
	}
	must(t, os.Rename(renamed, recorded))
	if to, err := s.RestoreTrashed(ctx, stampA, "", ""); err != nil || to != "keep.md" {
		t.Fatalf("restore = %q, %v", to, err)
	}
}

// TestARestoreFromTheTrashChecksItsRecord: until restores run under intents, a restore from the
// trash is the MVP's rename (ADR-0024), under the vault mutex after a check of its record: an
// item with a trashed record comes back, and its record stays, but the list skips it, its entry
// gone; an entry with no record is ErrNotInTrash (410), one whose record is being deleted
// ErrTrashBusy (409), and a destination an unfinished intent holds ErrBusy; none changes
// anything. The tombstones stay: the restored file has no row until the scan gives it a new ID.
func TestARestoreFromTheTrashChecksItsRecord(t *testing.T) {
	e, s, before := trashEnv(t)
	keepRow := before["keep.md"]
	keepID := ""
	for _, r := range e.records() {
		if r.Name == "keep.md" {
			keepID = r.OpID
		}
	}
	e.write(vault.TrashDir+"/20200101T000000.000000000Z/unrecorded.md", "x")
	if _, err := s.RestoreTrashed(ctx, "20200101T000000.000000000Z", "", ""); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("restore an unrecorded entry = %v, want ErrNotInTrash", err)
	}
	moving := vault.TrashStamp(t0.Add(time.Minute), 0)
	e.write(vault.TrashDir+"/"+moving+"/b.md", "bee")
	must(t, e.db.BeginDelete(ctx, moving, sqlstore.DeleteIntent{Path: "notes/b.md", Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "b.md", Kind: "file"}, t0.Add(time.Minute)))
	if _, err := s.RestoreTrashed(ctx, moving, "", ""); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("restore a moving record's entry = %v, want ErrTrashBusy", err)
	}
	must(t, e.db.Drop(ctx, moving))
	saveOfA(e)
	if _, err := s.RestoreTrashed(ctx, keepID, "notes", "a.md"); !errors.Is(err, vault.ErrBusy) {
		t.Fatalf("restore onto a held path = %v, want ErrBusy", err)
	}
	if !e.exists(vault.TrashDir + "/" + keepID + "/keep.md") {
		t.Fatal("a refused restore moved the item")
	}
	to, err := s.RestoreTrashed(ctx, keepID, "", "")
	if err != nil || to != "keep.md" || e.read("keep.md") != "keep" {
		t.Fatalf("restore = %q, %v", to, err)
	}
	if r := e.records()[keepID]; r.State != "trashed" {
		t.Fatalf("record %+v; want it left trashed", r)
	}
	items, _, err := s.ListTrash(ctx, 10)
	must(t, err)
	for _, it := range items {
		if it.ID == keepID {
			t.Fatal("the restored item is still listed")
		}
	}
	if _, there := e.rows()["keep.md"]; there {
		t.Fatal("the restored file has a row before the scan")
	}
	ts, err := e.db.TombstoneByID(ctx, keepRow.ID)
	must(t, err)
	e.scanPass()
	if now := e.rows()["keep.md"]; now.ID == "" || now.ID == keepRow.ID || now.Generation != 1 {
		t.Fatalf("keep.md's row after the scan %+v; want a new ID at generation 1 (it was %s)", now, keepRow.ID)
	}
	if again, err := e.db.TombstoneByID(ctx, keepRow.ID); err != nil || again != ts {
		t.Fatalf("the old ID's tombstone %+v (%v); want it kept, %+v", again, err, ts)
	}
}
