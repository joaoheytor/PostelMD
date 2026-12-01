package vault

import "strings"

// RecordedEntry returns what is in the trash for a trash record (ADR-0033's trash list): op
// ID opID, the trash entry a delete made or the upgrade imported (ADR-0031), and name, the
// item's name. A stamp folder's entry is <opID>/<name> (ADR-0022); an old-layout entry,
// <stamp>-<name>, is opID itself. An op ID or name in neither layout holds nothing: the
// record never names a path outside the trash. The list reads it only for a file's size, and
// to skip a record whose entry has gone.
func (v *Vault) RecordedEntry(opID, name string) (Item, error) {
	if stampOf(opID) == "" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return Item{}, nil
	}
	if newEntry.MatchString(opID) {
		it, err := v.trashItem(TrashDir + "/" + opID + "/" + name)
		if err != nil || it.Present {
			return it, err
		}
	}
	if m := oldEntry.FindStringSubmatch(opID); m != nil && m[2] == name {
		return v.trashItem(TrashDir + "/" + opID)
	}
	return Item{}, nil
}
