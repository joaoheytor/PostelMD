package vault

// The filesystem steps of a save or a create under an intent (ADR-0033's save and create, run
// by internal/intents under Locked): the check's read with its stat, the temp named by the op
// ID, and its rename onto the note (a create's never replaces anything). The re-stat is
// StatPath, the syncs SyncSaved, the temp's removal RemoveTemp.

import (
	"errors"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
)

// ReadForSave reads note p, the stat of the descriptor it read through (taken before the read,
// so a change after it shows in a later stat), and its permission bits: the save's check
// (step 1). A missing note is ErrNotFound; one grown past the store's read limit is a
// *ConflictError with no current note, as for Save (ADR-0029).
func (v *Vault) ReadForSave(p string) ([]byte, fs.Stat, uint32, error) {
	if err := checkPath(p); err != nil {
		return nil, fs.Stat{}, 0, err
	}
	b, st, err := v.root.ReadStat(p)
	if errors.Is(err, fs.ErrTooLarge) {
		return nil, fs.Stat{}, 0, &ConflictError{TooLarge: true}
	}
	if err != nil {
		return nil, fs.Stat{}, 0, notFound(err)
	}
	perm, err := v.root.Perm(p)
	if err != nil {
		return nil, fs.Stat{}, 0, notFound(err)
	}
	return b, st, perm, nil
}

// WriteTemp writes content as the temp named name, directly under the temp folder (step 3):
// created exclusively, given perm, and fsynced. A temp that fails is removed.
func (v *Vault) WriteTemp(name string, content []byte, perm uint32) error {
	if err := checkTemp(name); err != nil {
		return err
	}
	return v.root.CreateFileMode(TmpDir+"/"+name, content, perm)
}

// RenameTemp renames the temp named name onto note p, replacing it (step 5). The caller has
// re-stat'ed p under the vault mutex; SyncSaved then makes the rename durable.
func (v *Vault) RenameTemp(name, p string) error {
	if err := checkTemp(name); err != nil {
		return err
	}
	if err := checkPath(p); err != nil {
		return err
	}
	return notFound(v.root.Rename(TmpDir+"/"+name, p))
}

// NewFilePerm is a created note's permission bits, as Create gives them.
const NewFilePerm = newFilePerm

// CheckNewPath refuses a path a create can't make, as Create does: a reserved path is
// ErrNotFound, a part longer than the filesystem takes ErrNameTooLong. A create checks it
// before it begins its intent, so no intent names such a path.
func CheckNewPath(p string) error { return checkNewPath(p) }

// RenameTempNew renames the temp named name onto p, which must be absent: it never replaces
// anything (RENAME_NOREPLACE). Something at p is ErrExists, a missing folder ErrNotFound, as
// for Create.
func (v *Vault) RenameTempNew(name, p string) error {
	if err := checkTemp(name); err != nil {
		return err
	}
	if err := checkNewPath(p); err != nil {
		return err
	}
	return existsOrNotFound(v.root.RenameNoReplace(TmpDir+"/"+name, p))
}
