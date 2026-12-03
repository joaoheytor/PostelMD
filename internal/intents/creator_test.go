//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// rowAt returns the row on vault path p, or ok false.
func (e *env) rowAt(p string) (sqlstore.File, bool) {
	e.t.Helper()
	all, err := e.db.Files(ctx)
	must(e.t, err)
	for _, f := range all {
		if f.Path == p {
			return f, true
		}
	}
	return sqlstore.File{}, false
}

// createIntent begins a create of notes/b.md holding "new", as the create does before its
// temp (ADR-0033's create).
func (e *env) createIntent() {
	e.t.Helper()
	must(e.t, e.db.Begin(ctx, opA, sqlstore.CreateIntent{Path: "notes/b.md", NewSHA256: sum("new")}, t0))
}

// statOf is vault path p's stat now, as the database records it.
func (e *env) statOf(p string) sqlstore.FileStat {
	var st syscall.Stat_t
	must(e.t, syscall.Stat(filepath.Join(e.dir, p), &st))
	return sqlstore.FileStat{Size: st.Size, Device: st.Dev, Inode: st.Ino, MtimeNS: st.Mtim.Nano(), CtimeNS: st.Ctim.Nano()}
}

// checkCreatedRow fails unless notes/b.md's row is a new ID at generation 1 with the new
// hash and the file's stat now.
func (e *env) checkCreatedRow(t *testing.T) sqlstore.File {
	t.Helper()
	r, ok := e.rowAt("notes/b.md")
	if !ok || r.Generation != 1 || string(r.SHA256) != string(sum("new")) || r.Stat != e.statOf("notes/b.md") || r.Suspect ||
		!sqlstore.ValidID(r.ID) {
		t.Fatalf("b.md's row %+v (there %v); want a new ID at generation 1, the new hash and b.md's stat", r, ok)
	}
	return r
}

// TestCreateUnderAnIntent: a create begins its intent (the destination and the new hash),
// writes, and its completion gives the file a new ID at generation 1 and ends the intent
// (ADR-0033's create). The note gets the MVP's mode, 0600.
func TestCreateUnderAnIntent(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	s, b := e.saver()
	rev, err := s.Create(ctx, "notes/b.md", []byte("new"))
	must(t, err)
	if rev != vault.RevOf([]byte("new")) || e.read("notes/b.md") != "new" {
		t.Fatalf("Create = %s; b.md holds %q", rev, e.read("notes/b.md"))
	}
	if len(b.created) != 1 || string(b.created[0].Path) != "notes/b.md" || string(b.created[0].NewSHA256) != string(sum("new")) {
		t.Fatalf("create intents begun %+v; want one for b.md", b.created)
	}
	r := e.checkCreatedRow(t)
	if r.ID == a.ID {
		t.Fatal("the create took a.md's ID")
	}
	if got, _ := e.rowAt("notes/a.md"); !reflect.DeepEqual(got, a) {
		t.Fatalf("a.md's row %+v changed; want %+v", got, a)
	}
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	e.noTemp()
	fi, err := os.Stat(filepath.Join(e.dir, "notes", "b.md"))
	must(t, err)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("b.md's mode %v, want 0600", fi.Mode().Perm())
	}
}

// TestCreateAnswersAsTheVaultDoes: a create keeps vault.Create's answers. A missing folder is
// ErrNotFound after the no-clobber rename failed: the temp removed and the intent dropped.
// Something already at the path is ErrExists before any intent (ADR-0050), and a reserved
// path, a name too long or content too large begins no intent at all.
func TestCreateAnswersAsTheVaultDoes(t *testing.T) {
	for _, c := range []struct {
		name, path, content string
		want                error
		begins              bool
	}{
		{"a note already there", "notes/a.md", "new", vault.ErrExists, false},
		{"a folder already there", "notes", "new", vault.ErrExists, false},
		{"no such folder", "nowhere/b.md", "new", vault.ErrNotFound, true},
		{"a reserved path", vault.TmpDir + "/b.md", "new", vault.ErrNotFound, false},
		{"a name too long", "notes/" + strings.Repeat("n", vault.MaxNameBytes+1), "new", vault.ErrNameTooLong, false},
		{"too large", "notes/b.md", strings.Repeat("x", vault.MaxNoteSize+1), vault.ErrTooLarge, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			s, b := e.saver()
			if _, err := s.Create(ctx, c.path, []byte(c.content)); !errors.Is(err, c.want) {
				t.Fatalf("Create = %v, want %v", err, c.want)
			}
			if c.begins != (len(b.created) == 1) {
				t.Fatalf("%d intents begun; want one: %v", len(b.created), c.begins)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.noTemp()
			if e.read("notes/a.md") != "base" || !reflect.DeepEqual(e.row(), a) {
				t.Fatal("a.md or its row changed")
			}
		})
	}
}

// TestCreateGivesTheNewFileThePathsRow: a row still on the destination, whose file went
// outside PostelMD since the last scan, is vacated by the completion, never tombstoned: it
// keeps its ID, suspect, for the scan to decide (ADR-0033, "Giving a path a row").
func TestCreateGivesTheNewFileThePathsRow(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	must(t, os.Remove(filepath.Join(e.dir, "notes", "a.md")))
	s, _ := e.saver()
	_, err := s.Create(ctx, "notes/a.md", []byte("new"))
	must(t, err)
	all, err := e.db.Files(ctx)
	must(t, err)
	var gone, now sqlstore.File
	for _, f := range all {
		if f.ID == a.ID {
			gone = f
		} else if f.Path == "notes/a.md" {
			now = f
		}
	}
	if len(all) != 2 || !gone.Suspect || gone.Path == "notes/a.md" || now.Generation != 1 || string(now.SHA256) != string(sum("new")) {
		t.Fatalf("rows %+v; want a.md's old row vacated and suspect, and a new one at generation 1", all)
	}
}

// TestCreateIsServedUnderAnIntent: Saving's Create is the Saver's.
func TestCreateIsServedUnderAnIntent(t *testing.T) {
	e := newEnv(t)
	s, b := e.saver()
	_, err := Saving{Vault: e.v, Saver: s}.Create(context.Background(), "notes/b.md", []byte("new"))
	must(t, err)
	if len(b.created) != 1 {
		t.Fatal("Saving's Create began no intent")
	}
	e.checkCreatedRow(t)
}
