//go:build linux

package intents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// The create's recovery table (ADR-0033, "Recovery tables"), one case per row and per kind of
// temp the row names. Each case sets the destination D (notes/b.md) and the temp P as the
// crash or the outside writer left them, recovers, and checks the action's outcome: the
// intent, b.md's row, the temp, the copies in recovery/<op-id>/, and that no path reached the
// logs. a.md's row is never touched.
func TestRecoverACreate(t *testing.T) {
	type outcome int
	const (
		drop    outcome = iota
		keep            // drop, keeping the temp
		forward         // roll forward
		flag
	)
	cases := []struct {
		name string
		dest string // "" absent, "/" a folder
		temp string // "" absent, "/" a folder, "~" a symlink, "=" the same inode as D
		want outcome
	}{
		{"absent, no temp", "", "", drop},
		{"absent, a partial temp", "", "ne", drop},
		{"absent, a complete temp", "", "new", drop}, // the destination was never at risk
		{"new, no temp", "new", "", forward},
		{"new, the temp the same inode", "new", "=", forward},
		{"new, a complete temp of another inode", "new", "new", drop},
		{"new, a partial temp of another inode", "new", "ne", drop},
		{"other, no temp", "other", "", drop},
		{"other, a partial temp", "other", "ne", drop},
		{"a folder, no temp", "/", "", drop},
		{"a folder, a partial temp", "/", "ne", drop},
		{"other, a complete temp", "other", "new", keep},
		{"a folder, a complete temp", "/", "new", keep},
		{"other, the temp the same inode", "other", "=", flag},
		{"a temp that is a folder", "", "/", flag},
		{"a temp that is a symlink", "", "~", flag},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			e.createIntent()
			dest := filepath.Join(e.dir, "notes", "b.md")
			switch c.dest {
			case "":
			case "/":
				must(t, os.Mkdir(dest, 0o700))
			default:
				e.write("notes/b.md", c.dest)
			}
			e.placeTemp(c.temp, dest)
			e.recover()
			in, open := e.intent()
			_, there := e.rowAt("notes/b.md")
			switch c.want {
			case forward:
				if open {
					t.Fatal("rolled forward, but the intent is still there")
				}
				// The stat after the temp's name went: unlinking it changed the ctime.
				e.checkCreatedRow(t)
			case flag:
				if !open || !in.Flagged || there {
					t.Fatalf("intent %+v (open %v), b.md's row %v; want it flagged, no row", in, open, there)
				}
			default:
				if open || there {
					t.Fatalf("dropped: intent %v, b.md's row %v; want neither (the scan gives b.md its own ID)", open, there)
				}
			}
			if got, _ := e.rowAt("notes/a.md"); got.ID != a.ID || got.Generation != a.Generation {
				t.Fatalf("a.md's row %+v changed", got)
			}
			copies := e.copies()
			switch c.want {
			case keep:
				if len(copies) != 1 || copies["temp"] != "new" {
					t.Fatalf("recovery copies %v; want the complete temp", copies)
				}
			case flag:
				regular := c.temp != "/" && c.temp != "~"
				if regular != (copies["temp"] != "") || (c.dest != "" && c.dest != "/" && copies["target"] != c.dest) {
					t.Fatalf("recovery copies %v; want both sides that are files", copies)
				}
			default:
				if len(copies) != 0 {
					t.Fatalf("recovery copies %v; want none", copies)
				}
			}
			if spared := c.want == flag; e.exists(e.temp()) != (spared && c.temp != "") {
				t.Fatalf("the temp is there: %v; want it only for a flagged intent", e.exists(e.temp()))
			}
			if c.dest != "" && c.dest != "/" && e.read("notes/b.md") != c.dest {
				t.Fatalf("b.md holds %q, want %q", e.read("notes/b.md"), c.dest)
			}
			if strings.Contains(e.logs.String(), "b.md") {
				t.Fatalf("a path reached the logs: %s", e.logs.String())
			}
		})
	}
}

// placeTemp puts the temp as kind says: "" none, "/" a folder, "~" a symlink to target, "="
// a second name of target, else a file holding kind.
func (e *env) placeTemp(kind, target string) {
	e.t.Helper()
	temp := filepath.Join(e.dir, e.temp())
	switch kind {
	case "":
	case "/":
		must(e.t, os.Mkdir(temp, 0o700))
	case "~":
		must(e.t, os.Symlink("../notes/b.md", temp))
	case "=":
		must(e.t, os.Link(target, temp))
	default:
		e.write(e.temp(), kind)
	}
}

// TestRecoverACreateOverAVacatedRow: rolling a create forward over a row still on the
// destination (its file went outside PostelMD) vacates that row, its ID kept and suspect, and
// gives the file a new ID (ADR-0033, "Giving a path a row").
func TestRecoverACreateOverAVacatedRow(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	must(t, e.db.Begin(ctx, opA, sqlstore.CreateIntent{Path: "notes/a.md", NewSHA256: sum("new")}, t0))
	must(t, os.Remove(filepath.Join(e.dir, "notes", "a.md")))
	e.write("notes/a.md", "new")
	if tot := e.recover(); tot.RolledForward != 1 {
		t.Fatalf("recovery %+v, want the create rolled forward", tot)
	}
	now, _ := e.rowAt("notes/a.md")
	all, err := e.db.Files(ctx)
	must(t, err)
	if len(all) != 2 || now.ID == a.ID || now.Generation != 1 {
		t.Fatalf("rows %+v; want a.md's old row vacated beside a new one at generation 1", all)
	}
}

// staleCreate answers CompleteCreate as a completion whose rows aren't as the intent recorded.
type staleCreate struct{ Store }

func (staleCreate) CompleteCreate(context.Context, string, sqlstore.FileStat, time.Time) (string, error) {
	return "", sqlstore.ErrIntentStale
}

// TestARollForwardOfAStaleCreateIsFlagged: ErrIntentStale from the completion (which only a
// writer ignoring the instance lock can cause) flags the create, with b.md copied.
func TestARollForwardOfAStaleCreateIsFlagged(t *testing.T) {
	e := newEnv(t)
	e.createIntent()
	e.write("notes/b.md", "new")
	e.wrap = func(s Store) Store { return staleCreate{s} }
	if tot := e.recover(); tot.Flagged != 1 || tot.RolledForward != 0 {
		t.Fatalf("recovery %+v, want the create flagged", tot)
	}
	if in, open := e.intent(); !open || !in.Flagged || e.copies()["target"] != "new" {
		t.Fatalf("intent %+v, %v, copies %v; want it flagged, b.md copied", in, open, e.copies())
	}
}
