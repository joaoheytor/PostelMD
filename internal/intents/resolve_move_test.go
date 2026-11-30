//go:build linux

package intents

import (
	"os"
	"path/filepath"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// TestResolveAFlaggedMove: a flagged move ends with resolve (ADR-0046), and the scan then
// gives each file the ID that is its own. The flag is recovery's, on a state only an outside
// writer leaves: the move of notes to other/notes was begun, then, before its rename, a shell
// user made other/notes and moved notes' files into it (the source gone, the destination a
// folder of another inode). The database still had a row on other/notes/a.md, a file deleted
// outside PostelMD since the last scan: resolve vacates it, so the scan matches each moved file
// back to its own row by rule 1 (hash, device, inode, mtime), at generation + 1, and never
// takes other/notes/a.md as the change of that stale row.
func TestResolveAFlaggedMove(t *testing.T) {
	files := map[string]string{"other/notes/a.md": "deleted outside"}
	for p, b := range moveFiles {
		files[p] = b
	}
	e := newEnvWith(t, files)
	stale := e.rows()["other/notes/a.md"]
	must(t, os.RemoveAll(filepath.Join(e.dir, "other", "notes")))
	before := e.rows()
	e.moveIntent(moveCases[1])
	for _, d := range []string{"other/notes", "other/notes/sub"} {
		must(t, os.Mkdir(filepath.Join(e.dir, d), 0o700))
	}
	for _, f := range []string{"a.md", "b.md", "sub/c.md"} {
		must(t, os.Rename(filepath.Join(e.dir, "notes", f), filepath.Join(e.dir, "other", "notes", f)))
	}
	must(t, os.RemoveAll(filepath.Join(e.dir, "notes")))
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v; want the move flagged", tot)
	}
	res, err := e.resolve()
	must(t, err)
	if _, open := e.intent(); open || res.Kind != sqlstore.IntentMove || res.TempRemoved || res.TempLeft {
		t.Fatalf("resolution %+v; want the move's intent ended", res)
	}
	e.scanPass()
	after := e.rows()
	for _, f := range []string{"a.md", "b.md", "sub/c.md"} {
		was, now := before["notes/"+f], after["other/notes/"+f]
		if now.ID != was.ID || now.Generation != was.Generation+1 {
			t.Fatalf("other/notes/%s's row %+v; want its own ID %s at generation %d (the stale row was %s)", f, now, was.ID,
				was.Generation+1, stale.ID)
		}
	}
}

// TestResolveAFlaggedMoveLeavesItsSource: resolve leaves the rows under a flagged move's
// source as they are (ADR-0046): the move never changed them, so the scan decides for them as
// if it never began. Here the flag is recovery's on "another inode / absent": an editor saved
// notes/a.md by writing a new file and renaming it over the old one, before the rename. The
// scan then takes notes/a.md's new bytes as its row's change, as for any such save.
func TestResolveAFlaggedMoveLeavesItsSource(t *testing.T) {
	e := newMoveEnv(t)
	a := e.rows()["notes/a.md"]
	e.moveIntent(moveCases[0])
	tmp := filepath.Join(e.dir, "notes", ".a.md.swp")
	must(t, os.WriteFile(tmp, []byte("edited"), 0o600))
	must(t, os.Rename(tmp, filepath.Join(e.dir, "notes", "a.md")))
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v; want the move flagged", tot)
	}
	if c := e.copies(); len(c) != 1 || c["source"] != "edited" {
		t.Fatalf("copies %v; want the source's", c)
	}
	_, err := e.resolve()
	must(t, err)
	e.scanPass()
	if now := e.rows()["notes/a.md"]; now.ID != a.ID || now.Generation != a.Generation+1 || string(now.SHA256) != string(sum("edited")) {
		t.Fatalf("notes/a.md's row %+v; want its ID %s with the edit, at generation %d", now, a.ID, a.Generation+1)
	}
}
