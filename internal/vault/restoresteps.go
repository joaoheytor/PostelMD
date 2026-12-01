package vault

// The filesystem steps of a restore from the trash under an intent (ADR-0033's restore,
// ADR-0048, run by internal/intents under Locked), and what its recovery judges: the recorded
// entry E in the trash and the destination D, each by its device and inode. An entry is
// checked against its record's op ID before it names a path (checkEntry), so an entry read
// from the database can never reach outside the trash. checkEntry doesn't know whether the
// record was imported: an old-layout op ID (<stamp>-<name>, which <stamp>-N also matches) is
// accepted whole; RecordedEntry is what reads the old layout only for a record with no
// original path (ADR-0048).

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"path"
	"strings"
	"time"

	"github.com/joaoheytor/PostelMD/internal/errattr"
)

// CheckRestore refuses a restore's destination as a move's (ErrNotFound for a reserved path,
// ErrNameTooLong): a restore checks it before it begins its intent.
func CheckRestore(to string) error { return checkNewPath(to) }

// checkEntry refuses an entry that isn't the one RecordedEntry gives for op ID opID: the
// stamp folder's entry .postelmd-trash/<opID>/<name> (opID a stamp folder's name, name one
// plain name), or the old layout's .postelmd-trash/<opID> itself (opID <stamp>-<name>).
// Anything else is ErrNotFound, as for a reserved path, so recovery flags an intent that
// names one.
func checkEntry(opID, entry string) error {
	rest, ok := strings.CutPrefix(entry, TrashDir+"/"+opID)
	switch {
	case !ok || stampOf(opID) == "":
	case rest == "" && oldEntry.MatchString(opID):
		return nil
	case newEntry.MatchString(opID) && strings.HasPrefix(rest, "/"):
		name := rest[1:]
		if name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00") && len(name) <= MaxNameBytes {
			return nil
		}
	}
	return fmt.Errorf("%w: not a trash record's entry", ErrNotFound)
}

// EntryAt returns what is at a restore's entry: nothing, or an entry of any kind with its own
// stat (a symlink is never followed).
func (v *Vault) EntryAt(opID, entry string) (Item, error) {
	if err := checkEntry(opID, entry); err != nil {
		return Item{}, err
	}
	return v.trashItem(entry)
}

// RenameFromTrash renames the entry to to, which must be absent: it never replaces anything
// (RENAME_NOREPLACE). Something at to is ErrExists; a missing entry or folder ErrNotFound.
// SyncRestored then makes it durable.
func (v *Vault) RenameFromTrash(opID, entry, to string) error {
	if err := checkEntry(opID, entry); err != nil {
		return err
	}
	if err := checkNewPath(to); err != nil {
		return err
	}
	return existsOrNotFound(v.root.RenameNoReplace(entry, to))
}

// SyncRestored makes a restore's rename durable: the destination's folder first, then the
// entry's (its stamp folder, or the trash for the old layout). A power loss between the two
// can then leave the item in both places, never in neither (ADR-0033's restore table). A stamp
// folder that has gone (removed by hand once emptied) holds nothing to make durable.
func (v *Vault) SyncRestored(opID, entry, to string) error {
	if err := checkEntry(opID, entry); err != nil {
		return err
	}
	if err := checkPath(to); err != nil {
		return err
	}
	if err := v.root.SyncDir(parent(to)); err != nil {
		return err
	}
	err := v.root.SyncDir(parent(entry))
	if errors.Is(err, iofs.ErrNotExist) || errors.Is(err, errNotDir) || errors.Is(err, errSymlink) {
		return nil
	}
	return err
}

// UnlinkRestoredSecondName ends a power loss's second name for a restored file (ADR-0033's
// restore row "same inode, same inode": roll forward, unlink E first): the destination's
// folder is synced, so the file's name there is durable, then the entry is unlinked only if it
// is still the same file as the destination (a file, never a folder), and its folder synced.
func (v *Vault) UnlinkRestoredSecondName(opID, entry, to string) error {
	if err := checkEntry(opID, entry); err != nil {
		return err
	}
	if err := checkPath(to); err != nil {
		return err
	}
	if err := v.root.SyncDir(parent(to)); err != nil {
		return err
	}
	a, err := v.trashItem(entry)
	if err != nil {
		return err
	}
	b, err := v.ItemAt(to)
	if err != nil {
		return err
	}
	if a.Dir || !a.Present || !b.Same(false, a.Stat.Device, a.Stat.Inode) {
		return errors.New("vault: not a second name of the restored file")
	}
	if err := v.root.Remove(entry); err != nil {
		return err
	}
	return v.root.SyncDir(parent(entry))
}

// OpenEntry opens a restore's entry for reading, as OpenNote opens a note: anything but a
// regular file is ErrNotFound. A flagged restore copies it.
func (v *Vault) OpenEntry(opID, entry string) (io.ReadCloser, error) {
	if err := checkEntry(opID, entry); err != nil {
		return nil, err
	}
	f, _, err := v.root.OpenRegular(entry)
	if err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

// RemoveEmptiedStamp removes a restored entry's stamp folder if it is now empty (ADR-0024's
// last step, RemoveEmptyStamp), once the restore is complete. The old layout has no stamp
// folder. Failing doesn't undo the restore, so it is only logged: the folder left is the
// purge's cleanup (ADR-0033), and the list, read from the records, never shows it.
func (v *Vault) RemoveEmptiedStamp(opID, entry string) {
	err := checkEntry(opID, entry)
	if err == nil && entry != TrashDir+"/"+opID {
		err = v.RemoveEmptyStamp(opID)
	}
	if err != nil {
		v.log.Warn("trash: couldn't remove an emptied stamp folder; the purge's cleanup removes it", errattr.Pathless(err))
	}
}

// EntryRecord returns what a trash record for the entry would hold, read from the entry's
// path alone (ADR-0048, a flagged restore not applied whose record is gone): the item's name
// (the stamp folder's entry's name, or the old layout's <stamp>-<name>) and the time of its
// delete, the stamp's.
func EntryRecord(opID, entry string) (name string, deletedAt time.Time, err error) {
	if err := checkEntry(opID, entry); err != nil {
		return "", time.Time{}, err
	}
	deletedAt, err = time.Parse(stampLayout, stampOf(opID))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("%w: not a stamp's time", ErrNotFound)
	}
	if entry == TrashDir+"/"+opID {
		return oldEntry.FindStringSubmatch(opID)[2], deletedAt, nil
	}
	return path.Base(entry), deletedAt, nil
}

// ObserveAt hashes, as Survey does, every regular file at p: p itself, or every file under it
// that /api/v1/files would list. Nothing there, a symlink or a special file gives none. A
// restore's completion gives each a new ID.
func (v *Vault) ObserveAt(ctx context.Context, p string) ([]Observed, error) {
	it, err := v.ItemAt(p)
	if err != nil || !it.Present {
		return nil, err
	}
	var out []Observed
	add := func(f string, _ int64) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		o, ok, err := v.observe(ctx, f)
		if ok {
			out = append(out, o)
		}
		return err
	}
	if it.Dir {
		err = v.walk(p, add)
	} else {
		err = add(p, 0)
	}
	return out, err
}
