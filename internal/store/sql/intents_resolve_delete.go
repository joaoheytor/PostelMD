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
//   - applied (the deleted item is the stamp folder's entry): the record goes from moving to
//     trashed, its 7-day clock restarted now (a delete flagged for days isn't due the moment it
//     is listed), so the entry is listed, restorable and, in time, purged like any other; each row
//     the intent names that is still as the intent recorded it is tombstoned (trashed), its file
//     being in the trash, and any other is left to the scan; the holds under the item are
//     released, as CompleteDelete does;
//   - not applied (the item isn't in the trash): the moving record is removed, as a drop does,
//     and the rows and holds are left as they are: the completion never ran, so the scan decides
//     for them as if the delete had never begun.
//
// Either way the intent's row goes, in the same transaction. Nothing on disk changes. A bad op
// ID or payload is ErrBadIntent, another kind ErrResolveKind, an open intent ErrIntentOpen, a
// record not in moving ErrTrashState, no intent ErrNoIntent; none changes anything.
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
func endFlaggedDelete(ctx context.Context, tx *sql.Tx, opID string, p DeleteIntent, applied bool, now time.Time) error {
	if !applied {
		err := one(ctx, tx, "drop a moving trash record", "DELETE FROM trash_records WHERE op_id = ? AND state = 'moving'", opID)
		return staleAs(err, ErrTrashState)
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
	err := one(ctx, tx, "trash a resolved delete's record", "UPDATE trash_records SET state = 'trashed', clock_ms = ? "+
		"WHERE op_id = ? AND state = 'moving'", now.UnixMilli(), opID)
	return staleAs(err, ErrTrashState)
}
