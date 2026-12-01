//go:build linux

package sql

import (
	"bytes"
	"context"
	"database/sql"
	"time"
)

// DropCreate ends a create intent as not applied, as Drop does, when its destination holds a
// regular file the create didn't put there (recovery's drop rows with the destination present,
// ADR-0050). sha256 and stat are that file as recovery judged it. A row still on the
// destination whose file isn't that one (its (device, inode) or its hash differs: its file
// went since the last scan) is vacated in the same transaction, as a completion would
// (displace), so the scan gives the file there its own ID instead of taking it as that row's
// change. A row whose (device, inode) and hash both agree is that file's own, and stays; so
// does a hold, which records what the scan saw there.
func (db *DB) DropCreate(ctx context.Context, opID string, sha256 []byte, stat FileStat, now time.Time) error {
	return db.intentTx(ctx, "create-drop", func(tx *sql.Tx) error {
		var p CreateIntent
		if err := readOpen(ctx, tx, opID, &p); err != nil {
			return err
		}
		on, err := queryFilesOn(ctx, tx, "SELECT "+fileColumns+" FROM files WHERE path = ?", []byte(p.Path))
		if err != nil {
			return err
		}
		for _, f := range on {
			if f.Stat.Device == stat.Device && f.Stat.Inode == stat.Inode && bytes.Equal(f.SHA256, sha256) {
				continue
			}
			if err := displace(ctx, tx, f, now); err != nil {
				return err
			}
		}
		return deleteIntent(ctx, tx, opID)
	})
}
