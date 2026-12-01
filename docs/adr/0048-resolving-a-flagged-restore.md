# ADR-0048: Resolving a flagged restore, and which trash entry a restore takes

- **Status:** Accepted (with ADR-0033's restores slice, the first code that depends on it)
- **Date:** 2026-12-01

## Context
ADR-0033's fifth slice, second half
([#212](https://github.com/joaoheytor/PostelMD/issues/212)), runs restores from the trash
under an intent, with the restore's recovery table. It is the last kind whose recovery
hadn't shipped: `noRecoveryYet`, which flagged every such kind, goes with it, and so does
the release gate's reason to wait for it (`docs/operations/releasing.md`).

A restore can now be flagged: the item is neither in the trash nor at its destination,
another item took its entry in the trash, a folder is at both places, or the roll forward's
completion finds the trash record not `restoring` (`ErrTrashState`) or the destination's rows
not as the intent began them (`ErrIntentStale`), only a writer ignoring the instance lock in
either case. A flagged intent keeps every path under the destination out of the scan, and
saves, creates, moves and deletes there answer `503`, until the operator decides; its
`restoring` record can be neither listed, restored nor purged.
[ADR-0047](0047-resolving-a-flagged-delete.md) refused restores and left them to this slice.
The standard is ADR-0045's to ADR-0047's: say what resolve leaves in each state recovery
flags, so the scan never gives a file the wrong ID, no trash entry is left without a record
unless it isn't the restored item, and none is exposed to the purge that the user didn't
delete.

The restore also reads the trash on a client's request ([ADR-0024](0024-restore-from-the-trash.md)):
which entry it takes is a confinement question. ADR-0024 read the trash folder alone, in two
layouts, and a stamp folder with more than one entry as an old one. Under the trash records,
`<stamp>-1` names both a stamp folder of the new layout and, in the old one, an item called
`1` deleted at `<stamp>`; and a symlink in the trash, which only a shell user can put there,
was listed as long as its record said so.

Supersedes, and nothing else in them:
- the opening of [ADR-0047](0047-resolving-a-flagged-delete.md)'s "What ending does, per
  kind" bullet: "This build resolves a **save**, a **create**, a **move** and a **delete**.
  Every other kind (restore, and a kind it doesn't know) is refused as ADR-0044 says; restores
  extend resolve with their slice.";
- for a restore only, the first clause of [ADR-0033](0033-v02-intents.md)'s **Flag** bullet
  (under "Recovery tables"): "copy each side that exists (the temp, the target, the item) into
  `recovery/<op-id>/`", as ADR-0046 and ADR-0047 did for a move and a delete;
- for a restore only, the last sentence of [ADR-0033](0033-v02-intents.md)'s **Roll forward**
  bullet: "A completion whose rows aren't as the intent recorded (`ErrIntentStale`, which only
  a writer ignoring the instance lock can cause) is flagged.";
- in [ADR-0033](0033-v02-intents.md)'s **Restore** table heading, "entry E =
  `<op-id>/<name>` in the trash": E is the entry the trash record names (below);
- in [ADR-0024](0024-restore-from-the-trash.md)'s **Naming an item** bullet, "accepts only one
  in one of the two layouts (`<stamp>` or `<stamp>-<n>`, a stamp folder; `<stamp>-<name>`, an
  old entry)", and in its **Listing** bullet, "one with more is read as an old entry": the old
  layout is taken only for a record the upgrade imported (below);
- in [ADR-0047](0047-resolving-a-flagged-delete.md)'s **The trash list** bullet, "to skip a
  record whose entry has gone": an entry that is a symlink or a special file counts as gone.

## Decision
- **Which entry a restore takes.** A restore names a trash record by its op ID (the stamp,
  or the old entry's name), as ADR-0024 names an item. The entry is the record's, by exact
  path, never by reading what else the stamp folder holds:
  - a record a delete wrote (it has the item's original path): `<op-id>/<name>`, and only that;
    a stamp folder holding another entry beside it restores only the recorded one;
  - a record the upgrade imported (ADR-0031: no original path): `<op-id>/<name>` first, then
    the old layout's `<op-id>` itself. A delete's record never reads the old layout, so
    for it `<stamp>-1`, a stamp folder, never stands for an old entry named `1`. Every
    record with no original path reads the old layout, though: one `db rebuild` wrote again
    (ADR-0040 imports every record that way) and one resolve rebuilt (below), as well as
    the upgrade's. For those, ADR-0024's Negative stays: a stamp folder `<stamp>-N` whose
    entry `N` is gone and that holds something else is read as an old entry named `N`, and
    restored whole. Reaching it takes an outside writer in the trash (and, for a delete's
    record, a rebuild or a resolve); the destination keeps a move's checks.

  An entry that is a symlink or a special file, or is absent, is `410`, and the list skips its
  record, as one whose entry has gone (ADR-0047).
- **A restore's steps** (ADR-0024's, under the vault mutex, with the intent): the record must
  be `trashed` (`409` with the code `trash-busy` otherwise, `410` with no record or entry); the
  destination gets a move's checks (`IsReserved`, no overwrite, a destination an unfinished
  intent holds answers `503`); the entry's device, inode and kind go into the intent, which
  `BeginRestore` commits with the record's `trashed` → `restoring` before the first side
  effect. A purge that moved the record to `purging` meanwhile (it takes no vault mutex) makes
  `BeginRestore` fail: `409 trash-busy`, nothing changed. Then the one `RENAME_NOREPLACE`
  (`EEXIST`: `409`, the intent dropped); a destination that then isn't the recorded item (an
  entry an outside writer swapped after the check) fails the restore (`500`, as any
  interference: the client can't fix it) and leaves the intent open for recovery to flag; the `fsync` of the destination's folder, then of the
  stamp folder (tolerating its absence: recovery may run after the purge's cleanup removed
  it), the walk of the destination that hashes each file, and `CompleteRestore`: each file a
  new ID, the record dropped. The emptied stamp folder is then removed as ADR-0024 step 2 says
  (a failure is logged, without the path); an old-layout entry leaves no folder.
- **`409 trash-busy`.** A restore refused because the record is being deleted, restored or
  purged answers `409` with `{"code": "trash-busy", "error": …}`, so the app tells it from the
  name clash's `409`, which has no code and asks for another name.
- **A restore's roll forward and drop** (replaces, for a restore, the sentence of ADR-0033's
  Roll forward quoted above). A completion whose destination rows aren't as the intent began
  them (`ErrIntentStale`) or whose record isn't `restoring` (`ErrTrashState`), and a drop whose
  record isn't `restoring`, are flagged: only a writer ignoring the instance lock causes
  them, ADR-0033's "any state no row names is interference". So is an entry the item's other
  name in no row: E another inode with D the item.
- **What a flagged restore keeps** (replaces, for a restore, the clause of ADR-0033 quoted
  above). A restore's sides are its entry in the trash and its destination: each that is a
  regular file is copied into `recovery/<op-id>/`, as `entry` and `destination`. A folder is
  not copied, for ADR-0046's reason: neither the restore nor resolve removes a file.
- **What ending does, per kind** (replaces ADR-0047's opening quoted above). This build
  resolves a **save**, a **create**, a **move**, a **delete** and a **restore**. A kind it
  doesn't know is refused as ADR-0044 says.
  - **save**, **create**, **move**, **delete:** as ADR-0044 to ADR-0047.
  - **restore:** a restore writes no temp. Under the vault mutex, resolve judges the entry E
    (the one the record names, above) and the destination D on the device, inode and kind the
    intent recorded, never on a hash or a path alone:
    - **D is the item, E isn't: applied.** First the destination is made durable as the
      restore's own syncs make it (D's folder, then the stamp folder): an operator may have
      moved the item there by hand after the flag. Then, in the transaction that ends the
      intent, every file under D gets a new ID (rows left there by another writer are freed
      first, as the completion does), and the record goes. The trash no longer lists it.
    - **E is the item, D isn't: not applied.** The record goes back to `trashed`, its clock
      unchanged (the item has been in the trash since its delete); the rows and holds under D
      are left as they are. The item is listed again, and restorable.
    - **Neither: nowhere.** The record is removed; the tombstones stay, and the scan gives
      the item new IDs wherever the shell user put it.
    - **Both the item** (a file under two names; a folder only in theory): refused
      (`ErrRestoredAtBoth`), changing nothing. As applied, the entry would stay with no
      record; as not applied, the purge would one day remove what is also at D. The operator
      removes one of the two names by hand (they are the same file), then resolves.

    Resolve changes nothing on disk but that sync. An empty stamp folder left behind is the
    purge's (ADR-0033's cleanup); an entry that is another writer's has no record after an
    applied or nowhere ending, so it is neither listed nor purged, and stays for the operator.

  What each state gives (E the recorded entry, D the destination):

  | State | Ending | The record | The rows, after resolve and the scan |
  |---|---|---|---|
  | D the item; E absent or another inode (the completion's `ErrIntentStale` or `ErrTrashState`; or a shell user's entry) | Applied | Removed | Every file under D with a new ID; another writer's entry stays unrecorded |
  | E the item; D absent or another inode (the drop's `ErrTrashState`) | Not applied | `trashed`, clock unchanged (written back if gone, below) | Unchanged |
  | E and D absent or another inode (a shell user moved the item out of the trash) | Nowhere | Removed | The item new IDs where it went; the tombstones stay |
  | E and D both the item | Refused | `restoring` | Unchanged |

  The store's `ResolveRestore` re-checks in its transaction what it can: the kind, the intent
  flagged, and the rows' paths under D. It takes the record as it finds it: `restoring` or
  `trashed` is the restore's; none is fine for applied and nowhere; any other state
  (`purging`, `moving`) is another operation's: `ErrTrashState`, changing nothing, and
  `db rebuild` stays the way out. **Not applied with no record** (only a writer ignoring the
  instance lock removes one) writes it back, as the item is still in the trash and would
  otherwise be neither listed, restorable nor purged: its name and the time of its delete come
  from the entry's path (the stamp, and the name under it or after it), its kind from the
  intent, no original path (as an imported record), `trashed`, its clock starting at the
  resolve. Nothing is guessed: an entry whose path doesn't give them is refused. Which ending
  applies is the caller's judgment of the disk, made under the instance lock and the vault
  mutex with the server stopped; the store can't re-verify it. The store's `Resolve` still
  refuses a restore (ADR-0044), so no caller ends one without that judgment.
- ADR-0044's checks, its audit records (now with the ending: `applied`, `not applied` or
  `nowhere`, never a path) and its crash table apply unchanged: the record's change is part of
  the one transaction that ends the intent.
- **Runbook:** "Flagged intents: list and resolve" says what a flagged restore's copies hold,
  what each ending does, and what to do when resolve refuses one at both places.

## Consequences
- Positive:
  - every kind of intent now has its recovery and its resolve: no flagged intent needs
    `db rebuild`, and the release gate's `noRecoveryYet` check only guards a regression;
  - a restore takes only the entry its record names: an item a shell user put in a stamp
    folder, or a symlink, is never restored or listed;
  - the app can tell "busy, try again later" from "choose another name" by the code alone.
- Negative / costs:
  - resolve reads the disk to choose the ending, which the store can't re-check (above);
  - an old-layout entry a v0.1 delete left and the upgrade's import skipped (ADR-0031) stays
    unrestorable, as ADR-0033 already says for any unrecorded entry;
  - a restore's `trashed` records left by the MVP's restore in a format-2 build before this
    one (ADR-0047's consequence; no release wrote them) are skipped by the list, answer `410`,
    and are removed by the purge's "`trashed` / absent" row.
- Follow-ups: [#199](https://github.com/joaoheytor/PostelMD/issues/199), the web app (it shows
  `trash-busy`); [#200](https://github.com/joaoheytor/PostelMD/issues/200), emptying the trash.

## Alternatives considered
| Option | Why not |
|---|---|
| Keep refusing a restore until the web app (#199) | A flagged folder restore keeps every path under its destination out of the scan, and answers `503` there, until `db rebuild`, which replaces every file ID |
| End every flagged restore as not applied | The item at its destination keeps no ID, and the trash lists a record whose entry has gone; in the "nowhere" state the record names nothing |
| End every flagged restore as applied | In the "still in the trash" state the record goes and the entry stays with none: neither listed, restorable nor purged |
| Roll forward, rather than flag, "E another item, D the item" (as the move table's matching row does) | The same ending resolve gives, without a server stop; but the other item in the entry is an outside writer's, and ADR-0033 flags any state no row names, so the operator sees it before its entry is left with no record |
| Refuse "not applied" when the record is gone | The item stays in the trash with no record for good; the intent and the entry's path give everything the record held but the original path, which only the list's hint uses |
| Restart the record's clock on "not applied" | The item has been in the trash since its delete; a flag doesn't make it newer, and ADR-0047 restarts the clock only because the delete's item was never listed |
| Read the old layout for every record, as ADR-0024's list did | `<stamp>-1` is both a stamp folder and an old entry named `1`: a delete's record could restore an item a shell user named so |
| Copy a flagged folder's tree into `recovery/<op-id>/` | As for a move and a delete (ADR-0046, ADR-0047): it can be much of the vault, and nothing removes it |
| A clarification in ADR-0024, ADR-0033 or ADR-0047 | Resolving a fifth kind, narrowing the flag's copies and the entry a restore takes, change their Decisions, which only a superseding ADR may do (`docs/adr/README.md`) |
