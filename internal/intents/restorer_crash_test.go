//go:build linux

package intents

import (
	"fmt"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// restoreRecoveryRows are the restore table's rows that end the intent, as TestRecoverARestore
// builds them, and the vault steps each takes at least. The drop writes nothing to the vault
// (its one commit is store/sql's TestIntentCrashPoints, "restore-drop"): it is here for the
// power loss after it. A flag writes only to the state directory.
var restoreRecoveryRows = []struct {
	name, E, D string
	file       bool // a file only, as a folder can't have two names
	steps      int
}{
	{"drop", "same", "", false, 0},
	{"roll forward", "", "same", false, 2},
	{"roll forward over a second name", "same", "same", true, 2},
}

// TestRestoreRecoveryCrashEverywhere is TestRecoveryCrashEverywhere for the restore's table:
// recovery killed at each of its vault steps n, then the next start's at each step m, then a
// third start that finishes, ends where an uninterrupted recovery does: the restore applied
// (the item at its destination, its files with new IDs, no record). So does a power loss at
// each step n, kept in place (loseRestoreInPlace: a restore's recovery judges the recorded
// inode), and a power loss once recovery's last commit is in.
func TestRestoreRecoveryCrashEverywhere(t *testing.T) {
	for _, dc := range deleteCases {
		for _, row := range restoreRecoveryRows {
			if row.file && dc.folder {
				continue
			}
			name, applied := dc.name+"/"+row.name, row.steps > 0
			n := 0
			for ; ; n++ {
				crashed := false
				for m := 0; ; m++ {
					e, before := setUpRestoreCrash(t, dc, row.E, row.D)
					disk := e.kill(n)
					crashed = disk.Crashed()
					if !crashed {
						t.Run(name+"/uninterrupted", func(t *testing.T) { e.checkRestoreRecovered(t, dc, before, applied, false) })
						pe, pbefore := setUpRestoreCrash(t, dc, row.E, row.D)
						pe.loseRestoreInPlace(t, pe.kill(n), dc)
						t.Run(name+"/power loss after its commit", func(t *testing.T) {
							pe.checkRestoreRecovered(t, dc, pbefore, applied, false)
							if !applied && !pe.exists(dc.entry()) {
								t.Fatal("a dropped restore's item isn't in the trash")
							}
						})
						break
					}
					again := e.kill(m)
					t.Run(fmt.Sprintf("%s/process at %d, then %d", name, n, m), func(t *testing.T) {
						e.checkRestoreRecovered(t, dc, before, applied, false)
					})
					if !again.Crashed() {
						break
					}
				}
				if !crashed {
					break
				}
				e, before := setUpRestoreCrash(t, dc, row.E, row.D)
				both := e.loseRestoreInPlace(t, e.kill(n), dc)
				t.Run(fmt.Sprintf("%s/power loss at %d", name, n), func(t *testing.T) {
					e.checkRestoreRecovered(t, dc, before, applied, both && dc.folder)
				})
			}
			if n < row.steps {
				t.Fatalf("%s: %d steps; the loop isn't killing anything", name, n)
			}
		}
	}
}

// setUpRestoreCrash begins dc's restore of its trashed item and builds its sides in the states
// E and D (buildRestore), with the vault closed for kill. It returns the rows before the
// delete.
func setUpRestoreCrash(t *testing.T, dc deleteCase, E, D string) (*env, map[string]sqlstore.File) {
	t.Helper()
	e, before := trashedEnv(t, dc)
	e.restoreIntent(dc)
	e.buildRestore(dc, E, D)
	_ = e.v.Close()
	return e, before
}
