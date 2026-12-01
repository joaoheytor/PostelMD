# ADR-0050: A dropped create vacates a stale row on its destination

- **Status:** Accepted (with the fix for [#209](https://github.com/joaoheytor/PostelMD/issues/209), the first code that depends on it)
- **Date:** 2026-12-01

## Context
[ADR-0033](0033-v02-intents.md)'s create recovery table drops a create in three rows where its
destination D holds a file that the create did not put there, and says of each that "the scan
gives D its own ID". That holds only when the database has no row on D. If it still has one
(D's file went outside PostelMD since the last scan, and an outside writer then created D),
the drop leaves that row on D, and the scan takes D's file as that row's change
([ADR-0031](0031-v02-file-identity.md), "a changed file: generation + 1"): an unrelated file
gets the old note's ID and its history. A test of that case (#209) confirms it.

A create that rolls forward does not have this problem: its completion vacates a row still on
D, because its no-clobber rename proved D absent, so any row there belongs to a file that went
(ADR-0033, "Giving a path a row"). A resolved flagged create vacates it too, in the
transaction that ends the intent, as that completion would have
([ADR-0045](0045-resolving-a-flagged-create.md)). A drop has no such proof: its rename
failed or never ran. The file at D may be the row's own file, for
example after a create of a note that already exists (the `409` race) crashed before its drop
committed. Vacating that row would cost the note a generation, or its ID if the file was also
edited. So the drop must not vacate every row on D.

This ADR supersedes the **Action** cells of these three rows of ADR-0033's **Create** table,
and nothing else in it:
- "New | Present (partial or complete), another inode": "Drop. The scan gives D its own ID";
- "Other content, or not a regular file | Absent or partial": "Drop: the `412` race. The scan
  gives D its own ID; the client never got `201` and retries with its draft";
- "Other content, or not a regular file | New, another inode than D": "Drop, keeping the temp.
  The rest as the row above".

## Decision
- **The three rows' actions** (replacing the cells quoted above):

  | D | P | Action |
  |---|---|---|
  | New | Present (partial or complete), another inode | Drop, ending the intent with the **create's drop** (below) |
  | Other content, or not a regular file | Absent or partial | Drop: the `412` race, ending the intent with the **create's drop**. The client never got `201` and retries with its draft |
  | Other content, or not a regular file | New, another inode than D | Drop, keeping the temp, ending the intent with the **create's drop**. The rest as the row above |

  The rows' D, P and "Reached by" cells stay as in ADR-0033.
- **The create's drop** is one transaction, `DropCreate`, in place of the plain drop's. When D
  is a regular file, it reads the row on D, if any. That row stays if D's file is its own:
  the same `(device, inode)` **and** the same hash as the row records. Both signals must
  agree. Otherwise the row is **vacated** in the same transaction, exactly as "Giving a path
  a row" says: it keeps its ID, generation, hash and stat, becomes suspect, and moves to its
  placeholder path. Then the intent is deleted. Holds are left as they are, because a hold on
  D records what the scan saw at D. When D is a folder or a symlink, the plain drop's
  transaction runs: no file at D can take the row's ID, and the scan decides that row as any
  missing row's.
- **After the drop**, the scan gives D's file its own ID. It decides a vacated row by its
  rules 1 and 2 (ADR-0031): a row whose file is in fact at D, moved or copied, is matched back
  at generation + 1. Otherwise the second pass tombstones it under the path it had.
- **Recovery table** (rule 14). The steps are the drop's: for "keeping the temp", the
  durable copy first; then the temp removed and `.postelmd-tmp/` synced; then `DropCreate`.
  The transaction is one commit with `synchronous=FULL`, so a power loss there acts like a
  kill.

  | Crash point (kill or power loss) | State the next start sees | Action |
  |---|---|---|
  | Before or during the temp's removal (before the copy is durable, for "keeping the temp") | The intent open, the temp there (a power loss before the folder's sync may also bring back a removed temp), the row on D | The same row of the create's table, again |
  | After the temp's removal, before `DropCreate` commits | The intent open, no temp, the row on D | D "other content": the row "Other content, or not a regular file \| Absent or partial", the same drop. D "new": ADR-0033's row "New \| Absent", roll forward. Its completion vacates every row on D and gives D's file a new ID: a stale row ends as here, but so would a row that is D's own (an existing note already holding the create's bytes), which an uninterrupted drop keeps. That roll forward is ADR-0033's and unchanged here |
  | After `DropCreate` commits | No intent, the row vacated, or kept when it is D's own | None |

  A crash never leaves the row vacated with the intent still open: the vacate and the
  intent's deletion are one transaction.
- **Tests:** `internal/intents` builds each of the three rows over a stale row and checks that
  the scan then gives D its own ID. It keeps the row when D's file is its own, vacates it when
  only one signal agrees, and leaves it when D is a folder. It kills recovery at each vault
  step under both models, and before the transaction's commit. `internal/store/sql`'s
  `TestIntentCrashPoints` kills `DropCreate` before and after its commit.

## Consequences
- Positive: a file an outside writer put at a dropped create's destination gets its own ID,
  not the history of a note whose file went. This matches what a rolled-forward or resolved
  create does.
- Negative / costs:
  - one more store transaction for the create's drops;
  - a note whose own file is at D, but whose bytes or inode changed since its row was last
    recorded, does not count as the row's own file, because only one of the two signals
    agrees. Until the watcher slice, a row's hash and stat are refreshed only by the start's
    scan, its second pass and PostelMD's own writes, so this covers any note edited outside
    PostelMD (an editor, `git pull`) since the start, not only during the outage. Such a row is
    vacated; rule 1 and 2 need the same bytes, so the note gets a new ID and its old row is
    tombstoned: its history breaks. Reaching this needs a create of that existing note (a
    `409`) to crash between its intent's commit and its drop's;
  - a file with the row's bytes in another inode (a copy) is vacated as well, and the scan's
    rule 2 holds it pending for one pass before its ID moves back.
- Follow-ups: the server's own `409` race (a create whose no-clobber rename meets an outside
  writer's file while it runs) ends its intent with the plain drop, and has the same gap when
  a row is still on D. It is a separate change with its own tests (reported with #209). So is
  ADR-0033's roll forward of "New | Absent" when D is an existing note's own file (the
  recovery table above).

## Alternatives considered
| Option | Why not |
|---|---|
| Vacate every row on D, as `CompleteCreate` and ADR-0045 do | A drop never proved D absent: a create of an existing note that crashed before its drop would cost that note a generation, or its ID if the file was also edited |
| Keep the row when its inode **or** its hash agrees | Inode reuse after `rm` and a new file is common, so the stale case of #209 would often be kept. Inferring from one signal alone is what ADR-0033 rules out |
| Leave the drop rows as they are and fix only their wording (a clarification) | The rows promise that the scan gives D its own ID. Keeping the behaviour would change that promise, and a clarification can't change a Decision (`docs/adr/README.md`) |
| Record in the create's intent whether a row on D had lost its file when the create began | A new payload field and migration for a state the drop can judge from the row and the file at recovery time |
