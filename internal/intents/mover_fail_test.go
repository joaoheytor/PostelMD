//go:build linux

package intents

import (
	"errors"
	"log/slog"
	"syscall"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/ids"
	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

const opB = "fedcba9876543210fedcba9876543210"

// TestAMoveThatFailsBeforeItsRenameEndsItsIntent: a failure the process survives at the
// rename answers its error and drops the intent, leaving the item and its rows as they were
// (ADR-0033's drop).
func TestAMoveThatFailsBeforeItsRenameEndsItsIntent(t *testing.T) {
	for _, c := range moveCases {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.reopen(&failing{kind: fs.OpRenameNoReplace, prefix: c.from})
			s, b := e.saver()
			if err := s.Move(ctx, c.from, c.to); !errors.Is(err, syscall.ENOSPC) || len(b.moved) != 1 {
				t.Fatalf("Move = %v, %d begun; want ENOSPC after its intent", err, len(b.moved))
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.checkRowsUnmoved(t, before)
			if !e.exists(c.from) || e.exists(c.to) {
				t.Fatal("the item moved")
			}
		})
	}
}

// TestAMoveLeavesItsPathsAlone: a move of a folder that failed after its rename (a failed
// fsync, a failed completion) leaves its intent open, and every path under its source and its
// destination is that intent's until the next start (ADR-0033's Common rules): the read hook
// and the scan give a moved note no ID and leave the rows under the source alone; a save or a
// create of a note under either is ErrBusy; so is a move of a folder above either, or onto a
// path under either. The next start's recovery rolls the move forward. A flagged move's paths
// are ErrBusy too, and a move of a folder holding a note an intent names.
func TestAMoveLeavesItsPathsAlone(t *testing.T) {
	c := moveCases[1] // notes to other/notes
	for _, f := range []struct {
		name  string
		setup func(e *env, s *Saver)
	}{
		{"the folder's fsync", func(e *env, _ *Saver) { e.reopen(&failing{kind: fs.OpSyncDir, prefix: "other"}) }},
		{"the completion", func(_ *env, s *Saver) { s.db = &failComplete{SaveStore: s.db} }},
	} {
		t.Run(f.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			s, b := e.saver()
			f.setup(e, s)
			s.v = e.v
			if err := s.Move(ctx, c.from, c.to); err == nil {
				t.Fatal("a move whose step after the rename failed answered success")
			}
			if _, open := e.intent(); !open || !e.exists("other/notes/a.md") {
				t.Fatal("no intent, or no moved folder, left for recovery")
			}
			scan := ids.New(e.db, e.v, slog.New(slog.DiscardHandler))
			if wait, err := scan.Seen(ctx, "other/notes/sub/c.md"); err != nil || wait != 0 {
				t.Fatalf("the read hook = %v, %v", wait, err)
			}
			_, err := scan.Pass(ctx)
			must(t, err)
			e.checkRowsUnmoved(t, before)
			e.checkClaimed(t, s)
			if len(b.moved) != 1 || len(b.got) != 0 || len(b.created) != 0 {
				t.Fatalf("%d moves, %d saves, %d creates begun; want the first move only", len(b.moved), len(b.got), len(b.created))
			}
			if tot := e.recover(); tot.RolledForward != 1 || tot.Flagged != 0 {
				t.Fatalf("recovery %+v, want the move rolled forward", tot)
			}
			e.checkMoveOutcome(t, c, before, true, false)
		})
	}

	t.Run("flagged", func(t *testing.T) {
		e := newMoveEnv(t)
		e.moveIntent(c)
		must(t, e.db.Flag(ctx, opA))
		s, _ := e.saver()
		e.checkClaimed(t, s)
	})

	t.Run("a note under the source", func(t *testing.T) {
		e := newMoveEnv(t)
		r := e.rows()["notes/a.md"]
		must(t, e.db.Begin(ctx, opA, sqlstore.SaveIntent{FileID: r.ID, Path: "notes/a.md", BaseGeneration: r.Generation,
			BaseSHA256: r.SHA256, NewSHA256: sum("new"), Stat: r.Stat}, t0))
		s, b := e.saver()
		s.newOpID = func() (string, error) { return opB, nil }
		for _, to := range []string{"other/notes", "archive"} {
			if err := s.Move(ctx, "notes", to); !errors.Is(err, vault.ErrBusy) || len(b.moved) != 0 {
				t.Fatalf("a move of the folder holding a saved note = %v; want ErrBusy, no intent", err)
			}
		}
		if err := s.Move(ctx, "keep.md", "notes/a.md.bak"); err != nil {
			t.Fatalf("a move beside the saved note = %v; a sibling isn't the intent's", err)
		}
	})
}

// checkClaimed checks that every operation on a path under notes or other/notes, or above
// one, is ErrBusy and begins nothing.
func (e *env) checkClaimed(t *testing.T, s *Saver) {
	t.Helper()
	busy := map[string]error{
		"a save under the destination": func() error {
			_, err := s.Save(ctx, "other/notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
			return err
		}(),
		"a create under the destination": func() error { _, err := s.Create(ctx, "other/notes/new.md", []byte("x")); return err }(),
		"a create under the source":      func() error { _, err := s.Create(ctx, "notes/new.md", []byte("x")); return err }(),
		"a move of a folder above it":    s.Move(ctx, "other", "else"),
		"a move under the source":        s.Move(ctx, "keep.md", "notes/k.md"),
		"a move under the destination":   s.Move(ctx, "keep.md", "other/notes/k.md"),
	}
	for name, err := range busy {
		if !errors.Is(err, vault.ErrBusy) {
			t.Errorf("%s = %v, want ErrBusy", name, err)
		}
	}
}
