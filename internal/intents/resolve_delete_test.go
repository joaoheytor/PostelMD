//go:build linux

package intents

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// flagDelete begins dc's delete, builds S, F and E (buildDelete), and runs recovery, which must
// flag it; stale makes the roll forward's completion find the rows not as recorded.
func (e *env) flagDelete(t *testing.T, dc deleteCase, S, F, E string, stale bool) {
	t.Helper()
	e.deleteIntent(dc)
	e.buildDelete(dc, S, F, E)
	if stale {
		e.wrap = func(s Store) Store { return staleDelete{s, sqlstore.ErrIntentStale} }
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
			e.flagDelete(t, dc, "", "present", "same", true)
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
			e.flagDelete(t, dc, "", "present", "", false)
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
			e.flagDelete(t, dc, "same", "present", "another", false)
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

// TestResolveRefusesADeleteAtBoth: a flagged delete whose file is, by resolve's time, both at
// its path and in the trash (here relinked at its path after recovery flagged it) is refused
// (ErrDeletedAtBoth): as applied, the purge would one day remove what is still at its path; as
// not applied, the entry would stay unrecorded. Nothing changes.
func TestResolveRefusesADeleteAtBoth(t *testing.T) {
	dc := deleteCases[0]
	e := newMoveEnv(t)
	e.flagDelete(t, dc, "", "present", "same", true)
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
