//go:build linux

package intents

import (
	"fmt"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// deleteRecoveryRows are the delete table's rows whose recovery writes to the vault, as
// TestRecoverADelete builds them: the item's path, the stamp folder and the entry's states,
// and whether recovery applies the delete.
var deleteRecoveryRows = []struct {
	name, S, F, E string
	applied, file bool // file: a file only, as a folder can't have two names
}{
	{"drop, removing the stamp folder", "same", "present", "", false, false},
	{"roll forward", "", "present", "same", true, false},
	{"roll forward past another item", "another", "present", "same", true, false},
	{"roll forward over a second name", "same", "present", "same", true, true},
}

// TestDeleteRecoveryCrashEverywhere is TestRecoveryCrashEverywhere for the delete's table:
// recovery killed at each of its vault steps n, then the next start's at each step m, then a
// third start that finishes, ends where an uninterrupted recovery does: the delete applied (the
// item in the trash, its rows tombstoned, its record trashed) or, for the drop, not (the item
// in place, no record, no stamp folder). So does a power loss at each step n, kept in place
// (loseDeleteInPlace: a delete's recovery judges the recorded inode).
func TestDeleteRecoveryCrashEverywhere(t *testing.T) {
	for _, dc := range deleteCases {
		for _, row := range deleteRecoveryRows {
			if row.file && dc.folder {
				continue
			}
			name := dc.name + "/" + row.name
			n := 0
			for ; ; n++ {
				crashed := false
				for m := 0; ; m++ {
					e, before := setUpDeleteCrash(t, dc, row.S, row.F, row.E)
					disk := e.kill(n)
					crashed = disk.Crashed()
					if !crashed {
						t.Run(name+"/uninterrupted", func(t *testing.T) {
							e.checkDeleteRecovered(t, dc, before, row.applied, row.S == "another")
						})
						// A power loss once recovery's last commit is in: what its syncs
						// didn't make durable comes back, with no intent left to judge it.
						pe, pbefore := setUpDeleteCrash(t, dc, row.S, row.F, row.E)
						pe.loseDeleteInPlace(t, pe.kill(n), dc)
						t.Run(name+"/power loss after its commit", func(t *testing.T) {
							pe.checkDeleteRecovered(t, dc, pbefore, row.applied, row.S == "another")
						})
						break
					}
					again := e.kill(m)
					t.Run(fmt.Sprintf("%s/process at %d, then %d", name, n, m), func(t *testing.T) {
						e.checkDeleteRecovered(t, dc, before, row.applied, row.S == "another")
					})
					if !again.Crashed() {
						break
					}
				}
				if !crashed {
					break
				}
				e, before := setUpDeleteCrash(t, dc, row.S, row.F, row.E)
				disk := e.kill(n)
				e.loseDeleteInPlace(t, disk, dc)
				t.Run(fmt.Sprintf("%s/power loss at %d", name, n), func(t *testing.T) {
					e.checkDeleteRecovered(t, dc, before, row.applied, row.S == "another")
				})
			}
			if n < 2 {
				t.Fatalf("%s: %d steps; the loop isn't killing anything", name, n)
			}
		}
	}
}

// setUpDeleteCrash begins dc's delete and builds its sides in the states S, F and E
// (buildDelete), with the vault closed for kill.
func setUpDeleteCrash(t *testing.T, dc deleteCase, S, F, E string) (*env, map[string]sqlstore.File) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
	e.deleteIntent(dc)
	e.buildDelete(dc, S, F, E)
	_ = e.v.Close()
	return e, before
}
