//go:build linux

package intents

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Create writes a new note at p holding content (If-None-Match: *), as vault.Create does (the
// same answers: ErrExists if anything is there, ErrNotFound if its folder isn't, or for a
// reserved path, ErrNameTooLong, ErrTooLarge), under an intent and the vault mutex from the
// intent to the completion (ADR-0033's create): the temp, the no-clobber rename onto p, the
// syncs, then one transaction that gives the file a new ID at generation 1 (vacating a row
// still on p, whose file went since the last scan) and ends the intent. A path it can't make,
// or one with anything at it already (ErrExists), begins no intent. A failure before the
// rename ends the intent here; one after it leaves the intent open for the next start's
// recovery, which rolls the create forward, and until then the note is the intent's: a create
// or save of it is ErrBusy (claimed). Once the mutex is held the create no longer follows
// ctx, as for Save.
func (s *Saver) Create(ctx context.Context, p string, content []byte) (vault.Rev, error) {
	if err := vault.CheckNewPath(p); err != nil {
		return "", err
	}
	if len(content) > vault.MaxNoteSize {
		return "", vault.ErrTooLarge
	}
	err := s.v.Locked(ctx, func() error { return s.create(context.WithoutCancel(ctx), p, content) })
	if err != nil {
		return "", err
	}
	return vault.RevOf(content), nil
}

func (s *Saver) create(ctx context.Context, p string, content []byte) error {
	if err := s.claimed(ctx, p); err != nil {
		return err
	}
	// Anything at p (a file, a folder, a symlink) is the 409 before any intent: an open create
	// intent then proves its destination was absent when it began, under the mutex, so a row
	// still there is a file that went, which its drop vacates as its completion would
	// (ADR-0050).
	at, err := s.v.ItemAt(p)
	if err != nil {
		return err
	}
	if at.Present {
		return fmt.Errorf("%w: something is at the path", vault.ErrExists)
	}
	opID, err := s.newOpID()
	if err != nil {
		return err
	}
	newSum := sha256.Sum256(content)
	if err := s.db.Begin(ctx, opID, sqlstore.CreateIntent{Path: sqlstore.BytePath(p), NewSHA256: newSum[:]}, s.now()); err != nil {
		return err
	}
	if err := s.v.WriteTemp(opID, content, vault.NewFilePerm); err != nil {
		return s.drop(ctx, opID, err)
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	// Something at p (the 409 race: it appeared after the check above, ADR-0033's create
	// table) or no folder: nothing was created, and the client keeps its draft, so the temp
	// goes with the intent. In the race, the drop also frees p as recovery's does (ADR-0050).
	if err := s.v.RenameTempNew(opID, p); err != nil {
		if errors.Is(err, vault.ErrExists) {
			return s.dropCreate(ctx, opID, err)
		}
		return s.drop(ctx, opID, err)
	}
	if err := s.v.SyncSaved(p); err != nil {
		return err
	}
	st, on, err := s.v.StatPath(p)
	if err == nil && !on {
		err = fmt.Errorf("%w: the note went right after its create", vault.ErrNotFound)
	}
	if err != nil {
		return err
	}
	_, err = s.db.CompleteCreate(ctx, opID, fileStat(st), s.now())
	return err
}

// dropCreate is drop for a create whose rename met something at its destination: its temp
// removed, then DropCreate, which ends the intent and frees the destination (ADR-0050).
func (s *Saver) dropCreate(ctx context.Context, opID string, cause error) error {
	if err := s.v.RemoveTemp(opID); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, s.db.DropCreate(ctx, opID, s.now()))
}
