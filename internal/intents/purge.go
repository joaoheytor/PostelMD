//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/joaoheytor/PostelMD/internal/audit"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// PurgeStore is the database the purge works on: a *sqlstore.DB (tests watch its calls).
type PurgeStore interface {
	Intents(ctx context.Context) ([]sqlstore.Intent, error)
	TrashRecords(ctx context.Context) ([]sqlstore.TrashRecord, error)
	BeginPurge(ctx context.Context, opID string) error
	DropTrashRecord(ctx context.Context, opID, state string) error
}

// Purger removes items from the trash for good (ADR-0033's Purge, ADR-0049): by hand, one
// item or every one (PurgeTrashed, EmptyTrash), and in the background job (Start), 7 days
// after each record's clock. It takes no vault mutex: the trash is reserved, and the record's
// compare-and-set trashed → purging, committed before the first removal, excludes a restore.
// Only the cleanup of empty stamp folders takes it, briefly. Every item it removes is an
// audit event, named by its trash ID (vault.TrashLogID), never by a path or a name.
type Purger struct {
	db    PurgeStore
	v     *vault.Vault
	state string // the state directory: its recovery/ copies expire
	log   *slog.Logger
	audit *audit.Log
	now   func() time.Time
	every time.Duration // how often the job runs; tests shorten it
	// afterRound, in tests only, runs after each of the job's rounds; beforeCleanup before the
	// cleanup takes the vault mutex.
	afterRound, beforeCleanup func()

	mu       sync.Mutex
	inflight map[string]bool // the records a purge of this process is working on
}

// NewPurger returns the purger of v's trash, whose records are in db. state is the state
// directory.
func NewPurger(db PurgeStore, v *vault.Vault, state string, log *slog.Logger) *Purger {
	return &Purger{db: db, v: v, state: state, log: log, audit: audit.New(log), now: time.Now, every: time.Hour,
		inflight: map[string]bool{}}
}

// PurgeTrashed removes the item of trash entry id now, and its record, and answers once both
// are gone. No record is ErrNotInTrash (410); a record being deleted, restored or purged is
// vault.ErrTrashBusy (409). A record whose entry has gone (removed by hand) is purged all the
// same: its record goes. Once the compare-and-set is committed the purge no longer follows ctx,
// as a save doesn't: a client that goes away leaves it to finish.
func (p *Purger) PurgeTrashed(ctx context.Context, id string) error {
	if p.v.ReadOnly() {
		return vault.ErrReadOnly
	}
	r, err := p.record(ctx, id)
	if err != nil {
		return err
	}
	if r.State != "trashed" {
		return vault.ErrTrashBusy
	}
	return p.purge(context.WithoutCancel(ctx), r, "request")
}

// EmptyTrash purges every trashed record, oldest delete first, and returns how many it purged
// and how many were busy: taken by a restore or by another purge (the job's, which removes it
// all the same) between its read and its compare-and-set. A record being deleted, restored or
// purged when it starts isn't trashed, so it isn't counted. The first failure stops it: what
// it purged before is gone. ctx is checked before each record's compare-and-set, and a purge
// once begun no longer follows it.
func (p *Purger) EmptyTrash(ctx context.Context) (purged, busy int, err error) {
	if p.v.ReadOnly() {
		return 0, 0, vault.ErrReadOnly
	}
	recs, err := p.db.TrashRecords(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, r := range recs {
		if r.State != "trashed" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return purged, busy, err
		}
		err := p.purge(context.WithoutCancel(ctx), r, "empty")
		switch {
		case errors.Is(err, vault.ErrTrashBusy):
			busy++
		case err != nil:
			return purged, busy, err
		default:
			purged++
		}
	}
	p.audit.Record(context.WithoutCancel(ctx), "trash.emptied", slog.Int("purged", purged), slog.Int("busy", busy))
	return purged, busy, nil
}

// purge runs the purge of record r, trashed or purging (a purge to resume): the
// compare-and-set trashed → purging, committed before the first removal; the removal of the
// entry the record names, by its exact path (RecordedEntry: a stamp folder's entry, or the old
// layout's only for an imported record), bottom-up, then its stamp folder if empty, all synced;
// then the audit event, then the record deleted: a crash between the two repeats the event
// (trigger resume or recovery), never loses it. The tombstones stay. A record another purge of
// this process is working on, or that a restore or purge took first (the compare-and-set
// fails), is vault.ErrTrashBusy, and nothing changes. A failure after the compare-and-set
// leaves the record purging: the job's next round, or the next start, resumes it. A record
// already gone when it is to be deleted is the purge done.
func (p *Purger) purge(ctx context.Context, r sqlstore.TrashRecord, trigger string) error {
	if !p.claim(r.OpID) {
		return vault.ErrTrashBusy
	}
	defer p.release(r.OpID)
	switch r.State {
	case "trashed":
		if err := p.db.BeginPurge(ctx, r.OpID); err != nil {
			if errors.Is(err, sqlstore.ErrTrashState) {
				return fmt.Errorf("%w (%w)", vault.ErrTrashBusy, err)
			}
			return err
		}
	case "purging":
	default:
		return vault.ErrTrashBusy
	}
	entry, left, err := p.v.PurgedEntry(r.OpID, r.Name, r.OriginalPath == nil)
	if err != nil {
		return err
	}
	if left {
		p.log.Warn("a trash item's entry is a folder named like a stamp folder: the purge leaves it in the trash, unlisted; "+
			"look inside and remove it by hand (ADR-0049)", "trash_id", logID(r))
	}
	if err := p.v.PurgeEntry(ctx, r.OpID, entry); err != nil {
		return err
	}
	p.audit.Record(ctx, "trash.purged", slog.String("trash_id", logID(r)), slog.String("kind", r.Kind),
		slog.String("trigger", trigger), slog.Bool("entry_was_there", entry != ""), slog.Bool("entry_left", left))
	err = p.db.DropTrashRecord(ctx, r.OpID, "purging")
	if errors.Is(err, sqlstore.ErrTrashState) {
		if _, gone := p.record(ctx, r.OpID); errors.Is(gone, vault.ErrNotInTrash) {
			return nil // its record went meanwhile: the item and its record are gone
		}
	}
	return err
}

// logID is what logs and audit events name record r by (vault.TrashLogID).
func logID(r sqlstore.TrashRecord) string { return vault.TrashLogID(r.OpID, r.OriginalPath == nil) }

// claim marks opID as one this process is purging; false if it already is.
func (p *Purger) claim(opID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight[opID] {
		return false
	}
	p.inflight[opID] = true
	return true
}

func (p *Purger) release(opID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inflight, opID)
}

// record returns the record of trash entry id, or vault.ErrNotInTrash.
func (p *Purger) record(ctx context.Context, id string) (sqlstore.TrashRecord, error) {
	recs, err := p.db.TrashRecords(ctx)
	if err != nil {
		return sqlstore.TrashRecord{}, err
	}
	for _, r := range recs {
		if r.OpID == id {
			return r, nil
		}
	}
	return sqlstore.TrashRecord{}, fmt.Errorf("%w: no trash record", vault.ErrNotInTrash)
}
