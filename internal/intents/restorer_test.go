//go:build linux

package intents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestRestoreTable: every state of the entry E and the destination D finds the one row of
// ADR-0033's restore table it belongs to, for a file and for a folder, judged on the recorded
// device, inode and kind; a state no row names is flagged. It covers what no disk can be made
// to show: a folder at both places under one inode, the same inode number on another device,
// and an item of the other kind under the recorded inode.
func TestRestoreTable(t *testing.T) {
	const dev, ino = 7, 42
	item := func(dir bool, device, inode uint64) vault.Item {
		return vault.Item{Present: true, Dir: dir, Stat: fs.Stat{Device: device, Inode: inode}}
	}
	for _, folder := range []bool{false, true} {
		p := sqlstore.RestoreIntent{Folder: folder, Device: dev, Inode: ino}
		same, absent, another := item(folder, dev, ino), vault.Item{}, item(folder, dev, ino+1)
		otherDevice, otherKind := item(folder, dev+1, ino), item(!folder, dev, ino)
		forwardBoth := restoreForwardUnlink
		if folder {
			forwardBoth = restoreFlag
		}
		for _, c := range []struct {
			name string
			E, D vault.Item
			want restoreAction
		}{
			{"same, absent", same, absent, restoreDrop},
			{"same, another inode", same, another, restoreDrop},
			{"same, not the recorded kind", same, otherKind, restoreDrop},
			{"same, the inode on another device", same, otherDevice, restoreDrop},
			{"absent, same", absent, same, restoreForward},
			{"same, same", same, same, forwardBoth},
			{"absent, absent", absent, absent, restoreFlag},
			{"absent, another inode", absent, another, restoreFlag},
			{"absent, the inode on another device", absent, otherDevice, restoreFlag},
			{"another inode, same", another, same, restoreFlag},
			{"not the recorded kind, same", otherKind, same, restoreFlag},
			{"another inode, absent", another, absent, restoreFlag},
			{"another inode, another inode", another, another, restoreFlag},
			{"the inode on another device, absent", otherDevice, absent, restoreFlag},
		} {
			got, why := restoreRow(c.E, c.D, p)
			if got != c.want || (got == restoreFlag) != (why != "") {
				t.Errorf("folder %v, %s: %v %q, want %v", folder, c.name, got, why, c.want)
			}
		}
	}
}

// restoreStates are the restore table's states on disk, as TestRecoverARestore builds them (E
// and D as buildRestore names them).
var restoreStates = []struct {
	name, E, D string
	want       outcome
}{
	{"same, absent", "same", "", drop},
	{"same, another inode", "same", "another", drop},
	{"absent, same", "", "same", forward},
	{"absent with its stamp folder gone, same", "gone", "same", forward},
	{"same, same", "same", "same", forward}, // a file only: a folder can't have two names
	{"absent, absent", "", "", flag},
	{"absent, another inode", "", "another", flag},
	{"another inode, same", "another", "same", flag},
	{"another inode, absent", "another", "", flag},
}

// TestRecoverARestore: the restore table's rows on disk, for a file and for a folder, each
// state built as the crash or the outside writer leaves it, then recovered: the action's
// outcome on the intent, the record, the rows, the vault and the copies, and no path in the
// logs.
func TestRecoverARestore(t *testing.T) {
	for _, dc := range deleteCases {
		for _, c := range restoreStates {
			if dc.folder && c.E == "same" && c.D == "same" {
				continue // TestRestoreTable
			}
			t.Run(dc.name+"/"+c.name, func(t *testing.T) {
				e, before := trashedEnv(t, dc)
				e.restoreIntent(dc)
				e.buildRestore(dc, c.E, c.D)
				tot := e.recover()
				in, open := e.intent()
				switch c.want {
				case drop:
					if tot.Dropped != 1 || open || e.records()[stampA].State != "trashed" || !e.exists(dc.entry()) {
						t.Fatalf("recovery %+v, records %v; want the restore dropped, its record trashed", tot, e.records())
					}
					if c.D == "another" && (!e.exists(dc.path) || !dc.folder && e.read(dc.path) != "outside") {
						t.Fatal("the other item at the destination changed")
					}
					if c.D == "" && e.exists(dc.path) {
						t.Fatal("a dropped restore left something at its destination")
					}
				case forward:
					if tot.RolledForward != 1 || open {
						t.Fatalf("recovery %+v; want the restore rolled forward", tot)
					}
					e.checkRestoreOutcome(t, dc, before, true)
				case flag:
					if tot.Flagged != 1 || !open || !in.Flagged || e.records()[stampA].State != "restoring" {
						t.Fatalf("recovery %+v, records %v; want the restore flagged, its record restoring", tot, e.records())
					}
					e.checkRestoreCopies(t, dc)
				}
				if l := e.logs.String(); strings.Contains(l, "notes") || strings.Contains(l, "a.md") {
					t.Fatalf("a path reached the logs: %s", l)
				}
			})
		}
	}
}

// checkRestoreCopies checks a flagged restore's copies: each side that is a regular file, the
// entry as "entry" and the destination as "destination"; a folder has none.
func (e *env) checkRestoreCopies(t *testing.T, dc deleteCase) {
	t.Helper()
	want := map[string]string{}
	for name, p := range map[string]string{"entry": dc.entry(), "destination": dc.path} {
		if b, err := os.ReadFile(filepath.Join(e.dir, p)); err == nil { //nolint:gosec // G304: the test's own vault
			want[name] = string(b)
		}
	}
	got := e.copiesOf(opA)
	if len(got) != len(want) {
		t.Fatalf("copies %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("copies %v, want %v", got, want)
		}
	}
}

// staleRestore's CompleteRestore answers err, as if the record or the destination's rows
// weren't as the intent began them; its Drop answers err too when dropErr.
type staleRestore struct {
	Store
	err     error
	dropErr bool
}

func (s staleRestore) CompleteRestore(context.Context, string, []sqlstore.NewFile, time.Time) error {
	return s.err
}

func (s staleRestore) Drop(ctx context.Context, opID string) error {
	if s.dropErr {
		return s.err
	}
	return s.Store.Drop(ctx, opID)
}

// TestAStaleRestoreIsFlagged: a restore rolled forward whose completion finds the record
// (ErrTrashState) or the destination's rows (ErrIntentStale) not as the intent began them, and
// one dropped whose record isn't restoring (only a writer ignoring the instance lock, in each
// case), is flagged, its sides copied, nothing rolled forward or dropped (ADR-0048).
func TestAStaleRestoreIsFlagged(t *testing.T) {
	for _, dc := range deleteCases {
		for _, c := range []struct {
			name, E, D string
			err        error
			drop       bool
		}{
			{"roll forward, record", "", "same", sqlstore.ErrTrashState, false},
			{"roll forward, rows", "", "same", sqlstore.ErrIntentStale, false},
			{"drop, record", "same", "", sqlstore.ErrTrashState, true},
		} {
			t.Run(dc.name+"/"+c.name, func(t *testing.T) {
				e, _ := trashedEnv(t, dc)
				e.restoreIntent(dc)
				e.buildRestore(dc, c.E, c.D)
				e.wrap = func(s Store) Store { return staleRestore{s, c.err, c.drop} }
				if tot, err := e.tryRecover(); err != nil || tot.Flagged != 1 || tot.RolledForward+tot.Dropped != 0 {
					t.Fatalf("recovery %+v, %v; want the restore flagged", tot, err)
				}
				if in, open := e.intent(); !open || !in.Flagged {
					t.Fatal("the intent isn't flagged")
				}
				e.checkRestoreCopies(t, dc)
			})
		}
	}
}

// TestARestoreNamingNoTrashEntryIsFlagged: an intent whose entry isn't the one its trash op ID
// names (the store takes any path; the vault takes only that one) names no path a restore
// writes: flagged, never a path built from it, and nothing moves.
func TestARestoreNamingNoTrashEntryIsFlagged(t *testing.T) {
	dc := deleteCases[0]
	e, _ := trashedEnv(t, dc)
	E, err := e.v.EntryAt(stampA, dc.entry())
	must(t, err)
	for i, c := range []struct{ entry, to string }{
		{"keep.md", "back.md"},
		{vault.TrashDir + "/" + stampA, "back.md"},
		{vault.TrashDir + "/" + stampA + "/../" + stampA + "/a.md", "back.md"},
		{dc.entry(), vault.TrashDir + "/back.md"}, // a destination no restore writes
		{dc.entry(), ".postelmd-tmp/back.md"},
	} {
		op := strings.Repeat("0", 31) + string(rune('1'+i))
		must(t, e.db.BeginRestore(ctx, op, sqlstore.RestoreIntent{TrashOpID: stampA, Entry: sqlstore.BytePath(c.entry),
			To: sqlstore.BytePath(c.to), Device: E.Stat.Device, Inode: E.Stat.Inode, Mechanism: sqlstore.MechanismNoReplace}, t0))
		if tot := e.recover(); tot.Flagged != 1 {
			t.Fatalf("%s to %s: recovery %+v; want the restore flagged", c.entry, c.to, tot)
		}
		must(t, e.db.ResolveRestore(ctx, op, sqlstore.RestoreResolution{Ending: sqlstore.RestoreNotApplied}, t0))
	}
	if !e.exists(dc.entry()) || !e.exists("keep.md") || e.exists("back.md") {
		t.Fatal("an item moved")
	}
}
