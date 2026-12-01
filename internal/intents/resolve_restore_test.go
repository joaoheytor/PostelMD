//go:build linux

package intents

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// flaggedRestore begins dc's restore of its trashed item, builds E and D (buildRestore) and
// flags the intent: by recovery when stale is not nil (what the completion or drop answers,
// staleRestore), by hand otherwise, as a writer ignoring the instance lock would leave it for
// the states recovery itself ends. It returns the rows before the delete.
func flaggedRestore(t *testing.T, dc deleteCase, E, D string, stale error) (*env, map[string]sqlstore.File) {
	t.Helper()
	e, before := trashedEnv(t, dc)
	e.restoreIntent(dc)
	e.buildRestore(dc, E, D)
	if stale == nil {
		must(t, e.db.Flag(ctx, opA))
		return e, before
	}
	e.wrap = func(s Store) Store { return staleRestore{s, stale, E == "same"} }
	if tot := e.recover(); tot.Flagged != 1 {
		t.Fatalf("recovery %+v; want the restore flagged", tot)
	}
	e.wrap = nil
	return e, before
}

// TestResolveAFlaggedRestoreAtItsDestination: a flagged restore whose item is at its
// destination under the recorded inode ends as applied (ADR-0048): every file there gets a new
// ID, the record goes, and the trash no longer lists it. The flag is recovery's: the roll
// forward's completion found the record not restoring. The audit records say so, without a
// path.
func TestResolveAFlaggedRestoreAtItsDestination(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e, before := flaggedRestore(t, dc, "", "same", sqlstore.ErrTrashState)
			res, err := e.resolve()
			must(t, err)
			if !res.Applied || res.Nowhere || res.Kind != sqlstore.IntentRestore {
				t.Fatalf("resolution %+v; want the restore applied", res)
			}
			e.checkRestoreOutcome(t, dc, before, true)
			if l := e.logs.String(); !strings.Contains(l, `"ending":"applied"`) || strings.Contains(l, "notes") {
				t.Fatalf("the audit records: %s", l)
			}
		})
	}
}

// TestResolveAFlaggedRestoreStillInTheTrash: a flagged restore whose item is still in the
// trash ends as not applied (ADR-0048): its record trashed again, its clock unchanged, so the
// trash lists it and a restore takes it. The flag is recovery's: its drop found the record not
// restoring.
func TestResolveAFlaggedRestoreStillInTheTrash(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e, before := flaggedRestore(t, dc, "same", "", sqlstore.ErrTrashState)
			was := e.records()[stampA]
			res, err := e.resolve()
			must(t, err)
			if res.Applied || res.Nowhere {
				t.Fatalf("resolution %+v; want the restore not applied", res)
			}
			e.checkRestoreOutcome(t, dc, before, false)
			if r := e.records()[stampA]; !r.Clock.Equal(was.Clock) {
				t.Fatalf("record %+v; want its clock unchanged, %v", r, was.Clock)
			}
			s, _ := e.saver()
			if to, err := s.RestoreTrashed(ctx, stampA, dc.folderOf(), ""); err != nil || to != dc.path {
				t.Fatalf("restore after resolve = %q, %v", to, err)
			}
		})
	}
}

// TestResolveARestoreWhoseRecordIsGone: a flagged restore not applied whose record is gone
// (only a writer ignoring the instance lock removes one) gets it back from the intent and its
// entry (ADR-0048): the item's name and kind, the stamp's time as its delete's, no original
// path, its clock started at the resolve; the item is listed again and restorable.
func TestResolveARestoreWhoseRecordIsGone(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e, _ := flaggedRestore(t, dc, "same", "", nil)
			was := e.records()[stampA]
			must(t, e.db.DropTrashRecord(ctx, stampA, "restoring"))
			res, err := e.resolve()
			must(t, err)
			r, ok := e.records()[stampA]
			if res.Applied || res.Nowhere || !ok || r.State != "trashed" || r.Name != was.Name || r.Kind != was.Kind ||
				r.OriginalPath != nil || !r.DeletedAt.Equal(t0) || !r.Clock.After(t0) {
				t.Fatalf("resolution %+v, record %+v (there %v); want %+v's name and kind back, deleted at %v, trashed now",
					res, r, ok, was, t0)
			}
			items, _, err := NewSaver(e.db, e.v).ListTrash(ctx, 10)
			must(t, err)
			if len(items) != 1 || items[0].ID != stampA {
				t.Fatalf("the trash lists %+v; want the item back", items)
			}
			s, _ := e.saver()
			if to, err := s.RestoreTrashed(ctx, stampA, dc.folderOf(), ""); err != nil || to != dc.path {
				t.Fatalf("restore after resolve = %q, %v", to, err)
			}
		})
	}
}

// TestResolveAFlaggedRestoreFoundNowhere: a flagged restore whose item is neither in the trash
// nor at its destination (recovery's "absent / absent": a shell user moved it out of the trash)
// ends by removing its record (ADR-0048): the tombstones stay, and the scan gives the item, where
// it went, new IDs.
func TestResolveAFlaggedRestoreFoundNowhere(t *testing.T) {
	for _, dc := range deleteCases {
		t.Run(dc.name, func(t *testing.T) {
			e, before := flaggedRestore(t, dc, "", "", nil)
			res, err := e.resolve()
			must(t, err)
			if _, open := e.intent(); open || res.Applied || !res.Nowhere || len(e.records()) != 0 {
				t.Fatalf("resolution %+v, records %v; want the restore ended, its record removed", res, e.records())
			}
			e.scanPass()
			after := e.rows()
			for p, b := range before {
				if !dc.under(p) {
					continue
				}
				moved := "away" + strings.TrimPrefix(p, dc.path)
				if a, ok := after[moved]; !ok || a.ID == b.ID {
					t.Fatalf("%s's row %+v (there %v); want a new ID at %s", p, a, ok, moved)
				}
			}
		})
	}
}

// TestResolveJudgesARestoreByItsWholeIdentity: resolve takes E or D as the restored item only
// when it has the recorded inode and kind; another item there is not the item (ADR-0048). An
// outside item in the entry, the item at its destination: applied (recovery's own flag row);
// another item in either place and the item in neither: nowhere; the item in the trash and
// another at the destination: not applied.
func TestResolveJudgesARestoreByItsWholeIdentity(t *testing.T) {
	for _, dc := range deleteCases {
		for _, c := range []struct{ E, D, want string }{
			{"another", "same", "applied"},
			{"another", "", "nowhere"},
			{"", "another", "nowhere"},
			{"another", "another", "nowhere"},
			{"same", "another", "not applied"},
		} {
			t.Run(dc.name+"/"+c.E+","+c.D, func(t *testing.T) {
				e, _ := flaggedRestore(t, dc, c.E, c.D, nil)
				res, err := e.resolve()
				must(t, err)
				got := "not applied"
				switch {
				case res.Applied:
					got = "applied"
				case res.Nowhere:
					got = "nowhere"
				}
				if got != c.want {
					t.Fatalf("resolution %+v; want the restore %s", res, c.want)
				}
			})
		}
	}
}

// TestResolveRefusesARestoreAtBoth: a flagged restore whose file is, by resolve's time, both in
// the trash and at its destination is refused (ErrRestoredAtBoth): as applied, the entry would
// stay with no record; as not applied, the purge would one day remove what is also at the
// destination. Nothing changes. (A folder can't be at both on disk: TestRestoreTable.)
func TestResolveRefusesARestoreAtBoth(t *testing.T) {
	dc := deleteCases[0]
	e, _ := flaggedRestore(t, dc, "", "same", sqlstore.ErrIntentStale)
	must(t, os.Link(filepath.Join(e.dir, dc.path), filepath.Join(e.dir, dc.entry())))
	if _, err := e.resolve(); !errors.Is(err, ErrRestoredAtBoth) {
		t.Fatalf("resolve = %v, want ErrRestoredAtBoth", err)
	}
	if in, open := e.intent(); !open || !in.Flagged || e.records()[stampA].State != "restoring" ||
		strings.Contains(e.logs.String(), "intent.resolving") {
		t.Fatal("a refused resolve changed something")
	}
}
