//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// mkTrash makes the folder name in e's trash, holding file if not "".
func (e *env) mkTrash(name, file string) {
	e.t.Helper()
	must(e.t, os.MkdirAll(filepath.Join(e.dir, vault.TrashDir, name), 0o700))
	if file != "" {
		e.write(vault.TrashDir+"/"+name+"/"+file, "x")
	}
}

// beginMoving commits a delete's intent and moving record for keep.md under stamp, as a delete
// does before its mkdir.
func (e *env) beginMoving(stamp string) {
	e.t.Helper()
	in := sqlstore.DeleteIntent{Path: "keep.md", Mechanism: sqlstore.MechanismNoReplace}
	must(e.t, e.db.BeginDelete(ctx, stamp, in, sqlstore.NewTrashItem{Name: "keep.md", OriginalPath: "keep.md", Kind: "file"}, t0))
}

// TestTheCleanupRemovesOnlyUnrecordedEmptyStampFolders: a round removes an empty stamp folder
// no record names (a restore or a delete that crashed left it), and keeps an empty one a record
// names (a delete before its rename), one that holds anything, and a folder no delete makes.
func TestTheCleanupRemovesOnlyUnrecordedEmptyStampFolders(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	const empty, full = "20261001T000000.000000000Z", "20261002T000000.000000000Z-1"
	e.mkTrash(empty, "")
	e.mkTrash(full, "x.md")
	e.mkTrash("junk", "")
	e.beginMoving(stampB)
	e.mkTrash(stampB, "")
	tot, err := e.purger().Round(ctx)
	must(t, err)
	if tot.Stamps != 1 || e.exists(vault.TrashDir+"/"+empty) {
		t.Fatalf("round %+v; want the unrecorded empty stamp folder removed", tot)
	}
	for _, kept := range []string{full, "junk", stampB} {
		if !e.exists(vault.TrashDir + "/" + kept) {
			t.Fatalf("%s was removed", kept)
		}
	}
	e.checkInTrash(t, c)
}

// TestTheCleanupNeverRemovesAFolderADeleteIsFilling: a delete that commits its record and makes
// its stamp folder after the cleanup started, before the cleanup holds the vault mutex, has its
// folder named by the records the cleanup reads under the mutex: it stays.
func TestTheCleanupNeverRemovesAFolderADeleteIsFilling(t *testing.T) {
	e := newMoveEnv(t)
	p := e.purger()
	p.beforeCleanup = func() {
		must(t, e.v.EnsureTrash())
		e.beginMoving(stampB)
		must(t, e.v.MkdirStamp(stampB))
	}
	tot, err := p.Round(ctx)
	must(t, err)
	if tot.Stamps != 0 || !e.exists(vault.TrashDir+"/"+stampB) {
		t.Fatalf("round %+v; the folder a delete is filling was removed", tot)
	}
}

// TestTheCleanupTakesTheVaultMutex: while a delete holds the vault mutex (between its record
// and its rename, its folder empty), the cleanup waits for it and removes nothing: given up, it
// returns its context's error.
func TestTheCleanupTakesTheVaultMutex(t *testing.T) {
	e := newMoveEnv(t)
	const empty = "20261001T000000.000000000Z"
	e.mkTrash(empty, "")
	gone, cancel := context.WithCancel(ctx)
	cancel()
	must(t, e.v.Locked(ctx, func() error {
		_, err := e.purger().removeEmptyStamps(gone)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cleanup while the mutex is held = %v, want it to wait", err)
		}
		return nil
	}))
	if !e.exists(vault.TrashDir + "/" + empty) {
		t.Fatal("the cleanup removed a folder without the vault mutex")
	}
	p := e.purger()
	p.now = func() time.Time { return t0 }
	if n, err := p.removeEmptyStamps(ctx); n != 1 || err != nil {
		t.Fatalf("cleanup = %d, %v; want the folder removed once the mutex is free", n, err)
	}
}
