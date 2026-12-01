//go:build linux

package vault

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const stampT = "20261118T090000.000000000Z"

// TestADeletesStepsTakeOnlyAStamp: an op ID read from the database names a path in the trash
// only if it is a stamp folder's name (ADR-0022): anything else, ".." included, is ErrNotFound
// before any I/O, so recovery flags it and nothing outside the trash is touched.
func TestADeletesStepsTakeOnlyAStamp(t *testing.T) {
	v, dir := newVault(t)
	for _, bad := range []string{"..", ".", "", "x", stampT + "/x", stampT + "-0", "20261118T090000Z"} {
		if err := v.MkdirStamp(bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("MkdirStamp(%q) = %v, want ErrNotFound", bad, err)
		}
		if _, _, err := v.TrashedAt("notes/a.md", bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("TrashedAt(%q) = %v, want ErrNotFound", bad, err)
		}
		if err := v.RemoveEmptyStamp(bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RemoveEmptyStamp(%q) = %v, want ErrNotFound", bad, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "a.md")); err != nil {
		t.Fatal(err)
	}
	if got := TrashStamp(time.Date(2026, 11, 18, 6, 0, 0, 0, time.FixedZone("BRT", -3*3600)), 2); got != stampT+"-2" {
		t.Fatalf("TrashStamp = %q, want the UTC stamp, -2", got)
	}
}

// TestRemoveEmptyStamp: the drop's "F removed only if empty" (ADR-0033): an empty stamp folder
// goes; one holding anything, a file in its place, or nothing there, stays as it is with no
// error, so a drop can always end its intent.
func TestRemoveEmptyStamp(t *testing.T) {
	v, dir := newVault(t)
	trash := filepath.Join(dir, TrashDir)
	must(t, os.MkdirAll(filepath.Join(trash, stampT+"-1"), 0o700))
	must(t, os.WriteFile(filepath.Join(trash, stampT+"-1", "x.md"), nil, 0o600))
	must(t, os.WriteFile(filepath.Join(trash, stampT+"-2"), nil, 0o600))
	must(t, os.Mkdir(filepath.Join(trash, stampT), 0o700))
	for _, s := range []string{stampT, stampT + "-1", stampT + "-2", stampT + "-3"} {
		must(t, v.RemoveEmptyStamp(s))
	}
	for s, want := range map[string]bool{stampT: false, stampT + "-1": true, stampT + "-2": true} {
		if _, err := os.Lstat(filepath.Join(trash, s)); (err == nil) != want {
			t.Fatalf("%s there %v, want %v", s, err == nil, want)
		}
	}
}

// TestUnlinkDeletedSecondName unlinks the item's path only when it is the same file as the
// entry in the trash, never a folder or another file.
func TestUnlinkDeletedSecondName(t *testing.T) {
	v, dir := newVault(t)
	stamp := filepath.Join(dir, TrashDir, stampT)
	must(t, os.MkdirAll(stamp, 0o700))
	must(t, os.WriteFile(filepath.Join(stamp, "a.md"), []byte("other"), 0o600))
	if err := v.UnlinkDeletedSecondName("notes/a.md", stampT); err == nil {
		t.Fatal("another file was unlinked as a second name")
	}
	must(t, os.Remove(filepath.Join(stamp, "a.md")))
	must(t, os.Link(filepath.Join(dir, "notes", "a.md"), filepath.Join(stamp, "a.md")))
	must(t, v.UnlinkDeletedSecondName("notes/a.md", stampT))
	if _, err := os.Lstat(filepath.Join(dir, "notes", "a.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the second name: %v", err)
	}
}

// TestRecordedEntry: a trash record's entry and its exact path, in either layout (ADR-0022's
// <stamp>/<name>, the old <stamp>-<name>), and nothing for a record whose op ID or name no
// layout makes. The old layout is only an imported record's (ADR-0031): a delete's record
// names <stamp>/<name> alone, so its stamp folder <stamp>-1 (with its recorded entry gone, and
// another one in it) is never taken for an old-layout item named "1". A symlink or special
// file holds nothing a restore takes: nothing, never followed (ADR-0048).
func TestRecordedEntry(t *testing.T) {
	v, dir := newVault(t)
	trash := filepath.Join(dir, TrashDir)
	must(t, os.MkdirAll(filepath.Join(trash, stampT, "dir"), 0o700))
	must(t, os.WriteFile(filepath.Join(trash, stampT+"-old.md"), []byte("12345"), 0o600))
	must(t, os.MkdirAll(filepath.Join(trash, stampT+"-1", "other"), 0o700))
	must(t, os.Symlink(filepath.Join(dir, "notes", "a.md"), filepath.Join(trash, stampT, "link.md")))
	must(t, os.Symlink(filepath.Join(dir, "notes"), filepath.Join(trash, stampT+"-link")))
	for _, c := range []struct {
		op, name     string
		imported     bool
		present, dir bool
		entry        string // under the trash; "" for none
	}{
		{stampT, "dir", false, true, true, stampT + "/dir"},
		{stampT, "dir", true, true, true, stampT + "/dir"},
		{stampT + "-old.md", "old.md", true, true, false, stampT + "-old.md"},
		{stampT + "-old.md", "old.md", false, false, false, ""},
		{stampT + "-1", "1", true, true, true, stampT + "-1"},
		{stampT + "-1", "1", false, false, false, ""},
		{stampT, "link.md", false, false, false, ""},
		{stampT + "-link", "link", true, false, false, ""},
		{stampT, "none", false, false, false, ""},
		{stampT + "-old.md", "other.md", true, false, false, ""},
		{"..", "notes", true, false, false, ""},
		{stampT, "..", true, false, false, ""},
		{stampT, "dir/..", true, false, false, ""},
	} {
		entry, it, err := v.RecordedEntry(c.op, c.name, c.imported)
		must(t, err)
		want := ""
		if c.entry != "" {
			want = TrashDir + "/" + c.entry
		}
		if it.Present != c.present || it.Dir != c.dir || entry != want || c.present && !c.dir && it.Stat.Size != 5 {
			t.Fatalf("RecordedEntry(%q, %q, imported %v) = %q, %+v; want %q", c.op, c.name, c.imported, entry, it, want)
		}
	}
}
