package vault

// The filesystem steps of the purge (ADR-0033's Purge, ADR-0049, run by internal/intents
// without the vault mutex): the removal of the entry a trash record names, bottom-up, and the
// cleanup's removal of empty stamp folders no record names (under the mutex). Neither follows
// a symlink: a symlink inside a purged folder is unlinked itself, never what it points at, and
// every path is resolved through the root, which refuses one in any parent.

import (
	"context"
	"errors"
	iofs "io/fs"
	"syscall"
)

// PurgeEntry removes the entry of trash record opID: entry, as RecordedEntry gave it ("" when
// nothing is there), bottom-up, each folder synced once empty and before it is removed, then
// the entry's own folder synced; then, for a stamp folder's record, the stamp folder if it is
// empty, and the trash synced. Every step tolerates what an earlier run already removed, so a
// purge killed anywhere resumes by calling it again. An entry that isn't the one a record
// with op ID opID names is ErrNotFound, as for a restore's, and nothing is removed.
func (v *Vault) PurgeEntry(ctx context.Context, opID, entry string) error {
	if entry != "" {
		if err := checkEntry(opID, entry); err != nil {
			return err
		}
		if err := v.purgeTree(ctx, entry); err != nil {
			return err
		}
		if err := v.syncIfThere(parent(entry)); err != nil {
			return err
		}
		if entry == TrashDir+"/"+opID {
			return nil // the old layout: the entry was the item, with no stamp folder
		}
	}
	if !newEntry.MatchString(opID) {
		return nil
	}
	return v.RemoveEmptyStamp(opID)
}

// purgeTree removes rel and everything under it, children first. A folder is synced once
// empty, before its own removal, so a power loss never brings back a child of a folder whose
// removal survived. A symlink or special file is unlinked as it is. Unlike removeTree (an
// app-owned temp folder), every step tolerates what an earlier run removed.
func (v *Vault) purgeTree(ctx context.Context, rel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, dir, err := v.root.Lstat(rel)
	if err != nil {
		return ignoreGone(err)
	}
	if !dir {
		return ignoreGone(v.root.Remove(rel))
	}
	entries, err := v.root.ReadDir(rel)
	if err != nil {
		return ignoreGone(err)
	}
	for _, e := range entries {
		if err := v.purgeTree(ctx, rel+"/"+e.Name()); err != nil {
			return err
		}
	}
	if err := v.syncIfThere(rel); err != nil {
		return err
	}
	return ignoreGone(v.root.RemoveDir(rel))
}

// syncIfThere syncs the folder rel; one that has gone holds nothing to make durable.
func (v *Vault) syncIfThere(rel string) error {
	err := v.root.SyncDir(rel)
	if errors.Is(err, iofs.ErrNotExist) || errors.Is(err, errNotDir) {
		return nil
	}
	return err
}

func ignoreGone(err error) error {
	if errors.Is(err, iofs.ErrNotExist) {
		return nil
	}
	return err
}

// RemoveUnrecordedStamps removes every empty stamp folder in the trash that no trash record
// names (ADR-0033's cleanup: one a restore that crashed after dropping its record left, or a
// delete that crashed after its mkdir), and returns how many it removed. It holds the vault
// mutex throughout, and reads the records (recorded: each record's op ID) under it: a delete
// commits its record before its mkdir and holds the mutex until its completion, so a folder a
// delete is filling is always named. The remove only takes an empty folder.
func (v *Vault) RemoveUnrecordedStamps(ctx context.Context, recorded func() (map[string]bool, error)) (int, error) {
	removed := 0
	err := v.Locked(ctx, func() error {
		names, err := recorded()
		if err != nil {
			return err
		}
		entries, err := v.root.ReadDir(TrashDir)
		if err != nil {
			return ignoreGone(notGone(err))
		}
		for _, e := range entries {
			if !e.IsDir() || !newEntry.MatchString(e.Name()) || names[e.Name()] {
				continue
			}
			err := v.root.RemoveDir(TrashDir + "/" + e.Name())
			switch {
			case err == nil:
				removed++
			case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, iofs.ErrExist), errors.Is(err, iofs.ErrNotExist):
			default:
				return err
			}
		}
		if removed == 0 {
			return nil
		}
		return v.root.SyncDir(TrashDir)
	})
	return removed, err
}

// notGone maps a trash that isn't a folder (a symlink, never followed) to absent.
func notGone(err error) error {
	if errors.Is(err, errNotDir) || errors.Is(err, errSymlink) {
		return iofs.ErrNotExist
	}
	return err
}

// PurgedEntry is RecordedEntry for the purge (ADR-0049): the same entry, except that a folder
// named like a stamp folder (<stamp> or <stamp>-N) is never taken whole. An imported record
// whose op ID is <stamp>-N and whose name is N names both <stamp>-N/N and, in the old layout,
// <stamp>-N itself; when the first isn't there, the folder may be a stamp folder holding
// other files (or one whose entry an earlier run of the purge removed), so it is left in the
// trash (left), and the purge goes on as for an entry that has gone. A regular file there is
// only ever the old layout's item: it is taken.
func (v *Vault) PurgedEntry(opID, name string, imported bool) (entry string, left bool, err error) {
	entry, it, err := v.RecordedEntry(opID, name, imported)
	if err != nil || entry != TrashDir+"/"+opID || !newEntry.MatchString(opID) || !it.Dir {
		return entry, false, err
	}
	return "", true, nil
}

// TrashLogID is what logs and audit events name trash record opID by (CLAUDE.md rule 15): a
// stamp folder's op ID as it is (a time, with its -N), and for an old-layout entry, whose op
// ID is <stamp>-<name> and so holds the item's name, its stamp alone with "-*". The op ID of
// an imported record (imported) may be an old-layout entry whose name looks like a -N, so its
// suffix is never logged.
func TrashLogID(opID string, imported bool) string {
	if m := oldEntry.FindStringSubmatch(opID); m != nil && imported {
		return m[1] + "-*"
	}
	if newEntry.MatchString(opID) {
		return opID
	}
	if m := oldEntry.FindStringSubmatch(opID); m != nil {
		return m[1] + "-*"
	}
	return "?"
}
