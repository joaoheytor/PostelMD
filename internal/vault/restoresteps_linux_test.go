//go:build linux

package vault

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestARestoresStepsTakeOnlyTheRecordedEntry: an entry read from the database names a path in
// the trash only if it is the one a record with that op ID names (ADR-0048): <op>/<name> for
// a stamp folder, <op> itself for an old-layout entry. Anything else, a path outside the trash
// included, is ErrNotFound before any I/O, so recovery flags it and nothing is touched.
func TestARestoresStepsTakeOnlyTheRecordedEntry(t *testing.T) {
	v, dir := newVault(t)
	old := stampT + "-old.md"
	for _, c := range []struct{ op, entry string }{
		{stampT, "notes/a.md"},
		{stampT, TrashDir + "/" + stampT},
		{stampT, TrashDir + "/" + stampT + "/.."},
		{stampT, TrashDir + "/" + stampT + "/a/b"},
		{stampT, TrashDir + "/" + stampT + "/"},
		{stampT, TrashDir + "/" + stampT + "-1/a.md"},
		{old, TrashDir + "/" + old + "/a.md"},
		{"..", TrashDir + "/../notes"},
		{"x", TrashDir + "/x"},
		{stampT + "-1", TrashDir + "/" + stampT + "/a.md"},
	} {
		if _, err := v.EntryAt(c.op, c.entry); !errors.Is(err, ErrNotFound) {
			t.Fatalf("EntryAt(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
		if err := v.RenameFromTrash(c.op, c.entry, "back.md"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RenameFromTrash(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
		if err := v.SyncRestored(c.op, c.entry, "back.md"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("SyncRestored(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
		if err := v.UnlinkRestoredSecondName(c.op, c.entry, "notes/a.md"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("UnlinkRestoredSecondName(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
		if _, err := v.OpenEntry(c.op, c.entry); !errors.Is(err, ErrNotFound) {
			t.Fatalf("OpenEntry(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
	}
	for _, e := range []string{TrashDir + "/" + stampT + "/a.md", TrashDir + "/" + old} {
		if err := v.RenameFromTrash(stampT, e, ".postelmd-trash/x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a restore into the trash = %v, want ErrNotFound", err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "a.md")); err != nil {
		t.Fatal(err)
	}
}

// TestRenameFromTrash: a restore's rename takes only the recorded entry, never its stamp
// folder or another entry in it, and never replaces anything (ErrExists).
func TestRenameFromTrash(t *testing.T) {
	v, dir := newVault(t)
	stamp := filepath.Join(dir, TrashDir, stampT+"-1")
	must(t, os.MkdirAll(stamp, 0o700))
	must(t, os.WriteFile(filepath.Join(stamp, "a.md"), []byte("trashed"), 0o600))
	must(t, os.WriteFile(filepath.Join(stamp, "extra.md"), []byte("extra"), 0o600))
	entry := TrashDir + "/" + stampT + "-1/a.md"
	if err := v.RenameFromTrash(stampT+"-1", entry, "notes/a.md"); !errors.Is(err, ErrExists) {
		t.Fatalf("a restore onto a file = %v, want ErrExists", err)
	}
	must(t, v.RenameFromTrash(stampT+"-1", entry, "back.md"))
	must(t, v.SyncRestored(stampT+"-1", entry, "back.md"))
	if b, err := os.ReadFile(filepath.Join(dir, "back.md")); err != nil || string(b) != "trashed" { //nolint:gosec // G304: the test's own vault
		t.Fatalf("back.md: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(stamp, "extra.md")); err != nil {
		t.Fatalf("the other entry left its stamp folder: %v", err)
	}
}

// TestSyncRestoredWithItsStampFolderGone: a restore rolled forward after its emptied stamp
// folder was removed by hand syncs the destination's folder and has nothing else to sync.
func TestSyncRestoredWithItsStampFolderGone(t *testing.T) {
	v, _ := newVault(t)
	must(t, v.SyncRestored(stampT, TrashDir+"/"+stampT+"/a.md", "notes/a.md"))
	if err := v.SyncRestored(stampT, TrashDir+"/"+stampT+"/a.md", "gone/a.md"); err == nil {
		t.Fatal("a destination's folder that isn't there synced")
	}
}

// TestUnlinkRestoredSecondName unlinks the entry only when it is the same file as the
// destination, never a folder or another file.
func TestUnlinkRestoredSecondName(t *testing.T) {
	v, dir := newVault(t)
	stamp := filepath.Join(dir, TrashDir, stampT)
	must(t, os.MkdirAll(stamp, 0o700))
	must(t, os.WriteFile(filepath.Join(stamp, "a.md"), []byte("other"), 0o600))
	entry := TrashDir + "/" + stampT + "/a.md"
	if err := v.UnlinkRestoredSecondName(stampT, entry, "notes/a.md"); err == nil {
		t.Fatal("another file was unlinked as a second name")
	}
	must(t, os.Remove(filepath.Join(stamp, "a.md")))
	must(t, os.Link(filepath.Join(dir, "notes", "a.md"), filepath.Join(stamp, "a.md")))
	must(t, v.UnlinkRestoredSecondName(stampT, entry, "notes/a.md"))
	if _, err := os.Lstat(filepath.Join(stamp, "a.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the second name: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "a.md")); err != nil {
		t.Fatal(err)
	}
}

// TestOpenEntry opens a regular file entry for a flag's copy; a folder or a symlink is
// ErrNotFound.
func TestOpenEntry(t *testing.T) {
	v, dir := newVault(t)
	stamp := filepath.Join(dir, TrashDir, stampT)
	must(t, os.MkdirAll(filepath.Join(stamp, "d"), 0o700))
	must(t, os.WriteFile(filepath.Join(stamp, "a.md"), []byte("trashed"), 0o600))
	must(t, os.Symlink(filepath.Join(dir, "notes", "a.md"), filepath.Join(stamp, "l.md")))
	f, err := v.OpenEntry(stampT, TrashDir+"/"+stampT+"/a.md")
	must(t, err)
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if string(b) != "trashed" {
		t.Fatalf("OpenEntry read %q", b)
	}
	for _, name := range []string{"d", "l.md"} {
		if _, err := v.OpenEntry(stampT, TrashDir+"/"+stampT+"/"+name); !errors.Is(err, ErrNotFound) {
			t.Fatalf("OpenEntry(%s) = %v, want ErrNotFound", name, err)
		}
	}
}

// TestEntryRecord reads a record's name and deletion time from an entry's path, in either
// layout, and refuses an entry that isn't one.
func TestEntryRecord(t *testing.T) {
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ op, entry, name string }{
		{stampT + "-2", TrashDir + "/" + stampT + "-2/a b.md", "a b.md"},
		{stampT + "-old.md", TrashDir + "/" + stampT + "-old.md", "old.md"},
	} {
		name, deleted, err := EntryRecord(c.op, c.entry)
		if err != nil || name != c.name || !deleted.Equal(at) {
			t.Fatalf("EntryRecord(%q, %q) = %q, %v, %v; want %q at %v", c.op, c.entry, name, deleted, err, c.name, at)
		}
	}
	if _, _, err := EntryRecord(stampT, "notes/a.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("EntryRecord of a vault path = %v, want ErrNotFound", err)
	}
}

// TestRemoveEmptiedStamp removes a restored entry's stamp folder only once it is empty, and
// never the trash itself for an old-layout entry.
func TestRemoveEmptiedStamp(t *testing.T) {
	v, dir := newVault(t)
	trash := filepath.Join(dir, TrashDir)
	must(t, os.MkdirAll(filepath.Join(trash, stampT), 0o700))
	must(t, os.MkdirAll(filepath.Join(trash, stampT+"-1"), 0o700))
	must(t, os.WriteFile(filepath.Join(trash, stampT+"-1", "extra.md"), nil, 0o600))
	v.RemoveEmptiedStamp(stampT, TrashDir+"/"+stampT+"/a.md")
	v.RemoveEmptiedStamp(stampT+"-1", TrashDir+"/"+stampT+"-1/a.md")
	v.RemoveEmptiedStamp(stampT+"-old.md", TrashDir+"/"+stampT+"-old.md")
	for p, want := range map[string]bool{stampT: false, stampT + "-1": true, "": true} {
		if _, err := os.Lstat(filepath.Join(trash, p)); (err == nil) != want {
			t.Fatalf("%q there %v, want %v", p, err == nil, want)
		}
	}
}

// TestObserveAt: every regular file at a path, the path itself or under it, hashed as Survey
// hashes; a symlink, a reserved name and nothing there give none.
func TestObserveAt(t *testing.T) {
	v, dir := newVault(t)
	must(t, os.MkdirAll(filepath.Join(dir, "d", "sub"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "d", "x.md"), []byte("x"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "d", "sub", "y.md"), []byte("y"), 0o600))
	must(t, os.Symlink(filepath.Join(dir, "notes", "a.md"), filepath.Join(dir, "d", "l.md")))
	must(t, os.Symlink(filepath.Join(dir, "notes", "a.md"), filepath.Join(dir, "l.md")))
	for p, want := range map[string][]string{
		"d":          {"d/sub/y.md", "d/x.md"},
		"notes/a.md": {"notes/a.md"},
		"l.md":       nil,
		"none":       nil,
	} {
		obs, err := v.ObserveAt(context.Background(), p)
		must(t, err)
		var got []string
		for _, o := range obs {
			if o.SHA256 == nil {
				t.Fatalf("%s: no hash", o.Path)
			}
			got = append(got, o.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("ObserveAt(%q) = %v, want %v", p, got, want)
		}
	}
}
