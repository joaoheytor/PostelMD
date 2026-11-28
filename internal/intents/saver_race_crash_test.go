//go:build linux

package intents

import (
	"errors"
	"fmt"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	"github.com/joaoheytor/PostelMD/internal/store/fs/faultfs"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestSaveCrashInItsRace kills a save that meets an outside change at its re-stat (ADR-0033's
// save step 4: the note became "other" after the temp) at each vault step n, then at each
// database point of its drop and of the outside change's record, under the process-kill
// model. The next start reaches the save table's row for that state: a kill before the temp's
// removal leaves the edit complete in the temp, which recovery keeps in recovery/ (drop,
// keeping the temp); after it, recovery drops. The note stays "other" either way.
func TestSaveCrashInItsRace(t *testing.T) {
	keptAny := false
	for n := 0; ; n++ {
		e, disk, raced := crashRace(t, n, "")
		if !disk.Crashed() {
			if n < 4 || !raced {
				t.Fatalf("%d steps, raced %v; the loop isn't killing the race", n, raced)
			}
			break
		}
		t.Run(fmt.Sprintf("step %d", n), func(t *testing.T) { keptAny = e.checkRaced(t, raced) || keptAny })
	}
	if !keptAny && !t.Failed() { // a failed step returns before it reports
		t.Fatal("no kill left the race's temp: the drop-keeping-the-temp row was never reached")
	}
	for _, point := range []string{"drop-before", "drop-after", "outside-before", "outside-after"} {
		e, _, raced := crashRace(t, -1, point)
		t.Run(point, func(t *testing.T) { e.checkRaced(t, raced) })
	}
}

// crashRace saves "new" over notes/a.md ("base"), which becomes "other" once the temp is
// written, killed at vault step n (-1: never) or at the database point point ("" for none).
// raced reports whether the outside change happened before the kill.
func crashRace(t *testing.T, n int, point string) (e *env, disk *faultfs.Disk, raced bool) {
	t.Helper()
	e = newEnv(t)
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
	s.afterTemp = func() { e.write("notes/a.md", "other"); raced = true }
	_, err = s.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
	_ = e.v.Close()
	killed := disk.Crashed() || gate.dead
	var c *vault.ConflictError
	switch {
	case killed && err == nil:
		t.Fatalf("n %d, %s: a killed save answered success", n, point)
	case !killed && !errors.As(err, &c):
		t.Fatalf("n %d, %s: %v, want the race's conflict", n, point, err)
	}
	return e, disk, raced
}

// checkRaced starts on e's vault (recovery, then the sweep) and checks the save table's row:
// a kill that left the edit's temp after the note changed keeps it in recovery/ (the temp is
// removed before the intent ends, so a temp always has its intent), anything else is
// dropped; the note is as the outside change left it, its row describing it or the row as
// it was (the next scan records the change), and no intent or temp is left. It reports
// whether the temp was kept.
func (e *env) checkRaced(t *testing.T, raced bool) bool {
	e.t = t
	var err error
	e.v, err = vault.Open(e.dir)
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	kept := raced && e.exists(e.temp()) // a note still at its base is a plain drop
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
	want := "base"
	if raced {
		want = "other"
	}
	got, row := e.read("notes/a.md"), e.row()
	switch {
	case got != want:
		t.Fatalf("a.md holds %q, want %q", got, want)
	case row.Generation == e.base.Generation && string(row.SHA256) == string(e.base.SHA256):
	case raced && row.Generation == e.base.Generation+1 && string(row.SHA256) == string(sum("other")):
	default:
		t.Fatalf("a.md holds %q; row %+v describes neither it nor the row before", got, row)
	}
	return kept
}
