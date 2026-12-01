//go:build linux

package intents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// unsyncedRestore restores c's trashed item on a vault whose folder syncs fail once the
// restore's rename has run (noSyncAfterRename): the rename stays in the page cache only, as a
// process killed between the rename and its syncs leaves it, and the intent stays open. It
// checks a power loss now would put the item back in the trash, and returns the disk.
func unsyncedRestore(t *testing.T, e *env, c deleteCase) *faultfs.Disk {
	t.Helper()
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, faultfs.Never)
	must(t, err)
	h := &noSyncAfterRename{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(h))
	must(t, err)
	h.on = true // after Open's rename probe
	s, _ := e.saver()
	if _, err := s.RestoreTrashed(ctx, stampA, c.folderOf(), ""); !errors.Is(err, errNoSync) {
		t.Fatalf("the restore's syncs: %v, want them refused", err)
	}
	if lost := whereRestored(disk, c); lost != "trash" {
		t.Fatalf("a power loss now keeps the item at %s; the test needs its rename unsynced", lost)
	}
	h.on = false
	return disk
}

// TestARestoresRollForwardIsDurable is TestARollForwardIsDurable for a restore, of a file and
// of a folder: a restore whose rename landed but whose folder syncs didn't run leaves its
// intent open, and recovery syncs the destination's folder and the stamp folder before
// CompleteRestore commits, so a power loss then can't leave the record dropped and new IDs
// given while the item is back in the trash. The crash loops start from a durable rename and
// can't catch a missing sync here.
func TestARestoresRollForwardIsDurable(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e, _ := trashedEnv(t, c)
			disk := unsyncedRestore(t, e, c)
			atCommit := "not committed"
			e.wrap = func(s Store) Store {
				return committing{Store: s, at: func() { atCommit = whereRestored(disk, c) }}
			}
			if tot := e.recover(); tot.RolledForward != 1 {
				t.Fatalf("totals %+v, want one rolled forward", tot)
			}
			if atCommit != "destination" {
				t.Fatalf("a power loss as the completion committed would keep the item at %s, its record dropped", atCommit)
			}
		})
	}
}

// TestAResolvedRestoreIsDurable: resolve of a flagged restore found applied syncs the
// destination's folder and the stamp folder before ResolveRestore commits (ADR-0048), so a
// power loss then can't leave the record dropped while the item is back in the trash. The
// restore's rename is left unsynced, and the intent is flagged by hand to reach resolve with
// that disk.
func TestAResolvedRestoreIsDurable(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e, _ := trashedEnv(t, c)
			disk := unsyncedRestore(t, e, c)
			must(t, e.db.Flag(ctx, opA))
			atCommit := "not committed"
			e.wrap = func(s Store) Store {
				return committing{Store: s, at: func() { atCommit = whereRestored(disk, c) }}
			}
			res, err := e.resolve()
			must(t, err)
			if !res.Applied || atCommit != "destination" {
				t.Fatalf("resolution %+v; a power loss at resolve's commit keeps the item at %s", res, atCommit)
			}
		})
	}
}

// whereRestored says where a power loss now would keep c's item: "trash", "destination",
// "both" or "neither".
func whereRestored(disk *faultfs.Disk, c deleteCase) string {
	pl, key := disk.AfterPowerLoss(), func(p string) string { return p }
	if c.folder {
		key = func(p string) string { return p + "/" }
	}
	_, e := pl[key(c.entry())]
	_, d := pl[key(c.path)]
	switch {
	case e && d:
		return "both"
	case e:
		return "trash"
	case d:
		return "destination"
	}
	return "neither"
}

// committing runs at when a CompleteRestore or a ResolveRestore has committed.
type committing struct {
	Store
	at func()
}

func (c committing) CompleteRestore(ctx context.Context, opID string, files []sqlstore.NewFile, now time.Time) error {
	err := c.Store.CompleteRestore(ctx, opID, files, now)
	if err == nil {
		c.at()
	}
	return err
}

func (c committing) ResolveRestore(ctx context.Context, opID string, r sqlstore.RestoreResolution, now time.Time) error {
	err := c.Store.ResolveRestore(ctx, opID, r, now)
	if err == nil {
		c.at()
	}
	return err
}
