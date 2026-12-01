//go:build linux

package intents

import (
	"context"
	"errors"
	"log/slog"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// ErrDeletedAtBoth: a flagged delete's item is both at its path and in the trash under the
// inode the intent recorded (a file under two names; a folder only in theory). Neither ending
// is safe: as applied, the purge would one day remove what is still at its path; as not
// applied, the entry would stay in the trash with no record. Nothing was changed.
var ErrDeletedAtBoth = errors.New("intents: the deleted item is both at its path and in the trash; " +
	"remove one of its two names by hand (see the runbook, Flagged intents), then resolve")

// resolveDelete ends a flagged delete (ADR-0047). A delete writes no temp. It judges the stamp
// folder's entry E on the device, inode and kind the intent recorded, as recovery does: the item
// there is the delete applied (sqlstore.DB.ResolveDelete: the record trashed, the rows still as
// recorded tombstoned); anything else, the delete not applied (the moving record removed, the
// rows left to the scan). The item at both its path and in the trash is ErrDeletedAtBoth. It
// changes nothing on disk but the sync of an applied delete's entry (the stamp folder, then the
// item's old folder), before the record is trashed; an empty stamp folder left is the purge's
// (ADR-0033). The store takes the record as it finds it (ADR-0047). An op ID that
// isn't a stamp, or a payload that doesn't decode, is refused (vault.ErrNotFound,
// sqlstore.ErrBadIntent): `db rebuild` stays the way out.
func (r Recovery) resolveDelete(ctx context.Context, in sqlstore.Intent, res *Resolution) error {
	var p sqlstore.DeleteIntent
	if err := in.Decode(&p); err != nil {
		return err
	}
	S, err := r.Vault.ItemAt(string(p.Path))
	if err != nil {
		return err
	}
	_, E, err := r.Vault.TrashedAt(string(p.Path), in.OpID)
	if err != nil {
		return err
	}
	applied := E.Same(p.Folder, p.Device, p.Inode)
	if applied && S.Same(p.Folder, p.Device, p.Inode) {
		return ErrDeletedAtBoth
	}
	if applied { // an entry put there by hand after the flag may not be durable yet
		if err := r.Vault.SyncDeleted(string(p.Path), in.OpID); err != nil {
			return err
		}
	}
	attrs := []slog.Attr{slog.String("op_id", in.OpID), slog.String("kind", in.Kind), slog.Bool("applied", applied)}
	r.Audit.Record(ctx, "intent.resolving", attrs...)
	if err := r.DB.ResolveDelete(ctx, in.OpID, applied, time.Now()); err != nil {
		return err
	}
	r.Audit.Record(ctx, "intent.resolved", attrs...)
	res.Applied, res.Copies = applied, copiesOf(r.State, in.OpID)
	return nil
}
