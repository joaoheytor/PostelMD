//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

func (f *failComplete) CompleteMove(ctx context.Context, opID string, st map[string]sqlstore.FileStat, now time.Time) error {
	if !f.failed {
		f.failed = true
		return errors.New("injected: the completion failed")
	}
	return f.SaveStore.CompleteMove(ctx, opID, st, now)
}

func (c *cancelAt) CompleteMove(ctx context.Context, opID string, st map[string]sqlstore.FileStat, now time.Time) error {
	if c.call == "complete" {
		c.cancel()
	}
	return c.SaveStore.CompleteMove(ctx, opID, st, now)
}

// TestMoveUnderAnIntent: a move begins its intent (the source, the destination, the source's
// device and inode and kind, and every row under it), renames, and its completion gives every
// row its new path and generation + 1, its ID kept, and ends the intent (ADR-0033's move).
// A moved file's row takes its stat now, since the rename was its only change; the files in a
// moved folder keep theirs, which the rename didn't change.
func TestMoveUnderAnIntent(t *testing.T) {
	for _, c := range moveCases {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			it, err := e.v.ItemAt(c.from)
			must(t, err)
			s, b := e.saver()
			must(t, s.Move(ctx, c.from, c.to))
			if len(b.moved) != 1 {
				t.Fatalf("%d moves begun, want 1", len(b.moved))
			}
			p := b.moved[0]
			var want []string
			for path := range before {
				if c.under(path) {
					want = append(want, path)
				}
			}
			if string(p.From) != c.from || string(p.To) != c.to || p.Folder != c.folder || p.Device != it.Stat.Device ||
				p.Inode != it.Stat.Inode || len(p.Files) != len(want) || p.Mechanism != sqlstore.MechanismNoReplace {
				t.Fatalf("the intent %+v; want %s to %s, the source's identity, %d rows", p, c.from, c.to, len(want))
			}
			for _, f := range p.Files {
				if r := before[string(f.Path)]; r.ID != f.ID || r.Generation != f.Generation {
					t.Fatalf("the intent names %+v; the row is %+v", f, r)
				}
			}
			e.checkMoveOutcome(t, c, before, true, false)
			for path, r := range before {
				if !c.under(path) {
					continue
				}
				got, _ := e.rowAt(c.movedTo(path))
				if wantStat := e.statOf(c.movedTo(path)); got.Stat != wantStat || !c.folder && got.Stat == r.Stat {
					t.Fatalf("%s's stat %+v, was %+v; want its stat now %+v", path, got.Stat, r.Stat, wantStat)
				}
			}
		})
	}
}

// TestAMoveDoesntHideAnOutsideChange: a file changed outside PostelMD since the last scan,
// then moved, keeps its row's stat, so the scan re-hashes it and records the change; had the
// row taken the stat now, the scan would see a row matching its file and keep the old hash.
func TestAMoveDoesntHideAnOutsideChange(t *testing.T) {
	e := newMoveEnv(t)
	before := e.rows()["notes/a.md"]
	e.write("notes/a.md", "changed outside")
	s, _ := e.saver()
	must(t, s.Move(ctx, "notes/a.md", "other/a.md"))
	got, _ := e.rowAt("other/a.md")
	if got.Stat != before.Stat || string(got.SHA256) != string(before.SHA256) {
		t.Fatalf("the moved row %+v; want the row's stat and hash as they were, for the scan to see the change", got)
	}
	e.scanPass()
	got, _ = e.rowAt("other/a.md")
	if got.ID != before.ID || got.Generation != before.Generation+2 || string(got.SHA256) != string(sum("changed outside")) {
		t.Fatalf("after a scan, the row %+v; want the change recorded, ID %s at generation %d", got, before.ID, before.Generation+2)
	}
}

// TestMoveAnswersAsTheVaultDoes: each move vault.Move refuses, Saver.Move refuses with the
// same error, before any intent, and leaves the vault as it was; one it makes, it makes.
func TestMoveAnswersAsTheVaultDoes(t *testing.T) {
	long := strings.Repeat("x", 300)
	cases := []struct{ name, from, to string }{
		{"a file", "notes/a.md", "other/a.md"},
		{"a folder", "notes", "other/notes"},
		{"a rename in its folder", "notes/a.md", "notes/z.md"},
		{"a symlink", "link.md", "other/link.md"},
		{"onto a file", "notes/a.md", "keep.md"},
		{"onto a folder", "keep.md", "other"},
		{"onto itself", "notes/a.md", "notes/a.md"},
		{"onto its own folder", "notes/a.md", "notes"},
		{"into itself", "notes", "notes/sub/notes"},
		{"no source", "notes/none.md", "other/none.md"},
		{"no destination folder", "notes/a.md", "none/a.md"},
		{"a destination folder that is a file", "notes/a.md", "keep.md/a.md"},
		{"through a symlinked folder", "notes/a.md", "linked/a.md"},
		{"a reserved source", ".postelmd-tmp", "other/tmp"},
		{"a reserved destination", "notes/a.md", ".git/a.md"},
		{"a name too long", "notes/a.md", "other/" + long},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mvp := newMoveEnv(t)
			mvp.links()
			want := mvp.v.Move(ctx, c.from, c.to)
			e := newMoveEnv(t)
			e.links()
			s, b := e.saver()
			err := s.Move(ctx, c.from, c.to)
			if (err == nil) != (want == nil) || want != nil && !sameKind(err, want) {
				t.Fatalf("Saver.Move = %v; vault.Move = %v", err, want)
			}
			if err != nil && len(b.moved) != 0 {
				t.Fatalf("a refused move began %d intents", len(b.moved))
			}
			if _, open := e.intent(); open {
				t.Fatal("an intent is left")
			}
			if got, w := tree(t, e.dir), tree(t, mvp.dir); got != w {
				t.Fatalf("the vault:\n%s\nwant, as vault.Move leaves it:\n%s", got, w)
			}
		})
	}
}

func sameKind(err, want error) bool {
	for _, k := range []error{vault.ErrNotFound, vault.ErrExists, vault.ErrIntoItself, vault.ErrNameTooLong} {
		if errors.Is(want, k) {
			return errors.Is(err, k)
		}
	}
	return false
}

// links adds link.md, a symlink to keep.md, and linked, a symlink to other.
func (e *env) links() {
	must(e.t, os.Symlink("keep.md", filepath.Join(e.dir, "link.md")))
	must(e.t, os.Symlink("other", filepath.Join(e.dir, "linked")))
}

// tree lists the vault's entries, but the temp folder's, with each file's content.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var out string
	must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == vault.TmpDir {
			return filepath.SkipDir
		}
		out += rel
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p) //nolint:gosec // G304: the test's own vault
			if err != nil {
				return err
			}
			out += " " + string(b)
		}
		out += "\n"
		return nil
	}))
	return out
}

// TestMoveIsServedUnderAnIntent: the API's vault sends a move through the Saver.
func TestMoveIsServedUnderAnIntent(t *testing.T) {
	e := newMoveEnv(t)
	before := e.rows()
	s, b := e.saver()
	must(t, Saving{Vault: e.v, Saver: s}.Move(ctx, "notes", "other/notes"))
	if len(b.moved) != 1 {
		t.Fatalf("%d moves begun; want the served move under an intent", len(b.moved))
	}
	e.checkMoveOutcome(t, moveCases[1], before, true, false)
}

// TestAMoveOutlivesItsRequest: a client that goes away once the move holds the mutex doesn't
// leave its intent open: the completion, and the drop of a move whose destination appeared
// meanwhile, still commit.
func TestAMoveOutlivesItsRequest(t *testing.T) {
	for _, call := range []string{"complete", "drop"} {
		t.Run(call, func(t *testing.T) {
			e := newMoveEnv(t)
			s, _ := e.saver()
			rctx, cancel := context.WithCancel(ctx)
			defer cancel()
			s.db = &cancelAt{SaveStore: e.db, call: call, cancel: cancel}
			if call == "drop" {
				s.afterTemp = func() { e.write("other/a.md", "other") }
			}
			err := s.Move(rctx, "notes/a.md", "other/a.md")
			if call == "complete" && err != nil || call == "drop" && !errors.Is(err, vault.ErrExists) {
				t.Fatalf("Move = %v", err)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
		})
	}
}
