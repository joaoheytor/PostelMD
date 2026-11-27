//go:build linux

package fs

import (
	"errors"
	iofs "io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// TestReadStat: a regular file's bytes and the stat of the descriptor they were read from (a
// save's check, ADR-0033 step 1); never through a symlink, never a folder, never a file
// over MaxFileSize.
func TestReadStat(t *testing.T) {
	r, vault := newVault(t)
	b, st, err := r.ReadStat("dir/note.md")
	mustDo(t, err)
	var raw unix.Stat_t
	mustDo(t, unix.Lstat(filepath.Join(vault, "dir", "note.md"), &raw))
	if string(b) != "inside" || st != statFrom(&raw) {
		t.Fatalf("ReadStat = %q, %+v; want %q, %+v", b, st, "inside", statFrom(&raw))
	}
	f, err := os.Create(filepath.Join(vault, "huge.bin"))
	mustDo(t, err)
	mustDo(t, errors.Join(f.Truncate(MaxFileSize+1), f.Close()))
	for p, wantErr := range map[string]error{
		"link-inside":     ErrSymlink,
		"dirlink/note.md": ErrSymlink,
		"dir":             ErrNotRegular,
		"missing.md":      iofs.ErrNotExist,
		"../secret":       ErrInvalidPath,
		"huge.bin":        ErrTooLarge,
	} {
		if _, _, err := r.ReadStat(p); !errors.Is(err, wantErr) {
			t.Errorf("ReadStat(%q) = %v, want %v", p, err, wantErr)
		}
	}
}
