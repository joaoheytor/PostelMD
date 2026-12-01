# ADR-0047: Resolving a flagged delete, what it copies, and the trash list's gone entries

- **Status:** Accepted (with ADR-0033's deletes slice, the first code that depends on it);
  the opening of its "What ending does, per kind" bullet, and "to skip a record whose entry
  has gone" in its **The trash list** bullet (a symlink counts as gone), are superseded by
  [ADR-0048](0048-resolving-a-flagged-restore.md)
- **Date:** 2026-11-30

## Context
ADR-0033's fifth slice, first half, runs deletes to the trash under an intent, with the
delete's recovery table, and lists the trash from the trash records. A delete can now be
flagged: the item is neither at its path nor in the trash, another item replaced it or took
its name in the stamp folder (an outside writer, in each case), or the roll forward's
completion finds the rows not as the intent recorded (`ErrIntentStale`) or the trash record
not `moving` (`ErrTrashState`), only a writer ignoring the instance lock in either case. A flagged intent keeps every path under the deleted item out of the scan,
and saves, creates, moves and deletes there answer `503`, until the operator decides; its
`moving` trash record can be neither listed, restored nor purged.
[ADR-0044](0044-resolving-a-flagged-intent-offline.md) refused deletes because ending one as a
drop "would leave an entry with no record, orphaned for good", and left each kind to the PR
that brings its recovery. [ADR-0045](0045-resolving-a-flagged-create.md) and
[ADR-0046](0046-resolving-a-flagged-move.md) set the standard: say what resolve leaves in each
state recovery flags, so the scan never gives a file the wrong ID. For a delete there is a
second test: no trash entry is left without a record, and none is exposed to the purge that
the user didn't delete.

No single ending passes for every flagged state. A drop orphans the item when it is in the
trash (the `ErrIntentStale` row); marking the record `trashed` exposes another writer's entry
to the purge (the "same / present / another inode" state). The ending depends on the disk, so
resolve judges it, as recovery does.

Supersedes, and nothing else in them:
- the opening of [ADR-0046](0046-resolving-a-flagged-move.md)'s "What ending does, per kind"
  bullet: "This build resolves a **save**, a **create** and a **move**. Every other kind
  (delete, restore, and a kind it doesn't know) is refused as ADR-0044 says, and each later PR
  extends resolve for its own kind."
- for a delete only, the first clause of [ADR-0033](0033-v02-intents.md)'s **Flag** bullet
  (under "Recovery tables"): "copy each side that exists (the temp, the target, the item) into
  `recovery/<op-id>/`", as ADR-0046 did for a move;
- in [ADR-0033](0033-v02-intents.md)'s **The trash list** bullet, "and the disk only for a
  file's size": the list also skips a record whose entry has gone;
- for a delete only, the last sentence of [ADR-0033](0033-v02-intents.md)'s **Roll forward**
  bullet (under "Recovery tables"): "A completion whose rows aren't as the intent recorded
  (`ErrIntentStale`, which only a writer ignoring the instance lock can cause) is flagged.";
  a completion whose trash record isn't `moving` (`ErrTrashState`) is flagged too;
- in [ADR-0033](0033-v02-intents.md)'s **Purge** bullet, "7 days after the delete; for
  records imported at the upgrade, 7 days after the import": for a delete resolved as
  applied, 7 days after the resolve.

## Decision
- **What ending does, per kind** (replaces ADR-0046's opening quoted above). This build
  resolves a **save**, a **create**, a **move** and a **delete**. Every other kind (restore,
  and a kind it doesn't know) is refused as ADR-0044 says; restores extend resolve with their
  slice.
  - **save**, **create**, **move:** as ADR-0044, ADR-0045 and ADR-0046.
  - **delete:** a delete writes no temp. Under the vault mutex, resolve judges the stamp
    folder's entry E (`.postelmd-trash/<op-id>/<name>`) and the item's path S on the device,
    inode and kind the intent recorded, never on a hash or a path alone:
    - **E is the item, S isn't: applied.** First the entry is made durable as the delete's
      own syncs make it (the stamp folder, then S's folder): an operator may have moved the item
      into the stamp folder by hand after the flag. Then, in the transaction that ends the
      intent, the record goes to `trashed` (from `moving`, or `trashed` again) with its 7-day
      clock restarted at the resolve (a delete flagged
      for longer than 7 days isn't due the moment it is listed; the deletion time stays); each
      row the intent names that is still as it recorded it (ID, generation, path) is
      tombstoned (`trashed`), its file being in the trash; a row that isn't is left to the
      scan; the holds under S are released, as the completion does. The item is then listed,
      restorable, and purged in time like any other.
    - **E isn't the item (absent, or another item): not applied.** The record (`moving` or
      `trashed`) is removed, as a drop removes it, if there is one, and the rows and holds under S are left as they are: the
      completion never ran, so the scan decides for them as if the delete had never begun.
    - **E and S both the item** (a file under two names; a folder only in theory): refused,
      changing nothing. As applied, the purge would one day remove what is still at S; as not
      applied, E would stay with no record. The operator removes one of the two names by hand
      (they are the same file), then resolves.

    Resolve changes nothing on disk but that sync: an empty stamp folder left behind is the purge's
    (ADR-0033's cleanup of "empty stamp folders that no record names"); a stamp folder holding
    another writer's entry has no record after a not-applied ending, so it is neither listed
    nor purged, and stays for the operator, as ADR-0033 says for any unrecorded entry. An op
    ID that isn't a stamp (ADR-0022's layout), or a payload that doesn't decode, names no
    entry: resolve refuses it, and `db rebuild` stays the way out.

  What each state recovery flags gives (S the item's path, F the stamp folder, E its entry):

  | State | Ending | The record | The rows, after resolve and the scan |
  |---|---|---|---|
  | S absent; E absent or another inode (the item moved outside) | Not applied | Removed | Each is matched to its file wherever the other writer put it (rule 1, or rule 2), or tombstoned after two passes, as for any outside move |
  | S another inode; E absent or another inode (S replaced before the rename) | Not applied | Removed | A path under S with a row and a file is that row's change, as for any outside edit (the wrong ID only where the scan gives one for the same outside actions with no intent, as ADR-0046 says for a move's source) |
  | S the item; E another inode (F held another item under its name) | Not applied | Removed; E stays unrecorded | Unchanged: the item never left S |
  | E the item, S absent or another inode (`ErrIntentStale` or `ErrTrashState` on the roll forward) | Applied | `trashed`, clock restarted | Rows as recorded: tombstoned. A row another writer of `app.db` changed: the scan decides it; its file is in the trash, which the scan never reads, so rule 2 may match it to another file with the same bytes, or it is tombstoned after two passes |
  | E and S both the item (a folder at both: only `TestDeleteTable` shows it) | Refused | `moving` | Unchanged |

  The store's `ResolveDelete` re-checks in its transaction what it can: the kind and the intent
  flagged. It takes the record as it finds it, so a delete flagged because a writer ignoring
  the instance lock changed the record still ends: `moving` or `trashed` is the delete's
  (applied: `trashed`, clock restarted; not applied: removed); none is fine for a delete not
  applied; none for an applied delete is recreated from the intent, as `BeginDelete` wrote it
  (the item's name, path and kind, deleted at the intent's time; nothing is guessed), then
  trashed with its clock restarted, so its entry isn't left unlisted; any other state
  (`purging`, `restoring`) is another operation's: `ErrTrashState`, changing nothing, and
  `db rebuild` stays the way out. Which ending applies is the caller's judgment of the disk,
  made under the instance lock and the vault mutex with the server stopped; the store can't
  re-verify it. The store's `Resolve` still refuses a delete (ADR-0044), so no caller ends one
  without that judgment.
- **A delete's roll forward** (replaces, for a delete, the sentence of ADR-0033's Roll forward
  quoted above). A completion whose rows aren't as the intent recorded (`ErrIntentStale`) or
  whose trash record isn't `moving` (`ErrTrashState`), which only a writer ignoring the
  instance lock can cause, is flagged: ADR-0033's "any state no row names is interference".
  Resolve ends it, the record taken as it is found (above).
- **The purge's clock** (replaces, for a delete resolved as applied, the clause of ADR-0033's
  Purge quoted above): 7 days after the resolve, which restarts the record's clock; the
  deletion time the list shows stays the delete's.
- **What a flagged delete keeps** (replaces, for a delete, the clause of ADR-0033 quoted
  above). A delete's sides are the item's path and its entry in the trash: each that is a
  regular file is copied into `recovery/<op-id>/`, as `source` and `entry`. A side that isn't a
  regular file, a folder included, is not copied. Nothing is lost by it: a flag changes nothing
  on disk, a delete removes nothing (CLAUDE.md rule 4), and resolve removes nothing either.
- **The trash list** (replaces the clause of ADR-0033 quoted above): the list reads the
  `trashed` records, and the disk for a file's size and to skip a record whose entry has gone.
  Until restores run under intents (the slice's next part), the MVP's restore
  ([ADR-0024](0024-restore-from-the-trash.md)) moves the item back and leaves its record
  `trashed`; an entry removed by hand does the same. Listing such a record would show an item
  that a restore answers `410` for. The purge's row for it ("`trashed` / absent": delete the
  record, the tombstones stay) still removes it.
- ADR-0044's checks (offline, the vault check, the op ID's format), its audit records (now
  with whether the delete was applied) and its crash table apply unchanged: a delete's resolve
  has no temp step, and the record's change is part of the one transaction that ends the
  intent.
- **Runbook:** "Flagged intents: list and resolve" says what a flagged delete's copies hold,
  what each ending does, and what to do when resolve refuses one at both places.

## Consequences
- Positive:
  - a flagged delete ends without `db rebuild`, without losing a file, and no trash entry is
    left without a record or exposed to the purge unless it is the deleted item;
  - the trash list never shows an item a restore can't find.
- Negative / costs:
  - resolve reads the disk to choose the ending, which the store can't re-check (above);
  - in the applied ending, a row another writer of `app.db` changed is left to the scan, which
    can't see the trash: its ID may go to another file with the same bytes (rule 2), as for
    any file deleted outside PostelMD;
  - until restores run under intents, an item restored from the trash keeps its `trashed`
    record; the purge's "`trashed` / absent" row removes it, and its audit event says a shell
    user removed the entry. The next part of the slice drops the record in the restore's
    completion (ADR-0033), and must account for the records left before it.
- Follow-ups: restores extend resolve with their slice (ADR-0033's follow-up list);
  [#199](https://github.com/joaoheytor/PostelMD/issues/199), the web app.

## Alternatives considered
| Option | Why not |
|---|---|
| Keep refusing a delete until the web app (#199) | A flagged folder delete keeps every path under it out of the scan, and answers `503` there, until `db rebuild`, which replaces every file ID |
| End every flagged delete as a drop | Orphans the item when it is in the trash (the `ErrIntentStale` state): an entry with no record is neither listed nor restorable, and stays for good |
| End every flagged delete as applied | Lists another writer's entry as the deleted item and lets the purge remove it (the "same / present / another inode" state), and in the "item moved outside" state tombstones the IDs of files still in the vault |
| Keep the record's clock on the applied ending | A delete flagged for more than 7 days would be purged within the hour of its resolve, before the user sees it listed |
| Copy a flagged folder's tree into `recovery/<op-id>/`, as ADR-0033's flag reads | The copy can be much of the vault, written at start while the vault waits; it saves nothing the vault doesn't still hold, since neither the delete nor resolve removes a file (ADR-0046's reason for a move) |
| List every `trashed` record, its entry there or not | An item restored by the MVP's restore, or removed by hand, would show until the purge removes its record, and its restore would answer `410` |
| A clarification in ADR-0033, ADR-0044 or ADR-0046 | Resolving a fourth kind, and narrowing the flag's copies and the list's source, change their Decisions, which only a superseding ADR may do (`docs/adr/README.md`) |
