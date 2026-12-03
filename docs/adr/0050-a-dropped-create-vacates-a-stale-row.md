# ADR-0050: A create checks its destination first, and its drop vacates a stale row there

- **Status:** Accepted (with the fix for [#209](https://github.com/joaoheytor/PostelMD/issues/209), the first code that depends on it)
- **Date:** 2026-12-01

## Context
[ADR-0033](0033-v02-intents.md)'s create recovery table drops a create in three rows where its
destination D holds something the create did not put there, and says of them that "the scan
gives D its own ID". That holds only when the database has no row on D. If it still has one
(D's file went outside PostelMD since the last scan, and an outside writer then created D),
the drop leaves that row on D, and the scan takes D's file as that row's change
([ADR-0031](0031-v02-file-identity.md), "a changed file: generation + 1"): an unrelated file
gets the old note's ID and its history. A test of that case (#209) confirms it. The server's
own `409` race (the no-clobber rename meeting an outside file while the create runs) drops
the same way and has the same gap.

A create that rolls forward does not have this problem: its completion vacates a row still on
D, because its no-clobber rename proved D absent, so any row there belongs to a file that went
(ADR-0033, "Giving a path a row"). A resolved flagged create vacates it too, in the
transaction that ends the intent, as that completion would have
([ADR-0045](0045-resolving-a-flagged-create.md)). A drop has no such proof as ADR-0033 stands:
a create begins its intent without looking at D, so a create of a note that already exists
(an ordinary `409`) runs under an intent too, and its row on D is that note's own. A drop that
vacated it would cost the note a generation, or its ID if the file had changed since the last
scan.

The fix gives the drop the proof: a create looks at D under the vault mutex before it begins
its intent, and anything there is the `409` with no intent. Then every create intent says D
was empty when it began, and a drop can vacate whatever row is on D, exactly as the completion
and resolve do.

This ADR supersedes, in ADR-0033, and nothing else in it:
- the **Create** section's paragraph of steps: "Intent: op ID, destination path, new full
  hash, temp name. Steps: temp + `fsync`; `renameat2(RENAME_NOREPLACE)` onto the destination;
  `fsync` the destination's folder, then `.postelmd-tmp/`; one transaction: a new ID at
  generation 1, intent deleted (the outbox row comes with the outbox slice); `201`. The
  transaction resolves a row or hold on the destination first (Common rules, "Giving a path a
  row"). Recovery: the create's table (below).";
- the **Action** cells of three rows of its **Create** table:
  - "New | Present (partial or complete), another inode": "Drop. The scan gives D its own ID";
  - "Other content, or not a regular file | Absent or partial": "Drop: the `412` race. The
    scan gives D its own ID; the client never got `201` and retries with its draft";
  - "Other content, or not a regular file | New, another inode than D": "Drop, keeping the
    temp. The rest as the row above".

## Decision
- **Create** (replacing the paragraph quoted above). Intent: op ID, destination path, new full
  hash, temp name. Steps, under the vault mutex:
  1. look at the destination without following a symlink (`lstat` through the vault's root):
     anything there, a file, a folder, a symlink (dangling or not) or a special file, answers
     `409` as before (`ErrExists`, the same body), and **no intent begins**;
  2. commit the intent;
  3. temp + `fsync`;
  4. `renameat2(RENAME_NOREPLACE)` onto the destination. If something is there now (it came
     after step 1: the `409` race), remove the temp, then end the intent with the **create's
     drop** (below), and answer `409`. A missing folder removes the temp and drops the intent
     as before, and answers `404`;
  5. `fsync` the destination's folder, then `.postelmd-tmp/`;
  6. one transaction: a new ID at generation 1, intent deleted (the outbox row comes with the
     outbox slice). It resolves a row or hold on the destination first (Common rules, "Giving
     a path a row");
  7. `201`.

  Recovery: the create's table, with the three rows below.
- **The three rows' actions** (replacing the cells quoted above):

  | D | P | Action |
  |---|---|---|
  | New | Present (partial or complete), another inode | Drop, ending the intent with the **create's drop** |
  | Other content, or not a regular file | Absent or partial | Drop: the `412` race, ending the intent with the **create's drop**. The client never got `201` and retries with its draft |
  | Other content, or not a regular file | New, another inode than D | Drop, keeping the temp, ending the intent with the **create's drop**. The rest as the row above |

  Their D, P and "Reached by" cells stay as in ADR-0033. The row "Absent | Any" keeps the
  plain drop: nothing is at D for a row there to be given to, and the scan decides it as any
  missing row's.
- **The create's drop** is one transaction, `DropCreate`, in place of the plain drop's: it
  frees D as the completion does ("Giving a path a row"): every row on D or under it is
  vacated (ID, generation, hash and stat kept, suspect, on its placeholder path) and every
  hold there released, and the intent is deleted. Step 1 proved D empty when the intent
  began, so a row there is a file that went. After the drop, the scan gives D's file its own
  ID, and decides a vacated row by its rules 1 and 2 (ADR-0031): one whose file is in fact at
  D or elsewhere, unchanged, is matched back at generation + 1; otherwise the second pass
  tombstones it under the path it had.
- **Residual window.** Step 1 and step 4 see D at two instants. An outside writer that
  replaces a note non-atomically (unlink, then write) and whose gap between the two covers
  step 1, during a create of that same name, lets the create begin; its rename then meets the
  rewritten note and the drop vacates the note's row. If the note's bytes changed, rules 1 and
  2 cannot match it back, so it gets a new ID and its old row is tombstoned. A crash isn't
  needed for this (the live race drops the same way), but the name and the timing both are.
  A create whose rename lands in the same gap ends the same way, through `CompleteCreate`,
  which vacates the row before it gives D a new ID (ADR-0033): the window is not new to the
  drop. An atomic writer (write a temp, then rename) never leaves D empty and can't reach it.
- **Recovery table** (rule 14). Step 1 changes nothing on disk or in the database, so it adds
  no crash point. The create's drop has the drop's steps: for "keeping the temp", the durable
  copy first; then the temp removed and `.postelmd-tmp/` synced; then `DropCreate`, one commit
  with `synchronous=FULL`, so a power loss there acts like a kill. The live race's drop has
  the same steps after the failed rename.

  | Crash point (kill or power loss) | State the next start sees | Action |
  |---|---|---|
  | Before step 2 commits | No intent, no temp (the temp comes after the intent) | None; the client retries |
  | After the rename failed, before or during the temp's removal (before the copy is durable, for "keeping the temp") | The intent open, the temp there (a power loss before the folder's sync may also bring back a removed temp), D the other writer's, a row maybe on D | The same row of the create's table, again |
  | After the temp's removal, before `DropCreate` commits | The intent open, no temp, D the other writer's, a row maybe on D | D "other content" or not a regular file: the row "… \| Absent or partial", the same drop. D "new": ADR-0033's row "New \| Absent", roll forward, whose completion frees D the same way and gives D's file a new ID |
  | After `DropCreate` commits | No intent, D freed | None |

  A crash never leaves D freed with the intent still open: freeing it and deleting the intent
  are one transaction. Since step 1, the roll forward of "New \| Absent" can no longer meet a
  healthy note's own row on D (outside the residual window): a note that existed when the
  create came is a `409` with no intent.
- **Tests:** `internal/intents` checks that a create of an existing path (a note with other
  bytes or the same ones, a folder, a symlink, a dangling one) begins no intent and answers
  `409` through the API; that the live race and each of recovery's three rows vacate a stale
  row so that the scan gives D its own ID; and that a row on D under a folder or a symlink is
  vacated too. It kills recovery at each vault step under both models and before the drop's
  commit, and the create's race, with and without a stale row on D, at each vault step and
  before and after the drop's commit. `internal/store/sql` checks that `DropCreate` vacates
  the rows on D and under it and releases a hold there, and its `TestIntentCrashPoints` kills
  `DropCreate` before and after its commit.

## Consequences
- Positive:
  - a file an outside writer put at a create's destination gets its own ID, not the history
    of a note whose file went, whether the create's drop runs live or in recovery, as for a
    rolled-forward or resolved create;
  - a create of an existing note no longer writes an intent, a temp and a drop: one `lstat`
    under the mutex answers it.
- Negative / costs:
  - one more `lstat` per create, and one more store transaction;
  - the residual window above.
- Follow-ups: [#218](https://github.com/joaoheytor/PostelMD/issues/218): a move's and a
  restore's drops (their live `409` race and their recovery rows for it) leave a stale row on
  their destination the same way. Both already check their destination before their intent,
  so the same freeing drop applies; it needs its own superseding ADR and crash tests.

## Alternatives considered
| Option | Why not |
|---|---|
| Vacate on the drop unless D's file is the row's own by both `(device, inode)` and hash, without a check before the intent | With no proof that D was empty when the intent began, an existing note edited outside since the last scan (an editor, `git pull`) fails the check, so a `409` of its name that crashed before its drop committed would cost it its ID: a regression against ADR-0033's drop |
| A plain `Drop` live, vacating only in recovery | The outcome for the same files would depend on whether a crash happened; `CompleteCreate` already vacates in the same window (Residual window), so this protects nothing; and a live drop that leaves the row on D reopens #209 for the `409` race without a crash |
| Never vacate on the drop (keep ADR-0033's rows and fix only their wording) | Leaves #209's case: an unrelated file at the destination takes the old note's ID and history |
| Vacate every row on D on the drop, without the check | A `409` of an existing note under an intent would cost that note a generation, or its ID if it changed since the last scan |
| Keep the row when its inode **or** its hash agrees | Inode reuse after `rm` and a new file is common, so #209's case would often be kept; and inferring from one signal alone is what ADR-0033 rules out |
| Record at begin, in the intent's payload, whether a row on D had lost its file | Not needed: once the check runs before the intent, every create intent says D was empty, so the drop needs no field, payload change or migration |
