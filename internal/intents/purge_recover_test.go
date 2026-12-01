//go:build linux

package intents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestRecoverThePurgeTable builds each row of ADR-0033's purge table for a file and a folder,
// and checks the start's action: a trashed record with its entry, nothing; a purging record
// with its entry whole, partly removed or gone, resumed (the rest removed, the record
// deleted); a trashed record whose entry a shell user removed, the record deleted with a
// warning and an audit event. The tombstones stay, and no path or name reaches the logs.
func TestRecoverThePurgeTable(t *testing.T) {
	for _, c := range deleteCases {
		for _, row := range []struct{ state, entry string }{
			{"trashed", "whole"}, {"purging", "whole"}, {"purging", "partial"}, {"purging", "gone"}, {"trashed", "gone"},
		} {
			t.Run(c.name+"/"+row.state+"/"+row.entry, func(t *testing.T) {
				e, before := trashedEnv(t, c)
				if row.state == "purging" {
					must(t, e.db.BeginPurge(ctx, stampA))
				}
				switch row.entry {
				case "partial":
					first := filepath.Join(e.dir, c.entry())
					if c.folder {
						first = filepath.Join(first, "sub", "c.md")
					}
					must(t, os.Remove(first))
				case "gone":
					must(t, os.RemoveAll(filepath.Join(e.dir, c.entry())))
				}
				tot, err := e.purger().Recover(ctx)
				must(t, err)
				switch {
				case row.state == "trashed" && row.entry == "whole":
					if tot.any() {
						t.Fatalf("recovery %+v; want nothing done", tot)
					}
					e.checkInTrash(t, c)
				case row.state == "trashed":
					ev := e.audits(t, "trash.record_dropped")
					if tot.Dropped != 1 || len(ev) != 1 || ev[0]["trash_id"] != stampA || !strings.Contains(e.logs.String(), `"level":"WARN"`) {
						t.Fatalf("recovery %+v, audit %v; want the record dropped, with a warning and an audit event", tot, ev)
					}
					if _, there := e.records()[stampA]; there {
						t.Fatal("the record is still there")
					}
					e.checkTombstones(t, c, before)
				default:
					ev := e.audits(t, "trash.purged")
					there := row.entry == "whole" || row.entry == "partial" && c.folder // a file partly removed is gone
					if tot.Resumed != 1 || len(ev) != 1 || ev[0]["trigger"] != "recovery" || ev[0]["entry_was_there"] != there {
						t.Fatalf("recovery %+v, audit %v; want the purge resumed", tot, ev)
					}
					e.checkPurged(t, c, before)
				}
				e.checkNoNames(t)
			})
		}
	}
}

// TestRecoverLeavesOtherRecords: a restoring or moving record follows its intent's table, not
// the purge's, so the purge's recovery leaves it as it is, its entry there or not; so does it
// a trashed old-layout record with its entry, and one whose entry has gone goes with an audit
// event that names it by its stamp alone.
func TestRecoverLeavesOtherRecords(t *testing.T) {
	e, _, _ := trashEnv(t)
	keep := deleteCase{"keep", "keep.md", false}
	e.restoreIntent(keep)
	must(t, os.Remove(filepath.Join(e.dir, keep.entry())))
	tot, err := e.purger().Recover(ctx)
	must(t, err)
	if r := e.records()[stampA]; tot.any() || r.State != "restoring" || e.records()[oldEntry].State != "trashed" {
		t.Fatalf("recovery %+v, records %v; want nothing done", tot, e.records())
	}
	must(t, os.Remove(filepath.Join(e.dir, vault.TrashDir, oldEntry)))
	tot, err = e.purger().Recover(ctx)
	must(t, err)
	if _, there := e.records()[oldEntry]; there || tot.Dropped != 1 {
		t.Fatalf("recovery %+v, records %v; want the old record dropped", tot, e.records())
	}
	if ev := e.audits(t, "trash.record_dropped"); len(ev) != 1 || ev[0]["trash_id"] != "20200102T000000.000000000Z-*" {
		t.Fatalf("audit events %v", ev)
	}
	e.checkNoNames(t)
}
