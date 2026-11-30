# ADR-0045: Resolving a flagged create

- **Status:** Accepted (with ADR-0033's creates slice, the first code that depends on it)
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
    the destination its ID never ran, so the file there, PostelMD's or the other writer's,
    has no row. Once the intent is gone the scan gives it its own ID, as for any file it
    hasn't seen. Resolve vacates no row and tombstones nothing.
- ADR-0044's checks (offline, the vault check, the op ID's format), its audit records and its
  crash table apply unchanged: a create's resolve runs the same steps in the same order. The
  store's `Resolve` refuses the other kinds again in the transaction that ends the intent.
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
