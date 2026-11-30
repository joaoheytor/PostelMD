//go:build linux

package vault

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestItemAt: a move's side, of any kind, by its own device and inode: nothing, a parent that
// isn't a folder and a parent through a symlink hold nothing; a reserved path is ErrNotFound.
func TestItemAt(t *testing.T) {
	v, dir := newVault(t)
	must(t, os.Symlink("notes", filepath.Join(dir, "link")))
	for p, want := range map[string]struct{ present, dir bool }{
		"notes": {true, true}, "notes/a.md": {true, false}, "link": {true, false},
		"none": {}, "notes/a.md/x": {}, "link/a.md": {},
	} {
		it, err := v.ItemAt(p)
		must(t, err)
		if it.Present != want.present || it.Dir != want.dir {
			t.Fatalf("ItemAt(%s) = %+v, want %+v", p, it, want)
		}
		if !it.Present {
			continue
		}
		var st syscall.Stat_t
		must(t, syscall.Lstat(filepath.Join(dir, p), &st))
		if !it.Same(want.dir, st.Dev, st.Ino) || it.Same(!want.dir, st.Dev, st.Ino) || it.Same(want.dir, st.Dev, st.Ino+1) {
			t.Fatalf("ItemAt(%s) = %+v: Same doesn't match its own device, inode and kind only", p, it)
		}
	}
	if _, err := v.ItemAt(".postelmd-tmp"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ItemAt of a reserved path = %v, want ErrNotFound", err)
	}
}

// TestUnlinkSecondName removes a moved file's second name only: a file of another inode, or
// a folder, at the source is refused and left.
func TestUnlinkSecondName(t *testing.T) {
	v, dir := newVault(t)
	writeFiles(t, dir, map[string]string{"other/b.md": "B", "c.md": "A"})
	must(t, os.Link(filepath.Join(dir, "notes", "a.md"), filepath.Join(dir, "a.md")))
	for _, p := range []string{"other/b.md", "c.md", "other"} {
		if err := v.UnlinkSecondName(p, "notes/a.md"); err == nil {
			t.Fatalf("UnlinkSecondName(%s) removed another item", p)
		}
		if _, err := os.Lstat(filepath.Join(dir, p)); err != nil {
			t.Fatalf("%s is gone: %v", p, err)
		}
	}
	must(t, v.UnlinkSecondName("a.md", "notes/a.md"))
	if _, err := os.Lstat(filepath.Join(dir, "a.md")); !errors.Is(err, os.ErrNotExist) || content(t, dir, "notes/a.md") != "A" {
		t.Fatalf("the second name: %v; want it gone and notes/a.md kept", err)
	}
}
