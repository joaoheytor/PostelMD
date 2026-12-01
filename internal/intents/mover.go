//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"path"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Move renames the note or folder from to to, as vault.Move does (the same answers: nothing
// at from, or a missing folder for to, is ErrNotFound, anything at to ErrExists, a folder
// into its own subtree ErrIntoItself, a reserved path ErrNotFound, a part too long
// ErrNameTooLong), under an intent and the vault mutex from the check to the completion
// (ADR-0033's move or rename): the rows under from and the source's (device, inode) in the
// intent, the no-clobber rename, the syncs (the destination's folder, then the source's),
// then one transaction that gives every row its path under to and a generation bump, its ID
// kept, and ends the intent. A move it refuses begins no intent; a failure before the rename
// ends the intent here; one after it leaves the intent open for the next start's recovery,
// and until then every path under from and to is the intent's (claimed). Once the mutex is
// held the move no longer follows ctx, as for Save.
func (s *Saver) Move(ctx context.Context, from, to string) error {
	if err := vault.CheckMove(from, to); err != nil {
		return err
	}
	return s.v.Locked(ctx, func() error { return s.move(context.WithoutCancel(ctx), from, to) })
}

func (s *Saver) move(ctx context.Context, from, to string) error {
	if err := s.claimed(ctx, from, to); err != nil {
		return err
	}
	src, err := s.checkMove(from, to)
	if err != nil {
		return err
	}
	rows, err := s.db.FilesUnder(ctx, from)
	if err != nil {
		return err
	}
	opID, err := s.newOpID()
	if err != nil {
		return err
	}
	p := sqlstore.MoveIntent{From: sqlstore.BytePath(from), To: sqlstore.BytePath(to), Folder: src.Dir,
		Device: src.Stat.Device, Inode: src.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}
	for _, f := range rows {
		p.Files = append(p.Files, sqlstore.Affected{ID: f.ID, Generation: f.Generation, Path: sqlstore.BytePath(f.Path)})
	}
	if err := s.db.Begin(ctx, opID, p, s.now()); err != nil {
		return err
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	// Something at to (the 409 race, ADR-0033's move table) or no source: nothing moved.
	if err := s.v.RenameItem(from, to); err != nil {
		return errors.Join(err, s.db.Drop(ctx, opID))
	}
	if err := s.v.SyncMoved(from, to); err != nil {
		return err
	}
	stats, err := s.movedStats(src, rows, to)
	if err != nil {
		return err
	}
	return s.db.CompleteMove(ctx, opID, stats, s.now())
}

// checkMove answers what vault.Move would before its rename, so no intent names a move that
// can't run: the source, a file or a folder, must be there; the destination absent, in a
// folder that is there. A source at or under the destination is the rename's EEXIST: the
// destination is there.
func (s *Saver) checkMove(from, to string) (vault.Item, error) {
	src, err := s.v.ItemAt(from)
	if err != nil {
		return src, err
	}
	if !src.Present {
		return src, fmt.Errorf("%w: nothing to move", vault.ErrNotFound)
	}
	return src, s.checkDestination(to)
}

// checkDestination answers what a no-clobber rename onto to would, before it: something at
// to is ErrExists, no folder for it ErrNotFound. A move and a restore check it before they
// begin their intent.
func (s *Saver) checkDestination(to string) error {
	dst, err := s.v.ItemAt(to)
	if err != nil {
		return err
	}
	if dst.Present {
		return fmt.Errorf("%w: the destination is taken", vault.ErrExists)
	}
	if dir := path.Dir(to); dir != "." {
		in, err := s.v.ItemAt(dir)
		if err != nil {
			return err
		}
		if !in.Present || !in.Dir {
			return fmt.Errorf("%w: no folder for the destination", vault.ErrNotFound)
		}
	}
	return nil
}

// movedStats is the stat a moved file's row takes with it. A rename changes only the renamed
// entry's ctime: a file in a moved folder keeps its stat, and its row needs none. A moved
// file's row takes its stat now only if its stat before the rename was the row's: then the
// rename is its only change since the row was recorded. Otherwise the row keeps its stat, so
// the scan, which re-hashes a file whose stat isn't its row's, still sees an outside change
// the row doesn't hold.
func (s *Saver) movedStats(src vault.Item, rows []sqlstore.File, to string) (map[string]sqlstore.FileStat, error) {
	if src.Dir || len(rows) != 1 || rows[0].Stat != fileStat(src.Stat) {
		return nil, nil
	}
	st, on, err := s.v.StatPath(to)
	if err != nil || !on {
		return nil, err
	}
	return map[string]sqlstore.FileStat{rows[0].ID: fileStat(st)}, nil
}
