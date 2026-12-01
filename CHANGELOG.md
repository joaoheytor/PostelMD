# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Before 1.0, breaking changes bump the minor version (see [GOVERNANCE.md](GOVERNANCE.md)).

## [Unreleased]

### Added
- Foundation documents: PRD, architecture, ADRs 0001–0018, threat model, roadmap, CI/CD
  design, and governance files (Apache-2.0 license, DCO, Code of Conduct, security policy).
- The web app, embedded in the binary: first-run setup with the server's token, login, a file
  tree to open, create and delete notes and folders, and a CodeMirror 6 editor that autosaves
  with `If-Match` and shows a conflict instead of overwriting an edit made elsewhere.
- Rename or move a note or folder from the web app. A move never overwrites an existing note
  or folder, an open note is saved first and follows the move, and a folder can't move into
  itself (the API now answers 400 instead of an internal error).
- Commit from the web app: a dialog lists the changes since the last commit and commits them
  with a message, after saving the open note. A git lock left by a crash is shown with its
  age and removed only after you confirm that no other git command is running.
- A note's history in the web app: the commits that changed it, what changed since each one
  (a line diff against the current text) or its whole text, and "Restore this version",
  which saves the note first and replaces it only if it hasn't changed in the meantime.
- A container image (`make image`): distroless, non-root, about 24 MB, for amd64 and arm64,
  with a health check and `/data` owned by the image's user so a named volume needs no
  `--user`. Not published yet.
- A live preview beside the editor (the Preview button): CommonMark and GFM (tables, task
  lists, strikethrough, autolinks) and YAML front matter, rendered off the main thread and
  sanitized before it reaches the page. A relative link to a note opens it. The web app's CSP
  now requires Trusted Types and allows no inline script or style.
- The preview scrolls with the editor, both ways, and code blocks have a "Copy code"
  button. Where the browser denies clipboard access (plain http off localhost), the button
  selects the code instead.
- Mermaid diagrams in the preview. They render in a sandboxed frame that can't reach the
  app or the network, and are shown as images named by the diagram's `accTitle`. A diagram
  with an error keeps its code and shows the error under it.
- Unsaved edits are kept as drafts in the browser until the server has them. If a tab crashes,
  closes or reloads before a save lands, opening the note offers the draft: compare it with
  the saved text, restore it or discard it. "Unsaved drafts" lists every draft on the device,
  and a draft of a note deleted meanwhile can be saved as a new note. PostelMD never deletes
  a draft without asking.
- A warning when a note looks like it contains a secret (cloud and SaaS tokens, private
  keys, JWTs, kubeconfig client keys, passwords in URLs): at once on paste, and on every save.
  It names the kind of secret and the line, never the secret itself, and doesn't block saving.
- A fuzzy finder: press `Ctrl+P` (or **Find a note**), type part of a note's path, and press
  Enter to open it. Matches in the file name and at word starts rank first.
- Note templates: **New note** can start from a runbook, postmortem, ADR or on-call handoff.
  The note's name and today's date are filled in; the form asks for the rest, and anything left
  empty stays as a `{{placeholder}}` to fill in later.
- An optional settings file, `.postelmd/config.yaml` in the data directory. Flags and
  `POSTELMD_*` environment variables still win over it. An unknown key stops the server with
  its name, so a typo is never silently ignored.
- One log line for every write to the API (saves, creates, moves, deletes, commits, logins):
  the method, the route, the status and how long it took, never the note's path or content.
  Conflicts (412) and server errors can be counted from the logs.
- The server refuses to start when no volume is mounted at `/data`, since the next
  `docker rm` (every upgrade) would delete everything. It says how to add one;
  `POSTELMD_ALLOW_EPHEMERAL_DATA=true` (or `allow_ephemeral_data` in `config.yaml`) starts it
  anyway for a throwaway try.
- The notes folder's filesystem is checked like the data directory's: an adopted folder on a
  Windows path (9p) or a FUSE share (such as Docker Desktop's on macOS) is refused, with the
  fix.
- A runbook for running v0.1: backups, a restore drill, logs, upgrade and rollback, and
  recovering from a lost password, a git lock or a deleted note.
- The commit dialog checks every added or changed file it lists for secrets, including notes
  changed in another tab or on the host, and shows each finding by file, rule and line
  (never the secret). With a finding, or a file it couldn't check (binary or too large), the
  only way to commit is "Commit anyway".
- A Trash view in the web app: it lists deleted notes and folders, newest first, with when
  each was deleted, and restores one to the folder and name you choose (the vault root by
  default). A restore never overwrites: if the name is taken, it says so and you type
  another. Emptying the trash comes in v0.2.
- A "Delete folder" button in the file tree, named after the selected folder: after you
  confirm, the folder and everything in it go to the trash, from where they can be restored.
  An open note inside it is saved first, and the tree says when the folder has gone.
- Open and edit text files that aren't Markdown (YAML, JSON, shell scripts, config files,
  code) with syntax highlighting; binary files show why they can't open.
- The app shows the server's version beside its name once you log in, and the server logs
  it when it starts (#152). Nothing shown before login names it.
- The commit dialog names the folders that are git repositories of their own (a clone, a
  submodule), whose files commits leave out, next to the files over 50 MB, with how many of
  each and what to do: commit a repository with its own git, or add either to `.gitignore`
  to hide it there. The setup notice says how many folders the initial import left out that
  way (#118).
- Move notes and folders by dragging them onto a folder, or onto Vault, in the file tree
  (#130). The folder under the drag is highlighted; a folder can't go into itself or one of
  its subfolders, and a name already taken there is reported without changing anything. An
  open note follows the move with its unsaved edits. From the keyboard, the Rename or move
  form now has a Folder list: pick a folder, or type a path. The tree's status now says when
  something moved, and a move clears an earlier move's error. Files dragged in from outside the
  app are ignored.
- The server keeps a database, `.postelmd/app.db` (SQLite, owner-only), for the v0.2
  features to come; it is created at the first start and checked at every start. Each start
  records a boot ID there, and a server that finds another process's boot ID (two instances on
  one volume) stops serving and exits. Back up with the server stopped: a copy of a running
  instance can catch the database mid-write.
- If a write to `.postelmd/app.db` fails because the disk is full, the disk reports an I/O
  error or the database is damaged, the server goes read-only until it restarts: notes still
  open and read, every change (save, create, move, delete, restore, commit) is refused with
  `503` (JSON `code` `read-only`) and the web app keeps your edits as drafts, no transaction
  is written to the database again, `/readyz` stays `200` with the body `read-only`, and the
  log has one error record with `"event":"read_only"`. `docker ps` still shows the container
  healthy. Keep the tab open, fix the disk, then restart (the runbook's "Read-only after a
  storage error").
- `postelmd db rebuild` and `postelmd vault claim`, offline commands for a lost or damaged
  database and for a vault marker that doesn't name the database's vault, at data format 2
  (see the **Breaking** entry under Changed). `db rebuild` never deletes: the
  old database goes to `.postelmd/damaged-<time>/`, unfinished saves' temp files to
  `.postelmd/recovery/rebuild-<time>/`, and a rebuild interrupted by a crash is finished by
  running it again (a start refuses until then). `vault claim` shows how many file IDs match
  the mounted vault and asks before it writes the marker (`--yes`, or `--force` when they
  don't match). Each writes an audit record. While the first upgrade to data format 2 is
  under way (`.postelmd/upgrade.intent`), both refuse, changing nothing, and say to start the
  server so it finishes; only when that upgrade can't finish (its database or the vault
  marker names another vault) does `db rebuild` take it over, moving the intent into its
  `damaged-<time>/` folder. See the runbook's "Database lost, or the vault marker doesn't
  match".
- `postelmd intents list` and `postelmd intents resolve <op-id>`, offline commands for the
  operations a crash interrupted (intents, data format 2). `list` shows each one's op ID,
  kind, state, time and its folder of copies in `.postelmd/recovery/`. `resolve` ends a
  flagged save, create, move, delete or restore from the trash (one that found another program changing the note or
  folder meanwhile) once you have kept what you want from the copies. It runs the vault check a
  start runs first. It removes the temp file only after a copy of it is in
  `recovery/<op-id>/`, and keeps the copies. It writes `intent.resolving` and
  `intent.resolved` audit records, and lets the scan track the paths again; after a move,
  each file at the destination keeps its own file ID only if it is the same file (ADR-0046);
  a delete counts as done only if the deleted item is in the trash, and is then listed there
  with 7 days before the purge counted from the resolve (ADR-0047); a restore counts as done
  if the item is at its destination (its notes get new IDs), as not done if it is still in
  the trash (listed and restorable again), and if it is in neither, its trash record is
  removed and the scan finds it wherever it went (ADR-0048).
  It refuses an open intent, which the next start finishes. See the
  runbook's "Flagged intents: list and resolve".
- Saves are crash-safe under a durable intent (data format 2, ADR-0033). A save, and a
  restore from history, records what it is about to write in `app.db` before it touches the
  note, and records the result when the note is durable. After a crash or power loss at any
  step, the next start finishes or undoes it, so the note is either as it was or as saved,
  and its file ID's generation describes it. A note changed outside PostelMD is recorded as
  that change first (generation + 1), and a change made while the save writes answers `412`
  with the note as it is. A file the startup scan hasn't seen gets its ID when it is saved,
  as when it is read; one held for a rename match answers `503` with `Retry-After`. A save
  that fails and can't end its intent (a failed `fsync` after it replaced the note, a
  database error) leaves it for the next start, and until then every save of that note answers `503` (the
  runbook's "A note answers 503 until a restart"); so does a note a flagged intent names.
- New notes are crash-safe under a durable intent too (data format 2, ADR-0033). A create
  records the new note's path and hash in `app.db` before it writes, and gives the note its
  file ID (generation 1) in the same transaction that ends the intent, instead of waiting for
  the scan. After a crash or power loss at any step, the next start finishes it (the note is
  there with its ID) or undoes it (no note), and a note another program created at that path
  meanwhile is left as it is, with PostelMD's content kept in `.postelmd/recovery/` when the
  two differ. A create still answers `409` if anything is at the path, unless an unfinished
  or flagged intent names it: then it answers `503`. A create that fails after it wrote the
  note leaves the note to the next start: until then creating or saving it answers `503`.
- Moves and renames of notes and folders are crash-safe under a durable intent too (data
  format 2, ADR-0033). A move records its source, its destination and the file ID of every
  note it moves in `app.db` before it renames, and gives each note its new path in the same
  transaction that ends the intent, with its ID kept and its generation + 1, instead of
  waiting for the scan to match it. After a crash or power loss at any step, the next start
  finishes it or undoes it, so every note is where its ID says. A file deleted outside
  PostelMD at the destination no longer passes its ID to the moved note. A move answers as
  before (`409` onto anything, `404`, `400` into itself), except `503` when an unfinished or
  flagged intent names a path under its source or destination; and while a move's intent is
  unfinished, saving or creating a note under either answers `503` too.
- Deleting a note or folder is crash-safe under a durable intent too (data format 2,
  ADR-0033). A delete records the item and the file ID of every note in it, with a trash
  record, in `app.db` before it moves the item into the trash, and ends the notes' IDs in the
  same transaction that ends the intent. After a crash or power loss at any step, the next
  start finishes it (the item is in the trash and listed) or undoes it (the item is where it
  was, with its IDs). The trash list now reads those records, newest first, with the time
  each item will be removed by the purge (`removesAt`, not shown in the web app yet): an
  item moved into or out of the trash by hand no longer shows,
  and one still being deleted can't be restored (`409`). A delete answers `503` when an
  unfinished or flagged intent names a path under the item, or, once, when a folder with its
  trash stamp appeared in the trash meanwhile (retry it).
- Restoring a note or folder from the trash is crash-safe under a durable intent too (data
  format 2, ADR-0033, ADR-0048). A restore records the item and its destination in `app.db`
  before it moves the item out of the trash, and gives every note in it a new file ID, and
  removes its trash record, in the same transaction that ends the intent. After a crash or
  power loss at any step, the next start finishes it (the item is at its destination and no
  longer listed) or undoes it (the item is in the trash and listed). A restore takes only the
  item its trash record names: another file put in its trash folder by hand, or a symlink, is
  never restored or listed. A restore of an item being deleted, restored or purged answers
  `409` with the code `trash-busy`, which the name clash's `409` doesn't have; a destination
  an unfinished or flagged intent holds answers `503`.
- The trash can be emptied through the API (data format 2, ADR-0049, the backend of #200):
  `DELETE /api/v1/trash/{id}` removes one item for good (`204` once it is gone, `410` if it
  isn't in the trash, `409` `trash-busy` while it is being deleted, restored or purged), and
  `DELETE /api/v1/trash` removes every item (`200` with how many this call removed, and how
  many were busy: taken first by a restore, which keeps them, or by the purge job, which
  removes them all the same). Each item removed has at least one audit event
  (`trash.purged`), and emptying the whole trash adds `trash.emptied` when it finishes, all
  named by trash ID, never by a path or a name.
- "Delete forever" and "Empty trash" in the web app's Trash (data format 2, ADR-0049, #200).
  Each asks first, inside the dialog, says it can't be undone (Empty trash says how many
  items go), and starts on Cancel; Escape or Cancel gives the focus back to the button. Each
  item says when it is removed for good ("removed for good in 6 days"). After a failure the
  list is read again; an item another tab was moving stays, and the dialog says how many
  there were. When an item leaves the list, the focus moves to the next item's Restore
  button, or to Close when the trash is empty.

### Changed
- Deleted items now leave the trash on their own (data format 2, ADR-0033, ADR-0049): an
  hourly job, which also runs once the server is ready, removes each item within the hour after
  the `removesAt` the trash list shows, 7 days after its delete. Items deleted under v0.1 get
  7 days from the upgrade to v0.2, not from their delete. A removal is crash-safe: its trash
  record is marked before the first file goes, and after a crash or power loss the next start,
  or the job's next round, finishes it; an item is never left in the trash without its record.
  The same job removes empty trash folders a crash left, and copies in
  `.postelmd/recovery/` older than 7 days, except those of an intent still flagged;
  `postelmd intents resolve` now keeps an intent's copies 7 days from the resolve. A folder
  in the trash that may hold other files besides the item is never removed whole: it is left,
  with a warning, for you to remove by hand.
- `/healthz` and `/readyz` answer `200` instead of `204`. The server answers `/healthz` as
  soon as it holds the data directory, and `/readyz` and
  every other page with 503 and `Retry-After` until it has finished starting.
- A relative data directory (`--data`, `POSTELMD_DATA_DIR`) is resolved once, at start, to
  an absolute path. An empty `--data` is refused, and every configuration error (an empty
  `--data`, a setting that isn't a boolean, an unreadable `config.yaml`) now says what is
  wrong instead of exiting silently.
- **Breaking:** this version writes **data format 2**: every file in the vault gets a file
  ID, kept across renames, moves and edits made outside PostelMD, in `.postelmd/app.db`.
  0.1 can't open format-2 data: it refuses with `this data was written by a newer PostelMD
  (format 2)`. What changes for an operator:
  - **Back up first**, with the server stopped, and note the digest of the image you run:
    [Upgrading to data format 2](docs/operations/upgrading-to-format-2.md) has the steps.
  - **The first start runs the first upgrade**: it copies `.postelmd`'s files into
    `.postelmd/pre-format-2/`, gives every file an ID (one log record, `first upgrade`,
    with the count and the time it took), writes the vault UUID into the vault marker
    (`.postelmd-tmp/.created-by-postelmd`) and writes `2` into `.postelmd/format`. A crash
    or stop part way is finished by the next start (`.postelmd/upgrade.intent`). Each later
    start checks that the mounted vault is the one the database describes, and scans it for
    changes made outside PostelMD before it is ready.
  - Opening a note whose bytes match a note just removed outside PostelMD can wait up to
    10 s while the server decides whether it was moved (it answers 503 with `Retry-After`);
    the web app waits, up to 20 s, instead of showing "the server is busy".
  - **A start refuses, changing nothing,** when the vault marker names another vault or the
    database is lost or damaged; each refusal names its fix (`db rebuild` or `vault claim`).
  - **Offline commands run as the data's owner**: `db rebuild`, `vault claim`,
    `reset-password`, `db rollback` refuse another user's `.postelmd`. In Docker, run them
    in a container of the same image, with the server's volumes and `--user`.
  - **Going back to 0.1** is the runbook's [Rollback to 0.1](docs/operations/upgrading-to-format-2.md#rollback-to-01),
    not an image swap: it moves the database aside, empties the vault marker and writes
    format 1. Notes, the trash, the git history and the credentials are kept; the file IDs
    are not. CI runs those steps, as written, on every change (`make image-smoke-upgrade`).
  - A damaged database is fixed with `postelmd db rebuild`, which the refusal names; moving
    the files aside by hand would lose the file IDs.
- The first start of this version adds the file-identity tables to `.postelmd/app.db`
  (database version 2), empty until file IDs arrive with data format 2. It copies the
  database to `.postelmd/pre-migrate-1-2.db` first. An earlier `:main` build refuses the
  migrated database: to roll back to one, move the files the runbook's "Upgrade and
  rollback" section lists. Rolling back to 0.1.0-rc.1 is still the image swap. No release,
  release candidates included, ships this before `postelmd db rollback` (#174);
  `verify-release-tag.sh` refuses such a tag.
- `postelmd db rollback`: after an upgrade whose database migration didn't finish, it puts
  back the copy the migration took first, so the previous version starts again. Run it with
  the new image while no server runs. It refuses, changing nothing, once the new version has
  started after a finished migration, and it never deletes the database it replaces: that
  and the copy move into `.postelmd/rollback-<time>/`. A start refuses while a rollback is
  unfinished; running the command again finishes it. The runbook's "Upgrade and rollback"
  section has the steps.
- A stop (`docker stop`, Ctrl-C) while the server is still starting exits cleanly, with code
  0, instead of reporting an error.
- **Breaking:** `POSTELMD_ALLOW_NETWORK_FS` no longer covers `/data/.postelmd`: a server
  whose state folder is on NFS, SMB or another filesystem only that setting accepts refuses
  to start, because SQLite can't run there safely, and once the database exists
  `reset-password` refuses too. With the server stopped, copy `.postelmd` to a local folder
  or volume owned by the server's user and mount it at `/data/.postelmd` (the runbook's
  "State folder on a network filesystem" has the steps); the setting still applies to the
  notes folder.
- A note name with a dot in it, like `nginx.conf` or `v1.2`, now makes a note
  (`nginx.conf.md`): only a trailing `.md` counts as the extension, for New note and for
  Rename or move. A note's own name can't start with a dot (New note, Rename or move and
  Restore say so in their form); its folder can, as in `.github/pr-checklist`.
- The editor no longer completes or closes HTML tags as you type them, and Enter keeps the
  line's own indent, so a `<details>` body isn't indented into a code block.
- The conflict banner shows a line diff between your text and the other version, and says
  what "Keep my version" and "Use the other version" each do.
- The file tree shows the open note however it was opened (Ctrl+P, a link, "Save it as a new
  note"): its folders expand, it is marked as current and scrolled into view.
- Setup shows the password rule (at least 12 characters) under the field, and says how many
  files from the notes folder became the first commit.
- Save errors read as plain sentences, e.g. "Not saved: can't reach the server. Retrying;
  your edits are kept in this browser.", never a raw browser error.
- A commit takes exactly the changes the dialog listed. If anything changed after the dialog
  listed it, nothing is committed and the dialog lists and checks the changes again.
- The commit API now requires the listed `changes`; a tab left open across an upgrade gets
  422 and must be reloaded.
- After setup, the notice of the files imported into the first commit asks you to check them
  for secrets before you push the repository anywhere.

### Fixed
- In the Trash, a restore that failed because the item had left the trash meanwhile closed
  its form and dropped the focus to the page; it now goes to the next item, or Close, and
  the alert says the item is no longer in the trash instead of suggesting a retry (#216).
- Clicking a file PostelMD can't open (binary, not UTF-8, over 5 MiB, mixed line endings,
  or a failed read) no longer closes the note you have open. The note stays open with its
  cursor and edits, keeps saving, and a message says why the other file didn't open.
- The editor's cursor is visible in dark mode.
- Saving a file keeps its CRLF line endings and its UTF-8 byte order mark; saves used to
  turn CRLF into LF and drop the byte order mark. A file that mixes CRLF and LF line
  endings, or has a lone CR, is no longer converted silently: opening it offers "Convert
  line endings and open", which makes them LF and saves that as your edit. Diffs that
  differ only in line endings or a byte order mark now say so.
- A save retried after its response was lost (a dropped connection, a timeout) no longer
  shows a conflict between two identical texts: if the note already holds what was sent,
  the retry succeeds.
- Saving a note keeps its file permissions; every save used to make it readable by its
  owner only (`0600`), and took the executable bit off scripts.
- Clones and submodules inside the notes folder are left out of commits and the initial
  import, and listed as such, instead of having their files committed as notes. Commits no
  longer fail with a "file/directory conflict" when the repository already records one.
- Adopting a notes folder that already has a `.postelmd-tmp` or `.postelmd-trash` folder of
  its own now stops at the first start and says how to fix it, instead of deleting the
  files in `.postelmd-tmp`. PostelMD marks the folders it makes with
  `.postelmd-tmp/.created-by-postelmd`. **If you ran a `:main` build** and have deleted
  notes in the trash, the first start of this version stops once: run
  `mkdir -p .postelmd-tmp && touch .postelmd-tmp/.created-by-postelmd` in your notes folder,
  then start again. Don't rename the trash.
- PostelMD now records its data format in `/data/.postelmd/format`, so a future release
  that changes the format can't be rolled back onto data an older build doesn't understand:
  the older build refuses to start and says which version to run.
- The runbook's restore from a backup restarted the old container after moving its data
  folder aside. On Docker Desktop that container kept serving the moved folder, so new saves
  landed in the copy the runbook then said to delete. The restore now recreates the container,
  checks that a note made after the backup is gone, and deletes the old folder only after
  that check. Backups now restart the server even when the copy fails.
- The runbook's restore never moves, marks or deletes the folder the server uses: it
  extracts the backup into a new folder, can check it on a second port, and points the
  container at it, so a failed or interrupted extraction leaves the server running and a
  rollback is one `docker run` on the untouched previous folder, with the image ID that
  served it. Every switch is recorded in `~/postelmd-restores.log`; the rollback reads it,
  and refuses when the server doesn't serve the folder it names, or when the last restore
  finished and only the container is gone. Previous folders are kept, with a checklist for
  deleting one by hand. One block per step covers both setups. The runbook takes the data
  folder, the `-p` address and the image from the running container (`docker inspect`), so
  its commands work in a new terminal and after a restore. Backups get a timestamped name,
  are read back, and print their size. Every log export is timestamped, and the runbook's commands have no trailing
  comments, which zsh would take as arguments.
- A note closed while its edits couldn't be saved, then opened again in the same tab, now
  offers those edits as a draft to restore or compare, as it does after a reload. Typing in
  the reopened note no longer writes over them, and "Unsaved drafts" lists them at once.
  Restoring a draft made before the note's last save shows the conflict view, so you choose
  between the two instead of losing the newer text.
- A diagram whose renderer can't load now shows an error after 15 seconds instead of waiting
  forever, and editing a diagram no longer keeps every earlier version of it in memory.
- Opening two notes in quick succession always shows the one opened last, even when the
  first one takes longer to load.
- New note, New folder, Rename or move and the second setup step put the focus in their
  field, so typing a name and pressing Enter works. Cancelling gives the focus back to the
  button; after Delete it goes to the note's folder, and after a restore to the editor.
- Moving a note into a folder that doesn't exist says so ("Create it first with New folder")
  and keeps what was typed, instead of "not found" and a reset field.
- Error messages in setup, login and the commit dialog are red again, not grey.
- Accessibility: the login and setup pages have a main landmark, diffs can be scrolled from
  the keyboard, and text areas, selects and expandable summaries show a focus ring.
- An idle server no longer keeps about 65 MB after a login: the memory the password hash
  (argon2id) needs is handed back at once, so idle memory stays near 15 MB, well under the
  80 MB budget.
- Commits, and the initial import at setup, now skip the files your `.gitignore` files and
  `.git/info/exclude` ignore (such as `.env` or `node_modules/`), as `git add -A` does;
  files already in the history stay tracked. An existing repository you adopt also gets
  PostelMD's trash folder added to `.git/info/exclude`, so your own `git add -A` no longer
  commits deleted notes. Patterns are matched exactly as git matches them, including
  `!` re-includes, `**`, character classes and `core.ignorecase`. If
  `.git/info/exclude` is a symlink, commits stop with a message asking you to replace it
  with a regular file, rather than skip the patterns it holds.
- Reopening a note that was closed while it was saving no longer offers an unsaved draft that
  is the same as, or older than, what was saved.
- Deleting a note or folder whose name is close to the 255-byte limit works instead of
  failing with an internal error. Deleted items now go into a folder named after the time of
  the delete, keeping their full name, so they can be found and restored under it. A new,
  renamed or moved note or folder whose name is over 255 bytes is refused with a plain
  message instead of an internal error.
- The notice after setup counts exactly the files the first commit holds, and says how many
  files over 50 MB were left out of git instead of implying the whole folder was imported.
- Logging out no longer loses edits that couldn't be saved. It now stops and asks: stay, or
  log out and keep the edits in this browser as a draft, offered when you open the note
  again. That choice is offered only when the browser can keep the draft after you log out.
  While the last save runs, the button says "Saving before you log out…". Logging out also
  closes the open note and reloads the page, so nothing can later save the text the note was
  loaded with over your edits, and the file tree doesn't stay in memory. If the server can't
  be reached, the app says "Couldn't log out" and you can try again.
- A save that gets no answer within 15 seconds no longer leaves the note saying "Saving…"
  forever: the status says "Saving is taking too long; retrying", and the save is retried
  until it lands. If the stuck save had in fact reached the server, the retry no longer shows
  a conflict with your own text.
- When the browser refuses to keep a local copy of your edits (storage full, some private
  modes), the editor now says so instead of acting as if the copy existed, and tries again on
  your next edit. The save status says "your edits are kept in this browser" only when they
  are.
- A new note opens with the cursor after its title, so typing no longer goes in front of the
  `# title` line; notes opened from the tree still start at the top.
- A New note that fails (the name is taken) keeps its form open, with the template and the
  values typed, and puts the focus back on the name.
- The finder keeps the highlighted note in sight when the arrow keys move it through a long
  list.
- The preview renders raw HTML that spans Markdown blocks correctly: a `<details>` keeps the
  Markdown inside it collapsible and stays open while you edit inside it, and an unclosed
  `<div>` or a stray `</div>` no longer makes paragraphs show twice or vanish after an edit.
- A note that failed to open could keep saving in the background and, in rare cases, write
  another note's text into its file.
- Opening another note while a move, delete or history restore was in progress could reopen
  the old note over it.
- Opening a file over 64 MiB now says it's too large to open, instead of a server error
  (the API answers 413, and the server no longer logs it as an error).
- Saving a file that something outside PostelMD grew past 64 MiB while it was open no longer
  fails with a server error retried forever: the editor shows that the file changed into
  something PostelMD can't open, keeps your text, and offers to save it as a new file. The
  API answers 412 without an ETag and with the code `too-large-to-read` (ADR-0029).
- The write log records a save whose browser went away as status 499, no longer as a
  successful 200.
- `postelmd reset-password` now writes a `password.reset` audit record. Two vault warnings
  no longer log an error's text, which could quote a path.
- Restoring an item from the trash while it is being moved into or out of the trash (by the
  purge, or an unfinished restore or delete) now says so, instead of saying that the name is
  taken and asking for another one (#212).

### Security
- At startup the server now removes every git transport except `https`, which goes through
  its outbound-request policy, before it opens the vault. PostelMD doesn't fetch or push yet;
  this keeps a git remote from ever reaching a local path, `file://` or a private address
  once it does (#143).
- Names that Windows or macOS treat as `.git` (`.git ` with a trailing space or dot,
  `git~1`, or `.git` with invisible Unicode characters) are refused like `.git` itself, so
  a vault can't hold a path that git refuses to push or clone. Such names already on disk are
  hidden and never committed, and notes committed under such a name on the host no longer
  break the commit dialog. On a case-insensitive filesystem, a folder holding `.GIT` is now
  left out of commits as a nested repository, as git does, and history enabled there
  records that the filesystem ignores case (#119).
- Built with Go 1.27.4, which fixes an HTTP/1 server crash in the standard library
  (GO-2026-6859).
- PostelMD answers only to `localhost`, IP addresses and the host names in the new
  `allowed_hosts` setting (`POSTELMD_ALLOWED_HOSTS`); any other name gets
  `421 Misdirected Request`, which stops DNS-rebinding attacks from a web page. **If you reach
  PostelMD by a host name, add it to `allowed_hosts`.**
- Responses carry `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy`
  (`same-origin`).
- The setup page checks the token before hashing the password, and parallel wrong
  passwords from one address can no longer get past the login backoff: neither can be
  used to keep the server busy hashing and slow down your own login.
- Two password changes racing each other (for example someone with a stolen session and
  the old password, and you) can no longer overwrite each other: the second to save is
  refused.
- The wrong password that starts the login wait now says how long to wait, instead of a
  plain "Wrong password." the next attempt would contradict.
- The secret warning no longer freezes the tab on a crafted note: its patterns used to take
  seconds on some 200 KB inputs, and now take milliseconds.
- A diagram's SVG is sanitized in the app before it becomes an image, in case the sandboxed
  renderer is ever compromised.
- The startup message prints the setup page's full address (for example
  `http://localhost:8080/setup`), with the token kept out of the URL.
- An unexpected error in the notes or login API, or in the first import at setup, is logged
  without the error's text, which could name one of your notes: the log keeps the failed
  operation and the system error (for example `open`, `EIO`), as the trash API does.
- "Log out everywhere" and a password change now log out every session even when the
  server can't save the change (for example on a full disk), instead of leaving a stolen
  session valid. The server saves the change on its own once space is freed. Until then
  the request fails and says that a restart would undo the change (and, for a password
  change, bring the old password back), so free space and repeat it (#187).
