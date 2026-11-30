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

// moveAction is the action ADR-0033's move table names for a state.
type moveAction int

const (
	moveDrop          moveAction = iota + 1
	moveForward                  // roll forward
	moveForwardUnlink            // roll forward, unlinking the source's second name first
	moveFlag
)

// moveRow finds the move table's row for the source S and the destination D (ADR-0033, Move,
// rename-noreplace), each judged on the device and inode the intent recorded and its kind,
// never on a hash or a path alone, and returns its action, with why for a flag.
func moveRow(S, D vault.Item, p sqlstore.MoveIntent) (moveAction, string) {
	sameS := S.Same(p.Folder, p.Device, p.Inode)
	sameD := D.Same(p.Folder, p.Device, p.Inode)
	switch {
	case sameS && sameD && p.Folder:
		return moveFlag, "the moved folder is at both its source and its destination"
	case sameS && sameD:
		return moveForwardUnlink, "" // a power loss kept the source's name for the moved file
	case sameS:
		return moveDrop, "" // the rename never ran, or the destination was taken first (the 409 race)
	case sameD:
		return moveForward, "" // renamed; anything at the source now is another item, the scan's
	case !S.Present:
		return moveFlag, "the moved item is at neither its source nor its destination"
	default:
		return moveFlag, "another item replaced the source, and the moved item isn't at the destination"
	}
}

// recoverMove is ADR-0033's move table.
func (r Recovery) recoverMove(ctx context.Context, in sqlstore.Intent, p sqlstore.MoveIntent, t *Totals) error {
	from, to := string(p.From), string(p.To)
	S, err := r.Vault.ItemAt(from)
	if err == nil {
		var D vault.Item
		D, err = r.Vault.ItemAt(to)
		if err == nil {
			return r.moveAct(ctx, in, p, S, D, t)
		}
	}
	if errors.Is(err, vault.ErrNotFound) { // a reserved or invalid path: the store never writes one
		return r.flag(ctx, in, "the intent names a path no move writes", t, "", false)
	}
	return err
}

func (r Recovery) moveAct(ctx context.Context, in sqlstore.Intent, p sqlstore.MoveIntent, S, D vault.Item, t *Totals) error {
	from, to := string(p.From), string(p.To)
	switch act, why := moveRow(S, D, p); act {
	case moveDrop:
		// Nothing moved: the intent has no temp, so dropping it is its one transaction.
		if err := r.DB.Drop(ctx, in.OpID); err != nil {
			return err
		}
		t.Dropped++
		return nil
	case moveForwardUnlink:
		if err := r.Vault.UnlinkSecondName(from, to); err != nil {
			return err
		}
		return r.forwardMove(ctx, in, p, t)
	case moveForward:
		return r.forwardMove(ctx, in, p, t)
	default:
		return r.flagMove(ctx, in, why, t, from, to)
	}
}

// forwardMove rolls a move forward: the rename made durable (the destination's folder, then
// the source's), then the completion. A moved file keeps its row's stat: recovery can't know
// whether the file changed before the rename, so the scan, which re-hashes a file whose stat
// isn't its row's, decides. A completion whose rows aren't as the intent recorded
// (ErrIntentStale) is flagged instead.
func (r Recovery) forwardMove(ctx context.Context, in sqlstore.Intent, p sqlstore.MoveIntent, t *Totals) error {
	from, to := string(p.From), string(p.To)
	if err := r.Vault.SyncMoved(from, to); err != nil {
		return err
	}
	err := r.DB.CompleteMove(ctx, in.OpID, nil, time.Now())
	if errors.Is(err, sqlstore.ErrIntentStale) {
		return r.flagMove(ctx, in, "the moved rows aren't as the intent recorded", t, from, to)
	}
	if err != nil {
		return err
	}
	t.RolledForward++
	return nil
}

// flagMove is flag for a move: each side that is a regular file is copied, the source as
// "source" and the destination as "destination". A folder is not copied (keepIfFile): the
// flag changes nothing on disk, and resolve removes nothing from the vault (ADR-0046).
func (r Recovery) flagMove(ctx context.Context, in sqlstore.Intent, why string, t *Totals, from, to string) error {
	for name, p := range map[string]string{"source": from, "destination": to} {
		if err := r.keepIfFile(in.OpID, name, func() (io.ReadCloser, error) { return r.Vault.OpenNote(p) }); err != nil {
			return err
		}
	}
	return r.flag(ctx, in, why, t, "", false)
}
