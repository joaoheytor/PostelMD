//go:build linux

package intents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestDeleteTable: every state of the item's path S, the stamp folder F and the entry E finds
// the one row of ADR-0033's delete table it belongs to, for a file and for a folder, judged on
// the recorded device, inode and kind; a state no row names is flagged. It covers what no
// disk can be made to show: a folder at both its path and in the trash under one inode
// (folders can't have two names), the same inode number on another device, and an item of the
// other kind under the recorded inode.
func TestDeleteTable(t *testing.T) {
	const dev, ino = 7, 42
	item := func(dir bool, device, inode uint64) vault.Item {
		return vault.Item{Present: true, Dir: dir, Stat: fs.Stat{Device: device, Inode: inode}}
	}
	F := item(true, dev, 99)
	for _, folder := range []bool{false, true} {
		p := sqlstore.DeleteIntent{Folder: folder, Device: dev, Inode: ino}
		same, absent, another := item(folder, dev, ino), vault.Item{}, item(folder, dev, ino+1)
		otherDevice, otherKind := item(folder, dev+1, ino), item(!folder, dev, ino)
		forwardBoth := deleteForwardUnlink
		if folder {
			forwardBoth = deleteFlag
		}
		for _, c := range []struct {
			name    string
			S, F, E vault.Item
			want    deleteAction
		}{
			{"same, absent, absent", same, absent, absent, deleteDrop},
			{"same, present, absent", same, F, absent, deleteDrop},
			{"same, a file where F goes, absent", same, item(false, dev, 99), absent, deleteDrop},
			{"absent, present, same", absent, F, same, deleteForward},
			{"another inode, present, same", another, F, same, deleteForward},
			{"not the recorded kind, present, same", otherKind, F, same, deleteForward},
			{"same, present, same", same, F, same, forwardBoth},
			{"absent, absent, absent", absent, absent, absent, deleteFlag},
			{"absent, present, absent", absent, F, absent, deleteFlag},
			{"absent, present, another inode", absent, F, another, deleteFlag},
			{"absent, present, the inode on another device", absent, F, otherDevice, deleteFlag},
			{"absent, present, not the recorded kind", absent, F, otherKind, deleteFlag},
			{"another inode, absent, absent", another, absent, absent, deleteFlag},
			{"another inode, present, another inode", another, F, another, deleteFlag},
			{"same, present, another inode", same, F, another, deleteFlag},
			{"same, present, the inode on another device", same, F, otherDevice, deleteFlag},
			{"the inode on another device, absent, absent", otherDevice, absent, absent, deleteFlag},
		} {
			got, why := deleteRow(c.S, c.F, c.E, p)
			if got != c.want || (got == deleteFlag) != (why != "") {
				t.Errorf("folder %v, %s: %v %q, want %v", folder, c.name, got, why, c.want)
			}
		}
	}
}

// deleteStates are the delete table's states on disk, as TestRecoverADelete builds them: S, F
// and E, each "same" (the deleted item), "" absent, "another" (another item of the kind), and
// for F "present" (empty) or "full" (holding another name).
var deleteStates = []struct {
	name    string
	S, F, E string
	want    outcome
}{
	{"same, absent, absent", "same", "", "", drop},
	{"same, present, absent", "same", "present", "", drop},
	{"same, present with another name in it, absent", "same", "full", "", drop},
	{"absent, present, same", "", "present", "same", forward},
	{"another inode, present, same", "another", "present", "same", forward},
	{"same, present, same", "same", "present", "same", forward}, // a file only: a folder can't have two names
	{"absent, absent, absent", "", "", "", flag},
	{"absent, present, absent", "", "present", "", flag},
	{"absent, present, another inode", "", "present", "another", flag},
	{"another inode, absent, absent", "another", "", "", flag},
	{"another inode, present, another inode", "another", "present", "another", flag},
	{"same, present, another inode", "same", "present", "another", flag},
}

type outcome int

const (
	drop outcome = iota
	forward
	flag
)

// TestRecoverADelete: the delete table's rows on disk, for a file and for a folder, each state
// built as the crash or the outside writer leaves it, then recovered: the action's outcome on
// the intent, the record, the rows, the vault and the copies, and no path in the logs.
func TestRecoverADelete(t *testing.T) {
	for _, dc := range deleteCases {
		for _, c := range deleteStates {
			if dc.folder && c.S == "same" && c.E == "same" {
				continue // TestDeleteTable
			}
			t.Run(dc.name+"/"+c.name, func(t *testing.T) {
				e := newMoveEnv(t)
				before := e.rows()
				e.deleteIntent(dc)
				e.buildDelete(dc, c.S, c.F, c.E)
				tot := e.recover()
				in, open := e.intent()
				switch c.want {
				case drop:
					if tot.Dropped != 1 || open || len(e.records()) != 0 {
						t.Fatalf("recovery %+v, records %v; want the delete dropped", tot, e.records())
					}
					if stamp := vault.TrashDir + "/" + stampA; e.exists(stamp) != (c.F == "full") {
						t.Fatalf("stamp folder there %v; want it removed only if empty", e.exists(stamp))
					}
					e.checkRowsUnmoved(t, before)
				case forward:
					if tot.RolledForward != 1 || open {
						t.Fatalf("recovery %+v; want the delete rolled forward", tot)
					}
					if c.S == "same" && e.exists(dc.path) {
						t.Fatal("the item's second name is still there")
					}
					e.checkDeleteOutcome(t, dc, before, true, c.S == "another")
				case flag:
					if tot.Flagged != 1 || !open || !in.Flagged || e.records()[stampA].State != "moving" {
						t.Fatalf("recovery %+v, records %v; want the delete flagged, its record moving", tot, e.records())
					}
					e.checkRowsUnmoved(t, before)
					e.checkDeleteCopies(t, dc)
				}
				if l := e.logs.String(); strings.Contains(l, "notes") || strings.Contains(l, "a.md") {
					t.Fatalf("a path reached the logs: %s", l)
				}
			})
		}
	}
}

// buildDelete puts the item's path, the stamp folder and the entry of dc's begun delete in the
// states S, F and E name (as deleteStates).
func (e *env) buildDelete(dc deleteCase, S, F, E string) {
	e.t.Helper()
	src, entry, away := filepath.Join(e.dir, dc.path), filepath.Join(e.dir, dc.entry()), filepath.Join(e.dir, "away")
	stamp := filepath.Dir(entry)
	if F != "" {
		must(e.t, os.MkdirAll(stamp, 0o700))
	}
	if F == "full" {
		e.write(vault.TrashDir+"/"+stampA+"/other", "outside")
	}
	switch {
	case E == "same" && S == "same":
		must(e.t, os.Link(src, entry))
	case E == "same":
		must(e.t, os.Rename(src, entry))
	case S != "same":
		must(e.t, os.Rename(src, away)) // an outside writer moved it elsewhere
	}
	place := func(p string) {
		if dc.folder {
			must(e.t, os.Mkdir(p, 0o700))
			return
		}
		must(e.t, os.WriteFile(p, []byte("outside"), 0o600))
	}
	if S == "another" {
		place(src)
	}
	if E == "another" {
		place(entry)
	}
}

// checkDeleteCopies checks a flagged delete's copies: each side that is a regular file, the
// item's path as "source" and the entry as "entry"; a folder has none.
func (e *env) checkDeleteCopies(t *testing.T, dc deleteCase) {
	t.Helper()
	want := map[string]string{}
	for name, p := range map[string]string{"source": dc.path, "entry": dc.entry()} {
		if b, err := os.ReadFile(filepath.Join(e.dir, p)); err == nil { //nolint:gosec // G304: the test's own vault
			want[name] = string(b)
		}
	}
	got := e.copiesOf(stampA)
	if len(got) != len(want) {
		t.Fatalf("copies %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("copies %v, want %v", got, want)
		}
	}
}

// staleDelete's CompleteDelete answers err, as if the rows or the record weren't as the
// intent began them.
type staleDelete struct {
	Store
	err error
}

func (s staleDelete) CompleteDelete(context.Context, string, time.Time) error { return s.err }

// TestARollForwardOfAStaleDeleteIsFlagged: a delete rolled forward whose completion finds the
// rows not as the intent recorded (ErrIntentStale: only a writer ignoring the instance lock)
// is flagged, its sides copied, nothing rolled forward. One whose record is no longer moving
// (ErrTrashState, the same cause) stops the start instead, the intent left open: resolve needs
// that record, so a flag could never end.
func TestARollForwardOfAStaleDeleteIsFlagged(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.deleteIntent(dc)
			e.buildDelete(dc, "", "present", "same")
			e.wrap = func(s Store) Store { return staleDelete{s, sqlstore.ErrTrashState} }
			if _, err := e.tryRecover(); !errors.Is(err, sqlstore.ErrTrashState) {
				t.Fatalf("recovery = %v, want ErrTrashState", err)
			}
			if in, open := e.intent(); !open || in.Flagged {
				t.Fatal("the intent isn't left open")
			}
			e.wrap = func(s Store) Store { return staleDelete{s, sqlstore.ErrIntentStale} }
			if tot := e.recover(); tot.Flagged != 1 || tot.RolledForward != 0 {
				t.Fatalf("recovery %+v; want the delete flagged", tot)
			}
			if in, open := e.intent(); !open || !in.Flagged {
				t.Fatal("the intent isn't flagged")
			}
			e.checkRowsUnmoved(t, before)
			e.checkDeleteCopies(t, dc)
		})
	}
}

// TestADeleteNamingNoTrashPathIsFlagged: an intent whose op ID isn't a stamp (the store takes
// any name without a slash; the vault takes only a stamp) names no path in the trash: flagged,
// never a path built from it.
func TestADeleteNamingNoTrashPathIsFlagged(t *testing.T) {
	e := newMoveEnv(t)
	before := e.rows()
	r := e.rows()["notes/a.md"]
	must(t, e.db.BeginDelete(ctx, "..", sqlstore.DeleteIntent{Path: "notes/a.md", Device: r.Stat.Device, Inode: r.Stat.Inode,
		Mechanism: sqlstore.MechanismNoReplace}, sqlstore.NewTrashItem{Name: "a.md", OriginalPath: "notes/a.md", Kind: "file"}, t0))
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v; want the delete flagged", tot)
	}
	e.checkRowsUnmoved(t, before)
	if !e.exists("notes/a.md") {
		t.Fatal("the item moved")
	}
}
