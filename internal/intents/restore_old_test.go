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

// oldRestore is trashEnv with a restore of its imported old-layout entry oldEntry to old.md
// begun, as a restore killed before its rename leaves it.
func oldRestore(t *testing.T) *env {
	t.Helper()
	e, _, _ := trashEnv(t)
	entry := vault.TrashDir + "/" + oldEntry
	E, err := e.v.EntryAt(oldEntry, entry)
	must(t, err)
	if !E.Present || E.Dir {
		t.Fatalf("the old entry %+v; want a file", E)
	}
	must(t, e.db.BeginRestore(ctx, opA, sqlstore.RestoreIntent{TrashOpID: oldEntry, Entry: sqlstore.BytePath(entry),
		To: "old.md", Device: E.Stat.Device, Inode: E.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}, t0))
	return e
}

// TestRecoverARestoreOfAnImportedEntry: recovery of a restore of an old-layout entry, whose
// entry is a direct child of the trash: before its rename it is dropped, the record trashed
// again; after it, it is rolled forward (the trash itself synced as the entry's folder), the
// file at old.md with a new ID and the record gone.
func TestRecoverARestoreOfAnImportedEntry(t *testing.T) {
	e := oldRestore(t)
	if tot := e.recover(); tot.Dropped != 1 || e.records()[oldEntry].State != "trashed" {
		t.Fatalf("recovery %+v, records %v; want the restore dropped", tot, e.records())
	}
	e = oldRestore(t)
	must(t, os.Rename(filepath.Join(e.dir, vault.TrashDir, oldEntry), filepath.Join(e.dir, "old.md")))
	if tot := e.recover(); tot.RolledForward != 1 {
		t.Fatalf("recovery %+v; want the restore rolled forward", tot)
	}
	if r, there := e.records()[oldEntry]; there || e.read("old.md") != "old!!" || e.rows()["old.md"].Generation != 1 {
		t.Fatalf("record %+v (there %v), row %+v; want the file back with a new ID, no record", r, there, e.rows()["old.md"])
	}
}

// TestResolveARestoreOfAnImportedEntryWhoseRecordIsGone: not applied with no record writes it
// back from the old-layout entry's path (ADR-0048): the name after the stamp, the stamp's
// time as its delete's.
func TestResolveARestoreOfAnImportedEntryWhoseRecordIsGone(t *testing.T) {
	e := oldRestore(t)
	must(t, e.db.Flag(ctx, opA))
	must(t, e.db.DropTrashRecord(ctx, oldEntry, "restoring"))
	res, err := e.resolve()
	must(t, err)
	stamp := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	r, there := e.records()[oldEntry]
	if res.Applied || res.Nowhere || !there || r.State != "trashed" || r.Name != "old.md" || r.Kind != "file" ||
		!r.DeletedAt.Equal(stamp) {
		t.Fatalf("resolution %+v, record %+v (there %v); want old.md back, trashed, deleted at %v", res, r, there, stamp)
	}
}
