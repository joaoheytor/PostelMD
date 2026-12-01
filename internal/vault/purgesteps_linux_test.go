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

// TestTrashLogIDNamesNoItem: a stamp folder's op ID is logged as it is; an old-layout entry's,
// which holds the item's name, by its stamp alone.
func TestTrashLogIDNamesNoItem(t *testing.T) {
	for op, want := range map[string]string{
		stampT:              stampT,
		stampT + "-2":       stampT + "-2",
		stampT + "-plan.md": stampT + "-*",
		"notes":             "?",
	} {
		if got := TrashLogID(op); got != want {
			t.Fatalf("TrashLogID(%q) = %q, want %q", op, got, want)
		}
	}
}
