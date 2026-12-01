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

// restoreAction is the action ADR-0033's restore table names for a state.
type restoreAction int

const (
	restoreDrop          restoreAction = iota + 1 // the record back to trashed
	restoreForward                                // roll forward
	restoreForwardUnlink                          // roll forward, unlinking the entry first
	restoreFlag
)

// restoreRow finds the restore table's row (ADR-0033, Restore, state restoring) for the
// recorded entry E in the trash and the destination D, both judged on the device and inode the
// intent recorded and its kind, never on a hash or a path alone, and returns its action, with
// why for a flag. Any state no row names is interference: flagged.
func restoreRow(E, D vault.Item, p sqlstore.RestoreIntent) (restoreAction, string) {
	sameE := E.Same(p.Folder, p.Device, p.Inode)
	sameD := D.Same(p.Folder, p.Device, p.Inode)
	switch {
	case sameE && sameD && p.Folder:
		return restoreFlag, "the restored folder is both in the trash and at its destination"
	case sameE && sameD:
		return restoreForwardUnlink, "" // power loss between the two syncs: a file under two names
	case sameD && !E.Present:
		return restoreForward, "" // renamed; the empty stamp folder is the purge's
	case sameD:
		return restoreFlag, "another item is in the trash under the restored item's entry"
	case sameE:
		return restoreDrop, "" // before the rename, or the 409 race: D absent or another item
	case !E.Present:
		return restoreFlag, "the restored item is neither in the trash nor at its destination"
	default:
		return restoreFlag, "another item replaced the restored one in the trash, and it isn't at its destination"
	}
}

// recoverRestore is ADR-0033's restore table. An entry that isn't the one a record with the
// intent's trash op ID names, or a reserved destination (the store never writes either), names
// no path a restore writes: flagged.
func (r Recovery) recoverRestore(ctx context.Context, in sqlstore.Intent, p sqlstore.RestoreIntent, t *Totals) error {
	E, err := r.Vault.EntryAt(p.TrashOpID, string(p.Entry))
	if err == nil {
		var D vault.Item
		D, err = r.Vault.ItemAt(string(p.To))
		if err == nil {
			return r.restoreAct(ctx, in, p, E, D, t)
		}
	}
	if errors.Is(err, vault.ErrNotFound) {
		return r.flag(ctx, in, "the intent names a path no restore writes", t, "", false)
	}
	return err
}

func (r Recovery) restoreAct(ctx context.Context, in sqlstore.Intent, p sqlstore.RestoreIntent, E, D vault.Item, t *Totals) error {
	switch act, why := restoreRow(E, D, p); act {
	case restoreDrop:
		err := r.DB.Drop(ctx, in.OpID)
		if errors.Is(err, sqlstore.ErrTrashState) {
			return r.flagRestore(ctx, in, p, "the trash record isn't as the intent began it", t)
		}
		if err != nil {
			return err
		}
		t.Dropped++
		return nil
	case restoreForwardUnlink:
		if err := r.Vault.UnlinkRestoredSecondName(p.TrashOpID, string(p.Entry), string(p.To)); err != nil {
			return err
		}
		return r.forwardRestore(ctx, in, p, t)
	case restoreForward:
		return r.forwardRestore(ctx, in, p, t)
	default:
		return r.flagRestore(ctx, in, p, why, t)
	}
}

// forwardRestore rolls a restore forward: the rename made durable (the destination's folder,
// then the entry's), then the completion, with every file now at the destination. A
// completion whose record isn't restoring (ErrTrashState) or whose destination's rows aren't
// as recorded (ErrIntentStale), only a writer ignoring the instance lock in either case, is
// flagged instead (ADR-0048, as ADR-0047 for a delete).
func (r Recovery) forwardRestore(ctx context.Context, in sqlstore.Intent, p sqlstore.RestoreIntent, t *Totals) error {
	if err := r.Vault.SyncRestored(p.TrashOpID, string(p.Entry), string(p.To)); err != nil {
		return err
	}
	files, err := restoredFiles(ctx, r.Vault, string(p.To))
	if err != nil {
		return err
	}
	err = r.DB.CompleteRestore(ctx, in.OpID, files, time.Now())
	if errors.Is(err, sqlstore.ErrIntentStale) || errors.Is(err, sqlstore.ErrTrashState) {
		return r.flagRestore(ctx, in, p, "the trash record or the destination's rows aren't as the intent began them", t)
	}
	if err != nil {
		return err
	}
	t.RolledForward++
	return nil
}

// flagRestore is flag for a restore: each side that is a regular file is copied, the entry in
// the trash as "entry" and the destination as "destination". A folder is not copied: the flag
// changes nothing on disk, and neither the restore nor resolve removes a file (ADR-0048).
func (r Recovery) flagRestore(ctx context.Context, in sqlstore.Intent, p sqlstore.RestoreIntent, why string, t *Totals) error {
	sides := map[string]func() (io.ReadCloser, error){
		"entry":       func() (io.ReadCloser, error) { return r.Vault.OpenEntry(p.TrashOpID, string(p.Entry)) },
		"destination": func() (io.ReadCloser, error) { return r.Vault.OpenNote(string(p.To)) },
	}
	for name, open := range sides {
		if err := r.keepIfFile(in.OpID, name, open); err != nil {
			return err
		}
	}
	return r.flag(ctx, in, why, t, "", false)
}
