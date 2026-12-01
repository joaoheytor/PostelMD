//go:build linux

package intents

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/joaoheytor/PostelMD/internal/errattr"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// PurgeTotals counts what the purge's recovery or one of its job's rounds did, for its log
// record.
type PurgeTotals struct {
	Purged, Resumed, Dropped, Failed int // records
	Stamps, Copies                   int // empty stamp folders, expired recovery/ entries
}

func (t PurgeTotals) any() bool { return t != PurgeTotals{} }

// Recover is ADR-0033's purge table at start, after intent recovery and before HTTP: a
// purging record is resumed (the rest of its entry removed, then the record deleted, whether
// its entry is fully, partly or no longer there); a trashed record whose entry has gone (only
// a shell user removes one: the trash is reserved) is deleted, with a warning and an audit
// event; the tombstones stay. A record it can't end is logged and left for the job, which
// tries again each round: the trash isn't the vault, so the start goes on (ADR-0049). Reading
// the records failing is an error.
func (p *Purger) Recover(ctx context.Context) (PurgeTotals, error) {
	var t PurgeTotals
	recs, err := p.db.TrashRecords(ctx)
	if err != nil {
		return t, err
	}
	for _, r := range recs {
		switch r.State {
		case "purging":
			p.count(ctx, &t, &t.Resumed, r, p.purge(ctx, r, "recovery"))
		case "trashed":
			p.count(ctx, &t, &t.Dropped, r, p.dropGone(ctx, r))
		}
	}
	return t, nil
}

// errStillThere: dropGone found the entry.
var errStillThere = errors.New("intents: the trash entry is there")

// dropGone deletes trashed record r if its entry has gone, by compare-and-set (a record a
// restore took meanwhile stays), with a warning and an audit event; errStillThere if it hasn't.
func (p *Purger) dropGone(ctx context.Context, r sqlstore.TrashRecord) error {
	entry, _, err := p.v.RecordedEntry(r.OpID, r.Name, r.OriginalPath == nil)
	if err != nil {
		return err
	}
	if entry != "" {
		return errStillThere
	}
	if err := p.db.DropTrashRecord(ctx, r.OpID, "trashed"); err != nil {
		return err
	}
	p.log.Warn("a trash item's entry was removed outside PostelMD: its record is deleted, and its file IDs stay ended "+
		"(ADR-0033)", "trash_id", vault.TrashLogID(r.OpID))
	p.audit.Record(ctx, "trash.record_dropped", slog.String("trash_id", vault.TrashLogID(r.OpID)), slog.String("kind", r.Kind),
		slog.String("why", "the entry was removed outside PostelMD"))
	return nil
}

// count adds the outcome of one record's purge or drop to t, and logs a failure. A purge the
// server's stop cancelled isn't one: the next start resumes it.
func (p *Purger) count(ctx context.Context, t *PurgeTotals, n *int, r sqlstore.TrashRecord, err error) {
	switch {
	case err == nil:
		*n++
	case errors.Is(err, errStillThere), errors.Is(err, vault.ErrTrashBusy), errors.Is(err, sqlstore.ErrTrashState):
	case ctx.Err() != nil:
	default:
		t.Failed++
		p.log.Error("couldn't purge a trash item; a record already purging stays so, unlisted, and the purge's next round "+
			"tries again (ADR-0049)", "trash_id", vault.TrashLogID(r.OpID), errattr.Pathless(err))
	}
}

// Start runs the job's round now, then every hour, until ctx ends or stop is called; stop
// cancels it and waits for it (CLAUDE.md rule 8). The caller starts it once the server is
// ready.
func (p *Purger) Start(ctx context.Context) (stop func()) {
	bg, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { p.run(bg) })
	return func() { cancel(); wg.Wait() }
}

func (p *Purger) run(ctx context.Context) {
	tick := time.NewTicker(p.every)
	defer tick.Stop()
	quiet := false // a read-only vault is logged once: nothing changes until a restart
	for {
		t, err := p.Round(ctx)
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, vault.ErrReadOnly), errors.Is(err, sqlstore.ErrWriterFault):
			if !quiet {
				quiet = true
				p.log.Warn("the trash purge doesn't run: the vault is read-only until a restart", errattr.Pathless(err))
			}
		case err != nil:
			p.log.Error("the trash purge's round failed; the next one tries again", errattr.Pathless(err))
		}
		if t.any() {
			p.log.Info("trash purge", "purged", t.Purged, "resumed", t.Resumed, "failed", t.Failed,
				"empty_stamp_folders_removed", t.Stamps, "recovery_copies_removed", t.Copies)
		}
		if p.afterRound != nil {
			p.afterRound()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Round is one run of the job: every trashed record whose clock plus 7 days has passed is
// purged, and every purging record no purge of this process is working on is resumed (one a
// failure left); then the empty stamp folders no record names, and the recovery/ copies older
// than 7 days, are removed. A record it can't purge is logged and counted, and the rest go
// on; the error is any other failure (reading the records, the cleanups; a vault mutex that
// stays held only postpones the empty folders' cleanup to the next round).
func (p *Purger) Round(ctx context.Context) (PurgeTotals, error) {
	var t PurgeTotals
	if p.v.ReadOnly() {
		return t, vault.ErrReadOnly
	}
	now := p.now()
	recs, err := p.db.TrashRecords(ctx)
	if err != nil {
		return t, err
	}
	for _, r := range recs {
		if ctx.Err() != nil {
			return t, ctx.Err()
		}
		switch {
		case r.State == "purging":
			p.count(ctx, &t, &t.Resumed, r, p.purge(ctx, r, "resume"))
		case r.State == "trashed" && Due(r, now):
			p.count(ctx, &t, &t.Purged, r, p.purge(ctx, r, "schedule"))
		}
	}
	var cerr error
	t.Stamps, err = p.removeEmptyStamps(ctx)
	if errors.Is(err, vault.ErrBusy) {
		err = nil // the vault mutex stayed held: the next round cleans up
	}
	t.Copies, cerr = p.expireCopies(ctx, now)
	return t, errors.Join(err, cerr)
}

// Due reports whether the purge removes trash record r at now: its clock plus 7 days (the
// time of its delete, of the upgrade's import for an item deleted under v0.1, or of the
// resolve for a delete resolved as applied; ADR-0033, ADR-0031, ADR-0047) has passed. The
// trash list's removesAt is that same time.
func Due(r sqlstore.TrashRecord, now time.Time) bool { return !now.Before(r.Clock.Add(purgeAfter)) }

// removeEmptyStamps is the cleanup of empty stamp folders no record names: under the vault
// mutex, with the records read under it (vault.RemoveUnrecordedStamps). Once the mutex is held
// it no longer follows ctx, as a save doesn't: it is one read and a few empty-folder removes.
func (p *Purger) removeEmptyStamps(ctx context.Context) (int, error) {
	if p.beforeCleanup != nil {
		p.beforeCleanup()
	}
	return p.v.RemoveUnrecordedStamps(ctx, func() (map[string]bool, error) {
		recs, err := p.db.TrashRecords(context.WithoutCancel(ctx))
		if err != nil {
			return nil, err
		}
		names := make(map[string]bool, len(recs))
		for _, r := range recs {
			names[r.OpID] = true
		}
		return names, nil
	})
}

// expireCopies removes the recovery/ copies older than 7 days, except those of an intent
// still open or flagged (ADR-0049).
func (p *Purger) expireCopies(ctx context.Context, now time.Time) (int, error) {
	keep, err := Remaining(ctx, p.db)
	if err != nil {
		return 0, err
	}
	return sqlstore.ExpireRecoveryCopies(p.state, now.Add(-sqlstore.CopiesKept), keep)
}
