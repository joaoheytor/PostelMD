//go:build linux

package intents

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// oldEntry is an item the upgrade imported (ADR-0031) in the old layout, deleted an hour
// before t0: trashEnv's trash holds it.
const oldEntry = "20200102T000000.000000000Z-old.md"

// trashEnv is a move env where keep.md was deleted at t0 and the folder other a second later,
// both under intents, so each has a trashed record, and whose trash also holds oldEntry,
// imported at t0. It returns the rows before the deletes.
func trashEnv(t *testing.T) (*env, *Saver, map[string]sqlstore.File) {
	t.Helper()
	files := map[string]string{vault.TrashDir + "/" + oldEntry: "old!!"}
	for p, c := range moveFiles {
		files[p] = c
	}
	e := newEnvImporting(t, files, []sqlstore.TrashImport{{OpID: oldEntry, Name: "old.md", Kind: "file", DeletedAt: t0.Add(-time.Hour)}})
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
		id, name  string
		kind      vault.Kind
		at, clock time.Time
		size      int64 // -1: a folder
	}{
		{vault.TrashStamp(t0.Add(time.Second), 0), "other", vault.KindFolder, t0.Add(time.Second), t0.Add(time.Second), -1},
		{stampA, "keep.md", vault.KindFile, t0, t0, 4},
		{oldEntry, "old.md", vault.KindFile, t0.Add(-time.Hour), t0, 5}, // its clock from the import
	}
	if truncated || len(items) != len(want) {
		t.Fatalf("list %+v (truncated %v); want %d items", items, truncated, len(want))
	}
	for i, w := range want {
		it := items[i]
		if it.ID != w.id || it.Name != w.name || it.Kind != w.kind || !it.DeletedAt.Equal(w.at) || it.RemovesAt == nil ||
			!it.RemovesAt.Equal(w.clock.Add(week)) || (w.size < 0) != (it.Size == nil) || it.Size != nil && *it.Size != w.size {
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
