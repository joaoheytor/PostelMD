package vault

import "strings"

// RecordedEntry returns what is in the trash for a trash record (ADR-0033's trash list and
// restore), and its exact path: op ID opID, the trash entry a delete made or the upgrade
// imported (ADR-0031), and name, the item's name. A stamp folder's entry is <opID>/<name>
// (ADR-0022); an old-layout entry, <stamp>-<name>, is opID itself, which only an imported
// record (imported) can name: a delete's record names its stamp folder's entry alone, so
// another entry dropped in that folder is never taken for an old-layout item. An op ID or name
// in neither layout holds nothing: the record never names a path outside the trash. A symlink
// or special file holds nothing either (ADR-0048): never listed, followed or restored. entry
// is "" when nothing is there.
func (v *Vault) RecordedEntry(opID, name string, imported bool) (entry string, it Item, err error) {
	if stampOf(opID) == "" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return "", Item{}, nil
	}
	if newEntry.MatchString(opID) {
		entry = TrashDir + "/" + opID + "/" + name
		if it, err = v.regularOrDir(entry); err != nil || it.Present {
			return entry, it, err
		}
	}
	if m := oldEntry.FindStringSubmatch(opID); imported && m != nil && m[2] == name {
		entry = TrashDir + "/" + opID
		if it, err = v.regularOrDir(entry); err != nil || it.Present {
			return entry, it, err
		}
	}
	return "", Item{}, nil
}

// regularOrDir is trashItem for a folder or a regular file only: anything else (a symlink, a
// FIFO, a device) is nothing there.
func (v *Vault) regularOrDir(rel string) (Item, error) {
	it, err := v.trashItem(rel)
	if err != nil || !it.Present || it.Dir {
		return it, err
	}
	if _, err := v.root.Stat(rel); err != nil {
		if gone(err) == nil {
			return Item{}, nil
		}
		return Item{}, err
	}
	return it, nil
}
