//go:build linux

package intents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// noSyncAfterRename fails every folder sync, while on, once a rename has run: a delete's mkdir
// and the trash's sync go through, and its rename stays in the page cache only, as a process
// killed between the rename and its syncs leaves it.
type noSyncAfterRename struct {
	*faultfs.Disk
	renamed, on bool
}

func (h *noSyncAfterRename) Before(op fs.Op) error {
	if h.on && h.renamed && op.Kind == fs.OpSyncDir {
		return errNoSync
	}
	return h.Disk.Before(op)
}

func (h *noSyncAfterRename) After(op fs.Op, err error) {
	if h.on && err == nil && op.Kind == fs.OpRenameNoReplace {
		h.renamed = true
	}
	h.Disk.After(op, err)
}

// TestADeletesRollForwardIsDurable is TestARollForwardIsDurable for a delete, of a file and of
// a folder: a delete whose rename landed but whose folder syncs didn't run leaves its intent
// open, and recovery syncs the stamp folder and the item's old folder before CompleteDelete
// commits, so a power loss then can't leave the IDs tombstoned and the record trashed while
// the item is back at its path. The crash loops start from a durable rename and can't catch a
// missing sync here.
func TestADeletesRollForwardIsDurable(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			_ = e.v.Close()
			disk, err := faultfs.New(e.dir, faultfs.Never)
			must(t, err)
			h := &noSyncAfterRename{Disk: disk}
			e.v, err = vault.Open(e.dir, fs.WithHook(h))
			must(t, err)
			h.on = true // after Open's rename probe
			s, _ := e.saver()
			s.now = func() time.Time { return t0 }
			if _, err := s.Delete(ctx, c.path); !errors.Is(err, errNoSync) {
				t.Fatalf("the delete's syncs: %v, want them refused", err)
			}
			if lost := whereDeleted(disk, c); lost != "path" {
				t.Fatalf("a power loss before recovery keeps the item at %s; the test needs its rename unsynced", lost)
			}
			h.on = false
			atCommit := "not committed"
			e.wrap = func(s Store) Store {
				return completingDelete{Store: s, at: func() { atCommit = whereDeleted(disk, c) }}
			}
			if tot := e.recover(); tot.RolledForward != 1 {
				t.Fatalf("totals %+v, want one rolled forward", tot)
			}
			if atCommit != "trash" {
				t.Fatalf("a power loss as the completion committed would keep the item at %s, its IDs tombstoned", atCommit)
			}
		})
	}
}

// whereDeleted says where a power loss now would keep c's item: "path", "trash", or both.
func whereDeleted(disk *faultfs.Disk, c deleteCase) string {
	pl, key := disk.AfterPowerLoss(), func(p string) string { return p }
	if c.folder {
		key = func(p string) string { return p + "/" }
	}
	_, s := pl[key(c.path)]
	_, d := pl[key(c.entry())]
	switch {
	case s && d:
		return "both"
	case s:
		return "path"
	case d:
		return "trash"
	}
	return "neither"
}

// TestAResolvedDeleteIsDurable: resolve of a flagged delete found applied syncs the trash
// before ResolveDelete commits (ADR-0047), so a power loss then can't leave the record trashed
// and the IDs tombstoned while the item is back at its path. The delete's rename is left
// unsynced (a process killed before its syncs), and the intent is flagged by hand to reach
// resolve with that disk.
func TestAResolvedDeleteIsDurable(t *testing.T) {
	for _, c := range deleteCases {
		t.Run(c.name, func(t *testing.T) {
			e := newMoveEnv(t)
			_ = e.v.Close()
			disk, err := faultfs.New(e.dir, faultfs.Never)
			must(t, err)
			h := &noSyncAfterRename{Disk: disk}
			e.v, err = vault.Open(e.dir, fs.WithHook(h))
			must(t, err)
			h.on = true // after Open's rename probe
			s, _ := e.saver()
			s.now = func() time.Time { return t0 }
			if _, err := s.Delete(ctx, c.path); !errors.Is(err, errNoSync) {
				t.Fatalf("the delete's syncs: %v, want them refused", err)
			}
			if lost := whereDeleted(disk, c); lost != "path" {
				t.Fatalf("a power loss before resolve keeps the item at %s; the test needs its rename unsynced", lost)
			}
			h.on = false
			must(t, e.db.Flag(ctx, stampA))
			atCommit := "not committed"
			e.wrap = func(s Store) Store {
				return resolvingDelete{Store: s, at: func() { atCommit = whereDeleted(disk, c) }}
			}
			_, err = e.resolveID(stampA)
			must(t, err)
			if atCommit != "trash" {
				t.Fatalf("a power loss at resolve's commit keeps the item at %s, its record trashed", atCommit)
			}
		})
	}
}

// resolvingDelete runs at when a ResolveDelete has committed.
type resolvingDelete struct {
	Store
	at func()
}

func (r resolvingDelete) ResolveDelete(ctx context.Context, opID string, applied bool, now time.Time) error {
	err := r.Store.ResolveDelete(ctx, opID, applied, now)
	if err == nil {
		r.at()
	}
	return err
}

// completingDelete runs at when a CompleteDelete has committed.
type completingDelete struct {
	Store
	at func()
}

func (c completingDelete) CompleteDelete(ctx context.Context, opID string, now time.Time) error {
	err := c.Store.CompleteDelete(ctx, opID, now)
	if err == nil {
		c.at()
	}
	return err
}
