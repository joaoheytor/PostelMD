package vault

// The filesystem steps of a move under an intent (ADR-0033's move or rename, run by
// internal/intents under Locked), and what its recovery judges: each side's identity, a file
// or a folder, by its device and inode.

import (
	"errors"
	iofs "io/fs"
	"strings"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
)

// CheckMove refuses a move Move refuses before it touches the disk: a reserved source is
// ErrNotFound, a reserved destination ErrNotFound, a part of it too long ErrNameTooLong, and
// a folder into its own subtree ErrIntoItself. A move checks it before it begins its intent,
// so no intent names such a path.
func CheckMove(from, to string) error {
	if err := checkPath(from); err != nil {
		return err
	}
	if err := checkNewPath(to); err != nil {
		return err
	}
	if strings.HasPrefix(to, from+"/") {
		return ErrIntoItself
	}
	return nil
}

// Item is one side of a move: nothing there, or an entry of any kind, a folder or not, with
// its own stat (a symlink is never followed).
type Item struct {
	Present bool
	Dir     bool
	Stat    fs.Stat
}

// Same reports whether i is the item a move recorded: present, of the recorded kind, with its
// device and inode.
func (i Item) Same(dir bool, device, inode uint64) bool {
	return i.Present && i.Dir == dir && i.Stat.Device == device && i.Stat.Inode == inode
}

// ItemAt returns what is at the vault path p. Nothing, a parent that isn't a folder and a
// parent reached through a symlink all hold nothing at p. A reserved or invalid path is
// ErrNotFound.
func (v *Vault) ItemAt(p string) (Item, error) {
	if err := checkPath(p); err != nil {
		return Item{}, err
	}
	st, dir, err := v.root.Lstat(p)
	switch {
	case err == nil:
		return Item{Present: true, Dir: dir, Stat: st}, nil
	case errors.Is(err, iofs.ErrNotExist), errors.Is(err, fs.ErrNotDir), errors.Is(err, fs.ErrSymlink):
		return Item{}, nil
	}
	return Item{}, err
}

// RenameItem renames the file or folder from to to, which must be absent: it never replaces
// anything (RENAME_NOREPLACE). Something at to is ErrExists, a missing source or folder
// ErrNotFound, as for Move. SyncMoved then makes it durable.
func (v *Vault) RenameItem(from, to string) error {
	if err := CheckMove(from, to); err != nil {
		return err
	}
	return existsOrNotFound(v.root.RenameNoReplace(from, to))
}

// SyncMoved makes a move's rename durable: the destination's folder first, then the
// source's. A power loss between the two can then leave the item in both places, never in
// neither (ADR-0033's move table).
func (v *Vault) SyncMoved(from, to string) error {
	if err := checkPath(from); err != nil {
		return err
	}
	if err := checkPath(to); err != nil {
		return err
	}
	return v.syncDirs(parent(to), parent(from))
}

// UnlinkSecondName ends a power loss's second name for a moved file (ADR-0033's move row
// "same inode, same inode": roll forward, unlink the source first): keep's folder is synced,
// so the file's other name is durable, then p is unlinked only if it is still the same file as
// keep (a file, never a folder), and p's folder synced.
func (v *Vault) UnlinkSecondName(p, keep string) error {
	if err := checkPath(keep); err != nil {
		return err
	}
	if err := v.root.SyncDir(parent(keep)); err != nil {
		return err
	}
	a, err := v.ItemAt(p)
	if err != nil {
		return err
	}
	b, err := v.ItemAt(keep)
	if err != nil {
		return err
	}
	if a.Dir || !a.Present || !b.Same(false, a.Stat.Device, a.Stat.Inode) {
		return errors.New("vault: not a second name of the moved file")
	}
	if err := v.root.Remove(p); err != nil {
		return err
	}
	return v.root.SyncDir(parent(p))
}
