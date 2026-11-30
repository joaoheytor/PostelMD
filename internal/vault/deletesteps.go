package vault

// The filesystem steps of a delete under an intent (ADR-0033's delete, ADR-0022's layout, run
// by internal/intents under Locked), and what its recovery judges: the stamp folder F and the
// entry E = F/<name> in the trash, each by its device and inode. A stamp is checked against
// ADR-0022's layout before it names a path, so an op ID read from the database can never reach
// outside the trash.

import (
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
)

var errNotDir, errSymlink = fs.ErrNotDir, fs.ErrSymlink

// TrashStamp is the stamp folder's name for a delete at t, the i-th one tried (ADR-0022):
// the UTC time, then "-i" after the first.
func TrashStamp(t time.Time, i int) string {
	s := t.UTC().Format(stampLayout)
	if i > 0 {
		s += "-" + strconv.Itoa(i)
	}
	return s
}

// checkStamp refuses a name that isn't a stamp folder's (ADR-0022): ErrNotFound, as for a
// reserved path, so recovery flags an intent that names one.
func checkStamp(stamp string) error {
	if !newEntry.MatchString(stamp) {
		return fmt.Errorf("%w: not a trash stamp", ErrNotFound)
	}
	return nil
}

// CheckDelete refuses a delete Delete refuses before it touches the disk: a reserved path is
// ErrNotFound. A delete checks it before it begins its intent.
func CheckDelete(p string) error { return checkPath(p) }

// EnsureTrash makes the trash folder, durably, if it isn't there: it must be durable before
// anything moves into it, or a power loss could drop it with the item (ADR-0022).
func (v *Vault) EnsureTrash() error { return v.ensureDir(TrashDir) }

// TrashTaken reports whether the trash has an entry named name, of any kind: a stamp a delete
// can't take.
func (v *Vault) TrashTaken(name string) (bool, error) {
	_, _, err := v.root.Lstat(TrashDir + "/" + name)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, iofs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// MkdirStamp makes the stamp folder, then syncs the trash. A folder already there (made
// outside PostelMD since the stamp was chosen) is ErrExists: it is never reused (ADR-0022).
func (v *Vault) MkdirStamp(stamp string) error {
	if err := checkStamp(stamp); err != nil {
		return err
	}
	if err := v.root.Mkdir(TrashDir + "/" + stamp); err != nil {
		if errors.Is(err, iofs.ErrExist) {
			return fmt.Errorf("%w: the stamp folder is taken", ErrExists)
		}
		return err
	}
	return v.root.SyncDir(TrashDir)
}

// RenameToTrash moves the item at p into the stamp folder under its own name, with
// RENAME_NOREPLACE. Nothing at p is ErrNotFound; an entry already in the folder ErrExists.
func (v *Vault) RenameToTrash(p, stamp string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	if err := checkStamp(stamp); err != nil {
		return err
	}
	return existsOrNotFound(v.root.RenameNoReplace(p, entryPath(stamp, p)))
}

// SyncDeleted makes a delete's rename durable: the stamp folder first, then p's folder. A
// power loss between the two can then leave the item in both places, never in neither.
func (v *Vault) SyncDeleted(p, stamp string) error {
	if err := checkPath(p); err != nil {
		return err
	}
	if err := checkStamp(stamp); err != nil {
		return err
	}
	return v.syncDirs(TrashDir+"/"+stamp, parent(p))
}

// TrashedAt returns the stamp folder F and the entry E (F/<p's name>) of a delete of p.
func (v *Vault) TrashedAt(p, stamp string) (F, E Item, err error) {
	if err := checkPath(p); err != nil {
		return F, E, err
	}
	if err := checkStamp(stamp); err != nil {
		return F, E, err
	}
	if F, err = v.trashItem(TrashDir + "/" + stamp); err != nil || !F.Present || !F.Dir {
		return F, E, err
	}
	E, err = v.trashItem(entryPath(stamp, p))
	return F, E, err
}

func (v *Vault) trashItem(rel string) (Item, error) {
	st, dir, err := v.root.Lstat(rel)
	switch {
	case err == nil:
		return Item{Present: true, Dir: dir, Stat: st}, nil
	case errors.Is(err, iofs.ErrNotExist), errors.Is(err, errNotDir), errors.Is(err, errSymlink):
		return Item{}, nil
	}
	return Item{}, err
}

// RemoveEmptyStamp removes the stamp folder if it is an empty folder, then syncs the trash
// (ADR-0033's delete drop: "F removed only if empty"). A folder that holds anything, or isn't
// there, or isn't a folder, is left as it is: no error, so the drop can always end its intent.
func (v *Vault) RemoveEmptyStamp(stamp string) error {
	if err := checkStamp(stamp); err != nil {
		return err
	}
	err := v.root.RemoveDir(TrashDir + "/" + stamp)
	switch {
	case err == nil:
		return v.root.SyncDir(TrashDir)
	case errors.Is(err, syscall.ENOTEMPTY), errors.Is(err, iofs.ErrExist), errors.Is(err, iofs.ErrNotExist),
		errors.Is(err, errNotDir), errors.Is(err, errSymlink):
		return nil
	}
	return err
}

// UnlinkDeletedSecondName ends a power loss's second name for a deleted file (ADR-0033's
// delete row "same / present / same": roll forward, unlink S first): the stamp folder is
// synced, so the entry's name is durable, then p is unlinked only if it is still the same file
// as the entry (a file, never a folder), and p's folder synced.
func (v *Vault) UnlinkDeletedSecondName(p, stamp string) error {
	if err := checkStamp(stamp); err != nil {
		return err
	}
	if err := v.root.SyncDir(TrashDir + "/" + stamp); err != nil {
		return err
	}
	a, err := v.ItemAt(p)
	if err != nil {
		return err
	}
	_, b, err := v.TrashedAt(p, stamp)
	if err != nil {
		return err
	}
	if a.Dir || !a.Present || !b.Same(false, a.Stat.Device, a.Stat.Inode) {
		return errors.New("vault: not a second name of the deleted file")
	}
	if err := v.root.Remove(p); err != nil {
		return err
	}
	return v.root.SyncDir(parent(p))
}

// OpenTrashed opens the entry of a delete of p (F/<p's name>) for reading, as OpenNote opens a
// note: anything but a regular file is ErrNotFound. A flagged delete copies it.
func (v *Vault) OpenTrashed(p, stamp string) (io.ReadCloser, error) {
	if err := checkPath(p); err != nil {
		return nil, err
	}
	if err := checkStamp(stamp); err != nil {
		return nil, err
	}
	f, _, err := v.root.OpenRegular(entryPath(stamp, p))
	if err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

// entryPath is the path of p's entry in the stamp folder.
func entryPath(stamp, p string) string { return TrashDir + "/" + stamp + "/" + path.Base(p) }
