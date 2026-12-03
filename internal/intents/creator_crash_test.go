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

func (k *killedAt) CompleteCreate(ctx context.Context, opID string, st sqlstore.FileStat, now time.Time) (string, error) {
	var id string
	return id, k.at("complete", func() (err error) { id, err = k.SaveStore.CompleteCreate(ctx, opID, st, now); return err })
}

// TestCreateCrashEverywhere kills a create of notes/b.md at each of its vault steps n, then
// at each of its database points before and after the commit. After a process kill, and
// after a power loss at each vault step, the next start's recovery and sweep leave b.md
// either absent with no row, or created with a new ID at generation 1, and no intent and no
// temp. A create that answered is there, even after a power loss right after it.
func TestCreateCrashEverywhere(t *testing.T) {
	for n := 0; ; n++ {
		e, disk := crashCreate(t, n, "")
		if !disk.Crashed() {
			t.Run("uninterrupted", func(t *testing.T) { e.checkCreated(t, e.dir, true) })
			e, disk = crashCreate(t, n, "")
			lost := filepath.Join(t.TempDir(), "vault")
			must(t, disk.Materialize(lost))
			t.Run("power loss after", func(t *testing.T) { e.checkCreated(t, lost, true) })
			if n < 4 {
				t.Fatalf("%d steps; the loop isn't killing anything", n)
			}
			break
		}
		t.Run(fmt.Sprintf("process/step %d", n), func(t *testing.T) { e.checkCreated(t, e.dir, false) })
		e, disk = crashCreate(t, n, "")
		lost := filepath.Join(t.TempDir(), "vault")
		must(t, disk.Materialize(lost))
		t.Run(fmt.Sprintf("power loss/step %d", n), func(t *testing.T) { e.checkCreated(t, lost, false) })
	}
	for _, point := range []string{"begin-before", "begin-after", "complete-before", "complete-after"} {
		e, _ := crashCreate(t, -1, point)
		t.Run(point, func(t *testing.T) { e.checkCreated(t, e.dir, false) })
	}
}

// crashCreate creates notes/b.md holding "new", killed at vault step n (-1: never) or at the
// database point point ("" for none).
func crashCreate(t *testing.T, n int, point string) (*env, *faultfs.Disk) {
	t.Helper()
	e, disk, s := crashEnv(t, n, point)
	_, err := s.Create(ctx, "notes/b.md", []byte("new"))
	_ = e.v.Close()
	killed := disk.Crashed() || s.db.(*killedAt).gate.dead
	switch {
	case point != "" && !s.db.(*killedAt).gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case err == nil && killed:
		t.Fatalf("n %d, %s: a killed create answered success", n, point)
	case err != nil && !killed:
		t.Fatalf("n %d, %s: %v", n, point, err)
	}
	return e, disk
}

// crashEnv is a fresh env whose vault runs on a faultfs Disk killed at step n, and a Saver
// whose database is killed at point.
func crashEnv(t *testing.T, n int, point string) (*env, *faultfs.Disk, *Saver) {
	t.Helper()
	e := newEnv(t)
	e.base = e.row()
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	s := NewSaver(&killedAt{SaveStore: e.db, point: point, gate: gate}, e.v)
	s.newOpID = func() (string, error) { return opA, nil }
	return e, disk, s
}

// checkCreated starts on the vault at dir (recovery, then the sweep) and checks that b.md is
// absent with no row or holds "new" with a new ID at generation 1 (created, when the create
// answered), a.md's row as it was, and no intent and no temp.
func (e *env) checkCreated(t *testing.T, dir string, created bool) {
	e.t = t
	// A power loss after a completed create leaves a copy whose stat differs from the row's
	// (the copy is a new file): the scan re-hashes it, finds the row's hash and bumps nothing.
	keptStat := !created || dir == e.dir
	var err error
	e.v, err = vault.Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	e.dir = dir
	e.recover()
	spare, err := Remaining(ctx, e.db)
	must(t, err)
	must(t, e.v.Sweep(spare))
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	e.noTemp()
	r, row := e.rowAt("notes/b.md")
	switch {
	case e.exists("notes/b.md"):
		if b := e.read("notes/b.md"); b != "new" || !row || r.Generation != 1 || string(r.SHA256) != string(sum("new")) ||
			keptStat && r.Stat != e.statOf("notes/b.md") {
			t.Fatalf("b.md holds %q; its row %+v (there %v); want the new bytes at generation 1", b, r, row)
		}
	case created:
		t.Fatal("a create that answered success left no b.md")
	case row:
		t.Fatalf("no b.md, but a row %+v", r)
	}
	if a, _ := e.rowAt("notes/a.md"); a.ID != e.base.ID || a.Generation != e.base.Generation {
		t.Fatalf("a.md's row %+v changed", a)
	}
}

// TestCreateCrashInItsRace kills a create whose destination an outside writer creates once
// the temp is written, so the no-clobber rename fails, at each vault step n, then at each
// database point of its drop, under the process-kill model. The outside file holds other
// bytes, or the same ones. The next start reaches the create table's row for that state: a
// kill before the temp's removal leaves the content complete in the temp, which recovery
// keeps in recovery/ when b.md holds other bytes (drop, keeping the temp); with the same
// bytes, or after the removal, recovery drops (or, for the same bytes and no temp left, rolls
// forward, which gives the outside file the ID the scan would). b.md stays as written. In
// the stale cases the create goes to notes/a.md, whose file went with its row still there:
// once the outside file is there, every end of the create vacates that row (ADR-0050).
func TestCreateCrashInItsRace(t *testing.T) {
	for _, c := range []struct{ outside, dest string }{
		{"other", "notes/b.md"}, {"new", "notes/b.md"}, {"other", "notes/a.md"}, {"new", "notes/a.md"},
	} {
		name := c.outside
		if c.dest == "notes/a.md" {
			name += " over a stale row"
		}
		keptAny := false
		for n := 0; ; n++ {
			e, disk, raced := crashCreateRace(t, n, "", c.outside, c.dest)
			if !disk.Crashed() {
				if n < 3 || !raced {
					t.Fatalf("%s: %d steps, raced %v; the loop isn't killing the race", name, n, raced)
				}
				break
			}
			t.Run(fmt.Sprintf("%s/step %d", name, n), func(t *testing.T) {
				keptAny = e.checkCreateRaced(t, raced, c.outside, c.dest) || keptAny
			})
		}
		if c.outside == "other" && !keptAny && !t.Failed() { // a failed step returns before it reports
			t.Fatal("no kill left the race's temp: the drop-keeping-the-temp row was never reached")
		}
		for _, point := range []string{"drop-before", "drop-after"} {
			e, _, raced := crashCreateRace(t, -1, point, c.outside, c.dest)
			t.Run(name+"/"+point, func(t *testing.T) { e.checkCreateRaced(t, raced, c.outside, c.dest) })
		}
	}
}

// crashCreateRace creates dest, which an outside writer creates holding outside once the
// temp is written, killed at vault step n (-1: never) or at the database point point. For
// dest notes/a.md, a.md's file is removed first, its row left on the path. raced reports
// whether the outside file was written before the kill.
func crashCreateRace(t *testing.T, n int, point, outside, dest string) (e *env, disk *faultfs.Disk, raced bool) {
	t.Helper()
	e, disk, s := crashEnv(t, n, point)
	if dest == "notes/a.md" {
		must(t, os.Remove(filepath.Join(e.dir, "notes", "a.md")))
	}
	s.afterTemp = func() { e.write(dest, outside); raced = true }
	_, err := s.Create(ctx, dest, []byte("new"))
	_ = e.v.Close()
	killed := disk.Crashed() || s.db.(*killedAt).gate.dead
	switch {
	case point != "" && !s.db.(*killedAt).gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case killed && err == nil:
		t.Fatalf("n %d, %s: a killed create answered success", n, point)
	case !killed && !errors.Is(err, vault.ErrExists):
		t.Fatalf("n %d, %s: %v, want ErrExists", n, point, err)
	}
	return e, disk, raced
}

// checkCreateRaced starts on e's vault and checks the create table's row: a temp left beside
// an outside dest with other bytes is kept in recovery/, anything else is not; dest is as
// the outside writer left it, with no row (the scan gives it its own ID) or, for the same
// bytes, at most the row a roll forward gives it, a new ID; a stale row on dest is vacated;
// no intent or temp is left. It reports whether the temp was kept.
func (e *env) checkCreateRaced(t *testing.T, raced bool, outside, dest string) bool {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	kept := raced && outside != "new" && e.exists(e.temp())
	tot := e.recover()
	spare, err := Remaining(ctx, e.db)
	must(t, err)
	must(t, e.v.Sweep(spare))
	if _, there := e.intent(); there {
		t.Fatal("an intent is still there")
	}
	e.noTemp()
	cp := e.copies()
	if kept && (tot.Kept != 1 || len(cp) != 1 || cp["temp"] != "new") || !kept && (tot.Kept != 0 || len(cp) != 0) {
		t.Fatalf("recovery %+v, copies %v; want the temp kept: %v", tot, cp, kept)
	}
	if !raced {
		if e.exists(dest) {
			t.Fatalf("%s is there before the outside writer wrote it", dest)
		}
		return kept
	}
	if dest == "notes/a.md" {
		old, err := e.db.FileByID(ctx, e.base.ID)
		must(t, err)
		if !old.Displaced() || !old.Suspect || old.Generation != e.base.Generation || old.DisplacedFrom != dest {
			t.Fatalf("a.md's stale row %+v; want it vacated, its generation kept", old)
		}
	}
	r, row := e.rowAt(dest)
	switch {
	case e.read(dest) != outside:
		t.Fatalf("%s holds %q, want %q", dest, e.read(dest), outside)
	case !row:
	case outside == "new" && r.ID != e.base.ID && r.Generation == 1 && string(r.SHA256) == string(sum("new")):
	default:
		t.Fatalf("%s has a row %+v", dest, r)
	}
	return kept
}
