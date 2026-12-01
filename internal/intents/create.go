//go:build linux

package intents

import (
	"bytes"
	"context"
	"errors"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// recoverCreate is ADR-0033's create table: the destination D and the temp P, each judged
// on its hash and inode, never on one signal alone.
func (r Recovery) recoverCreate(ctx context.Context, in sqlstore.Intent, p sqlstore.CreateIntent, t *Totals) error {
	path := string(p.Path)
	D, err := r.Vault.Judge(ctx, path)
	if errors.Is(err, vault.ErrNotFound) { // a reserved or invalid path: the store never writes one
		return r.flag(ctx, in, "the intent names a path no create writes", t, "", true)
	}
	if err != nil {
		return err
	}
	P, err := r.Vault.JudgeTemp(ctx, in.OpID)
	if errors.Is(err, vault.ErrNotFound) {
		return r.flag(ctx, in, "the op ID isn't a temp's name", t, "", false)
	}
	if err != nil {
		return err
	}
	isNew := func(j vault.Judged) bool { return j.Regular && bytes.Equal(j.SHA256[:], p.NewSHA256) }
	sameInode := sameFile(D, P)
	switch {
	case P.Present && !P.Regular:
		return r.flag(ctx, in, "the temp isn't a regular file", t, path, false)
	case sameInode && isNew(D):
		// A power loss kept the temp's name for the created file: unlink it, then as applied.
		if err := r.Vault.RemoveTemp(in.OpID); err != nil {
			return err
		}
		return r.forwardCreate(ctx, in, path, t)
	case sameInode:
		return r.flag(ctx, in, "the temp is the created file, with other bytes", t, path, true)
	case !D.Present:
		return r.drop(ctx, in.OpID, t) // the rename never ran: the destination was never at risk
	case isNew(D) && !P.Present:
		return r.forwardCreate(ctx, in, path, t)
	case isNew(D):
		return r.dropEnding(in.OpID, t, r.createEnding(ctx, in.OpID, D)) // another writer created it with the same bytes
	case isNew(P):
		return r.dropKeeping(in, t, r.createEnding(ctx, in.OpID, D)) // the 409 race, with the content complete in the temp
	default:
		return r.dropEnding(in.OpID, t, r.createEnding(ctx, in.OpID, D)) // the 409 race; the client still has its draft
	}
}

// createEnding ends a create dropped with its destination D present. D a regular file:
// DropCreate, which vacates a row left on D whose file went, so the scan gives D's file its
// own ID, not that row's (ADR-0050). D a folder or a symlink: Drop; a row on D has no file
// there, and the scan decides it as any missing row's.
func (r Recovery) createEnding(ctx context.Context, opID string, D vault.Judged) func() error {
	if !D.Regular {
		return r.ending(ctx, opID)
	}
	return func() error { return r.DB.DropCreate(ctx, opID, D.SHA256[:], fileStat(D.Stat), time.Now()) }
}

// forwardCreate rolls a create forward: the rename made durable (the destination's folder,
// then the temp folder), then the completion with the file's stat now, which gives it a new
// ID. A completion whose rows aren't as it expects (ErrIntentStale) is flagged instead.
func (r Recovery) forwardCreate(ctx context.Context, in sqlstore.Intent, path string, t *Totals) error {
	if err := r.Vault.SyncSaved(path); err != nil {
		return err
	}
	st, ok, err := r.Vault.StatPath(path)
	if err != nil {
		return err
	}
	if !ok {
		return r.flag(ctx, in, "the created file went while it was rolled forward", t, "", false)
	}
	_, err = r.DB.CompleteCreate(ctx, in.OpID, fileStat(st), time.Now())
	if errors.Is(err, sqlstore.ErrIntentStale) {
		return r.flag(ctx, in, "the created file's path isn't as the intent expects", t, path, false)
	}
	if err != nil {
		return err
	}
	t.RolledForward++
	return nil
}
