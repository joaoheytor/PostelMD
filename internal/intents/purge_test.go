//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// stampB is a second delete's stamp, a second after stampA (trashEnv's "other").
const stampB = "20261118T090001.000000000Z"

// TestPurgeRemovesAnItemForGood: a purge by hand of a file, and of a folder of several files
// (one in a subfolder), removes the entry and its emptied stamp folder, deletes the record and
// keeps every file's trashed tombstone (ADR-0033's Purge). Its audit event names the item by
// its trash ID and kind, never by a path or a name.
func TestPurgeRemovesAnItemForGood(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e, before := trashedEnv(t, c)
			must(t, e.purger().PurgeTrashed(ctx, stampA))
			e.checkPurged(t, c, before)
			ev := e.audits(t, "trash.purged")
			if len(ev) != 1 || ev[0]["trash_id"] != stampA || ev[0]["kind"] != c.kind() || ev[0]["trigger"] != "request" ||
				ev[0]["entry_was_there"] != true {
				t.Fatalf("audit events %v; want one trash.purged for %s", ev, stampA)
			}
			e.checkNoNames(t)
		})
	}
}

// TestPurgeAnImportedOldLayoutItem: an item the upgrade imported in the old layout (the entry is
// <stamp>-<name> itself, ADR-0022) is purged by its exact path, and nothing else is touched;
// its audit event names it by its stamp alone, since its op ID holds its name.
func TestPurgeAnImportedOldLayoutItem(t *testing.T) {
	e, _, _ := trashEnv(t)
	must(t, e.purger().PurgeTrashed(ctx, oldEntry))
	recs := e.records()
	if e.exists(vault.TrashDir+"/"+oldEntry) || len(recs) != 2 || recs[stampA].State != "trashed" || recs[stampB].State != "trashed" {
		t.Fatalf("old entry there %v, records %v; want only the old entry and its record gone", e.exists(vault.TrashDir+"/"+oldEntry), recs)
	}
	if !e.exists(vault.TrashDir+"/"+stampA+"/keep.md") || !e.exists(vault.TrashDir+"/"+stampB+"/other/o.md") {
		t.Fatal("another item in the trash went")
	}
	if ev := e.audits(t, "trash.purged"); len(ev) != 1 || ev[0]["trash_id"] != "20200102T000000.000000000Z-*" {
		t.Fatalf("audit events %v; want the old entry named by its stamp alone", ev)
	}
	e.checkNoNames(t)
}

// TestPurgeRefusesWhatItCantTake: no record is ErrNotInTrash (410); a record being restored,
// purged or deleted is ErrTrashBusy (409); either way nothing on disk or in the records changes.
func TestPurgeRefusesWhatItCantTake(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	if err := e.purger().PurgeTrashed(ctx, "20261118T090000.000000000Z-9"); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("purge of no record = %v, want ErrNotInTrash", err)
	}
	e.restoreIntent(c)
	if err := e.purger().PurgeTrashed(ctx, stampA); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("purge of a restoring record = %v, want ErrTrashBusy", err)
	}
	must(t, e.db.Drop(ctx, opA)) // the record trashed again
	must(t, e.db.BeginPurge(ctx, stampA))
	if err := e.purger().PurgeTrashed(ctx, stampA); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("purge of a purging record = %v, want ErrTrashBusy", err)
	}
	if !e.exists(c.entry()) || e.records()[stampA].State != "purging" {
		t.Fatalf("entry there %v, record %+v; want both as they were", e.exists(c.entry()), e.records()[stampA])
	}
	moving := sqlstore.DeleteIntent{Path: "keep.md", Mechanism: sqlstore.MechanismNoReplace}
	must(t, e.db.BeginDelete(ctx, stampB, moving, sqlstore.NewTrashItem{Name: "keep.md", OriginalPath: "keep.md", Kind: "file"}, t0))
	if err := e.purger().PurgeTrashed(ctx, stampB); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("purge of a moving record = %v, want ErrTrashBusy", err)
	}
	if e.records()[stampB].State != "moving" {
		t.Fatalf("record %+v; want it moving still", e.records()[stampB])
	}
}

// TestAPurgeRacingARestoreIsBusy: a restore that takes the record between the purge's read and
// its compare-and-set wins: the purge answers ErrTrashBusy (409) and removes nothing (the
// other order is TestARestoreRacingThePurgeIsBusy).
func TestAPurgeRacingARestoreIsBusy(t *testing.T) {
	c := deleteCases[1]
	e, _ := trashedEnv(t, c)
	p := e.purgerOn(restoringFirst{PurgeStore: e.db, c: c, e: e})
	if err := p.PurgeTrashed(ctx, stampA); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("purge racing a restore = %v, want ErrTrashBusy", err)
	}
	if r := e.records()[stampA]; r.State != "restoring" {
		t.Fatalf("record %+v; want the restore's", r)
	}
	must(t, e.db.Drop(ctx, opA))
	e.checkInTrash(t, c)
}

// TestPurgeTakesOnlyTheRecordedEntry: the purge removes the entry its record names and nothing
// else: another file a shell user put in the stamp folder stays (so does the folder), and a
// symlink inside the purged folder is unlinked, never followed.
func TestPurgeTakesOnlyTheRecordedEntry(t *testing.T) {
	c := deleteCases[1]
	e, before := trashedEnv(t, c)
	e.write(vault.TrashDir+"/"+stampA+"/extra.md", "extra")
	must(t, os.Symlink(filepath.Join(e.dir, "keep.md"), filepath.Join(e.dir, c.entry(), "link.md")))
	must(t, os.Symlink(filepath.Join(e.dir, "other"), filepath.Join(e.dir, c.entry(), "sub", "linkdir")))
	must(t, e.purger().PurgeTrashed(ctx, stampA))
	if e.exists(c.entry()) || e.read(vault.TrashDir+"/"+stampA+"/extra.md") != "extra" {
		t.Fatalf("entry there %v; want it gone and the other file kept", e.exists(c.entry()))
	}
	if e.read("keep.md") != "keep" || e.read("other/o.md") != "oh" {
		t.Fatal("a symlink was followed")
	}
	if _, there := e.records()[stampA]; there {
		t.Fatal("the record is still there")
	}
	e.checkTombstones(t, c, before)
}

// TestEmptyTheTrash: emptying the trash purges every trashed record, both layouts, and counts
// one a restore took first as busy, which stays; one audit event per item and one for the
// whole.
func TestEmptyTheTrash(t *testing.T) {
	e, _, _ := trashEnv(t)
	keep := deleteCase{"keep", "keep.md", false}
	once := &onceFirst{PurgeStore: restoringFirst{PurgeStore: e.db, c: keep, e: e}, rest: e.db}
	purged, busy, err := e.purgerOn(once).EmptyTrash(ctx)
	must(t, err)
	recs := e.records()
	if purged != 2 || busy != 1 || len(recs) != 1 || recs[stampA].State != "restoring" {
		t.Fatalf("purged %d, busy %d, records %v; want the two others purged, keep.md's restoring", purged, busy, recs)
	}
	if e.exists(vault.TrashDir+"/"+oldEntry) || e.exists(vault.TrashDir+"/"+stampB) || !e.exists(keep.entry()) {
		t.Fatal("the trash doesn't hold just the restoring item")
	}
	ev, all := e.audits(t, "trash.purged"), e.audits(t, "trash.emptied")
	if len(ev) != 2 || len(all) != 1 || all[0]["purged"] != 2.0 || all[0]["busy"] != 1.0 {
		t.Fatalf("audit events %v, %v; want two items purged and the trash emptied", ev, all)
	}
	// Oldest delete first: the import (an hour before t0), keep.md (busy), then other.
	if ev[0]["trash_id"] != "20200102T000000.000000000Z-*" || ev[1]["trash_id"] != stampB ||
		ev[0]["trigger"] != "empty" || ev[1]["trigger"] != "empty" {
		t.Fatalf("audit events %v; want the import's then other's, by emptying", ev)
	}
	e.checkNoNames(t, "other")
}

// onceFirst is its PurgeStore for the first BeginPurge, then rest.
type onceFirst struct {
	PurgeStore
	rest PurgeStore
	done bool
}

func (o *onceFirst) BeginPurge(ctx context.Context, opID string) error {
	if o.done {
		return o.rest.BeginPurge(ctx, opID)
	}
	o.done = true
	return o.PurgeStore.BeginPurge(ctx, opID)
}
