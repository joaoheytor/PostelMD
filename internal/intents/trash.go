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
// file's size, and a record whose entry has gone (removed by hand, or restored by the MVP's
// restore before the upgrade's records, ADR-0047) or is a symlink or special file (ADR-0048)
// is skipped. An entry on disk with no record is neither listed nor restorable: it stays for
// the operator. A record being deleted, restored or purged isn't listed. It takes no lock, as
// the MVP's list.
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
		_, on, err := s.v.RecordedEntry(r.OpID, r.Name, r.OriginalPath == nil)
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
