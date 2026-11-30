//go:build linux

package intents

import (
	"context"
	"crypto/sha256"
	"fmt"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Create writes a new note at p holding content (If-None-Match: *), as vault.Create does (the
// same answers: ErrExists if anything is there, ErrNotFound if its folder isn't, or for a
// reserved path, ErrNameTooLong, ErrTooLarge), under an intent and the vault mutex from the
// intent to the completion (ADR-0033's create): the temp, the no-clobber rename onto p, the
// syncs, then one transaction that gives the file a new ID at generation 1 (vacating a row
// still on p, whose file went since the last scan) and ends the intent. A path it can't make
// begins no intent. A failure before the rename ends the intent here; one after it leaves the
// intent open for the next start's recovery, which rolls the create forward, and until then
// the note is the intent's: a create or save of it is ErrBusy (claimed). Once the mutex is
// held the create no longer follows ctx, as for Save.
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
	// Something at p (the 409 race, ADR-0033's create table) or no folder: nothing was
	// created, and the client keeps its draft, so the temp goes with the intent.
	if err := s.v.RenameTempNew(opID, p); err != nil {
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
