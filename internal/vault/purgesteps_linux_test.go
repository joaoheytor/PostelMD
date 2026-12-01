//go:build linux

package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestThePurgeTakesOnlyARecordsEntry: an entry read from the database is removed only if it is
// the one a record with that op ID names (ADR-0048's checkEntry): anything else, a path
// outside the trash included, is ErrNotFound before any I/O, and nothing is removed.
func TestThePurgeTakesOnlyARecordsEntry(t *testing.T) {
	v, dir := newVault(t)
	must(t, os.MkdirAll(filepath.Join(dir, TrashDir, stampT), 0o700))
	for _, c := range []struct{ op, entry string }{
		{stampT, "notes/a.md"},
		{stampT, TrashDir + "/" + stampT},
		{stampT, TrashDir + "/" + stampT + "/.."},
		{"..", TrashDir + "/../notes"},
		{stampT + "-1", TrashDir + "/" + stampT + "/a.md"},
	} {
		if err := v.PurgeEntry(context.Background(), c.op, c.entry); !errors.Is(err, ErrNotFound) {
			t.Fatalf("PurgeEntry(%q, %q) = %v, want ErrNotFound", c.op, c.entry, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "notes", "a.md")); err != nil {
		t.Fatalf("a note outside the trash: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, TrashDir, stampT)); err != nil {
		t.Fatalf("the stamp folder: %v", err)
	}
}

// TestThePurgeStopsWhenCancelled: a purge whose context has ended (the server stopping)
// removes nothing more; calling it again resumes it.
func TestThePurgeStopsWhenCancelled(t *testing.T) {
	v, dir := newVault(t)
	entry := TrashDir + "/" + stampT + "/notes"
	must(t, os.MkdirAll(filepath.Join(dir, entry, "sub"), 0o700))
	must(t, os.WriteFile(filepath.Join(dir, entry, "sub", "c.md"), []byte("c"), 0o600))
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.PurgeEntry(cancelled, stampT, entry); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled purge = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(dir, entry, "sub", "c.md")); err != nil {
		t.Fatalf("a cancelled purge removed a file: %v", err)
	}
	must(t, v.PurgeEntry(context.Background(), stampT, entry))
	if _, err := os.Lstat(filepath.Join(dir, TrashDir, stampT)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stamp folder after the purge: %v", err)
	}
}

// TestTheCleanupTakesOnlyEmptyStampFolders: the cleanup of unrecorded stamp folders removes an
// empty folder with a stamp's name, and never a file with one, a folder with another name, a
// folder with something in it, or a recorded one.
func TestTheCleanupTakesOnlyEmptyStampFolders(t *testing.T) {
	v, dir := newVault(t)
	trash := filepath.Join(dir, TrashDir)
	for _, d := range []string{stampT, stampT + "-1", stampT + "-2", "keep", stampT + "-3/x"} {
		must(t, os.MkdirAll(filepath.Join(trash, d), 0o700))
	}
	must(t, os.WriteFile(filepath.Join(trash, stampT+"-4"), nil, 0o600)) // a file
	n, err := v.RemoveUnrecordedStamps(context.Background(), func() (map[string]bool, error) {
		return map[string]bool{stampT + "-2": true}, nil
	})
	must(t, err)
	left, err := os.ReadDir(trash)
	must(t, err)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	want := []string{stampT + "-2", stampT + "-3", stampT + "-4", "keep"}
	if n != 2 || len(names) != len(want) {
		t.Fatalf("removed %d, left %v; want %v", n, names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("removed %d, left %v; want %v", n, names, want)
		}
	}
}

// TestTrashLogIDNamesNoItem: a stamp folder's op ID is logged as it is; an old-layout entry's,
// which holds the item's name, by its stamp alone.
func TestTrashLogIDNamesNoItem(t *testing.T) {
	for _, c := range []struct {
		op       string
		imported bool
		want     string
	}{
		{stampT, false, stampT},
		{stampT, true, stampT},
		{stampT + "-2", false, stampT + "-2"},
		{stampT + "-2024", true, stampT + "-*"}, // an imported v0.1 item named "2024"
		{stampT + "-plan.md", true, stampT + "-*"},
		{stampT + "-plan.md", false, stampT + "-*"},
		{"notes", false, "?"},
	} {
		if got := TrashLogID(c.op, c.imported); got != c.want {
			t.Fatalf("TrashLogID(%q, %v) = %q, want %q", c.op, c.imported, got, c.want)
		}
	}
}
