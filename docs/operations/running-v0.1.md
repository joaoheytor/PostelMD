# Running PostelMD v0.1

The runbook for one person running the v0.1 MVP with the README's `docker run`, on Linux or
WSL2. It covers backups, logs, upgrades and the things that can go wrong. Every command
assumes the README's setup: the container is called `postelmd`, its data directory is
`~/postelmd` on the host (after a restore, the folder the restore made: see
[Paths after a restore](#paths-after-a-restore)), and it runs as your user
(`--user "$(id -u):$(id -g)"`).

Set `IMAGE` once to the image you run, and use it below. Until the v0.1.0 release, that is
the newest release candidate (for testing, not for production):

```sh
IMAGE=ghcr.io/joaoheytor/postelmd:0.1.0-rc.1
```

After the v0.1.0 release, use `docker.io/joaoheytor/postelmd:0.1`. The candidate built from
every merge, `ghcr.io/joaoheytor/postelmd:main`, moves with each one. (The blocks in this
runbook have no trailing comments: zsh, by default, would take them as arguments.)

To see which version is running: the app shows it beside its name once you log in (reload
the page after an upgrade: an open tab keeps showing the version it loaded), and the
`listening` line of `docker logs postelmd` has its `version` and `commit`. Or ask the binary
itself: `docker exec postelmd /postelmd version`.

Note the digest of the image the container runs, so you can go back to it:

```sh
docker image inspect -f '{{index .RepoDigests 0}}' "$(docker inspect -f '{{.Image}}' postelmd)"
```

This asks the running container, not `$IMAGE`: after a `docker pull`, or when `$IMAGE` names
a tag you haven't pulled yet, `$IMAGE` is not what runs. For an image you built yourself, the
result depends on Docker's image store: it may print a `postelmd@sha256:…` that no registry
holds (it works only while that image stays on this machine), or fail with `index out of
range` because there is no digest. Either way, keep a tag to go back to instead:
`docker tag postelmd:dev postelmd:before-upgrade`. How to verify an image's signature:
[verify-images](verify-images.md).

## Where your data is

The data folder is whatever the container mounts at `/data`: `~/postelmd` until your first
restore, a `~/postelmd-restored-…` folder after one. Run this in each new terminal; the
sections below use `"$data"` (the data folder), `"$notes"` (an adopted notes folder, empty
otherwise) and `"$vault"` (the folder that holds your notes and their `.git`):

```sh
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)
vault=${notes:-$data/vaults/notes}
echo "data=$data notes=$notes vault=$vault"
```

## What to back up

All of the data folder, `~/postelmd` (or the folder the container mounts, after a restore).
Nothing important lives anywhere else:

| Path | What it is |
|---|---|
| `vaults/notes/` | Your notes, as `.md` files |
| `vaults/notes/.git/` | The vault's git history (your commits) |
| `vaults/notes/.postelmd-trash/` | Deleted notes and folders (not in git) |
| `.postelmd/` | Credentials (password hash), the session secret, `config.yaml` if you wrote one; from `:main` after PR #175, `app.db` (with `app.db-wal` and `app.db-shm` while it runs), the database; from `:main` with the file-identity tables, `pre-migrate-<from>-<to>.db` (the database as it was before an upgrade from version `<from>` to `<to>`, such as `pre-migrate-1-2.db`) and `post-migration-started-<from>-<to>` (a record that the upgrade finished): keep both with `app.db` |
| `.postelmd/rollback-<time>/` | Written by `db rollback` (any data format): the database it replaced, with its `-wal` and `-shm`, and the pre-migration copy it restored from |
| `.postelmd/damaged-<time>/` | From data format 2: the database files `db rebuild` moved aside (and any `attempt-<n>/` it made); the only copy of the old file IDs |
| `.postelmd/recovery/` | From data format 2: `rebuild-<time>/` holds the unfinished saves `db rebuild` kept; `<op-id>/` (32 hex digits, or a delete's trash stamp) holds what the start kept of a save that didn't finish: `temp`, the edit, when the note had changed outside PostelMD meanwhile (a warning in the log names the op ID), or `temp` and `target` (`source` and `destination` for a move, `source` and `entry` for a delete) for an operation flagged as interference (an error and an `intent.flagged` audit event name it; the note stays as it is until you decide, then `postelmd intents resolve`: see [Flagged intents](#flagged-intents-list-and-resolve)). Copy back what you want to keep. The purge job removes each entry here 7 days after its own modification time (within the hour after), except the folder of an intent still open or flagged, which stays until that intent is resolved; `intents resolve` sets the folder's time to the resolve's, so it is kept 7 days from then (ADR-0049) |
| `.postelmd/rebuild.intent` | Only while a `db rebuild` is unfinished: back it up with the rest, and restore it with them, so the restored instance finishes that rebuild |

If you adopted a folder with `-v ~/notes:/data/vaults/notes`, back up `~/notes` too: it
holds the notes, `.git` and `.postelmd-trash`, and `~/postelmd` holds the rest.

**Git is not a backup in v0.1.** Commits are manual (there is no auto-commit), nothing is
pushed anywhere, and the trash isn't in git. Anything saved since your last commit, and
everything you deleted, exists only in these files.

## Backup

The simplest consistent copy stops the server for a few seconds. It backs up the folders the
container mounts (after a restore, that is no longer `~/postelmd`; see
[Paths after a restore](#paths-after-a-restore)): the data folder to
`~/postelmd-backup-<time>.tar` and, with an adopted notes folder, that folder to
`~/notes-backup-<time>.tar`, with the same time. It checks that each archive reads back, and
prints the sizes:

```sh
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)
s=$(date +%F-%H%M%S)
f=~/postelmd-backup-$s.tar
g=~/notes-backup-$s.tar
echo "backing up $data to $f${notes:+, and $notes to $g}"
[ -n "$data" ] && docker stop postelmd && tar -C "$data" -cpf "$f" . && tar -tf "$f" >/dev/null \
  && { [ -z "$notes" ] || { tar -C "$notes" -cpf "$g" . && tar -tf "$g" >/dev/null; }; } \
  && du -h ~/*-backup-$s.tar || echo "BACKUP FAILED" >&2
docker start postelmd
docker ps --filter name=postelmd
```

Run the `docker start` always, even when the backup failed, and check that `docker ps` says
"Up" under STATUS. `docker start` is a separate command on purpose: chained after `tar` with `&&`, a failed
backup would leave the server stopped, and `--restart unless-stopped` never restarts a
container you stopped yourself. `docker stop` waits for in-flight saves (up to the
`--stop-timeout 60` you ran it with). The browser keeps unsaved edits as drafts and retries,
so a short stop loses nothing. `tar -C … .` includes the hidden entries PostelMD needs
(`.postelmd/format`, `.postelmd-tmp/.created-by-postelmd`, `.postelmd-trash`).

A backup restores only with the same image or a newer one: `.postelmd/format` records the
data format, and an older build refuses data a newer one wrote
([ADR-0025](../adr/0025-data-format-version.md)).

**On WSL2, copy the backup off the WSL disk.** Your WSL home lives in one virtual disk file;
a backup next to the data is lost with it. A tar file is safe on the Windows side (only the
live data must stay on the Linux filesystem). Any Windows folder works; better, one that is
itself backed up. In the same terminal as the backup:

```sh
mkdir -p /mnt/c/postelmd-backups
cp ~/*-backup-$s.tar /mnt/c/postelmd-backups/
```

For a nightly copy, point restic or borg at the folder the container mounts. The files belong to your user
(because of `--user`), so the backup tool needs no root. A copy taken while the server runs
is usually fine for the notes, but stop the container first if you want a guaranteed
consistent `.git`. With `:main` after PR #175, and 0.1.0 and later, which keep a database
in `.postelmd/app.db`, stop the server for every copy (or take an atomic snapshot of the
volume): a file-by-file copy of a running instance can catch the database mid-write
(ADR-0030).

**A named volume** (Docker Desktop on macOS, or `-v postelmd-data:/data`) isn't a folder you
can tar from the host, and the image has no shell. Use a helper container (it runs as root,
hence the `chown`), and start the server again even when the copy failed:

```sh
f=postelmd-backup-$(date +%F-%H%M%S).tar
docker stop postelmd
docker run --rm -v postelmd-data:/data:ro -v "$HOME:/backup" busybox:1.37 \
  tar -C /data -cpf "/backup/$f" .
docker start postelmd
docker ps --filter name=postelmd
sudo chown "$(id -u):$(id -g)" ~/"$f" && tar -tf ~/"$f" >/dev/null && du -h ~/"$f"
```

## Restore drill

Do this once at the start of the four weeks, and after any change to how you back up. It
proves the backup is complete without touching the running instance. It extracts the backup
into `~/postelmd-drill` (and its notes archive, if there is one, into `~/notes-drill`), and
starts a second container on it, on port 8081, with the image the server runs unless you set
`IMAGE`. `ls -t ~/*-backup-*.tar | head` lists the newest backups:

```sh
b=~/postelmd-backup-YYYY-MM-DD-HHMMSS.tar
n=${b/postelmd-backup/notes-backup}
IMAGE=${IMAGE:-$(docker inspect -f '{{.Config.Image}}' postelmd)}
v=(-v ~/postelmd-drill:/data)
[ ! -e "$n" ] || v+=(-v ~/notes-drill:/data/vaults/notes)
mkdir ~/postelmd-drill && tar -C ~/postelmd-drill -xpf "$b" \
  && { [ ! -e "$n" ] || { mkdir ~/notes-drill && tar -C ~/notes-drill -xpf "$n"; }; } \
  && docker run -d --name postelmd-drill -p 127.0.0.1:8081:8080 --user "$(id -u):$(id -g)" \
    "${v[@]}" "$IMAGE"
```

Open http://127.0.0.1:8081 **in a private window** (both instances are on `127.0.0.1`, and
browsers don't separate cookies by port, so logging in to one would log you out of the
other). Log in with your usual password, open a note, check the history of a note you
committed. Then remove it:

```sh
docker rm -f postelmd-drill && rm -rf ~/postelmd-drill ~/notes-drill
```

## Restore from a backup

**Never move, mark or delete the folder the server is using: restore into a new folder and
point the container at it.**

The live folder is whatever the running container mounts ([Where your data is](#where-your-data-is)).
Each restore and rollback appends one line to `~/postelmd-restores.log`:
`<time> <port> <image ID> <previous data> <previous notes> -> <new data> <new notes>` (`-` for
no notes folder; folder paths with spaces aren't supported). The image ID is the exact build
that served the previous folder. This is a manual procedure until
[the planned restore command](../adr/0017-backup-and-restore.md) (v0.3).

1. **Check the backup first** (optional, recommended): run the [Restore drill](#restore-drill)
   on it, and remove its container before step 2.
2. **Restore.** Set `b` to the backup (`ls -t ~/*-backup-*.tar | head`) and run the block.
   With an adopted notes folder it also restores `~/notes-backup-<same time>.tar`. Before it
   changes anything, it reads the served folders, the `-p` address and the image from the
   running container, and refuses if one is missing or the drill's container still runs.
   Then it extracts into `~/postelmd-restored-<time>` (and `~/notes-restored-<time>`): a
   failed or interrupted `tar` leaves the server untouched; delete the partial folder and
   retry. Last, it logs the switch, then stops, removes and recreates the container on the
   new folders with the README's flags and your `-p` (if you started it with other flags,
   edit the `docker run` line in the block). **Never `docker start` the old container after
   changing folders**: it would serve the old folder again. If its `docker run` fails with
   "port is already allocated" (Docker Desktop can hold a host port for a few seconds after
   the old container is removed), wait a few seconds and run the rollback below.

   ```sh
   b=~/postelmd-backup-YYYY-MM-DD-HHMMSS.tar
   n=${b/postelmd-backup/notes-backup}
   t=$(date +%F-%H%M%S)
   prev=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
   prev_notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)
   port=$(docker port postelmd 8080/tcp | head -n 1)
   img=$(docker inspect -f '{{.Image}}' postelmd)
   IMAGE=${IMAGE:-$img}
   new=~/postelmd-restored-$t new_notes=-
   [ -z "$prev_notes" ] || new_notes=~/notes-restored-$t
   v=(-v "$new":/data)
   [ "$new_notes" = - ] || v+=(-v "$new_notes":/data/vaults/notes)
   echo "prev=$prev ${prev_notes:+prev_notes=$prev_notes }port=$port IMAGE=$IMAGE"
   if docker inspect postelmd-drill >/dev/null 2>&1; then
     echo "RESTORE STOPPED: remove the drill first: docker rm -f postelmd-drill" >&2
   elif [ -z "$prev" ] || [ -z "$port" ] || [ -z "$IMAGE" ]; then
     echo "RESTORE STOPPED: nothing changed; is the container running?" >&2
   elif ! { mkdir "$new" && tar -C "$new" -xpf "$b" \
       && { [ "$new_notes" = - ] || { mkdir "$new_notes" && tar -C "$new_notes" -xpf "$n"; }; }; }; then
     echo "RESTORE STOPPED: the server is untouched; delete ~/*-restored-$t and retry" >&2
   else
     echo "$t $port $img $prev ${prev_notes:--} -> $new $new_notes" >> ~/postelmd-restores.log \
       && docker stop postelmd \
       && docker logs postelmd > ~/postelmd-logs-$t.jsonl 2>&1 \
       && docker rm postelmd \
       && docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
         --log-opt max-size=10m --log-opt max-file=3 \
         -p "$port":8080 --user "$(id -u):$(id -g)" "${v[@]}" "$IMAGE" \
       && touch ~/postelmd-switched-$t \
       && echo "now serving $new; point git, your IDE and backup jobs at it" \
       || echo "RESTORE STOPPED: if the server is down, roll back (below)" >&2
   fi
   ```
3. **Check** in the web app (log in again if asked, with the password you had when the
   backup was taken): a note you saved after the backup is missing, and the notes you know
   the backup has are there.

**Rollback.** The previous folder was never touched, so going back is starting the container
on it again, with the build that served it. The block takes the log's last line and shows it.
It refuses unless the server serves that line's new folder, or there is no container because
that switch never finished (step 2 failed after `docker rm`). It logs itself, so running it
again undoes it, and it works in a new terminal. That includes a rollback whose own
`docker run` failed: running it again starts the server on the restored folder instead of
retrying, and a third run gets back to the previous one. No data moves either way.

```sh
read -r t port img prev prev_notes x new new_notes <<< "$(tail -n 1 ~/postelmd-restores.log)"
live=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd 2>/dev/null)
echo "last switch $t: $prev $prev_notes -> $new $new_notes; served now: ${live:-no container}"
v=(-v "$prev":/data)
[ "$prev_notes" = - ] || v+=(-v "$prev_notes":/data/vaults/notes)
if [ -z "$live" ] && [ -e ~/postelmd-switched-$t ]; then
  echo "ROLLBACK STOPPED: the last restore finished; start the server with the README's docker run on $new ${new_notes#-}" >&2
elif [ -n "$live" ] && [ "$live" != "$new" ]; then
  echo "ROLLBACK STOPPED: the server doesn't serve $new, the last switch's new folder" >&2
elif [ ! -d "$prev" ] || { [ "$prev_notes" != - ] && [ ! -d "$prev_notes" ]; }; then
  echo "ROLLBACK STOPPED: $prev or $prev_notes is missing" >&2
else
  s=$(date +%F-%H%M%S)
  cur=$(docker inspect -f '{{.Image}}' postelmd 2>/dev/null)
  echo "$s $port ${cur:-$img} $new $new_notes -> $prev $prev_notes" >> ~/postelmd-restores.log \
    && { [ -z "$live" ] || { docker stop postelmd \
      && docker logs postelmd > ~/postelmd-logs-$s.jsonl 2>&1 && docker rm postelmd; }; } \
    && docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
      --log-opt max-size=10m --log-opt max-file=3 \
      -p "$port":8080 --user "$(id -u):$(id -g)" "${v[@]}" "$img" \
    && touch ~/postelmd-switched-$s \
    || echo "ROLLBACK FAILED: see the error above" >&2
fi
```

**Previous folders.** Keep them: they cost only disk, and v0.1 has no cleanup command (the
planned restore command will handle it, ADR-0017, v0.3). Before you delete one by hand:

- take a backup of the current data;
- check that it isn't a folder `docker inspect` reports (see
  [Where your data is](#where-your-data-is));
- check for anything written there after the switch: `find <old folder> -newer
  ~/postelmd-switched-<time> | head` prints nothing when it's untouched. `<time>` is the
  first field of the log line that switched away from that folder (the last line, after a
  single restore);
- bring over commits made after the backup, which the restored vault lacks. Fetch the old
  vault's branches, list what the new one is missing, and merge what you want before you
  delete anything:

```sh
git -C <new vault> fetch <old vault> 'refs/heads/*:refs/remotes/before-restore/*'
git -C <new vault> log --oneline --remotes=before-restore --not HEAD
```

Without the refspec, `fetch` keeps only the old HEAD in `FETCH_HEAD`, on no branch, where
git can garbage-collect it. Then `git -C <new vault> merge before-restore/<branch>`.

### Paths after a restore

After a restore your data lives at the new path (`~/postelmd-restored-…`), on purpose: the
old folder is never moved, so a rollback is always one `docker run` away. The commands in
this runbook take the path from `docker inspect` ([Where your data is](#where-your-data-is)),
so they follow it. Anything else that points at the old path must be pointed at the new one:

- restic, borg or cron jobs, and shell aliases;
- an IDE or editor. On Windows, one that opened the notes through
  `\\wsl$\<distribution>\home\<you>\postelmd\vaults\notes` must open
  `\\wsl$\<distribution>\home\<you>\postelmd-restored-…\vaults\notes` instead (or the
  `notes-restored-…` folder, with an adopted folder);
- a git clone of the vault elsewhere: `git remote set-url origin <new vault path>`.

The restored vault's `.git` came with the backup, so git works at the new path, at the
backup's commit. Commits made after the backup are only in the old folder (or a remote you
pushed to).
## Logs

The logs are JSON lines on the container's stdout. Docker deletes them with the container, so
**export them before every `docker rm`**. Docker's default log driver may not rotate; the
README's `docker run` caps it with `--log-opt max-size=10m --log-opt max-file=3`: Docker
keeps the last 30 MB or so, and drops older lines. Export them more often
than that fills up if you want the whole four weeks. The time in the name keeps a second
export on the same day from replacing the first:

```sh
docker logs postelmd > ~/postelmd-logs-$(date +%F-%H%M%S).jsonl 2>&1
```

Every write to the API (PUT, POST, DELETE, PATCH under `/api/v1/`) leaves one line: the
method, the route **pattern** (never the note's path or content), the status and the time it
took. Reads leave none.

```json
{"time":"…","level":"INFO","msg":"request","method":"PUT","route":"PUT /api/v1/notes/{path...}","status":204,"duration_ms":3.1}
{"time":"…","level":"WARN","msg":"request","method":"PUT","route":"PUT /api/v1/notes/{path...}","status":412,"duration_ms":1.4}
```

`INFO` is below 400, `WARN` is 4xx, `ERROR` is 5xx. What counts as a failure for the
four-week test (ADR-0020's success criteria):

- **Any 5xx on a save** (`PUT /api/v1/notes/{path...}`). The `ERROR` line just before it
  (`"msg":"notes API"`) has the cause.
- **A 412 you didn't resolve.** A 412 is a conflict: the note changed since the browser
  loaded it, and the conflict view opened. It's a failure only if you couldn't resolve it or
  lost text. The log has no paths, so check each 412 against your memory of the day.

Count them in the newest export (the setup lines aren't JSON, hence `fromjson?`):

```sh
f=$(ls -t ~/postelmd-logs-*.jsonl | head -n 1)
# 5xx except a busy 503; every 503 after a read_only record counts (see below)
jq -cnR 'foreach (inputs | fromjson? | objects) as $r (false;
    if $r.msg == "listening" then false elif $r.event == "read_only" then true else . end;
    select($r.msg == "request" and $r.status >= 500 and ($r.status != 503 or .)) | $r)' "$f"
jq -cR 'fromjson? | objects | select(.msg == "request" and .status == 412)' "$f" | wc -l
```

A 503 with `Retry-After` (the vault was busy) is retried by the browser and isn't a failure.
A 503 after an `"event":"read_only"` record is: the server refused the change because it is
read-only ([Read-only after a storage error](#read-only-after-a-storage-error)). The request
log doesn't record `Retry-After`, so the filter tells them apart by that record. Only a
restart ends the read-only state, so the filter forgets it at each `listening` record: an
export that spans restarts counts only the 503s between a `read_only` record and the next
start. Lines that aren't JSON objects are skipped.

One read-only 503 can be logged just before the `read_only` record: the server turns
read-only first and logs the record after, so no change slips in between (that order is
deliberate). Count a 503 logged within a second before that record as read-only too: the
filter above doesn't apply that rule, so it lists that 503 as a failure, and you check its
time against the `read_only` record's by hand.

## Health

The first command prints `healthy`, `starting` or `unhealthy`; restarts show in the second's
STATUS:

```sh
docker inspect -f '{{.State.Health.Status}}' postelmd
docker ps --filter name=postelmd
```

## Reaching it by a host name

Reaching PostelMD by a host name? Add it to `allowed_hosts` in
`"$data"/.postelmd/config.yaml` (`allowed_hosts: [notes.example.org]`; `$data` from
[Where your data is](#where-your-data-is)) or
`POSTELMD_ALLOWED_HOSTS`, and restart. Until then that name gets `421 Misdirected Request`
and the log a `WARN` naming the setting; `localhost` and IP addresses always work. Give
PostelMD its own host name: its session cookie is scoped to the host. Behind a TLS proxy,
see v0.2's trusted-proxy setting.

## Upgrade and rollback

v0.1 has no data migrations: any v0.1 build reads the same data folder. The data's format
is recorded in `"$data"/.postelmd/format` (`$data` from
[Where your data is](#where-your-data-is); v0.1 writes `1` at its first start; ADR-0025).
A later release that changes the format raises that number, and an older build then refuses
to start with `this data was written by a newer PostelMD (format N); run that version or
newer`, before it changes anything. So a **rollback across a format change** means restoring
the backup you took before the upgrade, not only the older image; within the same format,
the digest swap below is enough. Never edit `format` to get past the check.

**Data format 2** (file IDs, the first release after 0.1) has its own runbook,
[Upgrading to data format 2](upgrading-to-format-2.md): what to copy before, what the first
start does, and a rollback to 0.1 that keeps the notes you wrote since. That rollback writes
`1` into `format`, but only after it moved the database aside and emptied the vault marker,
which is what makes the data 0.1's again; follow it as written.

**Upgrading from rc.1 to `:main` after PR #175** (and to 0.1.0 and later): the first start
creates `.postelmd/app.db`, the database, and migrates it; later starts check it. Stop the
server and take the [backup](#backup) before you pull the new `:main`. The data format stays
`1`, so rolling back to rc.1 is still the digest swap below: rc.1 ignores `app.db`. If the
start refuses because the database is damaged, stop the server and move `app.db`,
`app.db-wal` and `app.db-shm` together into a new folder such as
`"$data"/.postelmd/damaged-<date>/` (never delete them); at format 1 they hold only the
start's boot ID, and the next start creates a new database (ADR-0034).

**Upgrading to `:main` after the file-identity tables** (the IDs slice's first part): the
first start migrates `app.db` from version 1 to 2. It first copies the database to
`.postelmd/pre-migrate-1-2.db` (owner-only) and, once migrated, writes
`.postelmd/post-migration-started-1-2`; keep both with `app.db`. The new tables stay empty
and the data format stays `1`, so rolling back to rc.1 is still the digest swap. An earlier
`:main` refuses the migrated database (`written by a newer PostelMD`) and, restarted by
`--restart unless-stopped`, refuses again and again. To roll back to one, follow
**Rollback to an earlier `:main`** below: the database and both files move together into a
new folder while no server runs, and the older image then creates a new database. Nothing
is lost: at format 1 they hold only the boot ID. If the migration **didn't finish** (the
first start stopped with `database migration refused or failed`), use `postelmd db rollback`
instead (below): it restores the database the earlier `:main` wrote.

**Upgrading to `:main` after the intents table** (version 3): the same, with the files
named after the versions the start migrates between: `pre-migrate-2-3.db` and
`post-migration-started-2-3` from a database at version 2, `pre-migrate-1-3.db` and
`post-migration-started-1-3` from one at version 1. The blocks below move every one of
these names that is there.

**Move the database aside** (used below), for the setup this runbook uses, a container
started with `docker run --name postelmd`. It runs only when `docker ps` works and finds no
`postelmd` container (run it after `docker rm`; a docker error stops it too) and `$data` is
set; it moves each file its `set --` line names only if it is there (after a clean stop there is
no `app.db-wal` or `app.db-shm`), and works the same in `sh`, `bash` and `zsh`:

```sh
set -- app.db app.db-wal app.db-shm pre-migrate-1-2.db post-migration-started-1-2 \
  pre-migrate-1-3.db post-migration-started-1-3 pre-migrate-2-3.db post-migration-started-2-3
if ! c=$(docker ps -aq --filter 'name=^postelmd$'); then
  echo "MOVE STOPPED: docker ps failed, so it can't tell whether a server runs" >&2
elif [ -n "$c" ]; then
  echo "MOVE STOPPED: a postelmd container still exists; stop and remove it first" >&2
elif [ -z "$data" ] || [ ! -d "$data/.postelmd" ]; then
  echo "MOVE STOPPED: \$data is empty, or has no .postelmd folder" >&2
else
  d="$data/.postelmd/rolled-back-$(date +%F-%H%M%S)"
  if mkdir -m 700 "$d"; then
    ok=yes
    for f in "$@"; do
      if [ -e "$data/.postelmd/$f" ]; then mv "$data/.postelmd/$f" "$d/" || ok=; fi
    done
    if [ -n "$ok" ]; then echo "moved into $d"; else echo "MOVE STOPPED: a file didn't move; see $d" >&2; fi
  else
    echo "MOVE STOPPED: can't create $d" >&2
  fi
fi
```

After `MOVE STOPPED: a file didn't move`, move the files already in `$d` back into
`"$data"/.postelmd/`, don't start a server, and report the error `mv` printed.

The `pre-migrate-*.db` copy must move too: left behind, the next upgrade refuses to migrate with
`a pre-migration snapshot is already there without an intent`. Moving
the `post-migration-started-*` record is a precaution that keeps it with its database; left behind it
does no harm.

**If a start refuses with that message** (the snapshot was left behind, and no
`migrate.intent` is in `.postelmd`; with one there, a migration was interrupted: keep
everything and follow the message):

1. Note `data=`, `port=` and `IMAGE=`. A container that `--restart` keeps restarting has no
   port for `docker port`, so take the host address and port from its configuration. Keep
   the address: without it, `-p` publishes on every interface, not only on `127.0.0.1`. An
   IPv6 address needs brackets for `-p` (`[::1]:8080`), which the `case` line adds:

   ```sh
   data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
   port=$(docker inspect -f '{{with index .HostConfig.PortBindings "8080/tcp"}}{{with index . 0}}{{if .HostIp}}{{.HostIp}}:{{end}}{{.HostPort}}{{end}}{{end}}' postelmd)
   case $port in *:*:*) port="[${port%:*}]:${port##*:}" ;; esac
   IMAGE=$(docker inspect -f '{{.Config.Image}}' postelmd)
   echo "data=$data port=$port IMAGE=$IMAGE"
   ```

   With an adopted notes folder, also
   `notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)`.
   If any of them printed empty, stop here: the container's configuration isn't what this
   runbook made, so start it again by hand with the flags you used.
2. Stop **and remove** the container: `docker stop postelmd && docker rm postelmd`.
3. Run the **Move the database aside** block with its `set --` line changed to
   `set -- pre-migrate-1-2.db post-migration-started-1-2 pre-migrate-1-3.db post-migration-started-1-3 pre-migrate-2-3.db post-migration-started-2-3`, so `app.db` stays.
4. Only if it printed `moved into …`, start it again (with an adopted notes folder, add
   `-v "$notes":/data/vaults/notes` before `"$IMAGE"`, and `[ -n "$notes" ]` to the checks):

   ```sh
   [ -n "$data" ] && [ -n "$port" ] && [ -n "$IMAGE" ] \
     && docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
       --log-opt max-size=10m --log-opt max-file=3 \
       -p "$port":8080 --user "$(id -u):$(id -g)" -v "$data":/data "$IMAGE" \
     || echo "START STOPPED: data, port or IMAGE is empty, or docker run failed" >&2
   ```

**If the first start after an upgrade stops with `database migration refused or failed`**
(in its log; `.postelmd/migrate.intent` is there), the migration didn't finish. Fix forward
with a newer image, or go back with `postelmd db rollback`, which the **new** image runs
while no server runs. It puts back the copy the migration took first, moves the database it
replaces (with its `-wal` and `-shm`) and that copy into `.postelmd/rollback-<time>/`,
never deletes them, and removes `migrate.intent`, so the previous image starts. It refuses,
changing nothing, if the migration finished (the new version started after it) or anything
doesn't match (ADR-0035):

1. Note `data=`, `port=` and `IMAGE=` as in step 1 above (`IMAGE` is the new image, which
   runs the rollback), and set `PREV` to the digest you noted before the upgrade. If the
   container already runs the previous image (you swapped the image back and it refuses on
   `migrate.intent`), `IMAGE` now names that previous image: set `IMAGE` by hand to the new
   image's digest, the one whose first start stopped.
2. Stop **and remove** the container: `docker stop postelmd && docker rm postelmd`.
3. Run the rollback (with an adopted notes folder, add `-v "$notes":/data/vaults/notes`
   before `"$IMAGE"`). It runs only when `docker ps` works and finds no `postelmd` container:
   a container left with `--restart` could start the new image again and redo the migration
   right after the rollback.

   ```sh
   if ! c=$(docker ps -aq --filter 'name=^postelmd$'); then
     echo "ROLLBACK STOPPED: docker ps failed, so it can't tell whether a server runs" >&2
   elif [ -n "$c" ]; then
     echo "ROLLBACK STOPPED: a postelmd container still exists; stop and remove it first" >&2
   elif [ -z "$data" ] || [ -z "$IMAGE" ]; then
     echo "ROLLBACK STOPPED: \$data or \$IMAGE is empty" >&2
   else
     docker run --rm --user "$(id -u):$(id -g)" -v "$data":/data "$IMAGE" db rollback \
       || echo "ROLLBACK STOPPED" >&2
   fi
   ```

4. Only if it printed `Undid the migration from version …` or `The migration from version …
   stopped before it changed the database`, start the previous image: run the block of step
   4 above with `IMAGE=$PREV`.

If it refuses:

- `nothing to roll back`, saying the new version started: the migration finished; follow
  **Rollback to an earlier `:main`** below.
- `the pre-migration snapshot doesn't verify`, or `app.db can't be read`: there is nothing
  to restore. Fix forward with a newer image, or restore the backup you took before the
  upgrade. Don't move `app.db` aside as for a damaged database: `migrate.intent` would stay,
  and the previous image would still refuse.
- `rollback.intent stays`, with `app.db is neither the moved database nor the snapshot's
  copy`, or `an app.db-wal` (`-shm`, `-journal`) `is beside app.db`: a server (an older
  image, after a crash) started while the rollback was unfinished and left its own `app.db`.
  Move it and the files beside it aside, never delete them, and run step 3 again. (If the
  failed migration's WAL was beside it, SQLite deleted that WAL when it created the new
  database; it held only the migration's work, which the rollback discards anyway.)

  ```sh
  d="$data/.postelmd/stray-$(date +%F-%H%M%S)"
  if mkdir -m 700 "$d"; then
    ok=yes
    for f in app.db app.db-wal app.db-shm app.db-journal; do
      if [ -e "$data/.postelmd/$f" ]; then mv "$data/.postelmd/$f" "$d/" || ok=; fi
    done
    if [ -n "$ok" ]; then echo "moved into $d"; else echo "STRAY MOVE STOPPED: a file didn't move; see $d" >&2; fi
  else
    echo "STRAY MOVE STOPPED: can't create $d" >&2
  fi
  ```

- `rollback.intent stays`, with `migrate.intent is gone, but the snapshot hasn't moved` or
  `the snapshot is in both places`: a server of the new version started while the rollback
  was unfinished and ran the migration again. Don't roll back: fix forward with a newer
  image, or restore the backup you took before the upgrade, and report the whole message.
- any other `rollback.intent stays`: start no server, and report the whole message.

If it stops part way (a crash, a full disk), run step 3 again: it finishes from where it
stopped, and until then a start refuses with `a db rollback was interrupted`.

If PostelMD says `format` is **damaged** (anything but a number on one line), back up
the data folder first. If only v0.1 ever used it, delete `"$data"/.postelmd/format` and start
again: the next start writes `1`. Otherwise restore the backup you took before the last
upgrade.

If PostelMD stops with **`.postelmd-trash` (or `.postelmd-tmp`) in your notes folder isn't
empty**, it found its own folders without its marker file. That happens after upgrading
from a build before 0.1.0-rc.1, after deleting `.postelmd-tmp` by hand, or after
`git clean -X` in the notes folder. If PostelMD made those folders, run this (`$vault` from
[Where your data is](#where-your-data-is)) and start again:

```sh
mkdir -p "$vault/.postelmd-tmp" && touch "$vault/.postelmd-tmp/.created-by-postelmd"
```

Don't rename PostelMD's own `.postelmd-trash`: the deleted notes in it would become ordinary
notes, shown and committed. Rename a folder only if it's really yours (ADR-0027).

To upgrade, set `IMAGE` to the new image (see the top of this runbook), then run the block
below. Its first command notes the digest the container runs now (not `$IMAGE`'s: that is the
new one). The next take the data folder and the `-p` host address from the container before
it is removed, so the new one keeps them; use the other flags you started with. It refuses
before stopping anything if one of them, or `$IMAGE`, is empty. `docker stop` waits up to
60 s for saves:

```sh
docker image inspect -f '{{index .RepoDigests 0}}' "$(docker inspect -f '{{.Image}}' postelmd)"
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
port=$(docker port postelmd 8080/tcp | head -n 1)
echo "data=$data port=$port IMAGE=$IMAGE"
[ -n "$data" ] && [ -n "$port" ] && [ -n "$IMAGE" ] && docker pull "$IMAGE" && docker stop postelmd \
  && docker logs postelmd > ~/postelmd-logs-$(date +%F-%H%M%S).jsonl 2>&1 \
  && docker rm postelmd \
  && docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
    --log-opt max-size=10m --log-opt max-file=3 \
    -p "$port":8080 --user "$(id -u):$(id -g)" -v "$data":/data "$IMAGE" \
  || echo "UPGRADE STOPPED" >&2
```

With an adopted notes folder, instead:

```sh
docker image inspect -f '{{index .RepoDigests 0}}' "$(docker inspect -f '{{.Image}}' postelmd)"
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)
port=$(docker port postelmd 8080/tcp | head -n 1)
echo "data=$data notes=$notes port=$port IMAGE=$IMAGE"
[ -n "$data" ] && [ -n "$notes" ] && [ -n "$port" ] && [ -n "$IMAGE" ] && docker pull "$IMAGE" \
  && docker stop postelmd \
  && docker logs postelmd > ~/postelmd-logs-$(date +%F-%H%M%S).jsonl 2>&1 \
  && docker rm postelmd \
  && docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
    --log-opt max-size=10m --log-opt max-file=3 \
    -p "$port":8080 --user "$(id -u):$(id -g)" \
    -v "$data":/data -v "$notes":/data/vaults/notes "$IMAGE" \
  || echo "UPGRADE STOPPED" >&2
```

If it stops after `docker rm`, run its `docker run` again by hand with the values it printed.
**Rollback** (within format 1; from format 2 see
[Rollback to 0.1](upgrading-to-format-2.md#rollback-to-01)) is the same sequence with the
digest you noted (`ghcr.io/joaoheytor/postelmd@sha256:…`) in place of `$IMAGE`, with one
exception:

**Rollback to an earlier `:main`, from a `:main` with the file-identity tables** (see above;
rollback to rc.1 is the plain sequence). This is for a migration that finished; after one
that didn't, use `postelmd db rollback` (above): this block leaves `migrate.intent` in
place, so the earlier `:main` would still refuse to start. The database has to move while
no server runs, so
the steps are, with `IMAGE` set to the digest you noted: take `data=` and `port=` from the
running container, stop and remove it, move the database aside, then run the older image:

```sh
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
port=$(docker port postelmd 8080/tcp | head -n 1)
echo "data=$data port=$port IMAGE=$IMAGE"
[ -n "$data" ] && [ -n "$port" ] && [ -n "$IMAGE" ] && docker pull "$IMAGE" && docker stop postelmd \
  && docker logs postelmd > ~/postelmd-logs-$(date +%F-%H%M%S).jsonl 2>&1 \
  && docker rm postelmd || echo "ROLLBACK STOPPED" >&2
```

With an adopted notes folder, instead:

```sh
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' postelmd)
port=$(docker port postelmd 8080/tcp | head -n 1)
echo "data=$data notes=$notes port=$port IMAGE=$IMAGE"
[ -n "$data" ] && [ -n "$notes" ] && [ -n "$port" ] && [ -n "$IMAGE" ] && docker pull "$IMAGE" \
  && docker stop postelmd \
  && docker logs postelmd > ~/postelmd-logs-$(date +%F-%H%M%S).jsonl 2>&1 \
  && docker rm postelmd || echo "ROLLBACK STOPPED" >&2
```

Then run the **Move the database aside** block above, as it is. Only if it printed
`moved into …`, start the older image:

```sh
docker run -d --name postelmd --restart unless-stopped --stop-timeout 60 \
  --log-opt max-size=10m --log-opt max-file=3 \
  -p "$port":8080 --user "$(id -u):$(id -g)" -v "$data":/data "$IMAGE"
```

With an adopted notes folder, add `-v "$notes":/data/vaults/notes` before `"$IMAGE"`.

## Setup token lost or expired

Before setup, the server prints a one-time token at every start. It is valid for 30 minutes,
and a restart replaces it:

```sh
docker restart postelmd
docker logs postelmd 2>&1 | grep -F '(valid' | tail -n 1
```

Then open the address the same message prints (http://localhost:8080/setup, or your `-p`
host port) and paste it. After setup no token is printed.

## Forgotten password

`reset-password` needs the server stopped (it takes the same instance lock):

```sh
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' postelmd)
IMAGE=${IMAGE:-$(docker inspect -f '{{.Config.Image}}' postelmd)}
[ -n "$data" ] && [ -n "$IMAGE" ] && docker stop postelmd \
  && docker run --rm -it --user "$(id -u):$(id -g)" -v "$data":/data "$IMAGE" reset-password
docker start postelmd
```

It asks for the new password twice (12 characters or more) and logs out every session.

From data format 2, `.postelmd/pre-format-2/` and any `pre-format-2-<time>/` hold copies of
the password hash and session secret from before the upgrade. Nothing reads them back, but
after a reset because the password leaked, remove them, and from your backups
([Cleanup](upgrading-to-format-2.md#cleanup)). `reset-password` keeps `secret.key`; the same
section says how to replace it after a key compromise.

## "A git lock is blocking commits"

The commit dialog shows this banner when `.git/index.lock` or the branch's ref lock exists.
A crash during a commit can leave one behind; so can a git command you're running on the host
against the vault (`"$vault"`, from [Where your data is](#where-your-data-is)). **Remove the lock** is safe only when no git command is
running there: no open `git commit`, `git rebase` or editor waiting for a commit message, no
IDE with a git integration polling the folder. Check, then tick the box and remove it. If
this prints nothing for the vault, it's safe:

```sh
pgrep -a git
```

`pgrep` only sees Linux processes: it can't see a Windows `git.exe` or an IDE working on the
vault through `\\wsl$`. Close those first.

## Restoring a deleted note

Deleting moves the note or folder into `.postelmd-trash/` in the vault, into a
folder named after the UTC time of the delete, under its own name:
`20261110T143005.123456789Z/runbook.md` (a second delete in the same instant uses a folder
ending in `-1`). Deletes made before this layout are named `20261110T143005.123456789Z-runbook.md`
instead. The trash doesn't record the folder the note was in.

In the web app, **Trash** (at the top) lists what was deleted, newest first; **Restore** asks
where to put the item (the vault root under its own name by default; `ops/` keeps the name in
the `ops` folder) and never overwrites: if the name is taken, type another one
([ADR-0024](../adr/0024-restore-from-the-trash.md)).

Without the web app, move it back by hand under a name that doesn't exist, then reload the
page (`$vault` from [Where your data is](#where-your-data-is)):

```sh
ls -lt "$vault"/.postelmd-trash/*/ | head -20
mv -n "$vault"/.postelmd-trash/20261110T143005.123456789Z/runbook.md "$vault"/runbook.md
```

An empty time-named folder in the trash is what a crash during a delete or a restore leaves:
the note is wherever the trash view and the tree show it, and the folder can be removed. At
data format 1 the trash is never emptied automatically: delete old entries by hand when
you're sure.

From data format 2 (builds with intents), the trash list reads the database's trash records,
not the folder ([ADR-0033](../adr/0033-v02-intents.md)): an item moved into
`.postelmd-trash/` by hand has no record, so it isn't listed, can't be restored from the web
app (move it back by hand as above), and is never purged; an item moved out by hand, or
restored, leaves the list.

**The purge** (data format 2, [ADR-0049](../adr/0049-purging-the-trash.md)). Each listed item
has a `removesAt`, 7 days after its delete (for an item deleted under v0.1, 7 days after the
upgrade to v0.2; for a delete you resolved, 7 days after the resolve). An hourly job, which
also runs once each time the server is ready, removes each item within the hour after its
`removesAt`, its folder in the trash and its record with it. The same job removes empty
time-named folders in the trash that no record names (left by a crash), and copies in
`.postelmd/recovery/` older than 7 days (except those of an intent still flagged, and those
of an intent you resolved, which are kept 7 days from the resolve; see
[Where your data is](#where-your-data-is)). The API removes items at once:
`DELETE /api/v1/trash/{id}` one item, `DELETE /api/v1/trash` all of them; in the web app's
**Trash**, **Delete forever** on an item and **Empty trash**, each after a confirmation in the
dialog. Each item there also says when the job removes it ("removed for good in 6 days"). An
item a restore or another tab was moving at that moment stays, and the dialog says how many
there were. Notes you committed stay in git history.

What it logs (never a path or a note's name): an `INFO` `trash purge` line after a round that
did something (`purged`, `resumed`, `failed`, `empty_stamp_folders_removed`,
`recovery_copies_removed`), and an audit line per item removed: `"event":"trash.purged"`
with the item's `trash_id` (its trash folder's time; an item deleted before ADR-0022's
layout, or imported from v0.1 with a `-N` after its time, is named by its time and `-*`),
`kind`, `entry_was_there`, `entry_left`, and `trigger` (`request` or `empty` from the API,
`schedule` from the job, `resume` or `recovery` for a purge finished after a failure or a
crash). A crash just after the removal may log a second `trash.purged` for the same item
(`resume` or `recovery`); there is never none. `"event":"trash.emptied"` with `purged` and
`busy` comes when emptying the whole trash finished (not when it stopped at an error); and,
at start, a `WARN` plus `"event":"trash.record_dropped"` when an item's trash folder was
removed by hand (its record goes; nothing else changes).

A `WARN` "a trash item's entry is a folder named like a stamp folder" (`entry_left: true` in
its audit line) means the purge left a folder in `.postelmd-trash/` it could not tell apart
from a time-named folder holding other files: an item imported from v0.1 whose name is a
number (`20261018T090000.000000000Z-1`). Its record is gone, so it is no longer listed; look
inside the folder the `trash_id`'s time names and remove it by hand. The purge also leaves
behind anything else you put in a time-named folder, and a symlink at an item's place: a
symlink is never followed or listed, so it stays in its folder after the record goes.

If a removal fails (an `ERROR` "couldn't purge a trash item" with the `trash_id` and the
error), the item is no longer listed and can't be restored (`409`), and the job's next round,
or the next start, tries again. A permission error usually means a file in
`.postelmd-trash/` that the server's user can't remove: fix its owner or mode (`ls -ln` on the
trash folder named by the `trash_id`), and the next round finishes. A crash or power loss in
the middle of a removal is finished by the next start, before the server is ready. A
read-only vault isn't purged: the job logs a `WARN` once.

## Disk full, or permission errors

Symptom: the note never reaches "Saved"; the browser keeps retrying.
The log has an `ERROR` `request` line with status 500, and before it a `notes API` line whose
`err` says `no space left on device` or `permission denied`.

Your edits are safe meanwhile: the browser keeps them as drafts (IndexedDB) and retries.
Don't close the tab or clear site data until a save succeeds. Then:

- **Disk full:** free space on the filesystem holding the data folder (`df -h "$data"`, with
  `$data` from [Where your data is](#where-your-data-is)). The next retry saves, unless the
  log also has an `"event":"read_only"` record: then the database couldn't be written
  either, and the server refuses changes until you restart it
  ([Read-only after a storage error](#read-only-after-a-storage-error)).
- **Permission denied:** something changed ownership, usually a `sudo` command or a `docker
  run` without `--user`. Fix it with `sudo chown -R "$(id -u):$(id -g)" "$data"` (and
  `"$notes"`, with an adopted folder).

## Read-only after a storage error

Builds after 0.1.0 only. Symptom: notes open and read, but nothing saves; the browser says
the server is busy and keeps retrying. Every change (save, new note, move, delete, restore,
commit) gets `503`. The log has one `ERROR` record with `"event":"read_only"`, and before it
the error of the write that failed (`err` with `ENOSPC`, `EIO`, or a damaged database). `GET
/readyz` answers `200` with the body `read-only`:

```sh
curl -s "http://localhost:$port/readyz"   # prints read-only ($port as in docker run's -p)
```

`docker ps` still shows the container **healthy**: its `HEALTHCHECK` uses `/healthz`, which
doesn't look at this state. Check the log or `/readyz`'s body.

The server stops writing `.postelmd/app.db` after a write failed there, because the disk
was full or reported an I/O error, or the database is damaged. Only a restart ends it:

1. **Keep the browser tab open.** Your edits are drafts in the browser; they save after the
   restart. Don't clear site data.
2. Fix the cause: free space (`df -h "$data"`), or check the disk (`dmesg` for I/O errors).
3. Restart: `docker restart postelmd`. The start checks the database (`quick_check`); if it
   is damaged, the start refuses and the message says what to do.

## Start refuses: intent recovery

Builds with intents only (data format 2). Symptom: the container exits at every start, and
the last line is `postelmd serve: intent recovery: the <kind> intent <op-id>: …`. At start,
PostelMD finishes or undoes each operation a crash interrupted (an *intent*, ADR-0033)
before it serves anything. Here it couldn't, so it refuses, and it refuses again at every start
until the cause is gone: serving with the operation half done could lose an edit.

1. Read the rest of the line: the error after the op ID says which step failed. Most often
   it is the disk (`ENOSPC`, `EIO`: free space with `df -h "$data"`, check `dmesg`) or a
   permission on `.postelmd/recovery/` or the vault's `.postelmd-tmp/` (they must belong to
   the user PostelMD runs as, mode `0700`). Fix it and restart.
2. `postelmd intents list` (with the server stopped, as the block in
   [Database lost](#database-lost-or-the-vault-marker-doesnt-match) runs it: `set -- intents
   list`) shows the intent as `open`. `postelmd intents resolve` refuses an open intent: the
   start's recovery owns it, and ending it by hand could lose the edit it holds. Only a
   `flagged` one is yours to resolve ([Flagged intents](#flagged-intents-list-and-resolve)).
   A command to flag it by hand is [#204](https://github.com/joaoheytor/PostelMD/issues/204).
3. If the error names a file that can't be read (the intent's temp,
   `<vault>/.postelmd-tmp/<op-id>`, or the note), move that one file out of the vault, to a
   folder outside the volume, with the server stopped, and start again. Recovery then judges
   that side as absent, and finishes or undoes the operation as it would after any crash. The
   file you moved is your copy: check it, and copy it back over the note if it holds the edit
   you want.
4. If the cause can't be fixed, the last resort is `postelmd db rebuild`
   ([Database lost](#database-lost-or-the-vault-marker-doesnt-match)). **It replaces every
   file ID**: links and history that name a note by its ID stop matching. It starts a new
   database with no intents, and keeps the vault's temps in `.postelmd/recovery/`.

## Flagged intents: list and resolve

Builds with intents only (data format 2). Symptom: the log has an `ERROR` record "an intent
met a state no PostelMD operation leaves (interference)" and an `intent.flagged` audit event,
each with an `op_id`. Something other than PostelMD changed a note while PostelMD was
writing it (another program, a sync tool, a restore over a running server). PostelMD kept
what was there in `.postelmd/recovery/<op-id>/` (`temp`, PostelMD's edit; `target`, the note
as the other writer left it; for a move, `source` and `destination`, each a file there, and
nothing for a folder, which stays in the vault as it is; for a delete, `source`, the file at
the note's path, and `entry`, the file in the trash under the delete's stamp, and nothing for
a folder; for a restore from the trash, `entry`, the file in the trash, and `destination`, the
file where it was being restored, and nothing for a folder), and leaves the note alone: the
scan doesn't track its path (for a move, every path under its source and its destination; for
a delete, every path under the deleted item; for a restore, every path under its
destination), and a save, create, move or delete of it answers `503`, until you decide. A
flagged delete's or restore's item isn't in the trash list and can't be restored until then. It keeps serving everything else.

With the server stopped (the block in
[Database lost](#database-lost-or-the-vault-marker-doesnt-match), with `set -- intents list`,
then `set -- intents resolve <op-id>`):

1. `postelmd intents list` prints each intent: op ID, kind (`save`, …), state (`open`: the
   next start finishes it; `flagged`: yours), time (UTC), and its copies' folder (`-` for
   none). An op ID that isn't one PostelMD writes prints as `<invalid op ID>`: the database
   was edited by hand, and resolve can't take it (see
   [Database lost](#database-lost-or-the-vault-marker-doesnt-match)).
2. Compare the note in the vault with the copies, and keep what you want: copy `temp` over
   the note to keep PostelMD's edit, or leave the note as it is. `target` is the note as it
   was when PostelMD found the interference.
3. `postelmd intents resolve <op-id>` ends a flagged `save`, `create`, `move`, `delete` or
   `restore` intent (ADR-0044). A delete's op ID is its trash stamp (`20261110T143005.123456789Z`). A
   flagged delete found the note or folder somewhere other than its path or the trash, or
   something else at its path or under its name in the trash, or found its database rows or
   trash record changed by another program. Resolve looks in the trash: if
   the deleted item is there, the delete counts as done (it is listed in the trash from then
   on, with 7 days before the purge counted from the resolve, and its file IDs end); if not,
   the delete didn't happen (nothing is listed, and the notes keep their IDs wherever they
   are). It moves no file either way; when the item is in the trash, it syncs it to disk
   first. If the item is both at its path and in the trash (one
   file under two names), resolve refuses ("both at its path and in the trash"): remove the
   name you don't want (`rm` of either path; it is the same file), then resolve again
   (ADR-0047). If the database was edited so that the trash record is gone while the item is
   in the trash, resolve writes the record back from the intent and the item is listed again.
   If the record is in another state, resolve refuses with "the trash item is being purged
   or restored, or is gone": `db rebuild` is the way out
   ([Database lost](#database-lost-or-the-vault-marker-doesnt-match)). A flagged restore
   (from the trash) found the note or folder neither in the trash nor where it was being
   restored, or something else in either place, or found its trash record or the database
   rows at its destination changed by another program. Resolve looks at both places: if the
   item is at its destination, the restore counts as done (its notes get new file IDs, and
   it is no longer in the trash); if it is still in the trash, the restore didn't happen (it
   is listed again, with its purge date unchanged, and you can restore it again; if the
   database was edited so that its trash record is gone, resolve writes it back from the
   intent); if it is in neither (someone moved it out of the trash by hand), its trash
   record is removed and the next scan finds it wherever it went. It moves no file; when the
   item is at its destination, it syncs it to disk first. If the item is in both places (one
   file under two names), resolve refuses ("both in the trash and at its destination"):
   remove the name you don't want, then resolve again (ADR-0048). If the trash record is
   being purged or deleted, resolve refuses as for a delete. A flagged create found another program's file where it created the note:
   `temp` is PostelMD's new note, `target` the file there. A flagged move found the note or
   folder it was moving somewhere else, or something else in its place (another program
   moved or replaced it). A move writes no temp and removes nothing, so every file is still
   in the vault where the other program left it, and `source` and `destination` are only
   copies of what was at each path. Resolve also takes the file IDs off every path under the
   move's destination, so the next scan gives each file there its own ID back only if it is
   the same file (same bytes, inode and modification time), and a new ID otherwise; the
   notes under the source keep their IDs as any other note does (ADR-0046). It first
   runs the vault check a start runs, then makes sure `recovery/<op-id>/temp` holds the
   intent's temp (it copies it if not, as `temp-1` if a different `temp` is there already),
   then removes the temp, then the intent. It prints an `intent.resolving` audit record before
   it ends the intent and `intent.resolved` after. The copies stay, for 7 days from the
   resolve: resolve sets their folder's time, and the server's purge job removes them after
   (ADR-0049). The next scan tracks the
   note's path again, as if you had edited it outside PostelMD. If it is interrupted, run
   `intents list`: if the intent is still there, run resolve again.

It refuses, changing nothing:

- an `open` intent (see [Start refuses](#start-refuses-intent-recovery)), and an op ID with
  no intent;
- a vault the check doesn't accept: no vault marker, a marker naming another vault, or
  another folder mounted in its place. The error names the fix, as at a start
  ([Database lost](#database-lost-or-the-vault-marker-doesnt-match)). Without the check,
  resolve could remove a temp that isn't the intent's, and the next correct start would sweep
  the real one;
- a kind of intent this build doesn't know: "this kind of intent can't be resolved by this
  build" (a newer build wrote it). Leave the intent flagged: it blocks nothing but its paths'
  tracking and saves.

The web app doesn't show flagged intents yet
([#199](https://github.com/joaoheytor/PostelMD/issues/199)).

## A note answers 503 until a restart

Builds with intents only (data format 2). Symptom: saving one note keeps failing with `503`
("busy, retry") while other notes save, or creating a note fails with `503`, and the log has
an error from that note's save or create just before (a failed `fsync`, a full disk, a
database error). The same goes for a move or rename: after one fails this way, saving,
creating or moving anything under its source or its destination answers `503` (for a
folder, every note in it); and for a delete, everything under the deleted item. A delete can
also answer `503` once on its own, when a folder with its trash stamp appeared in the trash
between its choice and its `mkdir` (made outside PostelMD): retry it, and it takes the next
stamp. The operation failed and couldn't end its intent (most often it
had already written the note or renamed the item), so the intent stays open: the next
start's recovery finishes or undoes it (ADR-0033), and until then those paths are that
intent's. PostelMD doesn't record any other change over them (a note created or moved this
way gets no file ID or new path from the scan yet), so recovery can tell what happened.

1. Fix the cause the error names, as in [Disk full](#disk-full-or-permission-errors).
2. Restart PostelMD. Recovery finishes the save, create or move if it had written the note
   or renamed the item (the note keeps that edit, a created note gets its file ID, and moved
   notes keep theirs at their new paths), or undoes it if not, and the note saves again.
   The editor keeps its unsaved changes while it retries a save, and saves them once the
   note is free. A create or move that failed this way isn't retried: once the note is there
   after the restart, open it.
3. If the start refuses, see [Start refuses](#start-refuses-intent-recovery). If the note's
   intent is `flagged` (`postelmd intents list`), see
   [Flagged intents](#flagged-intents-list-and-resolve).

## Database lost, or the vault marker doesn't match

From data format 2 only (the release that assigns file IDs, and `:main` since the commit
that raised the format; ADR-0040). Earlier `:main` builds have both commands but refuse them
with `this command arrives with data format 2`, changing nothing; on those, at format 1, a
damaged database is the manual move in [Upgrade and rollback](#upgrade-and-rollback). Both run with the server stopped, with the
same image, volumes and user as the server.

**First, free disk space** (see [Disk full](#disk-full-or-permission-errors)): `db rebuild`
needs at least the size of `app.db` plus that of the vault's `.postelmd-tmp/` free on the
data folder's filesystem (`df -h "$data"`; `du -sh "$data"/.postelmd/app.db*
"$data"/vaults/notes/.postelmd-tmp`). It never deletes the old database to make room.

The block below reads how the server's container mounts `/data`, and runs the command the
same way: a folder on the host (`bind`) as your user, with the notes folder if you adopted
one; a named volume (`volume`) by its own name, as the image's user, which owns it. It reads
the volume's name from the container, since a guessed one (with Compose it is
`<project>_postelmd-data`) would silently create a new, empty volume. It runs nothing when
a value is missing. Set `c` to your container's name, and the command on the `set --` line;
for `vault claim`, make that line `set -- vault claim; it=-it`:

```sh
c=postelmd
set -- db rebuild; it=
m=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Type}} {{.Name}}{{end}}{{end}}' "$c")
data=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' "$c")
notes=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data/vaults/notes"}}{{.Source}}{{end}}{{end}}' "$c")
IMAGE=$(docker inspect -f '{{.Image}}' "$c")
case "${m%% *}" in
  bind) src=$data; user="$(id -u):$(id -g)" ;;
  volume) src=${m#* }; user= ;;
  *) src= ;;
esac
if [ -z "$src" ] || [ -z "$IMAGE" ]; then
  echo "STOPPED: can't tell how $c mounts /data (\"$m\"), or IMAGE is empty; nothing was run" >&2
else
  docker stop "$c" >/dev/null
  docker run --rm $it ${user:+--user} ${user:+"$user"} -v "$src":/data \
    ${notes:+-v} ${notes:+"$notes":/data/vaults/notes} "$IMAGE" "$@" || echo "STOPPED: $* failed" >&2
  docker start "$c" >/dev/null
fi
```

It works the same in `sh`, `bash` and `zsh` (each optional flag and its value are separate
words, so `zsh`, which doesn't split a variable, passes them right). For `vault claim`, `it=-it`
lets it ask you (see below).

**`postelmd db rebuild`**, when the start refuses because `app.db` is missing or damaged,
or the vault marker names another vault and this vault is the one to keep. It moves `app.db`
and the files beside it into `.postelmd/damaged-<time>/` (never deleted), keeps the temp
files of unfinished saves in `.postelmd/recovery/rebuild-<time>/`, and gives every file a
new ID. Every old file ID is gone. If a migration was interrupted and `db rollback` can undo
it, `db rebuild` refuses and names `db rollback`; if it can't (the database is gone or
unreadable), the migration's files move into `damaged-<time>/` too. If it is interrupted (a
crash, a full disk), the start refuses with `a db rebuild was interrupted`: free space if
needed, and run `db rebuild` again; it finishes from where it stopped. If it stops with
`files don't match its intent`, something changed the state folder meanwhile: leave
`rebuild.intent` in place, start no server, and open an issue with the log.

`damaged-<time>/` is the only copy of the old database. Keep it on the host until the rebuilt
instance has run for a while and you have a new backup; then you may move it off the host
(to your backup storage), never delete it without a copy.

**`postelmd vault claim`**, when the start refuses because the vault marker
(`.postelmd-tmp/.created-by-postelmd`) is missing, empty, unreadable or names another vault,
and this is the right vault. It shows the vault's path, how many files it has, the vault UUID
the marker names (when another one), and how many file IDs it found at their path with the
same inode and size, then asks. To answer, it needs a terminal: run it with `docker run -it`
(`it=-it` in the block above).
With `-t` alone (no `-i`), it can't read your answer and waits forever; without a terminal it
refuses and names the flag to pass.

- When at least 90% match, type `yes` (or pass `--yes`).
- When fewer match, it is probably another folder: check the mount first. The expected case
  is a vault moved or restored to a new disk, which gives every file a new inode. To claim it
  anyway, type the vault's path as the prompt shows it (the path inside the container, such
  as `/data/vaults/notes`, not the host's), or pass `--force`. The next start then marks
  every file ID it doesn't find as missing, and those files get new IDs.
- In a script, pass `--yes` (claims only when the check passes) or `--force` (always) instead
  of `-it`: `set -- vault claim --yes; it=`.

A marker that is a symlink, a folder or a special file is refused: move it aside, then run
`vault claim` again. Both commands write an audit record (`db.rebuilt`, `vault.claimed`) to
their output, as the server's log does.

Offline commands run as the user you give `docker run`: with a host folder, that is the
folder's owner (`--user "$(id -u):$(id -g)"`), as for the server.

## State folder on a network filesystem

Symptom: the server refuses to start with `/data/.postelmd is on a filesystem that only
POSTELMD_ALLOW_NETWORK_FS accepts`. The database can't live on NFS, SMB or another network
filesystem (ADR-0030); the notes can, with that setting. Move only `.postelmd` to a local
disk (ext4, XFS, Btrfs, ZFS), owned by the user the server runs as. `reset-password`
refuses the same way once `app.db` exists. Every copy below checks that the source holds
`auth.json` first: copying from the wrong place would give an empty state folder, and the
next start would offer setup to whoever opens the page first.

Stop the server first: `docker stop postelmd`. Then pick the line for how `/data` is
mounted.

**`/data` is a folder on the host** (a bind mount; `$data` from
[Where your data is](#where-your-data-is)). Run it as the files' owner, which is you if the
server runs with `--user "$(id -u):$(id -g)"`; with NFS `root_squash` (the default) `sudo`
can't read them:

```sh
[ -f "$data/.postelmd/auth.json" ] && mkdir -m 700 ~/postelmd-state && cp -a "$data/.postelmd/." ~/postelmd-state/
```

**`/data` is a named volume** (Docker Desktop, or a volume on NFS). `$data` from
`docker inspect` is useless here; copy from the volume by name, into a new local volume owned
by the image's user. The first container reads as the files' owner (root can't read them
under `root_squash`), the second writes as root and hands the result to `65532`:

```sh
set -o pipefail
vol=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}' postelmd)
[ -n "$vol" ] || { echo "/data is a bind mount: use the line above"; false; }
owner=$(docker run --rm -v "$vol:/from:ro" busybox:1.37 stat -c %u:%g /from)
docker volume create postelmd-state
docker run --rm --user "$owner" -v "$vol:/from:ro" busybox:1.37 \
  sh -c '[ -f /from/.postelmd/auth.json ] && tar -C /from/.postelmd -cf - .' |
  docker run --rm -i -v postelmd-state:/to busybox:1.37 \
  sh -c 'tar -C /to -xpf - && [ -f /to/auth.json ] && chown -R 65532:65532 /to && chmod 700 /to'
```

Run the lines one by one, or as one script, in bash or zsh: `set -o pipefail` makes the copy
fail when the reading side skips a file it can't read. If any line fails, the copy may be
partial: run `docker volume rm postelmd-state`, fix the cause, start again from the top, and
don't start the server on it. Don't skip the `chown`: a fresh named volume is owned by root,
and the image's user couldn't write it.

Then recreate the container with the flags you started with, plus
`-v ~/postelmd-state:/data/.postelmd` (or `-v postelmd-state:/data/.postelmd`). The old
`.postelmd` stays under the mount, unchanged: remove it once the server runs and a backup of
the new folder exists. The instance lock now lives on the local disk, so it no longer stops
a PostelMD on another machine from opening the same shared notes folder: run only one
PostelMD against it (CLAUDE.md rule 12, ADR-0014).

## Commit regularly

v0.1 doesn't commit for you (auto-commit comes in v0.2). Open **Commit…** at the end of a
working session, or whenever you've done something you'd want to undo later. History and
"restore this version" only see committed versions.

## WSL2 and Docker Desktop

- **Keep `~/postelmd` on the Linux filesystem** (your WSL home), never under `/mnt/c`.
  Windows folders reach containers as 9p, which can't rename without replacing and isn't
  safe for the app state; PostelMD refuses to start on it (ADR-0009, ADR-0014). The same goes
  for an adopted notes folder.
- **Autostart.** With Docker Desktop, enable *Start Docker Desktop when you sign in*; the
  container's `--restart unless-stopped` brings PostelMD back. With Docker Engine inside WSL,
  enable systemd (`[boot]` `systemd=true` in `/etc/wsl.conf`) and
  `sudo systemctl enable docker`; the distribution must be running, so open a WSL terminal
  after a reboot.
- **No volume, no data.** PostelMD refuses to start when nothing is mounted at `/data`,
  because the container's own layer is deleted by the next `docker rm` (every upgrade).
  `POSTELMD_ALLOW_EPHEMERAL_DATA=true` overrides it for a throwaway try.
