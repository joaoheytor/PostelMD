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

func (k *killedAt) CompleteMove(ctx context.Context, opID string, st map[string]sqlstore.FileStat, now time.Time) error {
	return k.at("complete", func() error { return k.SaveStore.CompleteMove(ctx, opID, st, now) })
}

// moveSteps is a move's vault steps: the rename, then the destination's folder's sync and the
// source's.
const moveSteps = 3

// TestMoveCrashEverywhere kills a move of a file, and of a folder of several files, at each
// of its vault steps n, then at each of its database points before and after the commit.
// After a process kill, and after a power loss at each vault step, the next start's recovery
// and sweep leave the move not applied (the item at its source, every row as it was) or
// applied (the item at its destination, every row there with its ID and generation + 1), and
// no intent. A move that answered is applied, even after a power loss right after it.
func TestMoveCrashEverywhere(t *testing.T) {
	for _, c := range moveCases {
		bothAny := false // a power loss left the item at both its source and its destination
		for n := 0; ; n++ {
			e, disk, before, answered := crashMove(t, c, n, "", nil)
			if !disk.Crashed() {
				t.Run(c.name+"/uninterrupted", func(t *testing.T) { e.checkMoveRecovered(t, c, before, answered, false) })
				e, disk, before, answered = crashMove(t, c, n, "", nil)
				both := e.loseInPlace(t, disk, c)
				t.Run(c.name+"/power loss after", func(t *testing.T) { e.checkMoveRecovered(t, c, before, answered, both && c.folder) })
				// A failed step returns before the loop counts it: these guards only matter
				// when everything passed.
				if n != moveSteps && !t.Failed() {
					t.Fatalf("%s: %d steps, want %d; the loop isn't killing every step", c.name, n, moveSteps)
				}
				// A file under two names is the table's "same inode / same inode" row, rolled
				// forward; a folder's second copy, written as Materialize writes it, has
				// another inode: the "another inode / same inode" row (a folder can't have two
				// names on disk, so its "same / same" flag is TestMoveTable's).
				if !bothAny && !t.Failed() {
					t.Fatalf("%s: no power loss left the item in both places", c.name)
				}
				break
			}
			t.Run(fmt.Sprintf("%s/process/step %d", c.name, n), func(t *testing.T) { e.checkMoveRecovered(t, c, before, answered, false) })
			e, disk, before, answered = crashMove(t, c, n, "", nil)
			both := e.loseInPlace(t, disk, c)
			bothAny = bothAny || both
			t.Run(fmt.Sprintf("%s/power loss/step %d", c.name, n), func(t *testing.T) {
				e.checkMoveRecovered(t, c, before, answered, both && c.folder)
			})
		}
		for _, point := range []string{"begin-before", "begin-after", "complete-before", "complete-after"} {
			e, _, before, answered := crashMove(t, c, -1, point, nil)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkMoveRecovered(t, c, before, answered, false) })
		}
	}
}

// crashMove runs c's move, killed at vault step n (-1: never) or at the database point point
// ("" for none). race, if not nil, runs once the intent is begun, before the rename. It
// returns e, the disk, the rows before, and whether the move answered success.
func crashMove(t *testing.T, c moveCase, n int, point string, race func(*env)) (*env, *faultfs.Disk, map[string]sqlstore.File, bool) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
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
	err = s.Move(ctx, c.from, c.to)
	_ = e.v.Close()
	killed := disk.Crashed() || gate.dead
	switch {
	case point != "" && !gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case err == nil && killed:
		t.Fatalf("n %d, %s: a killed move answered success", n, point)
	case err != nil && !killed && race == nil:
		t.Fatalf("n %d, %s: %v", n, point, err)
	case race != nil && !killed && !errors.Is(err, vault.ErrExists):
		t.Fatalf("n %d, %s: %v, want ErrExists", n, point, err)
	}
	return e, disk, before, err == nil
}

// checkMoveRecovered starts on e's vault (recovery, then the sweep) and checks the outcome
// (checkMoveOutcome).
func (e *env) checkMoveRecovered(t *testing.T, c moveCase, before map[string]sqlstore.File, answered, again bool) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	e.recover()
	spare, err := Remaining(ctx, e.db)
	must(t, err)
	must(t, e.v.Sweep(spare))
	e.checkMoveOutcome(t, c, before, answered, again)
}

// TestMoveCrashInItsRace kills a move whose destination an outside writer takes once the
// intent is begun (a file at a file's destination, a folder at a folder's), so the no-clobber
// rename fails, at each vault step n, then at each database point of its drop. The next start
// reaches the move table's "same inode / another inode" row and drops: the item stays at its
// source with its rows, and the outside item is left as it was.
func TestMoveCrashInItsRace(t *testing.T) {
	race := func(c moveCase) func(*env) {
		return func(e *env) {
			if c.folder {
				must(e.t, os.Mkdir(filepath.Join(e.dir, c.to), 0o700))
				return
			}
			e.write(c.to, "outside")
		}
	}
	for _, c := range moveCases {
		for n := 0; ; n++ {
			e, disk, before, _ := crashMove(t, c, n, "", race(c))
			if !disk.Crashed() {
				if n != 1 {
					t.Fatalf("%s: %d steps, want the rename's; the loop isn't killing the race", c.name, n)
				}
				break
			}
			t.Run(fmt.Sprintf("%s/step %d", c.name, n), func(t *testing.T) { e.checkMoveRaced(t, c, before) })
		}
		for _, point := range []string{"drop-before", "drop-after"} {
			e, _, before, _ := crashMove(t, c, -1, point, race(c))
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkMoveRaced(t, c, before) })
		}
	}
}

// checkMoveRaced starts on e's vault and checks a raced move's outcome: dropped, the outside
// item at the destination.
func (e *env) checkMoveRaced(t *testing.T, c moveCase, before map[string]sqlstore.File) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	tot := e.recover()
	if tot.RolledForward != 0 || tot.Flagged != 0 {
		t.Fatalf("recovery %+v; want the raced move dropped, if anything", tot)
	}
	if !e.exists(c.from) || !e.exists(c.to) || !c.folder && e.read(c.to) != "outside" {
		t.Fatal("the source or the outside destination changed")
	}
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	after := e.rows()
	for p, b := range before {
		if a := after[p]; a.ID != b.ID || a.Generation != b.Generation {
			t.Fatalf("%s's row %+v, was %+v", p, a, b)
		}
	}
}
