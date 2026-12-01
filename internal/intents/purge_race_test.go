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

// onFirstRemove is a vault hook that runs do at the first removal in the trash, before it.
type onFirstRemove struct {
	do   func()
	done bool
}

func (h *onFirstRemove) Before(op fs.Op) error {
	if op.Kind == fs.OpRemove && strings.HasPrefix(op.Path, vault.TrashDir+"/") && !h.done && h.do != nil {
		h.done = true
		h.do()
	}
	return nil
}

func (*onFirstRemove) After(fs.Op, error) {}

// TestTheJobLeavesAPurgeInFlight: a job's round that runs while a purge by hand is removing
// an item (its record purging) leaves that record to it: the round resumes nothing, the purge
// by hand finishes, and the item has one trash.purged event.
func TestTheJobLeavesAPurgeInFlight(t *testing.T) {
	c := deleteCases[1]
	e, before := trashedEnv(t, c)
	_ = e.v.Close()
	hook := &onFirstRemove{}
	var err error
	e.v, err = vault.Open(e.dir, fs.WithHook(hook))
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	p := e.purger()
	var tot PurgeTotals
	var roundErr error
	hook.do = func() { tot, roundErr = p.Round(ctx) }
	must(t, p.PurgeTrashed(ctx, stampA))
	must(t, roundErr)
	if ev := e.audits(t, "trash.purged"); !hook.done || tot.Resumed != 0 || tot.Failed != 0 || len(ev) != 1 || ev[0]["trigger"] != "request" {
		t.Fatalf("round %+v, audit events %v; want the round to leave the purge in flight alone", tot, ev)
	}
	e.checkPurged(t, c, before)
}

// droppedMeanwhile is the store a purge sees when its record goes between its removal and its
// own delete of the record: that delete finds no purging record.
type droppedMeanwhile struct{ PurgeStore }

func (d droppedMeanwhile) DropTrashRecord(ctx context.Context, opID, state string) error {
	if err := d.PurgeStore.DropTrashRecord(ctx, opID, state); err != nil {
		return err
	}
	return d.PurgeStore.DropTrashRecord(ctx, opID, state)
}

// TestAPurgeWhoseRecordWentIsDone: a purge whose record is already gone when it comes to delete
// it has done its job: the item and the record are gone, so it answers success (204), not 500.
func TestAPurgeWhoseRecordWentIsDone(t *testing.T) {
	c := deleteCases[0]
	e, before := trashedEnv(t, c)
	must(t, e.purgerOn(droppedMeanwhile{e.db}).PurgeTrashed(ctx, stampA))
	e.checkPurged(t, c, before)
}

// TestEmptyTheTrashStopsAtAFailure: a removal that fails stops emptying the trash: the error
// is returned with what went before it counted, its record stays purging, the later items
// stay, and no trash.emptied event says the trash was emptied.
func TestEmptyTheTrashStopsAtAFailure(t *testing.T) {
	e, _, _ := trashEnv(t)
	_ = e.v.Close()
	var err error
	e.v, err = vault.Open(e.dir, fs.WithHook(&failingRemove{skip: 1})) // oldEntry goes, keep.md fails
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	purged, busy, err := e.purger().EmptyTrash(ctx)
	recs := e.records()
	if err == nil || purged != 1 || busy != 0 || recs[stampA].State != "purging" || recs[stampB].State != "trashed" {
		t.Fatalf("emptying = %d, %d, %v, records %v; want it stopped at keep.md", purged, busy, err, recs)
	}
	if n := len(e.audits(t, "trash.emptied")); n != 0 {
		t.Fatalf("%d trash.emptied events; want none", n)
	}
}

// cancelAfterFirst is the store of an EmptyTrash whose request goes away during its first
// purge.
type cancelAfterFirst struct {
	PurgeStore
	cancel func()
}

func (c cancelAfterFirst) BeginPurge(ctx context.Context, opID string) error {
	c.cancel()
	return c.PurgeStore.BeginPurge(ctx, opID)
}

// TestEmptyTheTrashFollowsItsRequestBetweenItems: a request that goes away while the trash is
// being emptied finishes the purge it began (past its compare-and-set) and begins no other.
func TestEmptyTheTrashFollowsItsRequestBetweenItems(t *testing.T) {
	e, _, _ := trashEnv(t)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	purged, _, err := e.purgerOn(cancelAfterFirst{e.db, cancel}).EmptyTrash(rctx)
	recs := e.records()
	if !errors.Is(err, context.Canceled) || purged != 1 || len(recs) != 2 || recs[stampA].State != "trashed" || recs[stampB].State != "trashed" {
		t.Fatalf("emptying = %d, %v, records %v; want the first purge done and no other begun", purged, err, recs)
	}
}

// TestResolveRestartsItsCopies7Days: resolving a flagged intent counts its copies' 7 days from
// the resolve (ADR-0049): copies made a month before are kept by the next round, and expire
// 7 days after the resolve.
func TestResolveRestartsItsCopies7Days(t *testing.T) {
	e := newEnv(t) // a flagged save with no temp left: resolve writes nothing into its copies
	e.saveIntent()
	must(t, e.db.Flag(ctx, opA))
	dir := filepath.Join(e.state, "recovery", opA)
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "target"), []byte("theirs"), 0o600))
	month := time.Now().Add(-30 * 24 * time.Hour)
	must(t, os.Chtimes(dir, month, month))
	_, err := e.resolve()
	must(t, err)
	p := e.purger()
	p.now = time.Now
	tot, err := p.Round(ctx)
	must(t, err)
	if tot.Copies != 0 || len(e.copiesOf(opA)) != 1 {
		t.Fatalf("round %+v; want the resolved intent's copies kept", tot)
	}
	p.now = func() time.Time { return time.Now().Add(sqlstore.CopiesKept + time.Hour) }
	tot, err = p.Round(ctx)
	must(t, err)
	if tot.Copies != 1 || len(e.copiesOf(opA)) != 0 {
		t.Fatalf("round %+v; want them gone 7 days after the resolve", tot)
	}
}
