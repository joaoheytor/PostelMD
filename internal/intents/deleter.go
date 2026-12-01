//go:build linux

package intents

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// maxStamps bounds the suffixes a delete tries for its stamp in one instant (ADR-0022's -1,
// -2…); past it the delete is ErrBusy, and a retry has another instant.
const maxStamps = 100

// Delete moves the note or folder at p into the trash, as vault.Delete does (the same answers:
// nothing at p, or a reserved path, is ErrNotFound; the same "<stamp>/<name>" back), under an
// intent and the vault mutex from the check to the completion (ADR-0033's delete): the stamp
// chosen from the trash folder and the trash records, then the intent and the item's trash
// record (moving) in one commit, then the stamp folder's mkdir, the no-clobber rename into it,
// the syncs (the stamp folder, then p's folder), and one transaction that tombstones every row
// under p (trashed), releases the holds there and sets the record trashed. Nothing is ever
// unlinked (CLAUDE.md rule 4). A stamp folder made outside PostelMD between the choice and the
// mkdir ends the intent as not applied and is ErrBusy: a retry chooses another stamp; nothing
// retries by itself. A delete it refuses begins no intent; any other failure before the rename
// ends the intent here; one after it leaves the intent open for the next start's recovery, and
// until then every path under p is the intent's (claimed). Once the mutex is held the delete no
// longer follows ctx, as for Save.
func (s *Saver) Delete(ctx context.Context, p string) (string, error) {
	if err := vault.CheckDelete(p); err != nil {
		return "", err
	}
	var name string
	err := s.v.Locked(ctx, func() error {
		var err error
		name, err = s.delete(context.WithoutCancel(ctx), p)
		return err
	})
	return name, err
}

func (s *Saver) delete(ctx context.Context, p string) (string, error) {
	if err := s.claimed(ctx, p); err != nil {
		return "", err
	}
	src, err := s.v.ItemAt(p)
	if err != nil {
		return "", err
	}
	if !src.Present {
		return "", fmt.Errorf("%w: nothing to delete", vault.ErrNotFound)
	}
	rows, err := s.db.FilesUnder(ctx, p)
	if err != nil {
		return "", err
	}
	if err := s.v.EnsureTrash(); err != nil {
		return "", err
	}
	now := s.now()
	stamp, err := s.newStamp(ctx, now)
	if err != nil {
		return "", err
	}
	in := sqlstore.DeleteIntent{Path: sqlstore.BytePath(p), Folder: src.Dir, Device: src.Stat.Device, Inode: src.Stat.Inode,
		Mechanism: sqlstore.MechanismNoReplace}
	for _, f := range rows {
		in.Files = append(in.Files, sqlstore.Affected{ID: f.ID, Generation: f.Generation, Path: sqlstore.BytePath(f.Path)})
	}
	item := sqlstore.NewTrashItem{Name: path.Base(p), OriginalPath: p, Kind: "file"}
	if src.Dir {
		item.Kind = "folder"
	}
	if err := s.db.BeginDelete(ctx, stamp, in, item, now); err != nil {
		return "", err
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	if err := s.v.MkdirStamp(stamp); err != nil {
		if errors.Is(err, vault.ErrExists) {
			// Made outside PostelMD since the choice: not ours to remove.
			return "", errors.Join(fmt.Errorf("%w: a folder appeared in the trash meanwhile; retry", vault.ErrBusy), s.db.Drop(ctx, stamp))
		}
		return "", s.dropDelete(ctx, stamp, err)
	}
	if err := s.v.RenameToTrash(p, stamp); err != nil {
		return "", s.dropDelete(ctx, stamp, err)
	}
	if err := s.v.SyncDeleted(p, stamp); err != nil {
		return "", err
	}
	if err := s.db.CompleteDelete(ctx, stamp, s.now()); err != nil {
		return "", err
	}
	return stamp + "/" + item.Name, nil
}

// newStamp chooses the delete's stamp (ADR-0022's layout, ADR-0033): the time of the delete,
// then -1, -2… while a trash entry or a trash record already has it. A record whose entry went
// (restored, or removed by hand) still holds its stamp, so no two records ever share one.
func (s *Saver) newStamp(ctx context.Context, now time.Time) (string, error) {
	recs, err := s.db.TrashRecords(ctx)
	if err != nil {
		return "", err
	}
	recorded := map[string]bool{}
	for _, r := range recs {
		recorded[r.OpID] = true
	}
	for i := range maxStamps {
		stamp := vault.TrashStamp(now, i)
		if recorded[stamp] {
			continue
		}
		taken, err := s.v.TrashTaken(stamp)
		if err != nil {
			return "", err
		}
		if !taken {
			return stamp, nil
		}
	}
	return "", fmt.Errorf("%w: too many deletes in one instant", vault.ErrBusy)
}

// dropDelete ends a delete that failed before its rename: the stamp folder removed if it is
// empty, then the intent and its moving record dropped (ADR-0033's drop). cause is the failure
// the caller answers.
func (s *Saver) dropDelete(ctx context.Context, stamp string, cause error) error {
	if err := s.v.RemoveEmptyStamp(stamp); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, s.db.Drop(ctx, stamp))
}
