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

// stampA is the stamp of a delete at t0, the op ID of the delete tests' intent.
const stampA = "20261118T090000.000000000Z"

// deleteCase is a delete the tests run: a file, or a folder of several files (moveFiles' notes,
// one in a subfolder, two identical).
type deleteCase struct {
	name, path string
	folder     bool
}

var deleteCases = []deleteCase{
	{"file", "notes/a.md", false},
	{"folder", "notes", true},
}

func (c deleteCase) under(p string) bool { return sqlstore.Under(p, c.path) }

// entry is the item's entry in the trash, under stampA.
func (c deleteCase) entry() string { return vault.TrashDir + "/" + stampA + "/" + path.Base(c.path) }

func (c deleteCase) kind() string {
	if c.folder {
		return "folder"
	}
	return "file"
}

// deleteIntent begins c's delete as Saver.Delete does before its mkdir: the rows under the
// item, its identity, and its trash record (moving).
func (e *env) deleteIntent(c deleteCase) sqlstore.DeleteIntent {
	e.t.Helper()
	it, err := e.v.ItemAt(c.path)
	must(e.t, err)
	under, err := e.db.FilesUnder(ctx, c.path)
	must(e.t, err)
	p := sqlstore.DeleteIntent{Path: sqlstore.BytePath(c.path), Folder: c.folder, Device: it.Stat.Device, Inode: it.Stat.Inode,
		Mechanism: sqlstore.MechanismNoReplace}
	for _, f := range under {
		p.Files = append(p.Files, sqlstore.Affected{ID: f.ID, Generation: f.Generation, Path: sqlstore.BytePath(f.Path)})
	}
	must(e.t, e.db.BeginDelete(ctx, stampA, p, sqlstore.NewTrashItem{Name: path.Base(c.path), OriginalPath: c.path, Kind: c.kind()}, t0))
	return p
}

// records returns the trash records by op ID.
func (e *env) records() map[string]sqlstore.TrashRecord {
	e.t.Helper()
	all, err := e.db.TrashRecords(ctx)
	must(e.t, err)
	out := map[string]sqlstore.TrashRecord{}
	for _, r := range all {
		out[r.OpID] = r
	}
	return out
}

// checkDeleteOutcome checks what a start left of c's delete on e: no intent, and either the
// delete applied (the item in the trash under stampA, a trashed record, every row that was
// under c.path gone and its ID tombstoned trashed) or not (the item at c.path, every row as in
// before, no record, no stamp folder). A delete that answered success must have applied. Rows
// elsewhere never change. again allows another item at c.path, with no row, once the delete
// applied: the second copy of a deleted folder a power loss modelled by faultfs can leave.
func (e *env) checkDeleteOutcome(t *testing.T, c deleteCase, before map[string]sqlstore.File, answered, again bool) {
	t.Helper()
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	trashed := e.exists(c.entry())
	if answered && !trashed {
		t.Fatal("a delete that answered success isn't in the trash")
	}
	if !trashed && !e.exists(c.path) || trashed && e.exists(c.path) && !again {
		t.Fatalf("item there %v, in the trash %v; want it at exactly one", e.exists(c.path), trashed)
	}
	recs := e.records()
	if r, ok := recs[stampA]; trashed != ok || ok && (r.State != "trashed" || r.Name != path.Base(c.path) || r.Kind != c.kind()) {
		t.Fatalf("records %+v; want a trashed one for %s only if it is in the trash", recs, stampA)
	}
	if !trashed && e.exists(vault.TrashDir+"/"+stampA) {
		t.Fatal("a delete that didn't apply left its stamp folder")
	}
	after := e.rows()
	for p, b := range before {
		a, ok := after[p]
		if !trashed || !c.under(p) {
			if !ok || a.ID != b.ID || a.Generation != b.Generation || a.Suspect {
				t.Fatalf("%s's row %+v (there %v), was %+v", p, a, ok, b)
			}
			continue
		}
		if ok {
			t.Fatalf("%s's row %+v is still there after its delete", p, a)
		}
		ts, err := e.db.TombstoneByID(ctx, b.ID)
		if err != nil || ts.Reason != "trashed" || ts.LastPath != p || ts.LastGeneration != b.Generation {
			t.Fatalf("%s's tombstone %+v (%v); want it trashed at generation %d", p, ts, err, b.Generation)
		}
		if got := e.read(vault.TrashDir + "/" + stampA + "/" + path.Base(c.path) + p[len(c.path):]); got != moveFiles[p] {
			t.Fatalf("%s holds %q in the trash, want %q", p, got, moveFiles[p])
		}
	}
	if len(after) > len(before) {
		t.Fatalf("%d rows, were %d", len(after), len(before))
	}
}

// loseDeleteInPlace turns e.dir, as the process kill left it, into what a power loss at that
// point keeps of c's delete (disk.AfterPowerLoss), keeping every inode, as loseInPlace does for
// a move: the item at its path, in the trash, or both (a file under two names is a hard link; a
// folder gets a second folder at its path whose files are links to the trash's), and the
// stamp folder and the trash itself gone where their mkdir wasn't synced. It reports whether
// it left the item in both places.
func (e *env) loseDeleteInPlace(t *testing.T, disk *faultfs.Disk, c deleteCase) (both bool) {
	t.Helper()
	pl := disk.AfterPowerLoss()
	key := func(p string, dir bool) bool {
		if dir {
			p += "/"
		}
		_, ok := pl[p]
		return ok
	}
	keepS, keepE := key(c.path, c.folder), key(c.entry(), c.folder)
	S, E := filepath.Join(e.dir, c.path), filepath.Join(e.dir, c.entry())
	onS, onE := e.exists(c.path), e.exists(c.entry())
	switch {
	case keepS == onS && keepE == onE:
	case keepS && keepE && !onS && onE && !c.folder:
		must(t, os.Link(E, S))
	case keepS && keepE && !onS && onE:
		must(t, linkTree(E, S))
	case keepS && !keepE && !onS && onE:
		must(t, os.Rename(E, S))
	default:
		t.Fatalf("a power loss keeps the item %v, the entry %v; the process left %v, %v", keepS, keepE, onS, onE)
	}
	for _, d := range []string{vault.TrashDir + "/" + stampA, vault.TrashDir} {
		if e.exists(d) && !key(d, true) {
			must(t, os.Remove(filepath.Join(e.dir, d))) // its mkdir wasn't durable: nothing in it was either
		}
	}
	if d := vault.TrashDir + "/" + stampA; !e.exists(d) && key(d, true) {
		must(t, os.Mkdir(filepath.Join(e.dir, d), 0o700)) // its removal wasn't durable: back, empty
	}
	return keepS && keepE
}
