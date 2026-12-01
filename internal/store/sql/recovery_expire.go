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
// decides on, ADR-0049). Each goes whole, a symlink as the link itself, and recovery/ is
// synced once after. It returns how many it removed. No recovery/, or one that isn't a folder,
// has nothing to remove. Every step goes through an os.Root on recovery/ itself, checked to be
// the folder first read: a recovery/ swapped for a symlink meanwhile is never followed, and
// nothing outside it is read or removed. Only start-up recovery and the offline commands write
// copies, never the running server, so nothing writes into a folder this removes.
func ExpireRecoveryCopies(stateDir string, before time.Time, keep func(name string) bool) (int, error) {
	root, err := openRecovery(stateDir)
	if root == nil || err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return 0, fmt.Errorf("sql: read the recovery folder: %w", err)
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return 0, fmt.Errorf("sql: read the recovery folder: %w", err)
	}
	removed := 0
	for _, name := range names {
		info, err := root.Lstat(name) // a symlink's own time
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, fmt.Errorf("sql: read a recovery copy's time: %w", err)
		}
		if !info.ModTime().Before(before) || keep(name) {
			continue
		}
		if err := root.RemoveAll(name); err != nil {
			return removed, fmt.Errorf("sql: remove an expired recovery copy: %w", err)
		}
		removed++
	}
	if removed == 0 {
		return 0, nil
	}
	if err := dir.Sync(); err != nil {
		return removed, fmt.Errorf("sql: sync the recovery folder: %w", err)
	}
	return removed, nil
}

// openRecovery opens stateDir's recovery/ as a root, nil when there is none or it isn't a
// folder (a symlink included). The root must be the folder the Lstat saw, or nothing is done.
func openRecovery(stateDir string) (*os.Root, error) {
	rec := filepath.Join(stateDir, "recovery")
	fi, err := os.Lstat(rec)
	if errors.Is(err, os.ErrNotExist) || err == nil && !fi.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sql: read the recovery folder: %w", err)
	}
	root, err := os.OpenRoot(rec)
	if err != nil {
		return nil, fmt.Errorf("sql: open the recovery folder: %w", err)
	}
	if st, err := root.Stat("."); err != nil || !os.SameFile(fi, st) {
		_ = root.Close()
		return nil, nil // swapped since the Lstat: leave it for the next round
	}
	return root, nil
}

// TouchIntentCopies sets the time of intent opID's recovery/<op-id>/ folder to now, durably,
// so its 7 days (ExpireRecoveryCopies) count from the resolve that ends the intent, not from
// when recovery made the copies (ADR-0049). No folder there, or something else (a symlink is
// never followed), has nothing to touch.
func TouchIntentCopies(stateDir, opID string, now time.Time) error {
	if IntentCopies(stateDir, opID) == "" { // a plain name, and a folder read without following
		return nil
	}
	root, err := openRecovery(stateDir)
	if root == nil || err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Lstat(opID); err != nil || !fi.IsDir() {
		return nil // gone or swapped since: nothing of the intent's to touch
	}
	if err := root.Chtimes(opID, now, now); err != nil {
		return fmt.Errorf("sql: set the time of an intent's recovery copies: %w", err)
	}
	d, err := root.Open(opID)
	if err != nil {
		return fmt.Errorf("sql: sync an intent's recovery copies: %w", err)
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
