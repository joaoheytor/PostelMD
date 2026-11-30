//go:build linux

package intents

import (
	"fmt"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// moveRecoveryRows are the move table's rows whose recovery writes to the vault, as
// TestRecoverAMove builds them: the source and the destination's states.
var moveRecoveryRows = []struct {
	name, S, D string
	file       bool // a file only: a folder can't have two names
}{
	{"roll forward", "", "same", false},
	{"roll forward past another source", "another", "same", false},
	{"roll forward over a second name", "same", "same", true},
}

// TestMoveRecoveryCrashEverywhere is TestRecoveryCrashEverywhere for the move's table:
// recovery killed at each of its vault steps n, then the next start's at each step m, then a
// third start that finishes, ends where an uninterrupted recovery does: the move applied, its
// rows under the destination. So does a power loss at each step n, kept in place
// (loseInPlace: a move's recovery judges the recorded inode).
func TestMoveRecoveryCrashEverywhere(t *testing.T) {
	for _, mc := range moveCases {
		for _, row := range moveRecoveryRows {
			if row.file && mc.folder {
				continue
			}
			name := mc.name + "/" + row.name
			for n := 0; ; n++ {
				crashed := false
				for m := 0; ; m++ {
					e, before := setUpMoveCrash(t, mc, row.S, row.D)
					disk := e.kill(n)
					crashed = disk.Crashed()
					if !crashed {
						t.Run(name+"/uninterrupted", func(t *testing.T) { e.checkMoveRecovered(t, mc, before, true, row.S == "another") })
						break
					}
					again := e.kill(m)
					t.Run(fmt.Sprintf("%s/process at %d, then %d", name, n, m), func(t *testing.T) {
						e.checkMoveRecovered(t, mc, before, true, row.S == "another")
					})
					if !again.Crashed() {
						break
					}
				}
				if !crashed {
					if n < 2 {
						t.Fatalf("%s: %d steps; the loop isn't killing anything", name, n)
					}
					break
				}
				e, before := setUpMoveCrash(t, mc, row.S, row.D)
				disk := e.kill(n)
				e.loseInPlace(t, disk, mc)
				t.Run(fmt.Sprintf("%s/power loss at %d", name, n), func(t *testing.T) {
					e.checkMoveRecovered(t, mc, before, true, row.S == "another")
				})
			}
		}
	}
}

// setUpMoveCrash begins mc's move and builds its sides in the states S and D (buildMove),
// with the vault closed for kill.
func setUpMoveCrash(t *testing.T, mc moveCase, S, D string) (*env, map[string]sqlstore.File) {
	t.Helper()
	e := newMoveEnv(t)
	before := e.rows()
	e.moveIntent(mc)
	e.buildMove(mc, S, D)
	_ = e.v.Close()
	return e, before
}
