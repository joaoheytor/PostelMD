//go:build linux

package intents

import (
	"context"
	"errors"
	"io"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// deleteAction is the action ADR-0033's delete table names for a state.
type deleteAction int

const (
	deleteDrop          deleteAction = iota + 1 // the stamp folder removed only if empty
	deleteForward                               // roll forward
	deleteForwardUnlink                         // roll forward, unlinking the item's old name first
	deleteFlag
)

// deleteRow finds the delete table's row (ADR-0033, Delete, state moving) for the item's path
// S, the stamp folder F and the entry E = F/<name>, S and E judged on the device and inode the
// intent recorded and its kind, never on a hash or a path alone, and returns its action, with
// why for a flag. Any state no row names is interference: flagged.
func deleteRow(S, F, E vault.Item, p sqlstore.DeleteIntent) (deleteAction, string) {
	sameS := S.Same(p.Folder, p.Device, p.Inode)
	sameE := E.Same(p.Folder, p.Device, p.Inode)
	switch {
	case sameS && sameE && p.Folder:
		return deleteFlag, "the deleted folder is at both its path and in the trash"
	case sameS && sameE:
		return deleteForwardUnlink, "" // ADR-0022's power-loss duplicate of a file
	case sameE:
		return deleteForward, "" // renamed; anything at S now is another item, the scan's
	case sameS && !E.Present:
		return deleteDrop, "" // before the rename: F absent, or present (ours or made outside)
	case sameS:
		return deleteFlag, "another item is in the trash under the deleted item's name"
	case !S.Present:
		return deleteFlag, "the deleted item is neither at its path nor in the trash"
	default:
		return deleteFlag, "another item replaced the deleted one, which isn't in the trash"
	}
}

// recoverDelete is ADR-0033's delete table. The op ID is the stamp; one that isn't (the store
// never writes one) names no path in the trash, and is flagged.
func (r Recovery) recoverDelete(ctx context.Context, in sqlstore.Intent, p sqlstore.DeleteIntent, t *Totals) error {
	S, err := r.Vault.ItemAt(string(p.Path))
	if err == nil {
		var F, E vault.Item
		F, E, err = r.Vault.TrashedAt(string(p.Path), in.OpID)
		if err == nil {
			return r.deleteAct(ctx, in, p, S, F, E, t)
		}
	}
	if errors.Is(err, vault.ErrNotFound) { // a reserved path, or an op ID that isn't a stamp
		return r.flag(ctx, in, "the intent names a path no delete writes", t, "", false)
	}
	return err
}

func (r Recovery) deleteAct(ctx context.Context, in sqlstore.Intent, p sqlstore.DeleteIntent, S, F, E vault.Item, t *Totals) error {
	item := string(p.Path)
	switch act, why := deleteRow(S, F, E, p); act {
	case deleteDrop:
		// The stamp folder first: a crash after it leaves the "F absent" row, dropped again.
		if err := r.Vault.RemoveEmptyStamp(in.OpID); err != nil {
			return err
		}
		if err := r.DB.Drop(ctx, in.OpID); err != nil {
			return err
		}
		t.Dropped++
		return nil
	case deleteForwardUnlink:
		if err := r.Vault.UnlinkDeletedSecondName(item, in.OpID); err != nil {
			return err
		}
		return r.forwardDelete(ctx, in, p, t)
	case deleteForward:
		return r.forwardDelete(ctx, in, p, t)
	default:
		return r.flagDelete(ctx, in, why, t, item)
	}
}

// forwardDelete rolls a delete forward: the rename made durable (the stamp folder, then the
// item's old folder), then the completion. A completion whose rows (ErrIntentStale) or record
// (ErrTrashState) aren't as the intent began them (only a writer ignoring the instance lock) is
// flagged instead: ADR-0033's roll forward for the rows, its "any state no row names is
// interference" for the record (ADR-0047, whose resolve takes the record as it finds it).
func (r Recovery) forwardDelete(ctx context.Context, in sqlstore.Intent, p sqlstore.DeleteIntent, t *Totals) error {
	item := string(p.Path)
	if err := r.Vault.SyncDeleted(item, in.OpID); err != nil {
		return err
	}
	err := r.DB.CompleteDelete(ctx, in.OpID, time.Now())
	if errors.Is(err, sqlstore.ErrIntentStale) || errors.Is(err, sqlstore.ErrTrashState) {
		return r.flagDelete(ctx, in, "the deleted rows or the trash record aren't as the intent began them", t, item)
	}
	if err != nil {
		return err
	}
	t.RolledForward++
	return nil
}

// flagDelete is flag for a delete: each side that is a regular file is copied, the item's path
// as "source" and the entry in the trash as "entry". A folder is not copied: the flag changes
// nothing on disk, and neither the delete nor resolve removes a file (ADR-0047).
func (r Recovery) flagDelete(ctx context.Context, in sqlstore.Intent, why string, t *Totals, item string) error {
	sides := map[string]func() (io.ReadCloser, error){
		"source": func() (io.ReadCloser, error) { return r.Vault.OpenNote(item) },
		"entry":  func() (io.ReadCloser, error) { return r.Vault.OpenTrashed(item, in.OpID) },
	}
	for name, open := range sides {
		if err := r.keepIfFile(in.OpID, name, open); err != nil {
			return err
		}
	}
	return r.flag(ctx, in, why, t, "", false)
}
