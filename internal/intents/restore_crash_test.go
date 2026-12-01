//go:build linux

package intents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

func (k *killedAt) BeginRestore(ctx context.Context, opID string, p sqlstore.RestoreIntent, now time.Time) error {
	return k.at("begin", func() error { return k.SaveStore.BeginRestore(ctx, opID, p, now) })
}

func (k *killedAt) CompleteRestore(ctx context.Context, opID string, files []sqlstore.NewFile, now time.Time) error {
	return k.at("complete", func() error { return k.SaveStore.CompleteRestore(ctx, opID, files, now) })
}

// restoreSteps is a restore's vault steps from a stamp folder: the rename, the destination's
// folder's sync and the stamp folder's, then the emptied stamp folder's removal and the
// trash's sync.
const restoreSteps = 5

// TestRestoreCrashEverywhere kills a restore of a file, and of a folder of several files, at
// each of its vault steps n, then at each of its database points before and after the commit.
// After a process kill, and after a power loss at each vault step, the next start's recovery
// leaves the restore not applied (the item in the trash, a trashed record, no row under its
// path) or applied (the item back, every file under it with a new ID, no record), and no
// intent. A restore that answered is applied, even after a power loss right after it. A power
// loss that leaves a folder at both places (faultfs's second copy has another inode, as a
// folder can't have two names on disk) is the table's "folder at both" row: flagged.
func TestRestoreCrashEverywhere(t *testing.T) {
	for _, c := range deleteCases {
		bothAny := false
		n := 0
		for ; ; n++ {
			e, disk, before, answered := crashRestore(t, c, n, "", nil)
			if !disk.Crashed() {
				t.Run(c.name+"/uninterrupted", func(t *testing.T) { e.checkRestoreRecovered(t, c, before, answered, false) })
				e, disk, before, answered = crashRestore(t, c, n, "", nil)
				both := e.loseRestoreInPlace(t, disk, c)
				t.Run(c.name+"/power loss after", func(t *testing.T) {
					e.checkRestoreRecovered(t, c, before, answered, both && c.folder)
				})
				break
			}
			t.Run(fmt.Sprintf("%s/process/step %d", c.name, n), func(t *testing.T) {
				e.checkRestoreRecovered(t, c, before, answered, false)
			})
			e, disk, before, answered = crashRestore(t, c, n, "", nil)
			both := e.loseRestoreInPlace(t, disk, c)
			bothAny = bothAny || both
			t.Run(fmt.Sprintf("%s/power loss/step %d", c.name, n), func(t *testing.T) {
				e.checkRestoreRecovered(t, c, before, answered, both && c.folder)
			})
		}
		if n != restoreSteps {
			t.Fatalf("%s: %d steps, want %d; the loop isn't killing every step", c.name, n, restoreSteps)
		}
		if !bothAny {
			t.Fatalf("%s: no power loss left the item in both places", c.name)
		}
		for _, point := range []string{"begin-before", "begin-after", "complete-before", "complete-after"} {
			e, _, before, answered := crashRestore(t, c, -1, point, nil)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkRestoreRecovered(t, c, before, answered, false) })
		}
	}
}

// TestRestoreCrashInItsRace kills a restore whose destination an outside writer fills once the
// intent is begun (ADR-0033's 409 race: the no-clobber rename fails and the intent is dropped),
// at its rename, then at each database point of its drop. The next start reaches the restore
// table's "same / another inode" row and drops: the item stays in the trash, its record
// trashed, and the other item stays.
func TestRestoreCrashInItsRace(t *testing.T) {
	for _, c := range deleteCases {
		race := func(e *env) { e.buildRestore(c, "same", "another") }
		n := 0
		for ; ; n++ {
			e, disk, _, _ := crashRestore(t, c, n, "", race)
			if !disk.Crashed() {
				break
			}
			t.Run(fmt.Sprintf("%s/step %d", c.name, n), func(t *testing.T) { e.checkRestoreRaced(t, c) })
		}
		if n != 1 { // the rename, which fails
			t.Fatalf("%s: %d steps, want the rename; the loop isn't killing the race", c.name, n)
		}
		for _, point := range []string{"drop-before", "drop-after"} {
			e, _, _, _ := crashRestore(t, c, -1, point, race)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkRestoreRaced(t, c) })
		}
	}
}

// crashRestore restores c's item, deleted as stampA, killed at vault step n (-1: never) or at
// the database point point ("" for none). race, if not nil, runs once the intent is begun,
// before the rename. It returns e, the disk, the rows before the delete, and whether the
// restore answered success. A restore killed once its completion committed (at the stamp
// folder's removal, which only logs a failure) answers success: it is complete.
func crashRestore(t *testing.T, c deleteCase, n int, point string, race func(*env)) (*env, *faultfs.Disk, map[string]sqlstore.File, bool) {
	t.Helper()
	e, before := trashedEnv(t, c)
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	k := &killedAt{SaveStore: e.db, point: point, gate: gate}
	s := NewSaver(k, e.v)
	s.newOpID = func() (string, error) { return opA, nil }
	if race != nil {
		s.afterTemp = func() { race(e) }
	}
	to, err := s.RestoreTrashed(ctx, stampA, c.folderOf(), "")
	_ = e.v.Close()
	killed := disk.Crashed() || gate.dead
	_, open := e.intent()
	switch {
	case point != "" && !gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case err == nil && killed && open:
		t.Fatalf("n %d, %s: a restore killed before its completion answered success", n, point)
	case err != nil && !killed && race == nil:
		t.Fatalf("n %d, %s: %v", n, point, err)
	case race != nil && !killed && err == nil:
		t.Fatalf("n %d, %s: a raced restore answered success", n, point)
	case err == nil && to != c.path:
		t.Fatalf("the restore answered %q", to)
	}
	return e, disk, before, err == nil
}

// checkRestoreRecovered starts on e's vault (recovery, then the sweep) and checks the outcome
// (checkRestoreOutcome), or, for a folder a power loss left at both places, that the restore
// is flagged with its record restoring.
func (e *env) checkRestoreRecovered(t *testing.T, c deleteCase, before map[string]sqlstore.File, answered, folderAtBoth bool) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	tot := e.recover()
	spare, err := Remaining(ctx, e.db)
	must(t, err)
	must(t, e.v.Sweep(spare))
	if folderAtBoth {
		if in, open := e.intent(); tot.Flagged != 1 || !open || !in.Flagged || e.records()[stampA].State != "restoring" {
			t.Fatalf("recovery %+v, records %v; want the restore of a folder at both places flagged", tot, e.records())
		}
		return
	}
	e.checkRestoreOutcome(t, c, before, answered)
}

// checkRestoreRaced starts on e's vault and checks a raced restore's outcome: not applied, the
// other item at the destination left as it is.
func (e *env) checkRestoreRaced(t *testing.T, c deleteCase) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	if tot := e.recover(); tot.RolledForward != 0 || tot.Flagged != 0 {
		t.Fatalf("recovery %+v; want the raced restore dropped, if anything", tot)
	}
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	if !e.exists(c.entry()) || !e.exists(c.path) || e.records()[stampA].State != "trashed" {
		t.Fatalf("in the trash %v, other item there %v, record %+v; want the item in the trash, its record trashed",
			e.exists(c.entry()), e.exists(c.path), e.records()[stampA])
	}
	if !c.folder && e.read(c.path) != "outside" {
		t.Fatal("the other item changed")
	}
}
