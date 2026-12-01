//go:build linux

package intents

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// oldPurgeSteps is the purge of an old-layout file (trashEnv's oldEntry): its unlink, then the
// trash's sync. It has no stamp folder.
const oldPurgeSteps = 2

// TestPurgeCrashEverywhereOldLayout is TestPurgeCrashEverywhere for an item the upgrade
// imported in the old layout (ADR-0022, ADR-0049): killed at each vault step and each database
// point, under both models, the next start leaves it whole in the trash under its trashed
// record, or gone with its record; the other items in the trash are never touched.
func TestPurgeCrashEverywhereOldLayout(t *testing.T) {
	n := 0
	for ; ; n++ {
		e, disk, answered := crashOldPurge(t, n, "")
		if !disk.Crashed() {
			t.Run("uninterrupted", func(t *testing.T) { e.checkOldRecovered(t, answered) })
			e, disk, answered = crashOldPurge(t, n, "")
			e.losePurgeInPlace(t, disk)
			t.Run("power loss after", func(t *testing.T) { e.checkOldRecovered(t, answered) })
			break
		}
		t.Run(fmt.Sprintf("process/step %d", n), func(t *testing.T) { e.checkOldRecovered(t, answered) })
		e, disk, answered = crashOldPurge(t, n, "")
		e.losePurgeInPlace(t, disk)
		t.Run(fmt.Sprintf("power loss/step %d", n), func(t *testing.T) { e.checkOldRecovered(t, answered) })
	}
	if n != oldPurgeSteps {
		t.Fatalf("%d steps, want %d; the loop isn't killing every step", n, oldPurgeSteps)
	}
	for _, point := range []string{"begin-before", "begin-after", "drop-before", "drop-after"} {
		e, _, answered := crashOldPurge(t, -1, point)
		t.Run(point, func(t *testing.T) { e.checkOldRecovered(t, answered) })
	}
}

// TestPurgeRecoveryCrashEverywhereOldLayout kills the start's resumption of an old-layout
// item's purge at each vault step, under both models; the second start finishes it.
func TestPurgeRecoveryCrashEverywhereOldLayout(t *testing.T) {
	for n := range oldPurgeSteps {
		for _, power := range []bool{false, true} {
			t.Run(fmt.Sprintf("step %d/power loss %v", n, power), func(t *testing.T) {
				e, _, _ := trashEnv(t)
				must(t, e.db.BeginPurge(ctx, oldEntry))
				disk, _ := e.reopenDying(t, n)
				tot, err := e.purger().Recover(ctx)
				must(t, err)
				_ = e.v.Close()
				if !disk.Crashed() || tot.Failed != 1 {
					t.Fatalf("recovery %+v, crashed %v; want it killed", tot, disk.Crashed())
				}
				if power {
					e.losePurgeInPlace(t, disk)
				}
				e.checkOldRecovered(t, true)
			})
		}
	}
}

// TestRecoverThePurgeTableOldLayout: a purging old-layout record is resumed at start, its
// entry whole or gone (a stamp-folder-less entry: nothing else is removed), and its audit
// event says whether the entry was there.
func TestRecoverThePurgeTableOldLayout(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("gone %v", gone), func(t *testing.T) {
			e, _, _ := trashEnv(t)
			must(t, e.db.BeginPurge(ctx, oldEntry))
			if gone {
				must(t, os.Remove(filepath.Join(e.dir, vault.TrashDir, oldEntry)))
			}
			tot, err := e.purger().Recover(ctx)
			must(t, err)
			ev := e.audits(t, "trash.purged")
			if tot.Resumed != 1 || tot.Failed != 0 || len(ev) != 1 || ev[0]["entry_was_there"] != !gone {
				t.Fatalf("recovery %+v, audit %v; want the purge resumed", tot, ev)
			}
			e.checkOldPurged(t)
			e.checkNoNames(t)
		})
	}
}

// ambiguous is an imported op ID that is both a stamp folder's (<stamp>-1) and the old layout's
// entry for an item named "1".
const ambiguous = "20261018T090000.000000000Z-1"

// TestThePurgeNeverTakesAStampFolderWhole: an imported record whose op ID is <stamp>-N and
// whose name is N names <stamp>-N/N, and, in the old layout, <stamp>-N itself. With the first
// gone (never there, or removed by a purge that died before deleting the record), the purge
// never takes the folder whole: what else is in it stays, with a warning, and the record goes.
// A regular file there is only ever the old layout's item: it goes.
func TestThePurgeNeverTakesAStampFolderWhole(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string // under the trash
		left  bool
	}{
		{"a stray file, no entry", map[string]string{ambiguous + "/keep.txt": "keep"}, true},
		{"a crash after the entry went", map[string]string{ambiguous + "/1": "item", ambiguous + "/keep.txt": "keep"}, true},
		{"an old-layout file named 1", map[string]string{ambiguous: "item"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{}
			for p, b := range c.files {
				files[vault.TrashDir+"/"+p] = b
			}
			e := newEnvImporting(t, files, []sqlstore.TrashImport{{OpID: ambiguous, Name: "1", Kind: "file", DeletedAt: t0}})
			if c.files[ambiguous+"/1"] != "" { // the purge died after removing its entry
				must(t, e.db.BeginPurge(ctx, ambiguous))
				must(t, os.Remove(filepath.Join(e.dir, vault.TrashDir, ambiguous, "1")))
				tot, err := e.purger().Recover(ctx)
				must(t, err)
				if tot.Resumed != 1 {
					t.Fatalf("recovery %+v; want the purge resumed", tot)
				}
			} else {
				must(t, e.purger().PurgeTrashed(ctx, ambiguous))
			}
			ev := e.audits(t, "trash.purged")
			if _, there := e.records()[ambiguous]; there || len(ev) != 1 || ev[0]["entry_left"] != c.left || ev[0]["trash_id"] != "20261018T090000.000000000Z-*" {
				t.Fatalf("records %v, audit %v; want the record gone, the entry left %v", e.records(), ev, c.left)
			}
			if c.left && (e.read(vault.TrashDir+"/"+ambiguous+"/keep.txt") != "keep" || !strings.Contains(e.logs.String(), `"level":"WARN"`)) {
				t.Fatal("the stray file went, or no warning said what was left")
			}
			if !c.left && e.exists(vault.TrashDir+"/"+ambiguous) {
				t.Fatal("the old-layout file is still there")
			}
		})
	}
}

// reopenDying reopens e's vault on a faultfs disk that crashes at vault step n, its gate on
// once Open's own probe has passed.
func (e *env) reopenDying(t *testing.T, n int) (*faultfs.Disk, *dying) {
	t.Helper()
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	return disk, gate
}

// crashOldPurge purges oldEntry killed at vault step n (-1: never) or at the database point
// point ("" for none), and returns e, the disk, and whether the purge answered success.
func crashOldPurge(t *testing.T, n int, point string) (*env, *faultfs.Disk, bool) {
	t.Helper()
	e, _, _ := trashEnv(t)
	disk, gate := e.reopenDying(t, n)
	err := e.purgerOn(purgeKilled{PurgeStore: e.db, k: &killedAt{point: point, gate: gate}}).PurgeTrashed(ctx, oldEntry)
	_ = e.v.Close()
	killed := disk.Crashed() || gate.dead
	switch {
	case point != "" && !gate.dead:
		t.Fatalf("%s: the database point never fired", point)
	case err == nil && killed:
		t.Fatalf("n %d, %s: a killed purge answered success", n, point)
	case err != nil && !killed:
		t.Fatalf("n %d, %s: %v", n, point, err)
	}
	return e, disk, err == nil
}

// checkOldRecovered starts on e's vault and checks oldEntry is whole under a trashed record,
// or gone with its record (answered means gone), and the other items are as they were.
func (e *env) checkOldRecovered(t *testing.T, answered bool) {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	tot, err := e.purger().Recover(ctx)
	must(t, err)
	if tot.Failed != 0 {
		t.Fatalf("recovery %+v; want nothing failed", tot)
	}
	if r, recorded := e.records()[oldEntry]; recorded && !answered {
		if r.State != "trashed" || e.read(vault.TrashDir+"/"+oldEntry) != "old!!" {
			t.Fatalf("record %+v; want it trashed, its entry whole", r)
		}
		return
	}
	e.checkOldPurged(t)
	if len(e.audits(t, "trash.purged")) == 0 {
		t.Fatal("the item went with no trash.purged audit event")
	}
}

// checkOldPurged checks oldEntry and its record are gone, and the two other items whole.
func (e *env) checkOldPurged(t *testing.T) {
	t.Helper()
	recs := e.records()
	if e.exists(vault.TrashDir+"/"+oldEntry) || len(recs) != 2 {
		t.Fatalf("entry there %v, records %v; want the entry and its record gone", e.exists(vault.TrashDir+"/"+oldEntry), recs)
	}
	if recs[stampA].State != "trashed" || recs[stampB].State != "trashed" ||
		e.read(vault.TrashDir+"/"+stampA+"/keep.md") != "keep" || e.read(vault.TrashDir+"/"+stampB+"/other/o.md") != "oh" {
		t.Fatalf("records %v; another item in the trash changed", recs)
	}
}
