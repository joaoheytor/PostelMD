//go:build linux

package intents

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

var createCrashRows = []crashRow{
	{"drop", "", "ne", false, false},
	{"drop keeping the temp", "other", "new", false, true},
	{"roll forward", "new", "", true, false},
	{"roll forward over a second name", "new", "=", true, false},
}

// TestCreateRecoveryCrashEverywhere is TestRecoveryCrashEverywhere for the create's table:
// recovery killed at each of its vault steps n, then the next start's at each step m, then a
// third start that finishes, ends where an uninterrupted recovery does; so does a power loss
// at each step n.
func TestCreateRecoveryCrashEverywhere(t *testing.T) {
	for _, row := range createCrashRows {
		for n := 0; ; n++ {
			crashed := false
			for m := 0; ; m++ {
				e := setUpCreateCrash(t, row)
				disk := e.kill(n)
				crashed = disk.Crashed()
				if !crashed {
					t.Run(row.name+"/uninterrupted", func(t *testing.T) { e.checkCreateRecovered(t, row, e.dir) })
					break
				}
				again := e.kill(m)
				t.Run(fmt.Sprintf("%s/process at %d, then %d", row.name, n, m), func(t *testing.T) { e.checkCreateRecovered(t, row, e.dir) })
				if !again.Crashed() {
					break
				}
			}
			if !crashed {
				if n < 2 {
					t.Fatalf("%s: %d steps; the loop isn't killing anything", row.name, n)
				}
				break
			}
			if row.temp != "=" { // faultfs loads a hard link as two files (TestRecoveryCrashEverywhere)
				e := setUpCreateCrash(t, row)
				disk := e.kill(n)
				lost := filepath.Join(t.TempDir(), "vault")
				must(t, disk.Materialize(lost))
				e.dir = lost
				t.Run(fmt.Sprintf("%s/power loss at %d", row.name, n), func(t *testing.T) { e.checkCreateRecovered(t, row, lost) })
			}
		}
	}
}

// setUpCreateCrash sets up row's sides under a create intent of notes/b.md: row.target is
// b.md ("" absent), row.temp the temp.
func setUpCreateCrash(t *testing.T, row crashRow) *env {
	t.Helper()
	e := newEnv(t)
	e.base = e.row()
	e.createIntent()
	if row.target != "" {
		e.write("notes/b.md", row.target)
	}
	e.placeTemp(row.temp, filepath.Join(e.dir, "notes", "b.md"))
	_ = e.v.Close()
	return e
}

// checkCreateRecovered starts on the vault at dir and checks the outcome: the intent ended,
// b.md's bytes, its row (after a roll forward, a new ID at generation 1 with b.md's stat now;
// otherwise none), a.md's row untouched, the temp gone and the copies.
func (e *env) checkCreateRecovered(t *testing.T, row crashRow, dir string) {
	e.t = t
	var err error
	e.v, err = vault.Open(dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	e.recover()
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	if row.forward {
		e.checkCreatedRow(t)
	} else if _, there := e.rowAt("notes/b.md"); there {
		t.Fatal("a dropped create left b.md a row")
	}
	if _, err := os.Lstat(filepath.Join(dir, "notes", "b.md")); (err == nil) != (row.target != "") ||
		row.target != "" && e.read("notes/b.md") != row.target {
		t.Fatalf("b.md: %v; want %q", err, row.target)
	}
	if a, _ := e.rowAt("notes/a.md"); a.ID != e.base.ID || a.Generation != e.base.Generation {
		t.Fatalf("a.md's row %+v changed", a)
	}
	if e.exists(e.temp()) {
		t.Fatal("the temp is still there")
	}
	if c := e.copies(); (row.kept && (len(c) != 1 || c["temp"] != "new")) || (!row.kept && len(c) != 0) {
		t.Fatalf("copies %v", c)
	}
}
