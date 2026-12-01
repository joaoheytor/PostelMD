//go:build linux

package intents

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// purger is e's purger, logging to e.logs, at now t0.
func (e *env) purger() *Purger {
	p := NewPurger(e.db, e.v, e.state, e.logger())
	p.now = func() time.Time { return t0 }
	return p
}

// purgerOn is purger on db, a watched e.db.
func (e *env) purgerOn(db PurgeStore) *Purger {
	p := e.purger()
	p.db = db
	return p
}

// checkPurged checks that c's item, deleted as stampA, is gone for good: no entry, no stamp
// folder, no record, and every file under it still has its trashed tombstone.
func (e *env) checkPurged(t *testing.T, c deleteCase, before map[string]sqlstore.File) {
	t.Helper()
	if e.exists(c.entry()) || e.exists(vault.TrashDir+"/"+stampA) {
		t.Fatalf("entry there %v, stamp folder there %v; want both gone", e.exists(c.entry()), e.exists(vault.TrashDir+"/"+stampA))
	}
	if r, there := e.records()[stampA]; there {
		t.Fatalf("record %+v; want it deleted", r)
	}
	e.checkTombstones(t, c, before)
}

// checkTombstones checks that every file under c still has its trashed tombstone.
func (e *env) checkTombstones(t *testing.T, c deleteCase, before map[string]sqlstore.File) {
	t.Helper()
	for p, b := range before {
		if !c.under(p) {
			continue
		}
		if ts, err := e.db.TombstoneByID(ctx, b.ID); err != nil || ts.Reason != "trashed" {
			t.Fatalf("%s's tombstone %+v (%v); want it kept", p, ts, err)
		}
	}
}

// checkInTrash checks that c's item is in the trash whole, every file with its content, under
// a trashed record.
func (e *env) checkInTrash(t *testing.T, c deleteCase) {
	t.Helper()
	if r := e.records()[stampA]; r.State != "trashed" {
		t.Fatalf("record %+v; want it trashed", r)
	}
	for p, content := range moveFiles {
		if c.under(p) {
			if got := e.read(vault.TrashDir + "/" + stampA + "/" + path.Base(c.path) + p[len(c.path):]); got != content {
				t.Fatalf("%s holds %q in the trash, want %q", p, got, content)
			}
		}
	}
}

// audits returns the audit records e.logs holds for event.
func (e *env) audits(t *testing.T, event string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		var rec map[string]any
		if line == "" || json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec["msg"] == "audit" && rec["event"] == event {
			out = append(out, rec)
		}
	}
	return out
}

// checkNoNames fails if a path or an item's name reached the logs.
func (e *env) checkNoNames(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range append(names, "notes", "a.md", "old.md", "keep.md") {
		if strings.Contains(e.logs.String(), n) {
			t.Fatalf("%q reached the logs: %s", n, e.logs.String())
		}
	}
}

// restoringFirst is the store a purge sees when a restore takes the record between the
// purge's read and its compare-and-set.
type restoringFirst struct {
	PurgeStore
	c deleteCase
	e *env
}

func (r restoringFirst) BeginPurge(ctx context.Context, opID string) error {
	r.e.restoreIntent(r.c)
	return r.PurgeStore.BeginPurge(ctx, opID)
}
