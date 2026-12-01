//go:build linux

package intents

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// begins records the save, create, move and delete intents a Saver begins.
type begins struct {
	SaveStore
	got     []sqlstore.SaveIntent
	created []sqlstore.CreateIntent
	moved   []sqlstore.MoveIntent
	deleted []sqlstore.DeleteIntent
	// restored is every restore begun, its record compare-and-set or not.
	restored []sqlstore.RestoreIntent
}

func (b *begins) BeginRestore(ctx context.Context, opID string, p sqlstore.RestoreIntent, now time.Time) error {
	b.restored = append(b.restored, p)
	return b.SaveStore.BeginRestore(ctx, opID, p, now)
}

func (b *begins) BeginDelete(ctx context.Context, opID string, p sqlstore.DeleteIntent, item sqlstore.NewTrashItem, now time.Time) error {
	b.deleted = append(b.deleted, p)
	return b.SaveStore.BeginDelete(ctx, opID, p, item, now)
}

func (b *begins) Begin(ctx context.Context, opID string, p sqlstore.Payload, now time.Time) error {
	switch p := p.(type) {
	case sqlstore.SaveIntent:
		b.got = append(b.got, p)
	case sqlstore.CreateIntent:
		b.created = append(b.created, p)
	case sqlstore.MoveIntent:
		b.moved = append(b.moved, p)
	}
	return b.SaveStore.Begin(ctx, opID, p, now)
}

// saver is a Saver of e's vault whose op ID is opA, watched by a begins.
func (e *env) saver() (*Saver, *begins) {
	b := &begins{SaveStore: e.db}
	s := NewSaver(b, e.v)
	s.newOpID = func() (string, error) { return opA, nil }
	return s, b
}

func sum(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

// diskStat is notes/a.md's stat now, as the database records it.
func (e *env) diskStat() sqlstore.FileStat {
	var st syscall.Stat_t
	must(e.t, syscall.Stat(filepath.Join(e.dir, "notes", "a.md"), &st))
	return sqlstore.FileStat{Size: st.Size, Device: st.Dev, Inode: st.Ino, MtimeNS: st.Mtim.Nano(), CtimeNS: st.Ctim.Nano()}
}

// noTemp fails if the temp folder holds anything but its marker.
func (e *env) noTemp() {
	e.t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.dir, vault.TmpDir))
	must(e.t, err)
	for _, d := range entries {
		if d.Name() != ".created-by-postelmd" {
			e.t.Fatalf("the temp folder holds %s", d.Name())
		}
	}
}

// TestSaveUnderAnIntent: a save begins its intent from the row and the note as read, then
// writes, and its completion records generation + 1, the new hash and the note's stat, and
// ends the intent (ADR-0033's save).
func TestSaveUnderAnIntent(t *testing.T) {
	e := newEnv(t)
	before := e.row()
	s, b := e.saver()
	rev, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
	must(t, err)
	if rev != vault.RevOf([]byte("new")) || e.read("notes/a.md") != "new" {
		t.Fatalf("Save = %s; a.md holds %q", rev, e.read("notes/a.md"))
	}
	if len(b.got) != 1 || b.got[0].FileID != before.ID || b.got[0].BaseGeneration != before.Generation ||
		string(b.got[0].BaseSHA256) != string(sum("base")) || string(b.got[0].NewSHA256) != string(sum("new")) ||
		b.got[0].Stat != before.Stat || string(b.got[0].Path) != "notes/a.md" {
		t.Fatalf("intents begun %+v; want one from a.md's row %+v", b.got, before)
	}
	got := e.row()
	if got.Generation != before.Generation+1 || string(got.SHA256) != string(sum("new")) || got.Stat != e.diskStat() {
		t.Fatalf("row %+v; want generation %d, the new hash and a.md's stat", got, before.Generation+1)
	}
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	e.noTemp()
}

// TestSaveRecordsAnOutsideChangeFirst: bytes that differ from the row's hash are recorded as
// an outside change (generation + 1) before the intent, so the intent's base is the note as
// read; a conflict records it too, and answers the note as it is.
func TestSaveRecordsAnOutsideChangeFirst(t *testing.T) {
	e := newEnv(t)
	before := e.row()
	e.write("notes/a.md", "other")
	s, b := e.saver()
	_, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
	var c *vault.ConflictError
	if !errors.As(err, &c) || string(c.Current) != "other" || c.Rev != vault.RevOf([]byte("other")) {
		t.Fatalf("a save from a stale base = %v, want a conflict with the note as it is", err)
	}
	if r := e.row(); r.Generation != before.Generation+1 || string(r.SHA256) != string(sum("other")) || len(b.got) != 0 {
		t.Fatalf("row %+v, intents %d; want the outside change recorded and no intent", r, len(b.got))
	}
	_, err = s.Save(ctx, "notes/a.md", vault.RevOf([]byte("other")), []byte("new"))
	must(t, err)
	if len(b.got) != 1 || b.got[0].BaseGeneration != before.Generation+1 || string(b.got[0].BaseSHA256) != string(sum("other")) {
		t.Fatalf("the intent %+v; want its base the outside change", b.got)
	}
	if r := e.row(); r.Generation != before.Generation+2 || e.read("notes/a.md") != "new" {
		t.Fatalf("row %+v after the save", r)
	}
}

// TestSaveWithNothingToWrite: equal bytes answer their revision whatever the base, a missing
// note is ErrNotFound, and a path with no row yet is ErrBusy (503 with Retry-After; the save
// never invents an ID). None begins an intent or writes.
func TestSaveWithNothingToWrite(t *testing.T) {
	e := newEnv(t)
	before := e.row()
	e.write("notes/b.md", "untracked")
	s, b := e.saver()
	if rev, err := s.Save(ctx, "notes/a.md", "stale", []byte("base")); err != nil || rev != vault.RevOf([]byte("base")) {
		t.Fatalf("saving equal bytes = %s, %v", rev, err)
	}
	if _, err := s.Save(ctx, "notes/gone.md", "stale", []byte("x")); !errors.Is(err, vault.ErrNotFound) {
		t.Fatalf("saving a missing note = %v, want ErrNotFound", err)
	}
	if _, err := s.Save(ctx, "notes/b.md", vault.RevOf([]byte("untracked")), []byte("x")); !errors.Is(err, vault.ErrBusy) {
		t.Fatalf("saving a path with no row = %v, want ErrBusy", err)
	}
	if len(b.got) != 0 || e.read("notes/b.md") != "untracked" || e.row().Generation != before.Generation {
		t.Fatalf("intents %+v; nothing should be written", b.got)
	}
	e.noTemp()
}

// TestSaveMeetsAnOutsideChangeAfterItsTemp: the re-stat sees the note changed after the
// check (ADR-0033's save step 4). The save removes its temp, drops the intent, records the
// outside change, and answers 412 with the note as it is now; the client keeps its draft, so
// nothing is copied into recovery/.
func TestSaveMeetsAnOutsideChangeAfterItsTemp(t *testing.T) {
	e := newEnv(t)
	before := e.row()
	s, _ := e.saver()
	s.afterTemp = func() { e.write("notes/a.md", "other") }
	_, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
	var c *vault.ConflictError
	if !errors.As(err, &c) || string(c.Current) != "other" {
		t.Fatalf("Save = %v, want a conflict with the note as it is", err)
	}
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	if cp := e.copies(); len(cp) != 0 {
		t.Fatalf("copies %v, want none", cp)
	}
	if r := e.row(); r.Generation != before.Generation+1 || string(r.SHA256) != string(sum("other")) {
		t.Fatalf("row %+v; want the outside change recorded", r)
	}
	e.noTemp()

	e.write("notes/a.md", "base") // gone at the re-stat: 404
	s.afterTemp = func() { must(t, os.Remove(filepath.Join(e.dir, "notes", "a.md"))) }
	s.newOpID = func() (string, error) { return "fedcba9876543210fedcba9876543210", nil }
	if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new")); !errors.Is(err, vault.ErrNotFound) {
		t.Fatalf("Save over a note deleted meanwhile = %v, want ErrNotFound", err)
	}
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	e.noTemp()
}
