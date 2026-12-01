//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestARestoreRunsUnderAnIntent: a restore from the trash begins its intent (the recorded
// entry, its device, inode and kind, the destination) with its record restoring, moves the item
// back, and its completion gives every file a new ID at generation 1 (the old IDs stay
// tombstoned), drops the record and ends the intent (ADR-0033's restore); the emptied stamp
// folder goes. The trash no longer lists it.
func TestARestoreRunsUnderAnIntent(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e, before := trashedEnv(t, c)
			s, b := e.saver()
			E, err := e.v.EntryAt(stampA, c.entry())
			must(t, err)
			to, err := s.RestoreTrashed(ctx, stampA, c.folderOf(), "")
			if err != nil || to != c.path {
				t.Fatalf("restore = %q, %v; want %q", to, err, c.path)
			}
			want := sqlstore.RestoreIntent{TrashOpID: stampA, Entry: sqlstore.BytePath(c.entry()), To: sqlstore.BytePath(c.path),
				Folder: c.folder, Device: E.Stat.Device, Inode: E.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}
			if len(b.restored) != 1 || b.restored[0] != want {
				t.Fatalf("intents begun %+v; want %+v", b.restored, want)
			}
			e.checkRestoreOutcome(t, c, before, true)
			if e.exists(vault.TrashDir + "/" + stampA) {
				t.Fatal("the emptied stamp folder is still there")
			}
			items, _, err := s.ListTrash(ctx, 10)
			must(t, err)
			if len(items) != 0 {
				t.Fatalf("the trash lists %+v", items)
			}
		})
	}
}

// TestARestoreRefusesBeforeItsIntent: a restore refused for its record, its entry or its
// destination begins no intent and moves nothing: no record (ErrNotInTrash, 410), a record
// being deleted (ErrTrashBusy, 409), a name with a slash, a reserved or taken destination, a
// destination folder that isn't there, and a destination an unfinished intent holds (ErrBusy,
// 503).
func TestARestoreRefusesBeforeItsIntent(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	s, b := e.saver()
	e.write(vault.TrashDir+"/20200101T000000.000000000Z/unrecorded.md", "x")
	moving := vault.TrashStamp(t0.Add(time.Minute), 0)
	e.write(vault.TrashDir+"/"+moving+"/b.md", "bee")
	must(t, e.db.BeginDelete(ctx, moving, sqlstore.DeleteIntent{Path: "notes/b.md", Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "b.md", OriginalPath: "notes/b.md", Kind: "file"}, t0.Add(time.Minute)))
	for _, r := range []struct {
		id, folder, name string
		want             error
	}{
		{"20200101T000000.000000000Z", "", "", vault.ErrNotInTrash},
		{"..", "", "", vault.ErrNotInTrash},
		{moving, "", "", vault.ErrTrashBusy},
		{stampA, "", "x/y.md", vault.ErrNameHasSlash},
		{stampA, vault.TrashDir, "", vault.ErrNotFound},
		{stampA, "", ".git", vault.ErrNotFound},
		{stampA, "", "keep.md", vault.ErrExists},
		{stampA, "nowhere", "", vault.ErrNotFound},
		{stampA, "", strings.Repeat("x", 256), vault.ErrNameTooLong},
	} {
		if _, err := s.RestoreTrashed(ctx, r.id, r.folder, r.name); !errors.Is(err, r.want) {
			t.Fatalf("restore %q into %q as %q = %v, want %v", r.id, r.folder, r.name, err, r.want)
		}
	}
	must(t, e.db.Drop(ctx, moving))
	b.restored = nil
	// An unfinished create holds notes/a.md.
	must(t, e.db.Begin(ctx, "fedcba9876543210fedcba9876543210", sqlstore.CreateIntent{Path: "notes/a.md", NewSHA256: sum("x")}, t0))
	if _, err := s.RestoreTrashed(ctx, stampA, "notes", ""); !errors.Is(err, vault.ErrBusy) {
		t.Fatalf("restore onto a held path = %v, want ErrBusy", err)
	}
	if len(b.restored) != 0 || !e.exists(c.entry()) || e.records()[stampA].State != "trashed" {
		t.Fatalf("a refused restore began %+v, or moved the item, or changed its record %+v", b.restored, e.records()[stampA])
	}
}

// TestARestoreTakesOnlyTheRecordedEntry: a restore takes the entry its record names by its
// exact path (ADR-0048, #212): another entry dropped into the stamp folder stays there, with
// the folder, and an entry renamed inside it is ErrNotInTrash (410) until it is renamed back.
func TestARestoreTakesOnlyTheRecordedEntry(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	s, _ := e.saver()
	second := vault.TrashStamp(t0, 1)
	s.now = func() time.Time { return t0 } // a second delete in the same instant: <stamp>-1
	if _, err := s.Delete(ctx, "keep.md"); err != nil {
		t.Fatal(err)
	}
	e.write(vault.TrashDir+"/"+second+"/extra.md", "extra")
	if to, err := s.RestoreTrashed(ctx, second, "", ""); err != nil || to != "keep.md" || e.read("keep.md") != "keep" {
		t.Fatalf("restore = %q, %v", to, err)
	}
	if e.read(vault.TrashDir+"/"+second+"/extra.md") != "extra" || e.exists("extra.md") {
		t.Fatal("the other entry moved with the restore")
	}
	recorded := filepath.Join(e.dir, c.entry())
	renamed := filepath.Join(e.dir, vault.TrashDir, stampA, "held.md")
	must(t, os.Rename(recorded, renamed))
	if _, err := s.RestoreTrashed(ctx, stampA, "", ""); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("restore of a renamed entry = %v, want ErrNotInTrash", err)
	}
	if e.exists("held.md") || e.exists(c.path) {
		t.Fatal("a refused restore moved the item")
	}
	must(t, os.Rename(renamed, recorded))
	if to, err := s.RestoreTrashed(ctx, stampA, "notes", ""); err != nil || to != c.path {
		t.Fatalf("restore = %q, %v", to, err)
	}
}

// TestADeletesStampFolderIsNeverAnOldEntry: a file named "1" deleted in the instant of
// another delete goes to <stamp>-1/1, which the old layout would read as an entry named "1".
// Its record is a delete's (it has an original path), so once its entry is renamed inside the
// folder neither the list nor a restore takes the stamp folder whole (ADR-0048).
func TestADeletesStampFolderIsNeverAnOldEntry(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	e.write("1", "one")
	e.scanPass()
	s, _ := e.saver()
	s.now = func() time.Time { return t0 }
	second := vault.TrashStamp(t0, 1)
	if _, err := s.Delete(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.dir, vault.TrashDir, second)
	must(t, os.Rename(filepath.Join(dir, "1"), filepath.Join(dir, "held")))
	items, _, err := s.ListTrash(ctx, 100)
	must(t, err)
	for _, it := range items {
		if it.ID == second {
			t.Fatalf("the trash lists %+v; want the renamed entry's record skipped", it)
		}
	}
	if to, err := s.RestoreTrashed(ctx, second, "", ""); !errors.Is(err, vault.ErrNotInTrash) || e.exists("1") {
		t.Fatalf("restore = %q, %v; want ErrNotInTrash, the stamp folder left", to, err)
	}
}

// TestARestoreOfAnImportedEntry: an item the upgrade imported (ADR-0031) is restored from the
// entry its record names in either layout: the old <stamp>-<name> itself, a file or a folder,
// or a stamp folder's entry. Each gets new IDs, and its record goes.
func TestARestoreOfAnImportedEntry(t *testing.T) {
	const old, oldDir, stamp = "20200102T000000.000000000Z-old.md", "20200103T000000.000000000Z-olddir",
		"20200104T000000.000000000Z"
	at := time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)
	e := newEnvImporting(t, map[string]string{
		vault.TrashDir + "/" + old: "old!!", vault.TrashDir + "/" + oldDir + "/x.md": "ex",
		vault.TrashDir + "/" + stamp + "/new.md": "new", "keep.md": "keep",
	}, []sqlstore.TrashImport{
		{OpID: old, Name: "old.md", Kind: "file", DeletedAt: at},
		{OpID: oldDir, Name: "olddir", Kind: "folder", DeletedAt: at.Add(24 * time.Hour)},
		{OpID: stamp, Name: "new.md", Kind: "file", DeletedAt: at.Add(48 * time.Hour)},
	})
	s, _ := e.saver()
	for id, want := range map[string]string{old: "old.md", oldDir: "olddir/x.md", stamp: "new.md"} {
		to, err := s.RestoreTrashed(ctx, id, "", "")
		must(t, err)
		if r, ok := e.rows()[want]; !ok || r.Generation != 1 || !strings.HasPrefix(want, to) {
			t.Fatalf("restore %s = %q; %s's row %+v (there %v)", id, to, want, r, ok)
		}
		if _, ok := e.records()[id]; ok || e.exists(vault.TrashDir+"/"+id) {
			t.Fatalf("restore %s left its record or its entry", id)
		}
	}
	if !e.exists(vault.TrashDir) {
		t.Fatal("an old-layout restore removed the trash")
	}
}

// TestADeletedSymlinkIsNeverRestored: a symlink deleted into the trash (its record a file's) is
// neither listed nor restored (ErrNotInTrash, 410), and never followed (ADR-0048).
func TestADeletedSymlinkIsNeverRestored(t *testing.T) {
	e := newMoveEnv(t)
	must(t, os.Symlink(filepath.Join(e.dir, "keep.md"), filepath.Join(e.dir, "link.md")))
	s, b := e.deleter()
	_, err := s.Delete(ctx, "link.md")
	must(t, err)
	items, _, err := s.ListTrash(ctx, 10)
	must(t, err)
	if len(items) != 0 {
		t.Fatalf("the trash lists %+v; want the symlink hidden", items)
	}
	if _, err := s.RestoreTrashed(ctx, stampA, "", ""); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("restore of a symlink = %v, want ErrNotInTrash", err)
	}
	if e.exists("link.md") || len(b.restored) != 0 {
		t.Fatal("the symlink was restored")
	}
}

// TestASpecialFileInTheTrashIsNeverRestored: a recorded entry an outside writer replaced with
// a FIFO is hidden from the list (which still lists the rest) and a restore of it is 410,
// without opening it (no hang).
func TestASpecialFileInTheTrashIsNeverRestored(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	entry := filepath.Join(e.dir, c.entry())
	must(t, os.Remove(entry))
	must(t, syscall.Mkfifo(entry, 0o600))
	s, _ := e.saver()
	items, _, err := s.ListTrash(ctx, 10)
	if err != nil || len(items) != 0 {
		t.Fatalf("the trash lists %+v, %v; want the FIFO hidden", items, err)
	}
	if _, err := s.RestoreTrashed(ctx, stampA, "notes", ""); !errors.Is(err, vault.ErrNotInTrash) {
		t.Fatalf("restore of a FIFO = %v, want ErrNotInTrash", err)
	}
}

// purgingFirst is the store a restore sees when the purge, which takes no vault mutex, takes
// the record between the restore's check and its compare-and-set.
type purgingFirst struct{ SaveStore }

func (p purgingFirst) BeginRestore(ctx context.Context, opID string, r sqlstore.RestoreIntent, now time.Time) error {
	if db, ok := p.SaveStore.(*sqlstore.DB); ok {
		if err := db.BeginPurge(ctx, r.TrashOpID); err != nil {
			return err
		}
	}
	return p.SaveStore.BeginRestore(ctx, opID, r, now)
}

// TestARestoreRacingThePurgeIsBusy: a record the purge takes before the restore's
// compare-and-set answers ErrTrashBusy (409), never a 500, and nothing moves.
func TestARestoreRacingThePurgeIsBusy(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	s := NewSaver(purgingFirst{e.db}, e.v)
	if _, err := s.RestoreTrashed(ctx, stampA, "notes", ""); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("restore racing the purge = %v, want ErrTrashBusy", err)
	}
	if _, there := e.intent(); there || !e.exists(c.entry()) || e.exists(c.path) {
		t.Fatal("a restore the purge beat changed something")
	}
}

// TestARestoreOfAnEntrySwappedBeforeItsRename: an outside writer that replaces the entry
// with a symlink after the intent began has its link renamed to the destination; the restore
// then finds there something other than the item its intent recorded, so it fails and leaves
// the intent open, and the next start's recovery flags it (E absent, D another: ADR-0033's
// last restore row). It never answers success for an item it didn't restore.
func TestARestoreOfAnEntrySwappedBeforeItsRename(t *testing.T) {
	for _, c := range deleteCases {
		for _, swap := range []string{"symlink", "another"} {
			t.Run(c.name+"/"+swap, func(t *testing.T) {
				e, _ := trashedEnv(t, c)
				s, _ := e.saver()
				entry := filepath.Join(e.dir, c.entry())
				s.afterTemp = func() {
					must(t, os.Rename(entry, filepath.Join(e.dir, "away")))
					switch {
					case swap == "symlink":
						must(t, os.Symlink("nowhere", entry))
					case c.folder:
						must(t, os.Mkdir(entry, 0o700)) // another item of the kind: another inode
					default:
						must(t, os.WriteFile(entry, []byte("outside"), 0o600))
					}
				}
				swappedRestore(t, e, s, c)
			})
		}
	}
}

// swappedRestore checks a restore of c whose entry was swapped after its intent began.
func swappedRestore(t *testing.T, e *env, s *Saver, c deleteCase) {
	t.Helper()
	if to, err := s.RestoreTrashed(ctx, stampA, c.folderOf(), ""); !errors.Is(err, ErrNotRestored) {
		t.Fatalf("restore of a swapped entry = %q, %v; want ErrNotRestored", to, err)
	}
	if _, there := e.intent(); !there {
		t.Fatal("the swapped restore's intent ended; want it left for recovery")
	}
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v, want the swapped restore flagged", tot)
	}
}

// TestARestoreInItsRaceIsDropped: something made at the destination after the intent began
// (ADR-0033's 409 race) fails the no-clobber rename: ErrExists, the intent dropped and the
// record trashed again, the item still in the trash, the other item untouched.
func TestARestoreInItsRaceIsDropped(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e, _ := trashedEnv(t, c)
			s, _ := e.saver()
			s.afterTemp = func() { e.buildRestore(c, "same", "another") }
			if _, err := s.RestoreTrashed(ctx, stampA, c.folderOf(), ""); !errors.Is(err, vault.ErrExists) {
				t.Fatalf("restore = %v, want ErrExists", err)
			}
			if _, there := e.intent(); there || !e.exists(c.entry()) || e.records()[stampA].State != "trashed" {
				t.Fatalf("intent there %v, record %+v; want the restore dropped", there, e.records()[stampA])
			}
		})
	}
}
