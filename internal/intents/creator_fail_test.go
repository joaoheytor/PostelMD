//go:build linux

package intents

import (
	"context"
	"errors"
	"log/slog"
	"syscall"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/ids"
	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

func (f *failComplete) CompleteCreate(ctx context.Context, opID string, st sqlstore.FileStat, now time.Time) (string, error) {
	if !f.failed {
		f.failed = true
		return "", errors.New("injected: the completion failed")
	}
	return f.SaveStore.CompleteCreate(ctx, opID, st, now)
}

func (c *cancelAt) CompleteCreate(ctx context.Context, opID string, st sqlstore.FileStat, now time.Time) (string, error) {
	if c.call == "complete" {
		c.cancel()
	}
	return c.SaveStore.CompleteCreate(ctx, opID, st, now)
}

func (c *cancelAt) DropCreate(ctx context.Context, opID string, now time.Time) error {
	if c.call == "drop" {
		c.cancel()
	}
	return c.SaveStore.DropCreate(ctx, opID, now)
}

// TestACreateThatFailsBeforeItsRenameEndsItsIntent:a failure the process survives before
// the rename (the temp's fsync, the no-clobber rename itself) answers its error, removes the
// temp and drops the intent: no b.md and no row (ADR-0033's drop).
func TestACreateThatFailsBeforeItsRenameEndsItsIntent(t *testing.T) {
	for _, c := range []struct {
		name string
		kind fs.OpKind
	}{
		{"the temp's fsync", fs.OpSyncFile},
		{"the rename", fs.OpRenameNoReplace},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.reopen(&failing{kind: c.kind, prefix: vault.TmpDir + "/"})
			s, _ := e.saver()
			if _, err := s.Create(ctx, "notes/b.md", []byte("new")); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("Create = %v, want ENOSPC", err)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.noTemp()
			if _, row := e.rowAt("notes/b.md"); row || e.exists("notes/b.md") {
				t.Fatalf("b.md there %v, its row %v; want neither", e.exists("notes/b.md"), row)
			}
		})
	}
}

// TestACreateLeavesItsUnfinishedNoteAlone: a create that failed after its rename (a failed
// fsync of the folder, a failed completion) leaves its intent open, and b.md, which has no
// row yet, is that intent's until the next start: the read hook and the scan give it no ID, a
// second create and a save of it are ErrBusy, and the next start's recovery rolls the create
// forward to exactly one row, at generation 1 (ADR-0033's Common rules).
func TestACreateLeavesItsUnfinishedNoteAlone(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(e *env, s *Saver)
	}{
		{"the folder's fsync", func(e *env, _ *Saver) { e.reopen(&failing{kind: fs.OpSyncDir, prefix: "notes"}) }},
		{"the completion", func(_ *env, s *Saver) { s.db = &failComplete{SaveStore: s.db} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			s, b := e.saver()
			c.setup(e, s)
			s.v = e.v
			if _, err := s.Create(ctx, "notes/b.md", []byte("new")); err == nil {
				t.Fatal("a create whose step after the rename failed answered success")
			}
			if _, open := e.intent(); !open || e.read("notes/b.md") != "new" {
				t.Fatal("no intent, or no b.md, left for recovery")
			}
			scan := ids.New(e.db, e.v, slog.New(slog.DiscardHandler))
			if wait, err := scan.Seen(ctx, "notes/b.md"); err != nil || wait != 0 {
				t.Fatalf("the read hook = %v, %v", wait, err)
			}
			_, err := scan.Pass(ctx)
			must(t, err)
			if _, row := e.rowAt("notes/b.md"); row {
				t.Fatal("the read hook or the scan gave the intent's b.md an ID")
			}
			if _, err := s.Create(ctx, "notes/b.md", []byte("new")); !errors.Is(err, vault.ErrBusy) {
				t.Fatalf("a second create = %v, want ErrBusy", err)
			}
			if _, err := s.Save(ctx, "notes/b.md", vault.RevOf([]byte("new")), []byte("newer")); !errors.Is(err, vault.ErrBusy) {
				t.Fatalf("a save of it = %v, want ErrBusy", err)
			}
			if len(b.created) != 1 || len(b.got) != 0 {
				t.Fatalf("%d creates and %d saves begun; want the first create only", len(b.created), len(b.got))
			}
			if tot := e.recover(); tot.RolledForward != 1 || tot.Flagged != 0 {
				t.Fatalf("recovery %+v, want the create rolled forward", tot)
			}
			e.checkCreatedRow(t)
			if all, err := e.db.Files(ctx); err != nil || len(all) != 2 {
				t.Fatalf("%d rows, %v; want a.md's and b.md's", len(all), err)
			}
		})
	}

	// A create under a flagged intent's path is ErrBusy too, and begins nothing.
	e := newEnv(t)
	e.createIntent()
	must(t, e.db.Flag(ctx, opA))
	s, b := e.saver()
	if _, err := s.Create(ctx, "notes/b.md", []byte("new")); !errors.Is(err, vault.ErrBusy) || len(b.created) != 0 {
		t.Fatalf("a create onto a flagged intent's path = %v, %d begun; want ErrBusy, none", err, len(b.created))
	}
}

// TestACreateOutlivesItsRequest: a client that goes away once the create holds the mutex
// doesn't leave its intent open: the completion, and the drop of a create whose destination
// appeared meanwhile, still commit.
func TestACreateOutlivesItsRequest(t *testing.T) {
	for _, call := range []string{"complete", "drop"} {
		t.Run(call, func(t *testing.T) {
			e := newEnv(t)
			s, _ := e.saver()
			rctx, cancel := context.WithCancel(ctx)
			defer cancel()
			s.db = &cancelAt{SaveStore: e.db, call: call, cancel: cancel}
			if call == "drop" {
				s.afterTemp = func() { e.write("notes/b.md", "other") }
			}
			_, err := s.Create(rctx, "notes/b.md", []byte("new"))
			if call == "complete" && err != nil || call == "drop" && !errors.Is(err, vault.ErrExists) {
				t.Fatalf("Create = %v", err)
			}
			if _, open := e.intent(); open {
				t.Fatal("the intent is still there")
			}
			e.noTemp()
		})
	}
}
