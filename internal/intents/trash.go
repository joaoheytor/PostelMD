//go:build linux

package intents

import (
	"context"
	"fmt"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// purgeAfter is how long a trashed item stays before the purge removes it (ADR-0033: the
// record's clock plus 7 days).
const purgeAfter = 7 * 24 * time.Hour

// ListTrash lists the trash from its records (ADR-0033's trash list), newest delete first: at
// most max, and truncated is true when there are more. Each trashed record gives its item's
// name, kind, time of the delete and removal date (its clock plus 7 days); the disk gives a
// file's size, and an entry that has gone (removed by hand, or restored by the MVP's restore,
// which leaves the record until restores run under intents, ADR-0047) is skipped. An entry on
// disk with no record is neither listed nor restorable: it stays for the operator. A record
// being deleted, restored or purged isn't listed. It takes no lock, as the MVP's list.
func (s *Saver) ListTrash(ctx context.Context, max int) (items []vault.TrashItem, truncated bool, err error) {
	recs, err := s.db.TrashRecords(ctx)
	if err != nil {
		return nil, false, err
	}
	items = []vault.TrashItem{}
	for i := len(recs) - 1; i >= 0; i-- { // oldest first: newest first
		r := recs[i]
		if r.State != "trashed" {
			continue
		}
		on, err := s.v.RecordedEntry(r.OpID, r.Name)
		if err != nil {
			return nil, false, err
		}
		if !on.Present {
			continue
		}
		if len(items) == max {
			return items, true, nil
		}
		removes := r.Clock.Add(purgeAfter).UTC()
		it := vault.TrashItem{ID: r.OpID, Name: r.Name, Kind: vault.KindFile, DeletedAt: r.DeletedAt.UTC(), RemovesAt: &removes}
		switch {
		case r.Kind == "folder":
			it.Kind = vault.KindFolder
		case !on.Dir:
			size := on.Stat.Size
			it.Size = &size
		}
		items = append(items, it)
	}
	return items, false, nil
}

// RestoreTrashed restores the item of trash entry id as vault.RestoreTrashed does (ADR-0024),
// once the vault's IDs are assigned, under the vault mutex: only an item with a trashed record
// whose recorded entry is there (an entry with none, or a record whose entry has gone or was
// renamed, is ErrNotInTrash, 410; one being deleted, restored or purged is
// vault.ErrTrashBusy, 409), and never onto a path an unfinished intent holds (ErrBusy). The
// record and the tombstones stay as they are: restores under an intent (ADR-0033's restore,
// which drops the record) are the next part of the slice, and until then the list skips a
// record whose entry has gone; the scan gives the restored files new IDs, as a restore does.
func (s *Saver) RestoreTrashed(ctx context.Context, id, folder, name string) (string, error) {
	var to string
	err := s.v.Locked(ctx, func() error {
		r, err := s.trashRecord(ctx, id)
		if err != nil {
			return err
		}
		if r.State != "trashed" {
			return vault.ErrTrashBusy
		}
		// Only the entry the record names, as the list: one renamed in its stamp folder isn't it.
		on, err := s.v.RecordedEntry(id, r.Name)
		if err != nil {
			return err
		}
		if !on.Present {
			return fmt.Errorf("%w: the recorded entry isn't there", vault.ErrNotInTrash)
		}
		if name == "" {
			name = r.Name // the claim check and the rename take the same path
		}
		dst := name
		if folder != "" {
			dst = folder + "/" + dst
		}
		if err := s.claimed(ctx, dst); err != nil {
			return err
		}
		to, err = s.v.RestoreTrashedLocked(id, folder, name)
		return err
	})
	return to, err
}

// trashRecord returns the record of trash entry id, or vault.ErrNotInTrash.
func (s *Saver) trashRecord(ctx context.Context, id string) (sqlstore.TrashRecord, error) {
	recs, err := s.db.TrashRecords(ctx)
	if err != nil {
		return sqlstore.TrashRecord{}, err
	}
	for _, r := range recs {
		if r.OpID == id {
			return r, nil
		}
	}
	return sqlstore.TrashRecord{}, fmt.Errorf("%w: no trash record", vault.ErrNotInTrash)
}
