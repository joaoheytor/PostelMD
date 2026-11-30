//go:build linux

package intents

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/ids"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// moveFiles is a move test's vault: notes, a folder of several files, one in a subfolder, two
// of them identical (the hash alone couldn't tell their IDs apart: each must reach its own
// path); other, a folder to move into; keep.md, which no move touches.
var moveFiles = map[string]string{"notes/a.md": "base", "notes/b.md": "bee", "notes/sub/c.md": "bee",
	"other/o.md": "oh", "keep.md": "keep"}

// moveCase is a move the tests run: a file into another folder, or a folder with its files.
type moveCase struct {
	name, from, to string
	folder         bool
}

var moveCases = []moveCase{
	{"file", "notes/a.md", "other/a.md", false},
	{"folder", "notes", "other/notes", true},
}

func newMoveEnv(t *testing.T) *env { t.Helper(); return newEnvWith(t, moveFiles) }

// rows returns every row by path.
func (e *env) rows() map[string]sqlstore.File {
	e.t.Helper()
	all, err := e.db.Files(ctx)
	must(e.t, err)
	out := map[string]sqlstore.File{}
	for _, f := range all {
		out[f.Path] = f
	}
	return out
}

// scanPass runs one full pass of the scan on e.
func (e *env) scanPass() {
	e.t.Helper()
	_, err := ids.New(e.db, e.v, slog.New(slog.DiscardHandler)).Pass(ctx)
	must(e.t, err)
}

// moveIntent begins c's intent as Saver.Move does before its rename: the rows under the
// source and the source's identity.
func (e *env) moveIntent(c moveCase) sqlstore.MoveIntent {
	e.t.Helper()
	it, err := e.v.ItemAt(c.from)
	must(e.t, err)
	under, err := e.db.FilesUnder(ctx, c.from)
	must(e.t, err)
	p := sqlstore.MoveIntent{From: sqlstore.BytePath(c.from), To: sqlstore.BytePath(c.to), Folder: c.folder,
		Device: it.Stat.Device, Inode: it.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}
	for _, f := range under {
		p.Files = append(p.Files, sqlstore.Affected{ID: f.ID, Generation: f.Generation, Path: sqlstore.BytePath(f.Path)})
	}
	must(e.t, e.db.Begin(ctx, opA, p, t0))
	return p
}

// movedTo is p, which is c.from or under it, under c.to.
func (c moveCase) movedTo(p string) string { return c.to + strings.TrimPrefix(p, c.from) }

func (c moveCase) under(p string) bool { return sqlstore.Under(p, c.from) }

// checkMoveOutcome checks what a start left of c's move on e: no intent, and either the move
// applied (the item at c.to, every row that was under c.from under c.to with its ID and
// generation + 1) or not (the item at c.from, nothing at c.to, every row as in before). A
// move that answered success must have applied. Rows elsewhere never change. again allows
// another item at c.from, with no row, once the move applied: an outside writer's, or the
// second copy of a moved folder that a power loss modelled by faultfs can leave (a folder
// can't have two names on disk; see loseInPlace).
func (e *env) checkMoveOutcome(t *testing.T, c moveCase, before map[string]sqlstore.File, answered, again bool) {
	t.Helper()
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	moved := e.exists(c.to)
	if answered && !moved {
		t.Fatal("a move that answered success isn't at its destination")
	}
	if !moved && !e.exists(c.from) || moved && e.exists(c.from) && !again {
		t.Fatalf("source there %v, destination there %v; want the item at exactly one", e.exists(c.from), moved)
	}
	after := e.rows()
	if len(after) != len(before) {
		t.Fatalf("%d rows, want %d", len(after), len(before))
	}
	for p, b := range before {
		want, gen := p, b.Generation
		if moved && c.under(p) {
			want, gen = c.movedTo(p), gen+1
		}
		if a, ok := after[want]; !ok || a.ID != b.ID || a.Generation != gen || a.Suspect {
			t.Fatalf("%s's row: %+v (there %v); want ID %s at %s, generation %d", p, a, ok, b.ID, want, gen)
		}
		if b := e.read(want); b != moveFiles[p] {
			t.Fatalf("%s holds %q, want %q", want, b, moveFiles[p])
		}
	}
}

// loseInPlace turns e.dir, as the process kill left it, into what a power loss at that point
// keeps of c's move (disk.AfterPowerLoss), keeping every inode: Materialize writes every file
// anew, which a move's recovery, judging the inode the intent recorded, would take for
// another item. The item may be at the source, the destination, or both: a file kept under
// two names is a hard link, as on disk; a folder can't have two names, so it gets a second
// folder at the source whose files are links to the destination's, as Materialize writes
// it (a folder of another inode). It reports whether it left the item in both places.
func (e *env) loseInPlace(t *testing.T, disk *faultfs.Disk, c moveCase) (both bool) {
	t.Helper()
	pl := disk.AfterPowerLoss()
	key := func(p string) string {
		if c.folder {
			return p + "/"
		}
		return p
	}
	_, keepS := pl[key(c.from)]
	_, keepD := pl[key(c.to)]
	S, D := filepath.Join(e.dir, c.from), filepath.Join(e.dir, c.to)
	onS, onD := e.exists(c.from), e.exists(c.to)
	switch {
	case keepS == onS && keepD == onD:
	case keepS && keepD && !onS && onD && !c.folder:
		must(t, os.Link(D, S))
	case keepS && keepD && !onS && onD:
		must(t, linkTree(D, S))
	case keepS && !keepD && !onS && onD:
		must(t, os.Rename(D, S))
	default:
		t.Fatalf("a power loss keeps source %v, destination %v, the process left %v, %v", keepS, keepD, onS, onD)
	}
	return keepS && keepD
}

// linkTree makes a folder at dst holding a hard link to every file under src.
func linkTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.Mkdir(filepath.Join(dst, rel), 0o700)
		}
		if !d.Type().IsRegular() {
			return errors.New("not a file")
		}
		return os.Link(p, filepath.Join(dst, rel)) //nolint:gosec // G122: the test's own vault, no other writer
	})
}
