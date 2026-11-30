//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

func (k *killedAt) BeginDelete(ctx context.Context, opID string, p sqlstore.DeleteIntent, item sqlstore.NewTrashItem, now time.Time) error {
	return k.at("begin", func() error { return k.SaveStore.BeginDelete(ctx, opID, p, item, now) })
}

func (k *killedAt) CompleteDelete(ctx context.Context, opID string, now time.Time) error {
	return k.at("complete", func() error { return k.SaveStore.CompleteDelete(ctx, opID, now) })
}

// deleteSteps is a delete's vault steps in a vault with no trash yet: the trash's mkdir and the
// vault root's sync, the stamp folder's mkdir and the trash's sync, the rename, then the stamp
// folder's sync and the item's folder's.
const deleteSteps = 7

// TestDeleteCrashEverywhere kills a delete of a file, and of a folder of several files, at each
// of its vault steps n, then at each of its database points before and after the commit.
// After a process kill, and after a power loss at each vault step, the next start's recovery
// and sweep leave the delete not applied (the item at its path, every row as it was, no record
// and no stamp folder) or applied (the item in the trash, every row under it tombstoned
// trashed, a trashed record), and no intent. A delete that answered is applied, even after a
// power loss right after it.
func TestDeleteCrashEverywhere(t *testing.T) {
	for _, c := range deleteCases {
		bothAny := false // a power loss left the item at both its path and in the trash
		n := 0
		for ; ; n++ {
			e, disk, before, answered := crashDelete(t, c, n, "", nil)
			if !disk.Crashed() {
				t.Run(c.name+"/uninterrupted", func(t *testing.T) { e.checkDeleteRecovered(t, c, before, answered, false) })
				e, disk, before, answered = crashDelete(t, c, n, "", nil)
				both := e.loseDeleteInPlace(t, disk, c)
				t.Run(c.name+"/power loss after", func(t *testing.T) {
					e.checkDeleteRecovered(t, c, before, answered, both && c.folder)
				})
				break
			}
			t.Run(fmt.Sprintf("%s/process/step %d", c.name, n), func(t *testing.T) {
				e.checkDeleteRecovered(t, c, before, answered, false)
			})
			e, disk, before, answered = crashDelete(t, c, n, "", nil)
			both := e.loseDeleteInPlace(t, disk, c)
			bothAny = bothAny || both
			t.Run(fmt.Sprintf("%s/power loss/step %d", c.name, n), func(t *testing.T) {
				e.checkDeleteRecovered(t, c, before, answered, both && c.folder)
			})
		}
		if n != deleteSteps {
			t.Fatalf("%s: %d steps, want %d; the loop isn't killing every step", c.name, n, deleteSteps)
		}
		// A file under two names is the table's "same / present / same" row, rolled forward; a
		// folder's second copy, written as Materialize writes it, has another inode: the
		// "another inode / present / same" row (a folder can't have two names on disk, so its
		// "same / present / same" flag is TestDeleteTable's).
		if !bothAny {
			t.Fatalf("%s: no power loss left the item in both places", c.name)
		}
		for _, point := range []string{"begin-before", "begin-after", "complete-before", "complete-after"} {
			e, _, before, answered := crashDelete(t, c, -1, point, nil)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkDeleteRecovered(t, c, before, answered, false) })
		}
	}
}

// crashDelete runs c's delete, killed at vault step n (-1: never) or at the database point
// point ("" for none), the trash not there yet. race, if not nil, runs once the intent is
// begun, before the mkdir. It returns e, the disk, the rows before, and whether the delete
// answered success.
func crashDelete(t *testing.T, c deleteCase, n int, point string, race func(*env)) (*env, *faultfs.Disk, map[string]sqlstore.File, bool) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
	_ = e.v.Close()
	if e.exists(vault.TrashDir) {
		t.Fatal("the vault has a trash already; the step count needs none")
	}
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	k := &killedAt{SaveStore: e.db, point: point, gate: gate}
	s := NewSaver(k, e.v)
	s.now = func() time.Time { return t0 }
	if race != nil {
		s.afterTemp = func() { race(e) }
	}
	name, err := s.Delete(ctx, c.path)
	_ = e.v.Close()
	killed := disk.Crashed() || gate.dead
	switch {
	case point != "" && !gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case err == nil && killed:
		t.Fatalf("n %d, %s: a killed delete answered success", n, point)
	case err != nil && !killed && race == nil:
		t.Fatalf("n %d, %s: %v", n, point, err)
	case race != nil && !killed && !errors.Is(err, vault.ErrBusy):
		t.Fatalf("n %d, %s: %v, want ErrBusy", n, point, err)
	case err == nil && name != stampA+"/"+filepath.Base(c.path):
		t.Fatalf("the delete answered %q", name)
	}
	return e, disk, before, err == nil
}

// checkDeleteRecovered starts on e's vault (recovery, then the sweep) and checks the outcome
// (checkDeleteOutcome).
func (e *env) checkDeleteRecovered(t *testing.T, c deleteCase, before map[string]sqlstore.File, answered, again bool) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	e.recover()
	spare, err := Remaining(ctx, e.db)
	must(t, err)
	must(t, e.v.Sweep(spare))
	e.checkDeleteOutcome(t, c, before, answered, again)
}

// TestDeleteCrashInItsRace kills a delete whose stamp folder an outside writer makes once the
// intent is begun (ADR-0033: the mkdir's EEXIST ends the intent as not applied), at each vault
// step n, then at each database point of its drop. The next start reaches the delete table's
// "same / present / absent" row and drops: the item stays at its path with its rows, the
// record goes, and the outside folder, empty, may be removed ("F removed only if empty").
func TestDeleteCrashInItsRace(t *testing.T) {
	race := func(e *env) { must(e.t, os.Mkdir(filepath.Join(e.dir, vault.TrashDir, stampA), 0o700)) }
	for _, c := range deleteCases {
		n := 0
		for ; ; n++ {
			e, disk, before, _ := crashDelete(t, c, n, "", race)
			if !disk.Crashed() {
				break
			}
			t.Run(fmt.Sprintf("%s/step %d", c.name, n), func(t *testing.T) { e.checkDeleteRaced(t, c, before) })
		}
		if n != 3 { // the trash's mkdir and sync, then the stamp folder's mkdir, which fails
			t.Fatalf("%s: %d steps, want the stamp folder's mkdir; the loop isn't killing the race", c.name, n)
		}
		for _, point := range []string{"drop-before", "drop-after"} {
			e, _, before, _ := crashDelete(t, c, -1, point, race)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkDeleteRaced(t, c, before) })
		}
	}
}

// checkDeleteRaced starts on e's vault and checks a raced delete's outcome: not applied.
func (e *env) checkDeleteRaced(t *testing.T, c deleteCase, before map[string]sqlstore.File) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	tot := e.recover()
	if tot.RolledForward != 0 || tot.Flagged != 0 {
		t.Fatalf("recovery %+v; want the raced delete dropped, if anything", tot)
	}
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	if !e.exists(c.path) || e.exists(c.entry()) || len(e.records()) != 0 {
		t.Fatalf("item there %v, in the trash %v, records %v; want it where it was, unrecorded",
			e.exists(c.path), e.exists(c.entry()), e.records())
	}
	e.checkRowsUnmoved(t, before)
}
