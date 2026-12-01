//go:build linux

package intents

import (
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// A restore test's item is a deleteCase, deleted under stampA by trashedEnv, and restored to
// the path it was deleted from.

// folder is where c's item is restored: its old path's folder ("" for the root).
func (c deleteCase) folderOf() string {
	if d := path.Dir(c.path); d != "." {
		return d
	}
	return ""
}

// trashedEnv is a move env whose c.path was deleted under an intent, as stampA. It returns the
// rows before the delete.
func trashedEnv(t *testing.T, c deleteCase) (*env, map[string]sqlstore.File) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
	s, _ := e.deleter()
	_, err := s.Delete(ctx, c.path)
	must(t, err)
	return e, before
}

// restoreIntent begins c's restore as Saver.RestoreTrashed does before its rename: the entry's
// identity, its trash record restoring.
func (e *env) restoreIntent(c deleteCase) sqlstore.RestoreIntent {
	e.t.Helper()
	E, err := e.v.EntryAt(stampA, c.entry())
	must(e.t, err)
	p := sqlstore.RestoreIntent{TrashOpID: stampA, Entry: sqlstore.BytePath(c.entry()), To: sqlstore.BytePath(c.path),
		Folder: c.folder, Device: E.Stat.Device, Inode: E.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}
	must(e.t, e.db.BeginRestore(ctx, opA, p, t0))
	return p
}

// buildRestore puts the entry and the destination of c's begun restore in the states E and D
// name: "same" (the trashed item), "" absent, "another" (another item of the kind), and for E
// "gone" (absent, its stamp folder removed too).
func (e *env) buildRestore(c deleteCase, E, D string) {
	e.t.Helper()
	entry, dst, away := filepath.Join(e.dir, c.entry()), filepath.Join(e.dir, c.path), filepath.Join(e.dir, "away")
	switch {
	case E == "same" && D == "same":
		must(e.t, os.Link(entry, dst))
	case D == "same":
		must(e.t, os.Rename(entry, dst))
	case E != "same":
		must(e.t, os.Rename(entry, away)) // an outside writer moved it elsewhere
	}
	if E == "gone" {
		must(e.t, os.Remove(filepath.Dir(entry)))
	}
	place := func(p string) {
		if c.folder {
			must(e.t, os.Mkdir(p, 0o700))
			return
		}
		must(e.t, os.WriteFile(p, []byte("outside"), 0o600))
	}
	if E == "another" {
		place(entry)
	}
	if D == "another" {
		place(dst)
	}
}

// checkRestoreOutcome checks what a start left of c's restore on e: no intent, and either the
// restore applied (the item at c.path, every file under it with a new ID at generation 1, its
// old ID still tombstoned, no record) or not (the item in the trash, a trashed record, no row
// under c.path). A restore that answered success must have applied. Rows elsewhere never
// change.
func (e *env) checkRestoreOutcome(t *testing.T, c deleteCase, before map[string]sqlstore.File, answered bool) {
	t.Helper()
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	restored, inTrash := e.exists(c.path), e.exists(c.entry())
	if answered && !restored {
		t.Fatal("a restore that answered success isn't at its destination")
	}
	if restored == inTrash {
		t.Fatalf("item at its destination %v, in the trash %v; want it at exactly one", restored, inTrash)
	}
	r, recorded := e.records()[stampA]
	if restored == recorded || recorded && r.State != "trashed" {
		t.Fatalf("record %+v (there %v); want a trashed one only while the item is in the trash", r, recorded)
	}
	after := e.rows()
	for p, b := range before {
		a, ok := after[p]
		switch {
		case !c.under(p):
			if !ok || a.ID != b.ID || a.Generation != b.Generation || a.Suspect {
				t.Fatalf("%s's row %+v (there %v), was %+v", p, a, ok, b)
			}
		case !restored && ok:
			t.Fatalf("%s has a row %+v while its item is in the trash", p, a)
		case restored && (!ok || a.ID == b.ID || a.Generation != 1 || a.Suspect || e.read(p) != moveFiles[p]):
			t.Fatalf("%s's row %+v (there %v); want a new ID at generation 1 (it was %s)", p, a, ok, b.ID)
		}
		if c.under(p) {
			if ts, err := e.db.TombstoneByID(ctx, b.ID); err != nil || ts.Reason != "trashed" {
				t.Fatalf("%s's old ID's tombstone %+v (%v); want it kept", p, ts, err)
			}
		}
	}
	if len(after) != len(before) && restored || !restored && len(after) >= len(before) {
		t.Fatalf("%d rows, were %d before the delete", len(after), len(before))
	}
}

// loseRestoreInPlace turns e.dir, as the process kill left it, into what a power loss at that
// point keeps of c's restore (disk.AfterPowerLoss), keeping every inode, as loseDeleteInPlace
// does for a delete: the item in the trash, at its destination, or both (a file under two names
// is a hard link; a folder gets a second folder in the trash whose files are links to the
// destination's), and the stamp folder back, empty, where its removal wasn't synced. It
// reports whether it left the item in both places.
func (e *env) loseRestoreInPlace(t *testing.T, disk *faultfs.Disk, c deleteCase) (both bool) {
	t.Helper()
	pl := disk.AfterPowerLoss()
	key := func(p string, dir bool) bool {
		if dir {
			p += "/"
		}
		_, ok := pl[p]
		return ok
	}
	keepE, keepD := key(c.entry(), c.folder), key(c.path, c.folder)
	E, D := filepath.Join(e.dir, c.entry()), filepath.Join(e.dir, c.path)
	stamp := vault.TrashDir + "/" + stampA
	if !e.exists(stamp) && key(stamp, true) {
		must(t, os.Mkdir(filepath.Join(e.dir, stamp), 0o700)) // its removal wasn't durable: back, empty
	}
	onE, onD := e.exists(c.entry()), e.exists(c.path)
	switch {
	case keepE == onE && keepD == onD:
	case keepE && keepD && !onE && onD && !c.folder:
		must(t, os.Link(D, E))
	case keepE && keepD && !onE && onD:
		must(t, linkTree(D, E))
	case keepE && !keepD && !onE && onD:
		must(t, os.Rename(D, E))
	default:
		t.Fatalf("a power loss keeps the entry %v, the destination %v; the process left %v, %v", keepE, keepD, onE, onD)
	}
	return keepE && keepD
}
