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

// deleter is a Saver of e's vault whose clock is t0, so its stamp is stampA.
func (e *env) deleter() (*Saver, *begins) {
	s, b := e.saver()
	s.now = func() time.Time { return t0 }
	return s, b
}

// TestDeleteUnderAnIntent: a delete begins its intent (the item, its device, inode and kind,
// and every row under it) and its trash record, moves the item into the stamp folder, and its
// completion tombstones every row under it (trashed), sets the record trashed (its name, kind,
// original path and times) and ends the intent (ADR-0033's delete). Rows elsewhere stay.
func TestDeleteUnderAnIntent(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			it, err := e.v.ItemAt(c.path)
			must(t, err)
			s, b := e.deleter()
			name, err := s.Delete(ctx, c.path)
			must(t, err)
			if name != stampA+"/"+filepath.Base(c.path) {
				t.Fatalf("Delete = %q", name)
			}
			if len(b.deleted) != 1 {
				t.Fatalf("%d deletes begun, want 1", len(b.deleted))
			}
			p, n := b.deleted[0], 0
			for path := range before {
				if c.under(path) {
					n++
				}
			}
			if string(p.Path) != c.path || p.Folder != c.folder || p.Device != it.Stat.Device || p.Inode != it.Stat.Inode ||
				len(p.Files) != n || p.Mechanism != sqlstore.MechanismNoReplace {
				t.Fatalf("the intent %+v; want %s, its identity, %d rows", p, c.path, n)
			}
			for _, f := range p.Files {
				if r := before[string(f.Path)]; r.ID != f.ID || r.Generation != f.Generation {
					t.Fatalf("the intent names %+v; the row is %+v", f, r)
				}
			}
			e.checkDeleteOutcome(t, c, before, true, false)
			r := e.records()[stampA]
			if r.OriginalPath == nil || *r.OriginalPath != c.path || !r.DeletedAt.Equal(t0) || !r.Clock.Equal(t0) {
				t.Fatalf("record %+v; want %s's, deleted and clocked at %v", r, c.path, t0)
			}
		})
	}
}

// TestADeleteRefusesBeforeItsIntent: what the MVP's delete refuses (a reserved path, nothing
// there) and a path an unfinished intent holds, above or below it, are refused before any
// intent or record is begun, changing nothing.
func TestADeleteRefusesBeforeItsIntent(t *testing.T) {
	for _, c := range []struct {
		name, path string
		want       error
		hold       func(e *env)
	}{
		{"the trash", vault.TrashDir, vault.ErrNotFound, nil},
		{"in the trash", vault.TrashDir + "/x", vault.ErrNotFound, nil},
		{"the temp folder", vault.TmpDir, vault.ErrNotFound, nil},
		{"nothing there", "notes/none.md", vault.ErrNotFound, nil},
		{"a note an open save holds", "notes/a.md", vault.ErrBusy, saveOfA},
		{"a folder holding a note an open save holds", "notes", vault.ErrBusy, saveOfA},
		{"a note in a folder an open move holds", "notes/b.md", vault.ErrBusy, func(e *env) {
			e.moveIntent(moveCase{"folder", "notes", "other/notes", true})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			if c.hold != nil {
				c.hold(e)
			}
			before := e.rows()
			s, b := e.deleter()
			if _, err := s.Delete(ctx, c.path); !errors.Is(err, c.want) {
				t.Fatalf("Delete = %v, want %v", err, c.want)
			}
			if len(b.deleted) != 0 || len(e.records()) != 0 || e.exists(vault.TrashDir+"/"+stampA) {
				t.Fatal("a refused delete began an intent, a record or a stamp folder")
			}
			e.checkRowsUnmoved(t, before)
		})
	}
}

// saveOfA begins a save of notes/a.md in a vault of several notes, left open.
func saveOfA(e *env) {
	r := e.rows()["notes/a.md"]
	must(e.t, e.db.Begin(ctx, opA, sqlstore.SaveIntent{FileID: r.ID, Path: "notes/a.md", BaseGeneration: r.Generation,
		BaseSHA256: r.SHA256, NewSHA256: sum("new"), Stat: r.Stat}, t0))
}

// TestADeleteChoosesAFreeStamp: the stamp is chosen from the trash folder and the trash
// records (ADR-0033): one taken by an entry, and one taken by a record whose entry has gone,
// are both skipped.
func TestADeleteChoosesAFreeStamp(t *testing.T) {
	e := newMoveEnv(t)
	must(t, os.MkdirAll(filepath.Join(e.dir, vault.TrashDir, stampA), 0o700))
	taken := vault.TrashStamp(t0, 1)
	must(t, e.db.BeginDelete(ctx, taken, sqlstore.DeleteIntent{Path: "gone.md", Mechanism: sqlstore.MechanismNoReplace},
		sqlstore.NewTrashItem{Name: "gone.md", OriginalPath: "gone.md", Kind: "file"}, t0))
	must(t, e.db.CompleteDelete(ctx, taken, t0))
	s, _ := e.deleter()
	name, err := s.Delete(ctx, "notes/a.md")
	must(t, err)
	if want := vault.TrashStamp(t0, 2) + "/a.md"; name != want {
		t.Fatalf("Delete = %q, want %q", name, want)
	}
}

// TestADeleteWhoseStampFolderAppears: a stamp folder made outside PostelMD between the choice
// and the mkdir (ADR-0033) ends the intent as not applied (no intent, no record) and fails the
// delete with ErrBusy, a retryable error; the item stays, and the outside folder isn't
// removed. A retry chooses the next stamp and goes through.
func TestADeleteWhoseStampFolderAppears(t *testing.T) {
	e := newMoveEnv(t)
	before := e.rows()
	s, _ := e.deleter()
	outside := filepath.Join(e.dir, vault.TrashDir, stampA)
	s.afterTemp = func() { must(t, os.Mkdir(outside, 0o700)) }
	if _, err := s.Delete(ctx, "notes/a.md"); !errors.Is(err, vault.ErrBusy) {
		t.Fatalf("Delete = %v, want ErrBusy", err)
	}
	if _, open := e.intent(); open || len(e.records()) != 0 || !e.exists("notes/a.md") {
		t.Fatal("the raced delete left an intent or a record, or moved the item")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the outside folder: %v", err)
	}
	e.checkRowsUnmoved(t, before)
	s.afterTemp = nil
	name, err := s.Delete(ctx, "notes/a.md")
	if err != nil || name != vault.TrashStamp(t0, 1)+"/a.md" {
		t.Fatalf("the retry: %q, %v", name, err)
	}
}

// TestADeleteWhoseItemGoes: an item taken away between the intent and the rename (only an
// outside writer) fails the delete as the MVP does (ErrNotFound), and ends the intent here: the
// stamp folder removed, no intent, no record.
func TestADeleteWhoseItemGoes(t *testing.T) {
	e := newMoveEnv(t)
	s, _ := e.deleter()
	s.afterTemp = func() { must(t, os.Rename(filepath.Join(e.dir, "notes", "a.md"), filepath.Join(e.dir, "away.md"))) }
	if _, err := s.Delete(ctx, "notes/a.md"); !errors.Is(err, vault.ErrNotFound) {
		t.Fatalf("Delete = %v, want ErrNotFound", err)
	}
	if _, open := e.intent(); open || len(e.records()) != 0 || e.exists(vault.TrashDir+"/"+stampA) {
		t.Fatal("the failed delete left an intent, a record or its stamp folder")
	}
}
