//go:build linux

package fs

import (
	"errors"
	iofs "io/fs"
	"path/filepath"
	"syscall"
	"testing"
)

// TestLstat: the entry itself, of any kind, without following a symlink, last or in the
// parent; a folder reports dir.
func TestLstat(t *testing.T) {
	r, vault := newVault(t)
	for _, c := range []struct {
		path string
		dir  bool
	}{{"dir", true}, {"dir/note.md", false}, {"link-inside", false}, {"dirlink", false}} {
		st, dir, err := r.Lstat(c.path)
		mustDo(t, err)
		var raw syscall.Stat_t
		mustDo(t, syscall.Lstat(filepath.Join(vault, c.path), &raw))
		if dir != c.dir || st.Device != raw.Dev || st.Inode != raw.Ino {
			t.Fatalf("Lstat(%s) = %+v, dir %v; want inode %d, dir %v", c.path, st, dir, raw.Ino, c.dir)
		}
	}
	for p, wantErr := range map[string]error{
		"dirlink/note.md":   ErrSymlink,
		"escape-dir/secret": ErrSymlink,
		"missing.md":        iofs.ErrNotExist,
		"missing/x.md":      iofs.ErrNotExist,
		"dir/note.md/x":     ErrNotDir,
		"../secret":         ErrInvalidPath,
	} {
		if _, _, err := r.Lstat(p); !errors.Is(err, wantErr) {
			t.Errorf("Lstat(%s) = %v, want %v", p, err, wantErr)
		}
	}
}
