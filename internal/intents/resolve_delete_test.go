//go:build linux

package intents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// flagDelete begins dc's delete, builds S, F and E (buildDelete), and runs recovery, which must
// flag it; a non-nil stale is what the roll forward's completion answers (ErrIntentStale: the
// rows not as recorded; ErrTrashState: the record not moving).
func (e *env) flagDelete(t *testing.T, dc deleteCase, S, F, E string, stale error) {
	t.Helper()
	e.deleteIntent(dc)
	e.buildDelete(dc, S, F, E)
	if stale != nil {
		e.wrap = func(s Store) Store { return staleDelete{s, stale} }
	}
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v; want the delete flagged", tot)
	}
	e.wrap = nil
}

// TestResolveAFlaggedDeleteInTheTrash: a flagged delete whose item is in the trash under the
// recorded inode ends as applied (ADR-0047): its record trashed, so the trash lists it and a
// restore takes it, and every row under it tombstoned (trashed). The flag is recovery's: the
// roll forward's completion found the rows not as recorded.
func TestResolveAFlaggedDeleteInTheTrash(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.flagDelete(t, dc, "", "present", "same", sqlstore.ErrIntentStale)
			res, err := e.resolveID(stampA)
			must(t, err)
			if !res.Applied || res.Kind != sqlstore.IntentDelete {
				t.Fatalf("resolution %+v; want the delete applied", res)
			}
			e.checkDeleteOutcome(t, dc, before, true, false)
			if r := e.records()[stampA]; !r.Clock.After(t0) || !r.DeletedAt.Equal(t0) {
				t.Fatalf("record %+v; want its clock restarted at the resolve", r)
			}
			items, _, err := NewSaver(e.db, e.v).ListTrash(ctx, 10)
			must(t, err)
			if len(items) != 1 || items[0].ID != stampA {
				t.Fatalf("the trash lists %+v; want the resolved delete's item", items)
			}
			if l := e.logs.String(); !strings.Contains(l, `"applied":true`) || strings.Contains(l, "notes") {
				t.Fatalf("the audit records: %s", l)
			}
		})
	}
}

// TestResolveAFlaggedDeleteNotInTheTrash: a flagged delete whose item isn't in the trash ends
// as not applied (ADR-0047): its moving record removed, its rows left as they were, so the scan
// finds each file wherever the other writer put it (rule 1) and keeps its ID. The flag is
// recovery's "absent / any / absent": a shell user moved the item out of the vault's notes, here
// to away, before the rename.
func TestResolveAFlaggedDeleteNotInTheTrash(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.flagDelete(t, dc, "", "present", "", nil)
			res, err := e.resolveID(stampA)
			must(t, err)
			if _, open := e.intent(); open || res.Applied || len(e.records()) != 0 {
				t.Fatalf("resolution %+v, records %v; want the delete ended, not applied, unrecorded", res, e.records())
			}
			e.checkRowsUnmoved(t, before)
			e.scanPass()
			after := e.rows()
			for p, b := range before {
				want := p
				if dc.under(p) {
					want = "away" + strings.TrimPrefix(p, dc.path)
				}
				if a := after[want]; a.ID != b.ID {
					t.Fatalf("%s's row %+v; want ID %s at %s", p, a, b.ID, want)
				}
			}
		})
	}
}

// TestResolveAFlaggedDeleteWithAnotherEntry: a flagged delete whose stamp folder holds another
// item under the deleted item's name (recovery's flag on "same / present / another inode")
// ends as not applied: the record removed, so the other item is neither listed nor purged
// (ADR-0033: an entry with no record stays for the operator), and the deleted item keeps its
// rows at its path.
func TestResolveAFlaggedDeleteWithAnotherEntry(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.flagDelete(t, dc, "same", "present", "another", nil)
			res, err := e.resolveID(stampA)
			must(t, err)
			if res.Applied || len(e.records()) != 0 || !e.exists(dc.entry()) {
				t.Fatalf("resolution %+v, records %v; want it not applied, the other entry left", res, e.records())
			}
			e.checkRowsUnmoved(t, before)
			items, _, err := NewSaver(e.db, e.v).ListTrash(ctx, 10)
			must(t, err)
			if len(items) != 0 {
				t.Fatalf("the trash lists %+v; want nothing", items)
			}
		})
	}
}

// TestResolveADeleteFlaggedForItsRecord: a delete whose roll forward found its record not
// moving (ErrTrashState: a writer ignoring the instance lock) is flagged, and resolve ends it
// either way (ADR-0047): applied with the item in the trash, or not applied once the operator
// has moved the item back to its path.
func TestResolveADeleteFlaggedForItsRecord(t *testing.T) {
	for _, dc := range deleteCases {
		for _, applied := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/applied %v", dc.name, applied), func(t *testing.T) {
				e := newMoveEnv(t)
				e.flagDelete(t, dc, "", "present", "same", sqlstore.ErrTrashState)
				if !applied {
					must(t, os.Rename(filepath.Join(e.dir, dc.entry()), filepath.Join(e.dir, dc.path)))
				}
				res, err := e.resolveID(stampA)
				must(t, err)
				state := e.records()[stampA].State
				if _, open := e.intent(); open || res.Applied != applied || applied != (state == "trashed") ||
					!applied && state != "" {
					t.Fatalf("resolution %+v, record %q; want the intent ended, applied %v", res, state, applied)
				}
			})
		}
	}
}

// TestResolveJudgesTheEntryByItsWholeIdentity: the entry is the deleted item only on the
// device, inode and kind the intent recorded (ADR-0047): an entry with the recorded inode on
// another device, or of another kind, is another item, so the delete wasn't applied.
func TestResolveJudgesTheEntryByItsWholeIdentity(t *testing.T) {
	dc := deleteCases[0]
	for name, tweak := range map[string]func(p *sqlstore.DeleteIntent){
		"another device": func(p *sqlstore.DeleteIntent) { p.Device++ },
		"another kind":   func(p *sqlstore.DeleteIntent) { p.Folder = true },
	} {
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			it, err := e.v.ItemAt(dc.path)
			must(t, err)
			p := sqlstore.DeleteIntent{Path: sqlstore.BytePath(dc.path), Device: it.Stat.Device, Inode: it.Stat.Inode,
				Mechanism: sqlstore.MechanismNoReplace}
			tweak(&p)
			must(t, e.db.BeginDelete(ctx, stampA, p, sqlstore.NewTrashItem{Name: "a.md", OriginalPath: dc.path, Kind: "file"}, t0))
			e.buildDelete(dc, "", "present", "same") // the file, its inode kept, in the stamp folder
			if tot := e.recover(); tot.Flagged != 1 {
				t.Fatalf("recovery %+v; want the delete flagged", tot)
			}
			res, err := e.resolveID(stampA)
			must(t, err)
			if res.Applied || len(e.records()) != 0 {
				t.Fatalf("resolution %+v, records %v; want it not applied", res, e.records())
			}
		})
	}
}

// TestResolveRefusesADeleteAtBoth: a flagged delete whose file is, by resolve's time, both at
// its path and in the trash (here relinked at its path after recovery flagged it) is refused
// (ErrDeletedAtBoth): as applied, the purge would one day remove what is still at its path; as
// not applied, the entry would stay unrecorded. Nothing changes.
func TestResolveRefusesADeleteAtBoth(t *testing.T) {
	dc := deleteCases[0]
	e := newMoveEnv(t)
	e.flagDelete(t, dc, "", "present", "same", sqlstore.ErrIntentStale)
	must(t, os.Link(filepath.Join(e.dir, dc.entry()), filepath.Join(e.dir, dc.path)))
	if _, err := e.resolveID(stampA); !errors.Is(err, ErrDeletedAtBoth) {
		t.Fatalf("resolve = %v, want ErrDeletedAtBoth", err)
	}
	if in, open := e.intent(); !open || !in.Flagged || e.records()[stampA].State != "moving" ||
		strings.Contains(e.logs.String(), "intent.resolving") {
		t.Fatal("a refused resolve changed something")
	}
	if !e.exists(vault.TrashDir + "/" + stampA) {
		t.Fatal("the stamp folder went")
	}
}
