//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// errKilled is a crash at one of the save's database points.
var errKilled = errors.New("killed")

// dying is the vault's hook during a crash test: Open's probe passes untouched (off), then
// every step goes to the Disk until the process "dies", at a vault step (the Disk crashes)
// or at a database point (dead): from then on every step fails, as nothing runs after a kill.
type dying struct {
	*faultfs.Disk
	on, dead bool
}

func (d *dying) Before(op fs.Op) error {
	switch {
	case d.dead:
		return errKilled
	case !d.on:
		return nil
	}
	return d.Disk.Before(op)
}

func (d *dying) After(op fs.Op, err error) {
	if d.on && !d.dead {
		d.Disk.After(op, err)
	}
}

// killedAt is the save's database, killed at point ("<call>-before" or "<call>-after" its
// commit): it refuses that call and every later one, and stops the vault with it.
type killedAt struct {
	SaveStore
	point string
	gate  *dying
}

func (k *killedAt) at(call string, do func() error) error {
	if k.gate.dead || k.gate.Crashed() {
		return errKilled
	}
	if k.point == call+"-before" {
		k.gate.dead = true
		return errKilled
	}
	err := do()
	if err == nil && k.point == call+"-after" {
		k.gate.dead = true
		return errKilled
	}
	return err
}

func (k *killedAt) ApplyScan(ctx context.Context, now time.Time, u [][]sqlstore.Change) ([]bool, error) {
	var out []bool
	return out, k.at("outside", func() (err error) { out, err = k.SaveStore.ApplyScan(ctx, now, u); return err })
}

func (k *killedAt) Begin(ctx context.Context, opID string, p sqlstore.Payload, now time.Time) error {
	return k.at("begin", func() error { return k.SaveStore.Begin(ctx, opID, p, now) })
}

func (k *killedAt) Drop(ctx context.Context, opID string) error {
	return k.at("drop", func() error { return k.SaveStore.Drop(ctx, opID) })
}

// DropCreate is a create's drop in its race (ADR-0050): the same "drop" points.
func (k *killedAt) DropCreate(ctx context.Context, opID string, now time.Time) error {
	return k.at("drop", func() error { return k.SaveStore.DropCreate(ctx, opID, now) })
}

func (k *killedAt) CompleteSave(ctx context.Context, opID string, st sqlstore.FileStat) error {
	return k.at("complete", func() error { return k.SaveStore.CompleteSave(ctx, opID, st) })
}

// TestSaveCrashEverywhere kills a save at each of its vault steps n, then at each of its
// database points before and after the commit, from a note at its row's bytes ("base") and
// from one changed outside first ("other"). After a process kill, and after a power loss at
// each vault step, the next start's recovery and sweep leave the note either as it was or
// as saved, its row describing it, no intent and no temp.
func TestSaveCrashEverywhere(t *testing.T) {
	points := []string{"outside-before", "outside-after", "begin-before", "begin-after", "complete-before", "complete-after"}
	for _, start := range []string{"base", "other"} {
		for n := 0; ; n++ {
			e, disk := crashSave(t, start, n, "")
			if !disk.Crashed() {
				t.Run(start+"/uninterrupted", func(t *testing.T) { e.checkSaved(t, start, e.dir, true) })
				// A power loss right after the save answered keeps it: its rename was durable first.
				e, disk = crashSave(t, start, n, "")
				lost := filepath.Join(t.TempDir(), "vault")
				must(t, disk.Materialize(lost))
				t.Run(start+"/power loss after", func(t *testing.T) { e.checkSaved(t, start, lost, true) })
				if n < 4 {
					t.Fatalf("%s: %d steps; the loop isn't killing anything", start, n)
				}
				break
			}
			t.Run(fmt.Sprintf("%s/process/step %d", start, n), func(t *testing.T) { e.checkSaved(t, start, e.dir, false) })
			e, disk = crashSave(t, start, n, "")
			lost := filepath.Join(t.TempDir(), "vault")
			must(t, disk.Materialize(lost))
			t.Run(fmt.Sprintf("%s/power loss/step %d", start, n), func(t *testing.T) { e.checkSaved(t, start, lost, false) })
		}
		for _, point := range points {
			if point[:7] == "outside" && start == "base" {
				continue // nothing to record
			}
			e, _ := crashSave(t, start, -1, point)
			t.Run(start+"/"+point, func(t *testing.T) { e.checkSaved(t, start, e.dir, false) })
		}
	}
}

// crashSave saves "new" over notes/a.md holding start, killed at vault step n (-1: never)
// or at the database point point ("" for none).
func crashSave(t *testing.T, start string, n int, point string) (*env, *faultfs.Disk) {
	t.Helper()
	e := newEnv(t)
	e.base = e.row()
	e.write("notes/a.md", start)
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	s := NewSaver(&killedAt{SaveStore: e.db, point: point, gate: gate}, e.v)
	s.newOpID = func() (string, error) { return opA, nil }
	_, err = s.Save(ctx, "notes/a.md", vault.RevOf([]byte(start)), []byte("new"))
	_ = e.v.Close()
	switch {
	case err == nil && (disk.Crashed() || gate.dead):
		t.Fatalf("n %d, %s: a killed save answered success", n, point)
	case err != nil && !disk.Crashed() && !gate.dead:
		t.Fatalf("n %d, %s: %v", n, point, err)
	}
	return e, disk
}

// checkSaved starts on the vault at dir (recovery, then the sweep) and checks that a.md is
// as it was or as saved (saved, when the save answered), its row's hash its bytes' (or, for a
// note never recorded, the row as it was), no intent and no temp.
func (e *env) checkSaved(t *testing.T, start, dir string, saved bool) {
	e.t = t
	// A power loss after a completed save leaves a copy whose stat differs from the row's (the
	// copy is a new file): the scan re-hashes it, finds the row's hash and bumps nothing.
	keptStat := !saved || dir == e.dir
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
	got, row := e.read("notes/a.md"), e.row()
	bumps := int64(0)
	if start != "base" {
		bumps = 1
	}
	switch {
	case got == "new":
		if row.Generation != e.base.Generation+bumps+1 || string(row.SHA256) != string(sum("new")) || keptStat && row.Stat != e.diskStat() {
			t.Fatalf("a.md saved; row %+v, want generation %d, the new hash and a.md's stat", row, e.base.Generation+bumps+1)
		}
	case saved:
		t.Fatalf("a save that answered success left a.md holding %q", got)
	case got != start:
		t.Fatalf("a.md holds %q, want %q or %q", got, start, "new")
	case string(row.SHA256) == string(sum(start)) && row.Generation == e.base.Generation+bumps:
	case row.Generation == e.base.Generation && string(row.SHA256) == string(e.base.SHA256):
	default:
		t.Fatalf("a.md holds %q; row %+v describes neither it nor the row before", got, row)
	}
}
