//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// failing is a vault hook that fails the first step of kind on a path under prefix with
// ENOSPC, as a full disk does, and lets the process run on. It is armed (on) after Open's
// probe.
type failing struct {
	kind     fs.OpKind
	prefix   string
	on, done bool
}

func (f *failing) Before(op fs.Op) error {
	if f.on && !f.done && op.Kind == f.kind && len(op.Path) >= len(f.prefix) && op.Path[:len(f.prefix)] == f.prefix {
		f.done = true
		return syscall.ENOSPC
	}
	return nil
}

func (f *failing) After(fs.Op, error) {}

// reopen opens e's vault again with hook f, then arms it.
func (e *env) reopen(f *failing) {
	e.t.Helper()
	_ = e.v.Close()
	var err error
	e.v, err = vault.Open(e.dir, fs.WithHook(f))
	must(e.t, err)
	f.on = true
}

// TestASaveThatFailsBeforeItsRenameEndsItsIntent: a failure the process survives before the
// rename (the temp's fsync, the rename itself) answers its error, removes the temp and drops
// the intent, leaving the note and its row as they were (ADR-0033's drop).
func TestASaveThatFailsBeforeItsRenameEndsItsIntent(t *testing.T) {
	for _, c := range []struct {
		name   string
		kind   fs.OpKind
		prefix string
	}{
		{"the temp's fsync", fs.OpSyncFile, vault.TmpDir + "/"},
		{"the rename", fs.OpRename, vault.TmpDir + "/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			before := e.row()
			e.reopen(&failing{kind: c.kind, prefix: c.prefix})
			s, _ := e.saver()
			if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new")); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("Save = %v, want ENOSPC", err)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.noTemp()
			if r := e.row(); e.read("notes/a.md") != "base" || r.Generation != before.Generation {
				t.Fatalf("a.md %q, row %+v; want both as they were", e.read("notes/a.md"), r)
			}
		})
	}
}

// failComplete fails CompleteSave once, as a database error the process survives.
type failComplete struct {
	SaveStore
	failed bool
}

func (f *failComplete) CompleteSave(ctx context.Context, opID string, st sqlstore.FileStat) error {
	if !f.failed {
		f.failed = true
		return errors.New("injected: the completion failed")
	}
	return f.SaveStore.CompleteSave(ctx, opID, st)
}

// TestASaveLeavesAnUnfinishedSavesNoteAlone: a save that failed after its rename (a failed
// fsync of the note's folder, a failed completion) leaves its intent open, and the note is
// that intent's until the next start: a retry, even with the same bytes, is ErrBusy and
// records nothing, so the next start's recovery rolls the save forward instead of flagging it
// (ADR-0033's Common rules). A flagged intent's note is ErrBusy too.
func TestASaveLeavesAnUnfinishedSavesNoteAlone(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *env, s *Saver)
	}{
		{"the folder's fsync", func(e *env, _ *Saver) { e.reopen(&failing{kind: fs.OpSyncDir, prefix: "notes"}) }},
		{"the completion", func(e *env, s *Saver) { s.db = &failComplete{SaveStore: e.db} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			before := e.row()
			s, _ := e.saver()
			c.setup(e, s)
			s.v = e.v
			if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new")); err == nil {
				t.Fatal("a save whose step after the rename failed answered success")
			}
			if _, open := e.intent(); !open {
				t.Fatal("no intent left for recovery")
			}
			for _, base := range []string{"base", "new"} {
				if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte(base)), []byte("new")); !errors.Is(err, vault.ErrBusy) {
					t.Fatalf("a retry from %s = %v, want ErrBusy", base, err)
				}
			}
			if r := e.row(); r.Generation != before.Generation {
				t.Fatalf("row %+v; the retries recorded something", r)
			}
			if tot := e.recover(); tot.RolledForward != 1 || tot.Flagged != 0 {
				t.Fatalf("recovery %+v, want the save rolled forward", tot)
			}
			if r := e.row(); r.Generation != before.Generation+1 || string(r.SHA256) != string(sum("new")) {
				t.Fatalf("row %+v after recovery", r)
			}
		})
	}

	e := newEnv(t)
	e.saveIntent()
	must(t, e.db.Flag(ctx, opA))
	s, b := e.saver()
	if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new")); !errors.Is(err, vault.ErrBusy) || len(b.got) != 0 {
		t.Fatalf("a save onto a flagged intent's note = %v, %d intents begun; want ErrBusy, none", err, len(b.got))
	}

	// An intent rooted at a folder (a move of notes/) holds every note under it.
	e = newEnv(t)
	r := e.row()
	// Its own op ID, so a save that ignored it would begin and write, not collide with it.
	must(t, e.db.Begin(ctx, "fedcba9876543210fedcba9876543210", sqlstore.MoveIntent{From: "notes", To: "moved", Folder: true, Mechanism: sqlstore.MechanismNoReplace,
		Files: []sqlstore.Affected{{ID: r.ID, Generation: r.Generation, Path: "notes/a.md"}}}, t0))
	s, b = e.saver()
	if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new")); !errors.Is(err, vault.ErrBusy) || len(b.got) != 0 {
		t.Fatalf("a save under a moving folder = %v, %d intents begun; want ErrBusy, none", err, len(b.got))
	}
}

// cancelAt cancels the request's context just before call, as a client that goes away does.
type cancelAt struct {
	SaveStore
	call   string
	cancel context.CancelFunc
}

func (c *cancelAt) CompleteSave(ctx context.Context, opID string, st sqlstore.FileStat) error {
	if c.call == "complete" {
		c.cancel()
	}
	return c.SaveStore.CompleteSave(ctx, opID, st)
}

func (c *cancelAt) Drop(ctx context.Context, opID string) error {
	if c.call == "drop" {
		c.cancel()
	}
	return c.SaveStore.Drop(ctx, opID)
}

// TestASaveOutlivesItsRequest: a client that goes away once the save holds the mutex doesn't
// leave its intent open: the completion, and the drop of a raced save, still commit.
func TestASaveOutlivesItsRequest(t *testing.T) {
	for _, call := range []string{"complete", "drop"} {
		t.Run(call, func(t *testing.T) {
			e := newEnv(t)
			s, _ := e.saver()
			rctx, cancel := context.WithCancel(ctx)
			defer cancel()
			s.db = &cancelAt{SaveStore: e.db, call: call, cancel: cancel}
			if call == "drop" {
				s.afterTemp = func() { e.write("notes/a.md", "other") }
			}
			_, err := s.Save(rctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
			var c *vault.ConflictError
			if call == "complete" && err != nil || call == "drop" && !errors.As(err, &c) {
				t.Fatalf("Save = %v", err)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.noTemp()
		})
	}
}

// TestSaveKeepsTheNotesMode: the temp takes the note's own permission bits before its rename
// (ADR-0003 §5), as the MVP's save does.
func TestSaveKeepsTheNotesMode(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o755, 0o664, 0o600} {
		t.Run(mode.String(), func(t *testing.T) {
			e := newEnv(t)
			p := filepath.Join(e.dir, "notes", "a.md")
			must(t, os.Chmod(p, mode))
			s, _ := e.saver()
			_, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
			must(t, err)
			fi, err := os.Stat(p)
			must(t, err)
			if fi.Mode().Perm() != mode || e.read("notes/a.md") != "new" {
				t.Fatalf("after a save: mode %v, a.md %q; want %v, new", fi.Mode().Perm(), e.read("notes/a.md"), mode)
			}
		})
	}
}

// staleScan answers ApplyScan as if the row changed after it was read.
type staleScan struct{ SaveStore }

func (staleScan) ApplyScan(context.Context, time.Time, [][]sqlstore.Change) ([]bool, error) {
	return []bool{false}, nil
}

// TestSaveOfARowThatChangedWhileRead: an outside change the database won't apply (the row
// moved on meanwhile) is ErrBusy, and the save begins nothing.
func TestSaveOfARowThatChangedWhileRead(t *testing.T) {
	e := newEnv(t)
	e.write("notes/a.md", "other")
	s, _ := e.saver()
	b := &begins{SaveStore: staleScan{e.db}}
	s.db = b
	if _, err := s.Save(ctx, "notes/a.md", vault.RevOf([]byte("other")), []byte("new")); !errors.Is(err, vault.ErrBusy) {
		t.Fatalf("Save = %v, want ErrBusy", err)
	}
	if _, open := e.intent(); open || len(b.got) != 0 || e.read("notes/a.md") != "other" {
		t.Fatal("the save began or wrote something")
	}
}
