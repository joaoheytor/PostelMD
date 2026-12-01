//go:build linux

package intents

import (
	"context"
	"errors"
	"log/slog"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// ErrRestoredAtBoth: a flagged restore's item is both in the trash and at its destination
// under the inode the intent recorded (a file under two names; a folder only in theory).
// Neither ending is safe: as applied, the entry would stay in the trash with no record; as not
// applied, the purge would one day remove what is also at the destination. Nothing was changed.
var ErrRestoredAtBoth = errors.New("intents: the restored item is both in the trash and at its destination; " +
	"remove one of its two names by hand (see the runbook, Flagged intents), then resolve")

// resolveRestore ends a flagged restore (ADR-0048). A restore writes no temp. It judges the
// recorded entry E and the destination D on the device, inode and kind the intent recorded, as
// recovery does: the item at D is the restore applied (sqlstore.RestoreApplied: the files
// there get new IDs, the record goes); the item in the trash, not applied (the record trashed
// again, or written back if gone); the item at neither, nowhere (the record removed, the
// tombstones kept: the scan finds the item wherever it went). The item at both is
// ErrRestoredAtBoth. It changes nothing on disk but the sync of an applied restore (the
// destination's folder, then the entry's) before its commit. An entry that isn't the record's,
// a reserved destination, or a payload that doesn't decode, is refused (vault.ErrNotFound,
// sqlstore.ErrBadIntent): `db rebuild` stays the way out.
func (r Recovery) resolveRestore(ctx context.Context, in sqlstore.Intent, res *Resolution) error {
	var p sqlstore.RestoreIntent
	if err := in.Decode(&p); err != nil {
		return err
	}
	E, err := r.Vault.EntryAt(p.TrashOpID, string(p.Entry))
	if err != nil {
		return err
	}
	D, err := r.Vault.ItemAt(string(p.To))
	if err != nil {
		return err
	}
	sameE, sameD := E.Same(p.Folder, p.Device, p.Inode), D.Same(p.Folder, p.Device, p.Inode)
	rr := sqlstore.RestoreResolution{Ending: sqlstore.RestoreNowhere}
	ending := "nowhere"
	switch {
	case sameE && sameD:
		return ErrRestoredAtBoth
	case sameD: // an item moved to D by hand after the flag may not be durable yet
		if err := r.Vault.SyncRestored(p.TrashOpID, string(p.Entry), string(p.To)); err != nil {
			return err
		}
		files, err := restoredFiles(ctx, r.Vault, string(p.To))
		if err != nil {
			return err
		}
		rr, ending = sqlstore.RestoreResolution{Ending: sqlstore.RestoreApplied, Files: files}, "applied"
	case sameE:
		name, deleted, err := vault.EntryRecord(p.TrashOpID, string(p.Entry))
		if err != nil {
			return err
		}
		kind := "file"
		if p.Folder {
			kind = "folder"
		}
		rec := sqlstore.TrashImport{OpID: p.TrashOpID, Name: name, Kind: kind, DeletedAt: deleted}
		rr, ending = sqlstore.RestoreResolution{Ending: sqlstore.RestoreNotApplied, Record: rec}, "not applied"
	}
	attrs := []slog.Attr{slog.String("op_id", in.OpID), slog.String("kind", in.Kind), slog.String("ending", ending)}
	r.Audit.Record(ctx, "intent.resolving", attrs...)
	if err := r.DB.ResolveRestore(ctx, in.OpID, rr, time.Now()); err != nil {
		return err
	}
	r.Audit.Record(ctx, "intent.resolved", attrs...)
	res.Applied, res.Nowhere = rr.Ending == sqlstore.RestoreApplied, rr.Ending == sqlstore.RestoreNowhere
	res.Copies = copiesOf(r.State, in.OpID)
	return nil
}
