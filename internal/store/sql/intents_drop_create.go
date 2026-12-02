//go:build linux

package sql

import (
	"context"
	"database/sql"
	"time"
)

// DropCreate ends a create intent as not applied, as Drop does, and frees its destination in
// the same transaction, as CompleteCreate and a create's Resolve do (freeTree): every row on
// it or under it is vacated, and every hold there released (ADR-0050). The create began only
// after it saw nothing at its destination under the vault mutex, so any row there is a file
// that went since the last scan; left there, the scan would take whatever file is at the
// destination now as that row's change and give an unrelated file the old ID.
func (db *DB) DropCreate(ctx context.Context, opID string, now time.Time) error {
	return db.intentTx(ctx, "create-drop", func(tx *sql.Tx) error {
		var p CreateIntent
		if err := readOpen(ctx, tx, opID, &p); err != nil {
			return err
		}
		if err := freeTree(ctx, tx, string(p.Path), now); err != nil {
			return err
		}
		return deleteIntent(ctx, tx, opID)
	})
}
