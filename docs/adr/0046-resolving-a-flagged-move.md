# ADR-0046: Resolving a flagged move

- **Status:** Accepted (with ADR-0033's moves slice, the first code that depends on it); the
  opening of its "What ending does, per kind" bullet (save, create and move only) is
  superseded by [ADR-0047](0047-resolving-a-flagged-delete.md)
- **Date:** 2026-11-30

## Context
ADR-0033's fourth slice runs moves and renames of notes and folders under an intent, with the
move's recovery table. A move can now be flagged: the item is at neither its source nor its
destination, or another item replaced the source before the rename (an outside writer, in both
cases), or the roll forward's completion finds the rows not as the intent recorded
(`ErrIntentStale`, only a writer ignoring the instance lock). A flagged intent keeps every path
under its source and its destination out of the scan, and saves, creates and moves there answer
`503`, until the operator decides. For a folder that can be much of the vault.
[ADR-0044](0044-resolving-a-flagged-intent-offline.md) gives the operator
`postelmd intents resolve`, and [ADR-0045](0045-resolving-a-flagged-create.md) extends it to a
create; each later slice extends it for its own kind.

The lesson of ADR-0045 applies here: what resolve leaves in the database decides which file the
scan gives which ID. The scan takes a file on a path that has a row as that row's change
([ADR-0031](0031-v02-file-identity.md): a changed file, generation + 1), whatever file it is, and
matches a row whose path is gone by its rules 1 (the same hash, device, inode and mtime) and 2
(the same hash, unique, after two passes).

Supersedes the opening of [ADR-0045](0045-resolving-a-flagged-create.md)'s "What ending does,
per kind" bullet, and nothing else in it: "This build resolves a **save** and a **create**.
Every other kind (move, delete, restore, and a kind it doesn't know) is refused as ADR-0044
says, and each later PR extends resolve for its own kind."

Also supersedes, for a move only, the first clause of [ADR-0033](0033-v02-intents.md)'s
**Flag** bullet (under "Recovery tables"): "copy each side that exists (the temp, the
target, the item) into `recovery/<op-id>/`". For a move's item that is a folder, that would copy
a whole tree, perhaps much of the vault, on every flag; the rest of that bullet is unchanged.

## Decision
- **What ending does, per kind** (replaces the opening quoted above). This build resolves a
  **save**, a **create** and a **move**. Every other kind (delete, restore, and a kind it
  doesn't know) is refused as ADR-0044 says, and each later PR extends resolve for its own kind.
  - **save:** as ADR-0044.
  - **create:** as ADR-0045.
  - **move:** a move writes no temp, so there is nothing to keep or remove; then the intent's
    row goes. A move began nothing but that row: its completion, which gives the rows their new
    paths, never ran, so every row the intent names is still where it was, under the source
    (unless a writer ignoring the instance lock moved it). In the transaction that ends the
    intent, every row on the destination and under it is **vacated** (left suspect, off its
    path, its ID, generation, hash and stat kept) and every hold there released, as the
    completion does ([ADR-0033](0033-v02-intents.md), "Giving a path a row"). The rows under
    the source are **left as they are**. Resolve tombstones nothing and changes no file.

  Why the destination is vacated: the move checked, under the vault mutex, that nothing was
  at its destination, and from its intent's commit no PostelMD operation could put a row
  there (the scan leaves those paths alone; a save, create or move there answers `503`). So a
  row under the destination is always a file that went outside PostelMD before the move. Left
  on its path, it would take whatever file is there now, a moved note or the other writer's,
  as its change: the wrong ID. Vacated, it is decided by rules 1 and 2 like any missing row,
  and each file under the destination gets the ID that is its own (rule 1: a moved file keeps
  its hash, inode and mtime) or a new one.

  Why the source isn't: the move never changed a row there, so the scan decides for them as
  if the move had never begun, by ADR-0031's rules. Vacating them too would take a note there
  that an editor saved by writing a new file and renaming it over the old one (a new inode,
  new bytes) for a new note, losing the ID ADR-0031 keeps for any other note.

  What that gives in each state recovery flags (S the source, D the destination):

  | State | The move's rows | After resolve, the scan |
  |---|---|---|
  | S absent; D absent or another inode (the item moved or replaced outside) | Under S, whose paths are gone | Matches each row to its file wherever the other writer put it, D included (rule 1 or 2), or tombstones it after two passes; every other file under D gets a new ID |
  | S another inode; D absent or another inode (S replaced before the rename) | Under S | A path under S with a row and a file is that row's change, as for any outside edit; a row whose path is gone, as above. A folder moved away outside and a new one made at S (`mv proj elsewhere; mkdir proj`) gives a new file at an old path that path's old ID, and the moved file from that path a new one (a moved file whose old path stays empty is still matched back by rule 1): the wrong ID only where the scan gives one for the same outside actions with no intent at all (ADR-0031) |
  | S and D the same folder (power loss; a folder can't have two names on Linux, so only the table names it) | Under S, present | S's files keep their rows; D's files, the same files under other names, get new IDs |
  | The completion found the rows not as recorded (`ErrIntentStale`) | Where the other writer of `app.db` left them | A row whose path is gone matches its file under D by rule 1 (the rename kept its hash, inode and mtime) |

  An intent whose payload doesn't decode names no destination: resolve refuses it
  (`ErrBadIntent`), as for a create, and `db rebuild` stays the way out.
- **What a flagged move keeps** (replaces, for a move, the clause of ADR-0033 quoted above).
  A move's sides are its source and its destination: each that is a regular file is copied
  into `recovery/<op-id>/`, as `source` and `destination`. A side that isn't a regular file, a
  folder included, is not copied, as the build already treats a save's or a create's target
  that isn't one. Nothing is lost by it: a flag changes nothing in the vault, a move removes
  nothing, and resolve removes nothing from the vault either, so every file stays where the
  other writer left it. The copies only record what each path held when recovery flagged.
- ADR-0044's checks (offline, the vault check, the op ID's format), its audit records and its
  crash table apply unchanged: a move's resolve has no temp step, and vacating the destination
  is part of the one transaction that ends the intent. The store's `Resolve` refuses the other
  kinds again in that transaction.
- **Runbook:** "Flagged intents: list and resolve" says what a flagged move's copies hold, that
  its files are in the vault where the other writer left them, and that resolve takes a move.

## Consequences
- Positive: a flagged move ends without `db rebuild`, without losing a file, and the scan never
  gives a file under its destination an ID that isn't its own.
- Negative / costs:
  - a moved file the other writer also changed (other bytes or another inode) gets a new ID,
    and its old ID is tombstoned after two passes, as for any outside move and edit the scan
    can't match;
  - resolving a flagged move of a large folder vacates and then re-matches one row per file,
    at generation + 1.
- Follow-ups: deletes and restores extend resolve with their slices (ADR-0033's follow-up
  list); [#199](https://github.com/joaoheytor/PostelMD/issues/199), the web app.

## Alternatives considered
| Option | Why not |
|---|---|
| Keep refusing a move until the web app (#199) | A flagged folder move keeps every path under both roots out of the scan, and answers `503` there, until `db rebuild`, which replaces every file ID |
| Vacate the source's rows too | The scan would match them only by rules 1 and 2, so a note under the source saved by an editor's write-and-rename (another inode, other bytes) would lose its ID, which ADR-0031 keeps for every other note |
| Vacate nothing (end the intent as a save is ended) | A row left under the destination by a file deleted outside PostelMD would take the moved note on its path as its change: the wrong ID (ADR-0045's lesson) |
| Roll the move forward on resolve | The item isn't where the intent says: that is why it was flagged. Moving rows to paths whose files may be the other writer's gives them the wrong IDs |
| Copy a flagged folder's tree into `recovery/<op-id>/`, as ADR-0033's flag reads | The copy can be much of the vault, written at start while the vault waits; it saves nothing the vault doesn't still hold, since neither the move nor resolve removes a file |
| A clarification in ADR-0044 or ADR-0045 | Resolving a third kind widens their Decision, which only a superseding ADR may do (`docs/adr/README.md`) |
