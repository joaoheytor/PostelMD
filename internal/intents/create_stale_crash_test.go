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

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// The create's drop rows with the destination a file, over a.md's stale row (ADR-0050): D is
// notes/a.md holding row.target, its row's file gone. In the third, D holds the create's
// bytes: a crash after the temp's removal leaves ADR-0033's "New | Absent", which rolls the
// create forward instead (its completion vacates the row too).
var staleCrashRows = []crashRow{
	{"drop", "other", "ne", false, false},
	{"drop keeping the temp", "other", "new", false, true},
	{"drop, D the create's bytes", "new", "new", false, false},
}

// failedDropCreate fails the transaction that ends the create and vacates the row, as a crash
// before its commit would (the store's TestIntentCrashPoints, create-drop, kills it there).
type failedDropCreate struct{ Store }

func (failedDropCreate) DropCreate(context.Context, string, time.Time) error {
	return errors.New("simulated")
}

// TestADroppedCreateOverAStaleRowCrashEverywhere: recovery killed at each of its vault steps
// n, or by a power loss there, or before the commit of the transaction that vacates the row
// and ends the intent, and then a start that finishes, ends where an uninterrupted recovery
// does: the intent gone, the row vacated, D as the outside writer left it. After the commit
// the drop is done.
func TestADroppedCreateOverAStaleRowCrashEverywhere(t *testing.T) {
	for _, row := range staleCrashRows {
		for n := 0; ; n++ {
			e := setUpStaleCreate(t, row)
			if disk := e.kill(n); !disk.Crashed() {
				if n < 2 {
					t.Fatalf("%s: %d steps; the loop isn't killing anything", row.name, n)
				}
				t.Run(row.name+"/uninterrupted", func(t *testing.T) { e.checkStaleDropped(t, row, e.dir) })
				break
			}
			t.Run(fmt.Sprintf("%s/process at %d", row.name, n), func(t *testing.T) { e.checkStaleDropped(t, row, e.dir) })
			e = setUpStaleCreate(t, row)
			disk := e.kill(n)
			lost := filepath.Join(t.TempDir(), "vault")
			must(t, disk.Materialize(lost))
			e.dir = lost
			t.Run(fmt.Sprintf("%s/power loss at %d", row.name, n), func(t *testing.T) { e.checkStaleDropped(t, row, lost) })
		}
		// The next start after a kill before DropCreate's commit: recovery's vault steps all
		// ran, the transaction didn't. failedDropCreate never reaches the database, so this
		// checks only that the next start finishes from there; that the vacate and the
		// intent's deletion commit together is TestIntentCrashPoints/create-drop's (store/sql).
		t.Run(row.name+"/before the commit", func(t *testing.T) {
			e := setUpStaleCreate(t, row)
			var err error
			e.v, err = vault.Open(e.dir)
			must(t, err)
			e.wrap = func(s Store) Store { return failedDropCreate{s} }
			if _, err := e.tryRecover(); err == nil {
				t.Fatal("a failed commit: nil")
			}
			_ = e.v.Close()
			e.wrap = nil
			e.checkStaleDropped(t, row, e.dir)
		})
	}
}

// setUpStaleCreate leaves a.md's row on notes/a.md with its file gone, a create of notes/a.md
// begun, notes/a.md written by an outside writer (row.target) and the temp (row.temp).
func setUpStaleCreate(t *testing.T, row crashRow) *env {
	t.Helper()
	e := newEnv(t)
	e.base = e.row()
	dest := filepath.Join(e.dir, "notes", "a.md")
	must(t, os.Remove(dest))
	e.beginKind(sqlstore.IntentCreate, "notes/a.md")
	e.write("notes/a.md", row.target)
	e.placeTemp(row.temp, dest)
	_ = e.v.Close()
	return e
}

// checkStaleDropped starts on the vault at dir and checks the drop: the intent ended, a.md's
// row vacated (its ID, generation and hash kept, suspect, off the path), notes/a.md as the
// outside writer left it with no row, the temp gone and the copies. Only when D holds the
// create's bytes and the start finds the intent still open with its temp already removed (a
// crash at or after the temp's removal) may it have rolled forward instead: then D has a new
// ID at generation 1 (ADR-0033's "New | Absent").
func (e *env) checkStaleDropped(t *testing.T, row crashRow, dir string) {
	e.t = t
	var err error
	e.v, err = vault.Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	_, open := e.intent()
	mayRoll := open && row.target == "new" && !e.exists(e.temp())
	e.recover()
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	all, err := e.db.Files(ctx)
	must(t, err)
	var old, onD []sqlstore.File
	for _, f := range all {
		if f.ID == e.base.ID {
			old = append(old, f)
		} else if f.Path == "notes/a.md" {
			onD = append(onD, f)
		}
	}
	if len(old) != 1 || old[0].Generation != e.base.Generation || !old[0].Suspect ||
		old[0].DisplacedFrom != "notes/a.md" || string(old[0].SHA256) != string(e.base.SHA256) {
		t.Fatalf("rows %+v; want a.md's vacated", all)
	}
	rolled := mayRoll && len(onD) == 1 && onD[0].Generation == 1 && string(onD[0].SHA256) == string(sum("new"))
	if len(all) != 1+len(onD) || (len(onD) != 0 && !rolled) {
		t.Fatalf("rows %+v; want a.md's vacated and notes/a.md without a row, or a new one after a roll forward", all)
	}
	if e.read("notes/a.md") != row.target {
		t.Fatalf("notes/a.md holds %q, want %q", e.read("notes/a.md"), row.target)
	}
	if e.exists(e.temp()) {
		t.Fatal("the temp is still there")
	}
	if c := e.copies(); (row.kept && (len(c) != 1 || c["temp"] != "new")) || (!row.kept && len(c) != 0) {
		t.Fatalf("copies %v", c)
	}
}
