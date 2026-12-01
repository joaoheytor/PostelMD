# ADR-0049: Purging the trash: the job, the API and the recovery copies' expiry

- **Status:** Accepted (with ADR-0033's purge slice, the first code that depends on it)
- **Date:** 2026-12-01

## Context
ADR-0033's sixth slice ships the purge: the background job that removes a trashed item 7 days
after its record's clock, the cleanup of empty stamp folders, and the expiry of the state
directory's `recovery/` copies. Its **Purge** bullet and its purge recovery table say what one
purge does and how a start finishes it; they leave open what a purge that fails while the
server runs leaves, which copies the expiry may remove, and how the API exposes the purge.

[#200](https://github.com/joaoheytor/PostelMD/issues/200) asks for emptying the trash by
hand, through the same compare-and-set as the job. ADR-0033 kept that out of the slice; its
API is a few lines over the same code, and the web app's actions need it, so the API ships
here and the web app's actions follow with #200. Removing data for good from a request is a
new kind of destruction through the API: a stolen session could already move every note to
the trash, and now it can also empty the trash at once instead of 7 days later.

The recovery copies are the second place an interrupted edit lives
([ADR-0033](0033-v02-intents.md)'s "drop, keeping the temp"), and, for a flagged intent, what
was at its paths when recovery stopped. A flagged intent stays until the operator resolves it
([ADR-0044](0044-resolving-a-flagged-intent-offline.md)), and nothing bounds how long that is.

Supersedes, and nothing else in them:
- in [ADR-0033](0033-v02-intents.md)'s **Purge** bullet, "Emptying the trash by hand (an API
  and the web app's action) is not in this slice:
  [#200](https://github.com/joaoheytor/PostelMD/issues/200). The automatic purge ships with
  it.";
- in ADR-0033's Common rules (the **Interference** bullet), "Copies in `recovery/` are kept 7
  days (ADR-0003), counted from their folder's time; the purge job removes older ones,
  `db rebuild`'s included."

## Decision
- **One purge** (ADR-0033's steps, restated with what this slice adds): the record moves
  `trashed` → `purging` by compare-and-set, committed before the first removal; the entry the
  record names, by its exact path (a stamp folder's entry, or the old layout's only for a
  record the upgrade imported, as for a restore, ADR-0048), is removed bottom-up, never
  following a symlink (one inside a purged folder is unlinked itself), each folder synced once
  empty and before its removal, then the entry's folder synced; for a stamp folder's record,
  the stamp folder is removed if empty and the trash synced; then the audit event is recorded,
  then the record is deleted. The tombstones stay. Anything else in the stamp folder (a shell
  user's file) stays, and so does the folder. Every step tolerates what an earlier run
  removed, so calling the purge again resumes it; a record already gone when the purge comes
  to delete it is the purge done. No vault mutex: the trash is reserved and the record's state
  excludes a restore. One process never runs two purges of one record: a purge claims the
  record in memory before its compare-and-set.
- **A folder named like a stamp folder is never taken whole.** An imported record (no original
  path: the upgrade's import, `db rebuild`, `intents resolve` writing a record back) whose op
  ID is `<stamp>-N` and whose name is `N` names two entries: `<stamp>-N/N` and, in the old
  layout, `<stamp>-N` itself. When the first isn't there (never was, or a purge removed it and
  died before deleting the record), the folder may be a stamp folder holding a shell user's
  files, so the purge leaves it in the trash, logs a warning with its trash ID, and goes on as
  for an entry that has gone (the record is deleted; `entry_left` in the audit event). The
  folder stays unlisted until the operator removes it by hand; if it was in fact a v0.1 folder
  named `N`, nothing in it is lost. A regular file at `<stamp>-N` is only ever the old
  layout's item, and is purged. A restore keeps ADR-0048's rule (it moves, never removes).
- **When it runs.**
  - The job: once when the server is ready, then every hour, until the server stops (its
    goroutine follows the server's context and is stopped and waited for before the vault and
    the database close). Each round purges every `trashed` record whose clock plus 7 days has
    passed (ADR-0033, ADR-0031's import clock, ADR-0047's resolve clock) and resumes every
    `purging` record no purge of this process is working on; then the cleanup and the expiry
    below. A record is due at exactly the `removesAt` the trash list shows, and goes within the
    hour after it.
  - At start, before HTTP, after intent recovery and before the sweep: ADR-0033's purge table
    (`purging` resumed; `trashed` whose entry has gone deleted, with a warning and an audit
    event).
  - By hand, through the API (below).
  - No setting: the hour and the 7 days are ADR-0033's, not the operator's.
- **Failures.** A purge that fails after its compare-and-set (an I/O or permission error)
  leaves its record `purging`: not listed, not restorable, `409` to the API. It is logged as
  an error with its trash ID and the error without its paths, and the job's next round, or the
  next start, resumes it. At start, a purge that can't finish is logged and the start goes on:
  the trash isn't the vault, and the record's state keeps it out of every other operation.
  Reading the records failing at start is an error, as for intent recovery. A read-only vault
  ([ADR-0037](0037-the-read-only-state.md)) isn't purged: the job logs it once, and the
  API answers `503` as for any write.
- **The cleanup** (ADR-0033's): after the purges, under the vault mutex, the records are read
  and the trash listed under it, and each folder with a stamp folder's name that no record of
  any state names is removed if empty (a remove that only takes an empty folder). Once the
  mutex is held it no longer follows the job's context, as a save doesn't; a mutex still held
  after the vault's wait (`503` for a request) postpones the cleanup to the next round.
- **The recovery copies' expiry** (replaces the sentence quoted above): each direct entry of
  the state directory's `recovery/` (an intent's `recovery/<op-id>/`, `db rebuild`'s
  `recovery/rebuild-*/`, a copy a crash left half made) is removed whole once its own
  modification time, read without following a symlink, is more than 7 days old; a symlink is
  removed as the link. Every read and removal goes through an `os.Root` opened on `recovery/`,
  checked to be the folder first read without following a symlink, so a `recovery/` swapped
  for a symlink is never followed. An entry whose name is the op ID of an intent still open or
  flagged is kept, however old: it holds what the operator decides on. `intents resolve` sets
  the time of the intent's `recovery/<op-id>/` folder to the resolve's, durably and before the
  intent ends, so its copies are kept 7 days from the resolve, as its message says. Only
  start-up recovery and the offline commands write copies, never the running server, so the
  expiry never races a copy being written.
- **The API** (both behind a session, checked on every request, rule 16; non-safe methods, so
  the cross-origin protection applies):
  - `DELETE /api/v1/trash/{id}` purges one item now and answers `204` once its entry and its
    record are gone; `410` when no record has that ID; `409` with
    `{"code": "trash-busy", "error": …}` when the record is `moving`, `restoring` or `purging`
    (as a restore, ADR-0048). A `trashed` record whose entry has gone (removed by hand) is
    purged all the same: `204`, its record deleted.
  - `DELETE /api/v1/trash` purges every `trashed` record, oldest delete first, and answers
    `200` with `{"purged": n, "busy": b}` once they are gone: `purged` counts the records this
    call removed; `busy` the records a restore or another purge took between the read and the
    compare-and-set (a restore's stay; one the job's purge took goes all the same). A record in
    another state when it starts isn't counted. The request's context is checked before each
    record's compare-and-set, so a client that goes away stops it between items. The first
    failure answers `500`; what went before it is gone, and no `trash.emptied` event is
    recorded.
  - Both answer only once the removal is done, not `202`: the client's next list must not show
    the item, and an accepted-but-pending purge would need a status route. Once the
    compare-and-set is committed the purge no longer follows the request's context, as a save
    doesn't: a client that goes away, or a removal longer than the server's write timeout,
    leaves it to finish, and the item is no longer listed meanwhile (`purging`).
  - The MVP's vault (no trash records, before the first upgrade) answers `404` to both.
- **Audit events** (the audit package's sink; never a path or a name, rule 15). The item is
  named by its trash ID: a stamp folder's op ID as it is (a time, with its `-N`); an
  old-layout op ID, `<stamp>-<name>`, which holds the item's name, by its stamp and `-*`; and
  any op ID with a suffix of a record with no original path (whose `-N` may be a v0.1 item's
  name) the same way.
  - `trash.purged`, at least once per item removed: recorded after the removal and before the
    record's deletion, so a crash between them repeats it (trigger `resume` or `recovery`) and
    never loses it: `trash_id`, `kind` (`file` or `folder`), `trigger` (`request`, `empty`,
    `schedule`, `resume` or `recovery`), `entry_was_there`, `entry_left` (a folder left by the
    rule above);
  - `trash.emptied`: `purged`, `busy`, only when emptying the trash finished;
  - `trash.record_dropped` (ADR-0033's "`trashed` / absent" row): `trash_id`, `kind`, `why`.

### Recovery table
ADR-0033's purge table is unchanged; this slice runs it at start and, for `purging` records,
in each round. The steps and what a crash leaves (process kill, or power loss with the
filesystem model of `faultfs`):

| Crash point | State left | Action |
|---|---|---|
| Before the compare-and-set commits | `trashed`, entry whole | None; the job purges it when due |
| After the compare-and-set, before or during the removal | `purging`, entry whole or partly removed (a power loss may bring back what wasn't synced) | Resume the removal, then delete the record |
| After the removal and its syncs, before the record's deletion (the audit event recorded or not) | `purging`, no entry, maybe an empty stamp folder | Remove the empty stamp folder, record the audit event (again), delete the record |
| After the record's deletion | No record, no entry, no stamp folder (all synced first), the audit event recorded | None |
| The cleanup, at any point | An empty stamp folder no record names, or none | None; the next round removes it |
| The expiry, between entries | Some old copies removed, some not | None; the next round removes the rest |
| The expiry, inside one entry's removal | That entry partly removed, its folder's time now the crash's | None; what is left of it goes 7 days after the crash (removing children changes a folder's time; the copies were already past their 7 days) |
| `intents resolve`, after the copies' time is set, before the intent ends | A flagged intent whose copies are newer | None; resolve again |

## Consequences
- Positive:
  - the trash list's `removesAt` is true: each item goes within the hour after it;
  - a purge never leaves an entry without its record, under either crash model, and a failed
    one finishes on its own;
  - the copies a flagged intent's operator needs outlive the 7 days.
- Negative / costs:
  - a removal longer than the server's write timeout answers the client with a broken
    connection, though it finishes; the client sees the item gone on its next list;
  - a stolen session can empty the trash at once (threat model **T14**); before, items stayed
    there for 7 days;
  - copies of a flagged intent that nobody resolves grow without a bound in time (each intent's
    copies are bounded in number, ADR-0033's `maxCopies`).
- Follow-ups: [#200](https://github.com/joaoheytor/PostelMD/issues/200), the web app's
  "Delete forever" and "Empty trash", both asking for confirmation.

## Alternatives considered
| Option | Why not |
|---|---|
| Answer `202` and purge in the background | The item would show in the next list until the job ran, and the client would need a status route to say when it's gone |
| Leave a failed purge `purging` until the next start | A permission error on one file would hide an item until a restart, with nothing retrying it |
| Refuse the start when a purge can't finish | The trash isn't the vault: one unreadable trashed folder would stop every note from being served |
| Expire every copy after 7 days, a flagged intent's too | The copies are the evidence the operator resolves the intent on; ADR-0003's 7 days were for copies whose intent had ended |
| A setting for the interval or the 7 days | ADR-0033 and ADR-0003 fixed them; nothing asks for another value yet, and every setting is a test matrix |
| `POST /api/v1/trash/empty` for emptying the trash | `DELETE` on the collection says the same, and the route needs no body |
