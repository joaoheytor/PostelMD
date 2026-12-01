//go:build linux

package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ResolveDelete ends a flagged delete: the operator decided (ADR-0047, postelmd intents
// resolve). The caller judged the trash under the vault mutex, and applied says what it found:
//   - applied (the deleted item is the stamp folder's entry): the record goes to trashed (from
//     moving, or trashed again), its 7-day clock restarted now (a delete flagged for days isn't due the moment it
//     is listed), so the entry is listed, restorable and, in time, purged like any other; each row
//     the intent names that is still as the intent recorded it is tombstoned (trashed), its file
//     being in the trash, and any other is left to the scan; the holds under the item are
//     released, as CompleteDelete does;
//   - not applied (the item isn't in the trash): the record (moving or trashed) is removed, as a
//     drop does, if there is one, and the rows and holds are left as they are: the completion never ran, so the scan decides
//     for them as if the delete had never begun.
//
// Either way the intent's row goes, in the same transaction. Nothing on disk changes. A bad op
// ID or payload is ErrBadIntent, another kind ErrResolveKind, an open intent ErrIntentOpen, a
// record another operation holds (or none, applied) ErrTrashState, no intent ErrNoIntent; none
// changes anything.
func (db *DB) ResolveDelete(ctx context.Context, opID string, applied bool, now time.Time) error {
	if !ValidOpID(IntentDelete, opID) {
		return fmt.Errorf("%w: no intent has an op ID like that", ErrBadIntent)
	}
	return db.intentTx(ctx, "resolve", func(tx *sql.Tx) error {
		var kind, state, payload string
		err := tx.QueryRowContext(ctx, "SELECT kind, state, payload FROM intents WHERE op_id = ?", opID).Scan(&kind, &state, &payload)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w (no intent has that op ID)", ErrNoIntent)
		case err != nil:
			return fmt.Errorf("sql: read an intent: %w", err)
		case kind != IntentDelete:
			return ErrResolveKind
		case state != "flagged":
			return ErrIntentOpen
		}
		var p DeleteIntent
		if err := (Intent{OpID: opID, Kind: kind, payload: []byte(payload)}).Decode(&p); err != nil {
			return err
		}
		if err := endFlaggedDelete(ctx, tx, opID, p, applied, now); err != nil {
			return err
		}
		return staleAs(one(ctx, tx, "resolve an intent", "DELETE FROM intents WHERE op_id = ? AND state = 'flagged'", opID), ErrNoIntent)
	})
}

// endFlaggedDelete is ResolveDelete's change to the record, the rows and the holds.
// The record is taken as it is found (a delete flagged for ErrTrashState found it changed by a
// writer ignoring the instance lock): moving or trashed is the delete's; none is fine for a
// delete not applied; any other state (purging, restoring) is another operation's, and none
// for an applied delete would list nothing for its entry: ErrTrashState, nothing changed.
func endFlaggedDelete(ctx context.Context, tx *sql.Tx, opID string, p DeleteIntent, applied bool, now time.Time) error {
	var state string
	err := tx.QueryRowContext(ctx, "SELECT state FROM trash_records WHERE op_id = ?", opID).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows) && !applied:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%w: the applied delete has no trash record (see the runbook, Flagged intents)", ErrTrashState)
	case err != nil:
		return fmt.Errorf("sql: read a trash record: %w", err)
	case state != "moving" && state != "trashed":
		return ErrTrashState
	}
	if !applied {
		return one(ctx, tx, "drop a delete's trash record", "DELETE FROM trash_records WHERE op_id = ?", opID)
	}
	for _, f := range p.Files {
		err := TombstoneFile{Row: Row{ID: f.ID, Path: string(f.Path), Generation: f.Generation}, Reason: "trashed"}.apply(ctx, tx, now)
		if err != nil && !errors.Is(err, errStale) { // a row not as recorded is the scan's
			return err
		}
	}
	if err := releaseUnder(ctx, tx, string(p.Path)); err != nil {
		return err
	}
	return one(ctx, tx, "trash a resolved delete's record", "UPDATE trash_records SET state = 'trashed', clock_ms = ? "+
		"WHERE op_id = ?", now.UnixMilli(), opID)
}
