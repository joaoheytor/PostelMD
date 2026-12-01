//go:build linux

package sql

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CopiesKept is how long the state directory's recovery/ copies are kept (ADR-0033's Common
// rules, after ADR-0003): counted from each entry's own time.
const CopiesKept = 7 * 24 * time.Hour

// ExpireRecoveryCopies removes from stateDir's recovery/ every entry (an intent's
// recovery/<op-id>/, db rebuild's recovery/rebuild-*/, a copy a crash left half made) whose
// own modification time, read without following a symlink, is before before, except one whose
// name keep reports (an intent still open or flagged: its copies are what the operator
// decides on, ADR-0049). Each goes whole, a symlink as the link itself (os.RemoveAll never
// follows one), and recovery/ is synced once after. It returns how many it removed. No
// recovery/, or one that isn't a folder, has nothing to remove. Only start-up recovery and
// the offline commands write copies, never the running server, so nothing writes into a
// folder this removes.
func ExpireRecoveryCopies(stateDir string, before time.Time, keep func(name string) bool) (int, error) {
	rec := filepath.Join(stateDir, "recovery")
	fi, err := os.Lstat(rec)
	if errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir() {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("sql: read the recovery folder: %w", err)
	}
	entries, err := os.ReadDir(rec)
	if err != nil {
		return 0, fmt.Errorf("sql: read the recovery folder: %w", err)
	}
	removed := 0
	for _, e := range entries {
		info, err := e.Info() // lstat: a symlink's own time
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, fmt.Errorf("sql: read a recovery copy's time: %w", err)
		}
		if !info.ModTime().Before(before) || keep(e.Name()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(rec, e.Name())); err != nil {
			return removed, fmt.Errorf("sql: remove an expired recovery copy: %w", err)
		}
		removed++
	}
	if removed == 0 {
		return 0, nil
	}
	return removed, syncDir(rec + "/.") // the folder holding rec/. is rec itself
}
