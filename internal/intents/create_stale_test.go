//go:build linux

package intents

import (
	"os"
	"path/filepath"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// TestADroppedCreateVacatesAStaleRow (#209): a.md's row is still on notes/a.md, but its file
// went outside PostelMD since the last scan; a create of notes/a.md begins; an outside writer
// creates notes/a.md first; recovery drops the create. The row is vacated in the drop's
// transaction (ADR-0050), so the scan gives the outside file its own ID, not a.md's, whose
// row it then decides as any missing row's. Each create row that drops with D a file.
func TestADroppedCreateVacatesAStaleRow(t *testing.T) {
	cases := []struct{ name, dest, temp string }{
		{"other, no temp", "other", ""},
		{"other, a partial temp", "other", "ne"},
		{"other, a complete temp", "other", "new"},
		{"new, a complete temp of another inode", "new", "new"},
		{"new, a partial temp of another inode", "new", "ne"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			dest := filepath.Join(e.dir, "notes", "a.md")
			must(t, os.Remove(dest))
			e.beginKind(sqlstore.IntentCreate, "notes/a.md")
			e.write("notes/a.md", c.dest)
			e.placeTemp(c.temp, dest)
			if tot := e.recover(); tot.Dropped+tot.Kept != 1 {
				t.Fatalf("recovery %+v, want the create dropped", tot)
			}
			if _, there := e.rowAt("notes/a.md"); there {
				t.Fatal("the drop left a.md's row on notes/a.md")
			}
			e.scanPass()
			now, there := e.rowAt("notes/a.md")
			if !there || now.ID == a.ID || now.Generation != 1 || string(now.SHA256) != string(sum(c.dest)) {
				t.Fatalf("after the scan, notes/a.md's row %+v (there %v); want its own ID at generation 1, not %s", now, there, a.ID)
			}
		})
	}
}

// TestADroppedCreateVacatesTheRowUnderAFolderOrASymlink: whatever came to the destination, a
// folder or a symlink too, the drop frees it as the completion would: the stale row is vacated,
// suspect, its ID kept (ADR-0050).
func TestADroppedCreateVacatesTheRowUnderAFolderOrASymlink(t *testing.T) {
	for _, kind := range []string{"a folder", "a symlink"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			dest := filepath.Join(e.dir, "notes", "a.md")
			must(t, os.Remove(dest))
			e.beginKind(sqlstore.IntentCreate, "notes/a.md")
			if kind == "a folder" {
				must(t, os.Mkdir(dest, 0o700))
			} else {
				must(t, os.Symlink("elsewhere.md", dest))
			}
			if tot := e.recover(); tot.Dropped != 1 {
				t.Fatalf("recovery %+v, want the create dropped", tot)
			}
			if got, there := e.rowAt("notes/a.md"); there {
				t.Fatalf("a.md's row %+v left on notes/a.md", got)
			}
			all, err := e.db.Files(ctx)
			must(t, err)
			if len(all) != 1 || all[0].ID != a.ID || !all[0].Suspect || all[0].DisplacedFrom != "notes/a.md" {
				t.Fatalf("rows %+v; want a.md's vacated", all)
			}
		})
	}
}

// TestADroppedCreateOverTheRowsOwnFile: the pre-check (ADR-0050) keeps a create of an existing
// note from beginning, so a row whose file is at the destination under a create intent can
// only come from an outside writer that removed the file and put it back between the check
// and the rename. The drop vacates it all the same, and the scan's rule 1 (same bytes, inode
// and mtime) moves the ID straight back, at generation + 1.
func TestADroppedCreateOverTheRowsOwnFile(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	e.beginKind(sqlstore.IntentCreate, "notes/a.md")
	e.write(e.temp(), "new")
	if tot := e.recover(); tot.Kept != 1 {
		t.Fatalf("recovery %+v, want the create dropped, keeping the temp", tot)
	}
	if _, there := e.rowAt("notes/a.md"); there {
		t.Fatal("the drop left the row on its path")
	}
	e.scanPass()
	if got, _ := e.rowAt("notes/a.md"); got.ID != a.ID || got.Generation != a.Generation+1 {
		t.Fatalf("after the scan, a.md's row %+v; want ID %s at generation %d", got, a.ID, a.Generation+1)
	}
}
