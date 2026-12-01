//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// ErrNotRestored: after a restore's rename, its destination doesn't hold the item the intent
// recorded (an outside writer replaced the entry between the check and the rename). The
// intent stays open, and the next start's recovery flags it.
var ErrNotRestored = errors.New("intents: the restored item isn't the one the restore recorded; left for recovery")

// RestoreTrashed moves the item of trash entry id back into the vault, into folder ("" for the
// root) under name (its own name when ""), and returns its new path, under an intent and the
// vault mutex from the check to the completion (ADR-0033's restore, ADR-0048). It takes only
// the entry the item's trashed record names, by its exact path (<id>/<name>, or <id> itself
// for an entry imported in the old layout): an entry with no record, a record whose entry has
// gone, was renamed or is a symlink or special file, is ErrNotInTrash (410); a record being
// deleted, restored or purged is vault.ErrTrashBusy (409). The destination gets a move's
// checks (a reserved path ErrNotFound, a part too long ErrNameTooLong, anything there
// ErrExists, no folder ErrNotFound) and is never one an unfinished intent holds (ErrBusy).
//
// Then the entry's (device, inode) and kind go in the intent, committed with the record's
// compare-and-set trashed → restoring before the first side effect; the no-clobber rename,
// after which the destination must hold the recorded item (ErrNotRestored otherwise); the syncs (the destination's folder, then the entry's); and one transaction that gives every
// file now at the destination a new ID at generation 1 (the tombstones stay, ADR-0003),
// resolves rows and holds there, drops the record and ends the intent. The emptied stamp
// folder is then removed, best effort. A restore it refuses begins no intent; a rename that
// fails (the 409 race) ends it as not applied, the record trashed again; any later failure
// leaves it open for the next start's recovery. Once the mutex is held the restore no longer
// follows ctx, as for Save.
func (s *Saver) RestoreTrashed(ctx context.Context, id, folder, name string) (string, error) {
	if strings.ContainsRune(name, '/') {
		return "", vault.ErrNameHasSlash
	}
	var to string
	err := s.v.Locked(ctx, func() error {
		var err error
		to, err = s.restore(context.WithoutCancel(ctx), id, folder, name)
		return err
	})
	return to, err
}

func (s *Saver) restore(ctx context.Context, id, folder, name string) (string, error) {
	r, err := s.trashRecord(ctx, id)
	if err != nil {
		return "", err
	}
	if r.State != "trashed" {
		return "", vault.ErrTrashBusy
	}
	entry, on, err := s.v.RecordedEntry(id, r.Name, r.OriginalPath == nil)
	if err != nil {
		return "", err
	}
	if !on.Present {
		return "", fmt.Errorf("%w: the recorded entry isn't there", vault.ErrNotInTrash)
	}
	if name == "" {
		name = r.Name
	}
	to := name
	if folder != "" {
		to = folder + "/" + name
	}
	if err := vault.CheckRestore(to); err != nil {
		return "", err
	}
	if err := s.claimed(ctx, to); err != nil {
		return "", err
	}
	if err := s.checkDestination(to); err != nil {
		return "", err
	}
	opID, err := s.newOpID()
	if err != nil {
		return "", err
	}
	p := sqlstore.RestoreIntent{TrashOpID: id, Entry: sqlstore.BytePath(entry), To: sqlstore.BytePath(to), Folder: on.Dir,
		Device: on.Stat.Device, Inode: on.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}
	if err := s.db.BeginRestore(ctx, opID, p, s.now()); err != nil {
		if errors.Is(err, sqlstore.ErrTrashState) { // the purge, which takes no vault mutex, took it
			return "", fmt.Errorf("%w (%w)", vault.ErrTrashBusy, err)
		}
		return "", err
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	if err := s.v.RenameFromTrash(id, entry, to); err != nil {
		return "", errors.Join(err, s.db.Drop(ctx, opID))
	}
	if it, err := s.v.ItemAt(to); err != nil {
		return "", err
	} else if !it.Same(p.Folder, p.Device, p.Inode) {
		return "", ErrNotRestored
	}
	if err := s.v.SyncRestored(id, entry, to); err != nil {
		return "", err
	}
	files, err := restoredFiles(ctx, s.v, to)
	if err != nil {
		return "", err
	}
	if err := s.db.CompleteRestore(ctx, opID, files, s.now()); err != nil {
		return "", err
	}
	s.v.RemoveEmptiedStamp(id, entry)
	return to, nil
}

// restoredFiles is every file now at a restore's destination to, as CompleteRestore gives
// each a new ID: hashed as the first assignment hashes (vault.ObserveAt).
func restoredFiles(ctx context.Context, v *vault.Vault, to string) ([]sqlstore.NewFile, error) {
	obs, err := v.ObserveAt(ctx, to)
	if err != nil {
		return nil, err
	}
	files := make([]sqlstore.NewFile, 0, len(obs))
	for _, o := range obs {
		f := sqlstore.NewFile{Path: o.Path, Stat: fileStat(o.Stat)}
		if o.SHA256 != nil {
			f.SHA256 = o.SHA256[:]
		}
		files = append(files, f)
	}
	return files, nil
}
