# ADR-0045: Resolving a flagged create

- **Status:** Accepted (with ADR-0033's creates slice, the first code that depends on it); the
  opening of its "What ending does, per kind" bullet (a save and a create only) is superseded
  by [ADR-0046](0046-resolving-a-flagged-move.md)
- **Date:** 2026-11-28

## Context
ADR-0033's third slice runs creates under an intent, with the create's recovery table. A
create can now be flagged: its temp is the same file as a destination holding other bytes
(an outside writer changed the created file in place), or its completion finds the rows not
as the intent expects. [ADR-0044](0044-resolving-a-flagged-intent-offline.md) gives the
operator `postelmd intents resolve`, but for a save only, and leaves each later kind to the
PR that brings its recovery: "each later PR extends resolve for its own kind". Without one, a
flagged create keeps its path out of the scan until `db rebuild`, which replaces every file
ID.

Supersedes the opening of [ADR-0044](0044-resolving-a-flagged-intent-offline.md)'s "What
ending does, per kind" bullet, and nothing else in it: "This build resolves **only a save**.
Every other kind is refused, and each later PR extends resolve for its own kind."

## Decision
- **What ending does, per kind** (replaces the opening quoted above). This build resolves a
  **save** and a **create**. Every other kind (move, delete, restore, and a kind it doesn't
  know) is refused as ADR-0044 says, and each later PR extends resolve for its own kind.
  - **save:** as ADR-0044.
  - **create:** the save's steps. The temp is removed only once a copy of it is durable in
    `recovery/<op-id>/` (as `temp`, or `temp-1` and so on beside a `temp` with other bytes);
    a temp that isn't a regular file is left for the next start's sweep. Then the intent's
    row goes. A create began nothing but that row and its temp: the completion that gives
    the destination its ID never ran. A row the database may still have on the destination
    (its file went outside PostelMD since the last scan) and a hold there are what that
    completion would have cleared, so the transaction that ends the intent does it instead,
    as the completion does ([ADR-0033](0033-v02-intents.md), "Giving a path a row"): the
    row is vacated, left suspect off the path, and the hold released. Otherwise the scan
    would take the file there, PostelMD's or the other writer's, as that row's change, and
    give an unrelated file the old ID. Once the intent is gone the scan gives the file its
    own ID, as for any file it hasn't seen, and still decides a vacated row by its rules 1
    and 2: a row whose file is in fact there, unchanged, is matched back by rule 1, at
    generation + 1 as for any moved ID. Resolve tombstones nothing.
- ADR-0044's checks (offline, the vault check, the op ID's format), its audit records and its
  crash table apply unchanged: a create's resolve runs the same steps in the same order, and
  vacating the destination is part of the one transaction that ends the intent. The store's
  `Resolve` refuses the other kinds again in that transaction.
- **Runbook:** "Flagged intents: list and resolve" says what a flagged create's copies hold
  (`temp`, PostelMD's new note; `target`, the file at the destination) and that resolve takes
  a create.

## Consequences
- Positive: a flagged create ends without `db rebuild`, and without losing the note's content.
- Negative / costs: the file left at the destination may be the other writer's, not
  PostelMD's; the operator compares it with the copies before resolving, as for a save.
- Follow-ups: moves, deletes and restores extend resolve with their slices (ADR-0033's
  follow-up list); [#199](https://github.com/joaoheytor/PostelMD/issues/199), the web app.

## Alternatives considered
| Option | Why not |
|---|---|
| Keep refusing a create until the web app (#199) | A flagged create blocks its path's tracking until `db rebuild`, which replaces every file ID |
| Roll the create forward on resolve: give the destination the intent's new ID | The destination may hold the other writer's bytes; the scan already decides for a file it hasn't seen, on its hash and inode |
| A clarification in ADR-0044 | Resolving a second kind widens ADR-0044's Decision, which only a superseding ADR may do (`docs/adr/README.md`) |
