//go:build linux

package sql

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestExpireRecoveryCopies: the purge's expiry removes the recovery/ entries older than its
// cutoff, by each entry's own time, whole (an intent's copies, db rebuild's, a half-made copy),
// except those keep names; a newer one stays; a symlink goes as the link, its target kept;
// recovery/ missing has nothing to remove.
func TestExpireRecoveryCopies(t *testing.T) {
	state := t.TempDir()
	if n, err := ExpireRecoveryCopies(state, time.Now(), func(string) bool { return false }); n != 0 || err != nil {
		t.Fatalf("no recovery folder: %d, %v", n, err)
	}
	rec := filepath.Join(state, "recovery")
	now := time.Now()
	ages := map[string]time.Duration{"0123456789abcdef0123456789abcdef": 8 * 24 * time.Hour, "rebuild-20261101T000000Z": 30 * 24 * time.Hour,
		"fedcba9876543210fedcba9876543210": 6 * 24 * time.Hour, "flagged": 8 * 24 * time.Hour, ".x.temp.copying": 8 * 24 * time.Hour}
	for name, age := range ages {
		p := filepath.Join(rec, name)
		if name[0] == '.' {
			must(t, os.MkdirAll(rec, 0o700))
			must(t, os.WriteFile(p, []byte("half"), 0o600))
		} else {
			must(t, os.MkdirAll(p, 0o700))
			must(t, os.WriteFile(filepath.Join(p, "temp"), []byte("edit"), 0o600))
		}
		must(t, os.Chtimes(p, now.Add(-age), now.Add(-age)))
	}
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "kept.md"), []byte("kept"), 0o600))
	must(t, os.Symlink(outside, filepath.Join(rec, "link")))
	keep := func(name string) bool { return name == "flagged" }

	n, err := ExpireRecoveryCopies(state, now.Add(-CopiesKept), keep)
	must(t, err)
	left := names(t, rec)
	if n != 3 || len(left) != 3 || !left["fedcba9876543210fedcba9876543210"] || !left["flagged"] || !left["link"] {
		t.Fatalf("removed %d, left %v; want the three older than 7 days gone, the newer, the kept and the link left", n, left)
	}
	n, err = ExpireRecoveryCopies(state, now.Add(time.Hour), keep)
	must(t, err)
	if left := names(t, rec); n != 2 || len(left) != 1 || !left["flagged"] {
		t.Fatalf("removed %d, left %v; want only the kept one left", n, left)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "kept.md")); err != nil || string(b) != "kept" { //nolint:gosec // G304: the test's own folder
		t.Fatalf("the symlink's target: %q, %v; want it kept", b, err)
	}
}

func names(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	must(t, err)
	out := map[string]bool{}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}
