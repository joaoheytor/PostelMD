//go:build linux

package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// RestoreEnding is what resolve found of a flagged restore on disk (ADR-0048): the caller's
// judgment, under the instance lock and the vault mutex, which the store can't re-check.
type RestoreEnding int

const (
	// RestoreApplied: the item is at its destination, not in the trash.
	RestoreApplied RestoreEnding = iota + 1
	// RestoreNotApplied: the item is in the trash, not at its destination.
	RestoreNotApplied
	// RestoreNowhere: the item is neither in the trash nor at its destination.
	RestoreNowhere
)

// RestoreResolution is how ResolveRestore ends a flagged restore.
type RestoreResolution struct {
	Ending RestoreEnding
	// Files is, for RestoreApplied, every file now at the destination (the destination itself,
	// or under it), each to get a new ID at generation 1, as CompleteRestore gives them.
	Files []NewFile
	// Record is, for RestoreNotApplied, the record written back if none is found: the trash
	// entry's op ID, name and kind and the time of its delete, as the caller read them from
	// the intent and the entry.
	Record TrashImport
}

// ResolveRestore ends a flagged restore: the operator decided (ADR-0048, postelmd intents
// resolve). The caller judged the trash entry and the destination under the vault mutex:
//   - RestoreApplied: the destination is freed and its files get new IDs (as CompleteRestore),
//     and the record is removed;
//   - RestoreNotApplied: the record goes back to trashed (its clock unchanged), as a drop puts
//     it; a record that is gone, which only a writer ignoring the instance lock can remove, is
//     written back from r.Record, trashed, its clock started now;
//   - RestoreNowhere: the record is removed, and no row changes: the tombstones stay, and the
//     scan finds the item wherever it went.
//
// Either way the intent's row goes, in the same transaction. The record is taken as it is
// found: restoring or trashed is the restore's, none is fine; purging or moving is another
// operation's: ErrTrashState. A bad op ID, payload, ending or r.Record is ErrBadIntent, another
// kind ErrResolveKind, an open intent ErrIntentOpen, no intent ErrNoIntent. None changes
// anything.
func (db *DB) ResolveRestore(ctx context.Context, opID string, r RestoreResolution, now time.Time) error {
	if !ValidOpID(IntentRestore, opID) {
		return fmt.Errorf("%w: no restore has an op ID like that", ErrBadIntent)
	}
	return db.intentTx(ctx, "resolve", func(tx *sql.Tx) error {
		var kind, state, payload string
		err := tx.QueryRowContext(ctx, "SELECT kind, state, payload FROM intents WHERE op_id = ?", opID).Scan(&kind, &state, &payload)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w (no intent has that op ID)", ErrNoIntent)
		case err != nil:
			return fmt.Errorf("sql: read an intent: %w", err)
		case kind != IntentRestore:
			return ErrResolveKind
		case state != "flagged":
			return ErrIntentOpen
		}
		var p RestoreIntent
		if err := (Intent{OpID: opID, Kind: kind, payload: []byte(payload)}).Decode(&p); err != nil {
			return err
		}
		if err := endFlaggedRestore(ctx, tx, p, r, now); err != nil {
			return err
		}
		return staleAs(one(ctx, tx, "resolve an intent", "DELETE FROM intents WHERE op_id = ? AND state = 'flagged'", opID), ErrNoIntent)
	})
}

// endFlaggedRestore is ResolveRestore's change to the record and the rows.
func endFlaggedRestore(ctx context.Context, tx *sql.Tx, p RestoreIntent, r RestoreResolution, now time.Time) error {
	var state string
	err := tx.QueryRowContext(ctx, "SELECT state FROM trash_records WHERE op_id = ?", p.TrashOpID).Scan(&state)
	found := err == nil
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("sql: read a trash record: %w", err)
	case state != "restoring" && state != "trashed":
		return ErrTrashState
	}
	switch r.Ending {
	case RestoreApplied:
		if err := restoreRows(ctx, tx, p, r.Files, now); err != nil {
			return err
		}
	case RestoreNowhere:
	case RestoreNotApplied:
		if found {
			return setTrashState(ctx, tx, p.TrashOpID, state, "trashed")
		}
		return rebuildRecord(ctx, tx, p, r.Record, now)
	default:
		return fmt.Errorf("%w: no such ending", ErrBadIntent)
	}
	if !found {
		return nil
	}
	return one(ctx, tx, "drop a resolved restore's trash record", "DELETE FROM trash_records WHERE op_id = ?", p.TrashOpID)
}

// restoreRows gives every file at a restore's destination a new ID at generation 1, after
// freeing the destination (freeTree): an applied restore's rows (ADR-0033's restore).
func restoreRows(ctx context.Context, tx *sql.Tx, p RestoreIntent, files []NewFile, now time.Time) error {
	if err := freeTree(ctx, tx, string(p.To), now); err != nil {
		return err
	}
	for _, f := range files {
		if !Under(f.Path, string(p.To)) {
			return fmt.Errorf("%w: a restored file outside the destination", ErrBadIntent)
		}
		if err := insertRow(ctx, tx, NewID(now), f.Path, f.SHA256, f.Stat); err != nil {
			return err
		}
	}
	return nil
}

// rebuildRecord writes back the trashed record of a restore not applied whose record is gone,
// from rec: it must be the intent's (its op ID, its kind) and name the item. No original path
// is known, as for a record imported at the upgrade (ADR-0031); its clock starts now.
func rebuildRecord(ctx context.Context, tx *sql.Tx, p RestoreIntent, rec TrashImport, now time.Time) error {
	kind := "file"
	if p.Folder {
		kind = "folder"
	}
	if rec.OpID != p.TrashOpID || rec.Kind != kind || rec.Name == "" {
		return fmt.Errorf("%w: the record to write back isn't the restore's", ErrBadIntent)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO trash_records (op_id, name, original_path, kind, state,
		deleted_at_ms, clock_ms) VALUES (?, ?, NULL, ?, 'trashed', ?, ?)`,
		rec.OpID, []byte(rec.Name), kind, rec.DeletedAt.UnixMilli(), now.UnixMilli())
	if err != nil {
		return fmt.Errorf("sql: write back a trash record: %w", err)
	}
	return nil
}
