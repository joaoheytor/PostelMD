//go:build linux

package fs

import (
	"golang.org/x/sys/unix"
)

// Lstat returns the stat of the entry rel itself, of any kind, and whether it is a folder:
// a symlink is not followed, as the last component or anywhere in its parent. A move under
// an intent records its source's (device, inode) this way, and recovery judges both sides by
// it (ADR-0033's move table), so a folder, which Stat refuses, has an identity too. It
// changes nothing on disk, so it is no Hook step.
func (r *Root) Lstat(rel string) (st Stat, dir bool, err error) {
	if err := checkRel(rel); err != nil {
		return Stat{}, false, err
	}
	parent, base := splitParent(rel)
	dfd, err := r.openat(parent, unix.O_PATH|unix.O_DIRECTORY)
	if err != nil {
		return Stat{}, false, err
	}
	defer func() { _ = unix.Close(dfd) }()
	var raw unix.Stat_t
	if err := unix.Fstatat(dfd, base, &raw, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return Stat{}, false, mapErr("stat", rel, err)
	}
	return statFrom(&raw), raw.Mode&unix.S_IFMT == unix.S_IFDIR, nil
}
