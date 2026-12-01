//go:build linux

package intents

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// purgeKilled is the purge's database, killed at point ("begin" or "drop", "-before" or
// "-after" its commit), as killedAt is a save's.
type purgeKilled struct {
	PurgeStore
	k *killedAt
}

func (p purgeKilled) BeginPurge(ctx context.Context, opID string) error {
	return p.k.at("begin", func() error { return p.PurgeStore.BeginPurge(ctx, opID) })
}

func (p purgeKilled) DropTrashRecord(ctx context.Context, opID, state string) error {
	return p.k.at("drop", func() error { return p.PurgeStore.DropTrashRecord(ctx, opID, state) })
}

// purgeSteps is a purge's vault steps: for the file, its unlink, the stamp folder's sync, its
// removal and the trash's sync; for the folder (two files and a subfolder with one), each
// file's unlink, each folder's sync then removal, then the stamp folder's and the trash's.
var purgeSteps = map[string]int{"file": 4, "folder": 10}

// TestPurgeCrashEverywhere kills a purge by hand of a file, and of a folder of several files,
// at each of its vault steps n, then at each database point before and after its two commits.
// After a process kill, and after a power loss at each vault step, the next start's recovery
// (ADR-0033's purge table) leaves the item either whole in the trash under a trashed record,
// or gone with its stamp folder and its record, the tombstones kept; never a purging record,
// and never an entry without its record. A purge that answered is gone.
func TestPurgeCrashEverywhere(t *testing.T) {
	for _, c := range deleteCases {
		n := 0
		for ; ; n++ {
			e, disk, before, answered := crashPurge(t, c, n, "")
			if !disk.Crashed() {
				t.Run(c.name+"/uninterrupted", func(t *testing.T) { e.checkPurgeRecovered(t, c, before, answered) })
				e, disk, before, answered = crashPurge(t, c, n, "")
				e.losePurgeInPlace(t, disk)
				t.Run(c.name+"/power loss after", func(t *testing.T) { e.checkPurgeRecovered(t, c, before, answered) })
				break
			}
			t.Run(fmt.Sprintf("%s/process/step %d", c.name, n), func(t *testing.T) { e.checkPurgeRecovered(t, c, before, answered) })
			e, disk, before, answered = crashPurge(t, c, n, "")
			e.losePurgeInPlace(t, disk)
			t.Run(fmt.Sprintf("%s/power loss/step %d", c.name, n), func(t *testing.T) { e.checkPurgeRecovered(t, c, before, answered) })
		}
		if n != purgeSteps[c.name] {
			t.Fatalf("%s: %d steps, want %d; the loop isn't killing every step", c.name, n, purgeSteps[c.name])
		}
		for _, point := range []string{"begin-before", "begin-after", "drop-before", "drop-after"} {
			e, _, before, answered := crashPurge(t, c, -1, point)
			t.Run(c.name+"/"+point, func(t *testing.T) { e.checkPurgeRecovered(t, c, before, answered) })
		}
	}
}

// TestPurgeRecoveryCrashEverywhere kills the start's resumption of a purge (a purging record,
// its entry whole) at each of its vault steps, under both models, then starts again: the
// second recovery finishes it.
func TestPurgeRecoveryCrashEverywhere(t *testing.T) {
	for _, c := range deleteCases {
		for n := 0; n < purgeSteps[c.name]; n++ {
			for _, power := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/step %d/power loss %v", c.name, n, power), func(t *testing.T) {
					e, before := trashedEnv(t, c)
					must(t, e.db.BeginPurge(ctx, stampA))
					_ = e.v.Close()
					disk, err := faultfs.New(e.dir, n)
					must(t, err)
					gate := &dying{Disk: disk}
					e.v, err = vault.Open(e.dir, fs.WithHook(gate))
					must(t, err)
					gate.on = true
					tot, err := e.purger().Recover(ctx)
					must(t, err)
					_ = e.v.Close()
					if !disk.Crashed() || tot.Failed != 1 {
						t.Fatalf("recovery %+v, crashed %v; want it killed", tot, disk.Crashed())
					}
					if power {
						e.losePurgeInPlace(t, disk)
					}
					e.checkPurgeRecovered(t, c, before, true)
				})
			}
		}
	}
}

// crashPurge purges c's item, deleted as stampA, killed at vault step n (-1: never) or at the
// database point point ("" for none). It returns e, the disk, the rows before the delete, and
// whether the purge answered success.
func crashPurge(t *testing.T, c deleteCase, n int, point string) (*env, *faultfs.Disk, map[string]sqlstore.File, bool) {
	t.Helper()
	e, before := trashedEnv(t, c)
	_ = e.v.Close()
	disk, err := faultfs.New(e.dir, n)
	must(t, err)
	gate := &dying{Disk: disk}
	e.v, err = vault.Open(e.dir, fs.WithHook(gate))
	must(t, err)
	gate.on = true
	p := e.purgerOn(purgeKilled{PurgeStore: e.db, k: &killedAt{point: point, gate: gate}})
	err = p.PurgeTrashed(ctx, stampA)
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
	return e, disk, before, err == nil
}

// checkPurgeRecovered starts on e's vault (the purge's recovery) and checks the outcome: the
// item whole in the trash under a trashed record, or gone with its record; answered means gone.
func (e *env) checkPurgeRecovered(t *testing.T, c deleteCase, before map[string]sqlstore.File, answered bool) {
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
	if _, recorded := e.records()[stampA]; recorded && !answered {
		e.checkInTrash(t, c)
		return
	}
	e.checkPurged(t, c, before)
	if len(e.audits(t, "trash.purged")) == 0 { // at least once: a crash may repeat it, never lose it
		t.Fatal("the item went with no trash.purged audit event")
	}
}

// losePurgeInPlace turns e.dir, as the process kill left it, into what a power loss at that
// point keeps (disk.AfterPowerLoss): each entry under the trash whose removal wasn't durable
// comes back, a file with the content the model kept. A purge only removes, so nothing else
// changes.
func (e *env) losePurgeInPlace(t *testing.T, disk *faultfs.Disk) {
	t.Helper()
	pl := disk.AfterPowerLoss()
	for _, p := range slices.Sorted(maps.Keys(pl)) {
		if !strings.HasPrefix(p, vault.TrashDir+"/") || e.exists(strings.TrimSuffix(p, "/")) {
			continue
		}
		full := filepath.Join(e.dir, p)
		if strings.HasSuffix(p, "/") {
			must(t, os.Mkdir(full, 0o700))
			continue
		}
		must(t, os.WriteFile(full, pl[p], 0o600)) //nolint:gosec // G703: the test's own vault
	}
}
