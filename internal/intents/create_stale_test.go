//go:build linux

package intents

import (
	"os"
	"path/filepath"
	"reflect"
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

// TestADroppedCreateOverAFolderLeavesTheRow: with a folder at the destination, no file there
// can take the stale row's ID, so the drop leaves the row on its path, and the scan decides
// it as any missing row's (ADR-0050).
func TestADroppedCreateOverAFolderLeavesTheRow(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	dest := filepath.Join(e.dir, "notes", "a.md")
	must(t, os.Remove(dest))
	e.beginKind(sqlstore.IntentCreate, "notes/a.md")
	must(t, os.Mkdir(dest, 0o700))
	if tot := e.recover(); tot.Dropped != 1 {
		t.Fatalf("recovery %+v, want the create dropped", tot)
	}
	if got, there := e.rowAt("notes/a.md"); !there || got.ID != a.ID {
		t.Fatalf("a.md's row %+v (there %v); want it left on its path", got, there)
	}
}

// TestADroppedCreateNeedsBothSignals:the file at the destination is the row's own only if
// its (device, inode) and its hash both agree, never on one of them: the row's bytes in
// another inode (a copy, or an editor's save by rename), or other bytes in the row's inode
// (an edit in place, or a freed inode reused), and the row is vacated. The scan then decides
// it by its rules 1 and 2, or tombstones it (ADR-0050's cost).
func TestADroppedCreateNeedsBothSignals(t *testing.T) {
	for _, c := range []struct{ name, content string }{{"the row's bytes, another inode", "base"}, {"other bytes, the row's inode", "edited"}} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.beginKind(sqlstore.IntentCreate, "notes/a.md")
			if c.content == "base" {
				e.write("notes/copy", "base")
				must(t, os.Rename(filepath.Join(e.dir, "notes", "copy"), filepath.Join(e.dir, "notes", "a.md")))
			} else {
				e.write("notes/a.md", c.content) // os.WriteFile truncates: the same inode
			}
			if tot := e.recover(); tot.Dropped != 1 {
				t.Fatalf("recovery %+v, want the create dropped", tot)
			}
			if _, there := e.rowAt("notes/a.md"); there {
				t.Fatal("the drop left a.md's row on notes/a.md on one signal")
			}
		})
	}
}

// TestADroppedCreateKeepsTheRowOfTheFileThere:a create of a note that is there, its row's own
// file by its (device, inode) and its hash (the 409 race, crashed before the drop), is
// dropped by recovery and leaves that row as it is: the note keeps its ID and generation
// (ADR-0050). Vacating it would cost the note a generation (rule 1 matches it back).
func TestADroppedCreateKeepsTheRowOfTheFileThere(t *testing.T) {
	for _, temp := range []string{"", "ne", "new"} {
		t.Run("temp "+temp, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			e.beginKind(sqlstore.IntentCreate, "notes/a.md")
			e.placeTemp(temp, "")
			if tot := e.recover(); tot.Dropped+tot.Kept != 1 {
				t.Fatalf("recovery %+v, want the create dropped", tot)
			}
			if got, _ := e.rowAt("notes/a.md"); !reflect.DeepEqual(got, a) {
				t.Fatalf("the drop changed a.md's row: %+v, was %+v", got, a)
			}
			e.scanPass()
			if got, _ := e.rowAt("notes/a.md"); got.ID != a.ID || got.Generation != a.Generation {
				t.Fatalf("after the scan, a.md's row %+v; want ID %s at generation %d", got, a.ID, a.Generation)
			}
		})
	}
}
