# PostelMD: Threat Model (STRIDE)

- **Status:** Draft v0.2 (revised after design review). Update this file whenever a trust
  boundary changes.
- **Last updated:** 2026-11-12

**MVP (v0.1, [ADR-0020](adr/0020-mvp-scope.md)):** one user and no remote, so the
multi-user rows (horizontal and vertical escalation, roles, invites, membership changes),
the remote and push rows, and the plugin rows don't apply yet. Rows whose mitigation the MVP
builds only in part say so with an **MVP** note; a row marked **not in the MVP (v0.x)**
describes something that arrives in that version (R2: the threat is open until then; I12:
the endpoint doesn't exist yet). In particular:
- **the ETag is a hash of the content** (ADR-0020), not ADR-0003's ID + generation + hash,
  and there are no file IDs or tombstones, so T3 and T4 are covered only in part: a note
  deleted and recreated with exactly the bytes an old edit was based on matches that edit's
  `If-Match` (an undetected ABA), as does a note edited in place from A to B and back to A.
  Accepted: the edit was based on exactly those bytes, so no update is lost;
- **the audit log is stdout only** (ADR-0020): no audit database, retention, file sink or
  hash chain (R1, R2).

The MVP adds:
- **a stolen session cookie** is valid until it expires (7 days) or the password changes;
  one session can't be revoked server-side. Mitigations: `HttpOnly`, `SameSite=Lax`,
  `Secure` on TLS, "log out everywhere" bumps the epoch, and a password change needs the
  current password, so a stolen cookie can't lock the owner out. When `auth.json` can't be
  saved, both still take effect in memory (ADR-0038, #187): the epoch jumps by a random
  32-bit amount so a later bump never reuses it, and logins and session checks retry the
  save, at most once every five seconds (ADR-0039). Until a save succeeds, a restart
  undoes the change: the old sessions and the old password are back. The request, a
  warning in the log and the audit record (`saved=false`) say so, and the user must log in (with the old password, after a restart) and repeat it;
- **`auth.json` and `secret.key`** in `/data/.postelmd/` (`0600`, reserved paths) are the
  whole credential: anyone who can read the volume can forge sessions, as with the key ring
  in the full design;
- **secrets in commits (I3, T9) are warned about, not blocked.** The commit gate's server
  scan is v0.2. Until then the web app's commit dialog scans, in the browser, exactly the
  bytes it lists, and the server commits only that list (revision by revision, under the
  vault mutex, from the same read), so the web app's commit dialog never commits a change
  made after it listed the changes. The server checks that the list matches but can't
  verify that a scan ran. With a finding, or a file the dialog couldn't check, the user
  must choose "Commit anyway". The setup's initial import commits an adopted folder
  unscanned; it stays local (no push), and the notice after setup tells the user to check
  it before pushing.

## Assets
1. Note contents (possibly sensitive operational knowledge)
2. Credentials: user passwords and passkeys, sessions, git remote tokens, the OIDC client
   secret, the key ring
3. Secrets accidentally pasted into notes, including in git history
4. Integrity and attribution of the git history
5. Availability and consistency of the instance (single writer, backups)

## Actors
- **Anonymous network attacker** (LAN, Tailscale peer, or the internet if exposed)
- **Authenticated user** trying to reach other users' vaults (horizontal escalation) or admin
  functions (vertical escalation)
- **Former user or member** whose access was revoked
- **Malicious or compromised plugin**
- **Malicious note content** (shared vault, `git pull` from a remote)
- **External writer** (a well-meaning tool that races with PostelMD)
- **Operator error** (force-deleting a pod, two containers on one volume)
- **Supply-chain attacker** (dependencies, build pipeline, fork PRs)

## Trust boundaries
```
[Browser main window] ──TLS?── [postelmd HTTP] ── [service/authz] ── [store/*: os.Root + reserved paths] ── [/data]
   │                                   │                    │
[per-plugin opaque iframe (+ its workers)]   [egress client] → git remotes (https only; I13), IdP, registry, approved hosts
```

## STRIDE

| # | Threat | Mitigation | ADR |
|---|---|---|---|
| S1 | Forged identity header | Trusted-header auth off by default. When enabled: TCP peer in `TRUSTED_PROXIES` only, header rejected from untrusted peers, NetworkPolicy, explicit identity linking | 0005 |
| S2 | Credential stuffing or brute force | argon2id, per-account backoff and per-IP limits (never a lockout an attacker could trigger), passkeys, invite-only signup. The backoff is checked again once an attempt may hash, so parallel guesses get no more hashes than sequential ones. **MVP:** per-IP backoff only (after 5 failures, 1 s doubling up to 15 min; a success resets it), no account-wide backoff and no other per-IP limit (ADR-0020). Behind Docker Desktop's port proxy every local client reaches the server from the same address: verified on WSL2, where failed logins from a WSL process made the next correct login from Windows answer `429`. So any local process can keep delaying the owner's login: each wait lasts up to 15 minutes, and one failure per wait re-arms it. `docker restart` clears the backoff (it is in memory). The backoff is keyed by the exact client address, so an IPv6 client can rotate through the addresses of its prefix (#142), and it tracks at most 10,000 addresses: while that many addresses are waiting, or finished waiting less than an hour ago, a new address gets no backoff; filling the table takes 6 failed logins from each address. Hashes run one at a time, so such a flood also delays the owner's login | 0005, 0020 |
| S5 | Credential change from a hijacked session | Re-authentication within 5 min for every credential change; removing a credential revokes the other sessions; passkeys reviewed during a reset. A password change saves only over the credential it checked, so a racing change from a hijacked session can't overwrite the owner's | 0018, 0005 |
| S3 | First-run setup hijack | Single-use, expiring token printed to logs only (never in the printed URL); headless `ADMIN_*_FILE` alternative. The token is checked before the password is hashed, so the setup route can't be used to queue hashes | 0009 |
| S6 | DNS rebinding: a site the user visits points its own name at the server and drives the API from the same "origin" | Host allowlist: `localhost`, IP literals and `allowed_hosts` only, else `421`; `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy: same-origin`. Cookies are scoped to the host, not the port: give PostelMD its own host name; TLS proxies wait for v0.2's trusted-proxy setting. While the server starts, the unauthenticated surface is `/healthz` (`200`, empty) and a `503` with `Retry-After` for everything else, behind the same host check and security headers | 0005, 0030 |
| S4 | Account takeover via an OIDC email match | No automatic linking by email; linking requires a fresh login | 0018 |
| T1 | Path traversal or symlink escape | `os.Root` per vault; symlinks not followed; fuzz tests | 0006 |
| T2 | Access to `.git/`, `.postelmd/` or the allow-list through the API, or reserved paths arriving in a pulled commit | `store.IsReserved` on every operation, including watcher, commit-scan, staging and pull; 404; a pull with a reserved path is refused; test matrix | 0006, 0016 |
| T2b | A hook or config planted in a nested repository's `.git` (a clone or submodule in the notes folder) through the API, run when the user next runs git in it on the host | Every `.git` path component is reserved at any depth and in any letter case, as are the names Windows, macOS or Linux casefold treat as `.git` (`.git `, `.git.`, `git~1`, `.git` with the code points HFS+ ignores or the wider default-ignorable set older Linux kernels' casefold ignored), for listing, read, write, move, delete and restore (404), and in any tree PostelMD writes; the commit walk never descends into a nested repository, whose `.git` it matches in any letter case and without ignorable code points when git folds case, and PostelMD sets `core.ignorecase` when it creates a repository on a case-folding filesystem (ADR-0026, ADR-0028); tested over HTTP | 0006, 0026, 0028 |
| T2a | The trash restore used to reach into or out of `.postelmd-trash` (a path, `..`, a symlink), or to put an item in a reserved place | The client names an item only by a trash entry's name, looked up among the trash's direct children; symlinks (including a symlinked trash folder) and entries no delete makes are never listed or restored (410); the destination gets a move's checks (`IsReserved`, no overwrite; 404). **From data format 2** the list and the restore are gated by the trash records too (ADR-0033, ADR-0047): only an item with a `trashed` record is listed or restored; a record being deleted (`moving`) answers 409; a record whose entry has gone, or was renamed inside its stamp folder, is skipped by the list and answers 410 to a restore, which needs the entry the record names (`<stamp>/<recorded name>`) and checks an unfinished intent's hold on the same destination it renames to (503 otherwise). Since restores run under an intent (#212, ADR-0048), a restore takes only the entry its record names, by exact path: a stamp folder an outside writer gave a second entry restores only the recorded one, and the old layout (`<stamp>-<name>`) is read only for a record the upgrade imported, so `<stamp>-1` never stands for an old entry named `1`; an entry that is a symlink or a special file is skipped by the list and answers 410, never followed or renamed; a record being restored or purged answers 409 `trash-busy` | 0024, 0006, 0033, 0047, 0048 |
| T3 | Lost update between PostelMD clients | ID + generation + hash ETag; locks; atomic rename. **MVP:** the ETag is the SHA-256 of the content; a save needs `If-Match` and a create `If-None-Match: *`, a mismatch is `412` with the current note, unless the note already holds exactly the content sent (ADR-0027: `204` with the current revision); over a file past the 64 MiB read limit, the `412` has no note and no `ETag`, and nothing is written (ADR-0029); and the save is one atomic rename under the vault mutex; no file IDs, generations or locks (v0.2) | 0003, 0020 |
| T4 | ABA: an old autosave applied to a recreated file | File IDs + tombstones → 410/412. **MVP:** no file IDs or tombstones (v0.2). A save to a missing note is `404`, and autosave never recreates it; a recreated note with other bytes gets `412`. A note recreated with exactly the bytes of the old edit's base matches the old `If-Match`, and the save applies: undetected, and accepted (preamble) | 0003, 0020 |
| T5 | Overwrite by a race with an external writer | Re-`stat` before rename; detection metric; maintenance mode. The lost bytes are neither detectable nor recoverable (ADR-0003 §1). **Residual, documented.** | 0003 |
| T6 | A move clobbers a destination | No-replace rename; 409 | 0003 |
| T7 | Two writers on one volume (split brain) | Instance `flock`; boot-UUID check; RWOP PVC; fencing runbook; network-filesystem refusal | 0014 |
| T9 | A secret slips in between the scan and the commit (external writer) | Commit gate scans and stages the **same in-memory bytes**; results bound to the blob hash | 0010 |
| T10 | Repository write access acknowledges secrets (imported allow-list) | Allow-list authority lives in the DB; imported changes are inert until an owner approves them | 0010 |
| T11 | A crash mid-merge is discarded as "didn't happen" | Intent evidence covers the index, working tree and merge state; never discard; recovery copies | 0016 |
| T12 | Rollback resurrects revoked access | DB-only rollback only before any mutation; otherwise full restore + access revalidation. **Live since #174:** `postelmd db rollback` runs offline under the instance lock and refuses, changing nothing (with a WAL, SQLite may rewrite its `-shm` index), unless a migration was interrupted (`migrate.intent` from this build), neither `post_migration_started` marker exists (file or committed row), and the snapshot verifies; the database it replaces is moved aside, never deleted, and never replayed into the restored file | 0015, 0035 |
| T8 | Tampered image, chart or binary | cosign with pinned identities; SBOM; digest pinning. Images: the release signature (`release.yaml`) is made at each registry address; build provenance and the SBOM are signed only by the builder (`prerelease.yaml`) and copied verbatim; provenance signed by `release.yaml` fails the documented check, which pins `prerelease.yaml` (operations/verify-images.md). Both exact addresses verify before any tag moves (ci-cd §4) | 0015 |
| T8b | A forged or misplaced release tag starts a release | Tag ruleset (admin only); `scripts/verify-release-tag.sh` before any release job: SemVer name, annotated tag, SSH signature from a key in `.github/allowed_signers` on `main` (revocable), tagged commit on `main` | 0015 |
| T13 | A database corrupted, swapped or edited (volume access, a bad restore, a failing disk, another vault mounted under the same state) misleads identity or recovery, or a copy of it leaks file names and hashes | Every database file and copy is created `0600` (snapshots and backups included) in the reserved state directory; `quick_check` at every start and a refusal, never a silent rebuild, when it fails or `app.db` is missing; defensive mode, `trusted_schema=OFF`, `cell_size_check`; the vault marker's UUID must match the database's, or startup refuses (an absent marker, or an empty one that fails the identity check, too); `pre-format-2*/` keeps `0600` copies of the v0.1 `auth.json` and `secret.key`, which the key-compromise and password-reset runbooks remove; a path read from the database is never trusted: it goes through `os.Root` and `store.IsReserved` like a request path; recovery never acts on one signal (intent, hash and inode), and only accepts temp names directly in `.postelmd-tmp/`; queries are parameterized and the DSN is a constant. The search index is a separate, derived `index.db` that keeps no note text (contentless or external-content FTS5). Anyone who can write the volume can already rewrite the notes and `auth.json`. **Live since #175 (data format 1):** `app.db` and every copy created `0600` with `O_EXCL`/`O_NOFOLLOW` (symlinked `-wal`/`-shm` refused), `quick_check` at every start with a refusal that changes nothing, the defensive pragmas, `ATTACH` denied, parameterized queries, and the boot UUID check (ADR-0014). Not yet: the vault marker's UUID and the refusal when `app.db` is missing start with format 2; at format 1 a missing `app.db` is recreated, holding only the boot UUID (and, from the IDs slice's first part, empty identity tables). The marker's reader is in place for format 2: the marker is outside writers' data, so it is read without following a symlink, only as a regular file of at most 256 bytes holding exactly ADR-0031's three lines (a lower-case UUID, a format number), and anything else is refused, never guessed at. Writing a marker where none exists adopts the folder as ADR-0027 does, refusal included, so marking a folder never makes the next start's sweep delete files a user keeps in `.postelmd-tmp/` (or take a `.postelmd-trash/` that isn't PostelMD's); a marker that is a symlink (dangling or not), a folder or a special file is refused and left as it is, never replaced. The startup scan (ADR-0036) runs only when the database's "assigned" flag is set and the marker names its vault UUID, so a swapped mount is never scanned (which would tombstone every ID); every path it reads from the database is stat'ed through `os.Root` and `store.IsReserved`; a walk that fails changes nothing, and its log records carry counts, never paths. A read of a path with no row runs a single-path pass (ADR-0036) only after the session check and the path's confinement (`os.Root`, `store.IsReserved`, a regular file only), never for a file over the read size limit, and once per path however many reads arrive together. The offline `intents resolve` runs the same vault check before any vault I/O, so a wrong mount never loses a flagged intent's temp, and `intents list` prints an op ID that fails its format check as `<invalid op ID>`, never raw (ADR-0044). A delete's op ID, read from the database, is checked against the trash's stamp layout (`checkStamp`) before it names any path, so it never reaches outside `.postelmd-trash/<stamp>/`; resolving a delete changes nothing on disk but a sync of the stamp folder and the item's old folder, and a flagged delete's copies go only under `recovery/<op-id>/`, whose name is checked to be a plain name first (ADR-0047). A restore's entry, read from the database, names a path only if it is the one its trash op ID gives (`<op-id>/<plain name>`, or `<op-id>` itself in the old layout), and its destination only if it passes `store.IsReserved`; anything else is flagged by recovery and refused by resolve, never a path built from it; resolving a restore changes nothing on disk but a sync of the destination's folder and the stamp folder, and its copies go only under `recovery/<op-id>/` (ADR-0048) | 0030, 0031, 0033, 0034, 0036, 0044, 0047, 0048 |
| R1 | Who changed or deleted a note, or who acknowledged a secret? | Per-author git commits; external changes labelled; append-only audit log (365 days). **MVP:** one user, so every commit carries that user's name and email, including changes made outside PostelMD that the commit dialog listed (not labelled). No audit log of its own: logins, failed and throttled logins, setup, password changes and resets and "log out everywhere" are structured records on stdout, kept only as long as the operator's log collection keeps them. "Commit anyway" over a secret finding isn't recorded | 0016, 0020, arch §9 |
| R2 | Audit records edited or removed after the fact | External sink; the `file:` sink is HMAC-chained with a key that stays in `/data`; chain head also logged to `stdout`; `postelmd audit verify`. **Not in the MVP (v0.3):** no file sink, chain or `audit verify`; stdout records are as tamper-resistant as the log collection that stores them | arch §9, 0020 |
| I1 | Stored XSS through Markdown | markdown-it (restricted HTML) → DOMPurify inside the only Trusted Types policy; CSP `script-src 'self'`, `style-src 'self'` and `require-trusted-types-for 'script'`; a smoke test fails on any CSP violation. Mermaid runs in strict mode in a sandboxed frame (opaque origin; its own CSP, `default-src 'none'`, allows no fetch, XHR or subresource load), and its SVG is sanitized by DOMPurify in the app before it becomes a blob URL shown as an `<img>`. CSP doesn't govern navigation: a hostile diagram can navigate the sandboxed frame (the app then drops it), and diagram sources are posted to that one shared frame, so a hostile diagram can read the later diagram sources sent to it. One frame per diagram is a v0.2 follow-up | 0007, 0019, 0021 |
| I2 | A plugin exfiltrates notes or reads the session | Sandboxed plugins in a per-plugin opaque iframe, with Workers created inside it and a per-plugin CSP; capability RPC; negative tests. The trusted tier is admin-only. | 0008 |
| I3 | A secret reaches git or a remote | Paste warning; synchronous save scan; commit gate; scan of the **whole outgoing range**, including paths and ref names, before push; owner-only acknowledgement; path globs never suppress unapproved fingerprints; HMAC fingerprints never exported | 0010 |
| I12 | `/metrics` reveals operational detail | Token on the main listener (`404` without one) or a separate scrape-only listener. **Not in the MVP (v0.3):** there is no metrics endpoint; nothing serves metrics at `/metrics` or elsewhere | 0009, 0020 |
| I4 | SSRF through server-side fetches or git remotes | Egress client: only globally reachable unicast after `Unmap()` (special-purpose, NAT64 and 6to4 blocks denied), exact-host exceptions per purpose, pinned DNS, re-checked redirects; git remotes `https`/`ssh` only, SSH through the same dialer with pinned host keys. **Not in the MVP (v0.2):** `ssh` remotes; the URL check accepts only `https`, and go-git has no other transport (I13) | arch §11, 0010 |
| I13 | A vault reads another vault, or the host, through its git remote (a local path, `file://`, or an `insteadOf` rewrite in an imported `.git/config`) | The remote URL is a trust boundary: `https://` only, no credentials, query or fragment, checked by two parsers before it is stored and again before every fetch or push (after `insteadOf` rewrites); a stored remote that fails puts the vault in `unsupported`. At startup, before it opens the vault, `serve` leaves go-git only the `https` transport, through the egress client, so a URL that skips the check still can't reach the filesystem or a private address (#40, #143). **MVP:** no fetch or push, so no remote is ever contacted, including one in an adopted repository's `.git/config` | 0016 |
| I14 | The exact version helps pick known exploits | `GET /api/v1/about` needs a session; nothing served before login names the version or commit (pages, health checks, headers). Accepted: the content-hashed asset names and source maps served before login still identify a public build to someone who builds every release (#152) | 0020 |
| I5 | Uploaded SVG or HTML executes | Content sniffing + allow-list; `nosniff`; SVG served as an attachment. **MVP:** no upload (v0.2), but the notes API reads and writes any file in the vault. Only `.md` is served as `text/markdown`; every other file, SVG and HTML included, is `application/octet-stream` with `nosniff`, `Content-Security-Policy: sandbox; default-src 'none'` and `no-store`, so a browser neither renders it as a page of the app's origin nor runs it. No `Content-Disposition` is sent | 0009, 0020 |
| I6 | Logs leak content or secrets | Never log bodies, secret values or tokens; no log endpoint | 0009 |
| I7 | A revoked user keeps receiving events | Per-event authorization; stream closed on revocation; replay re-authorized | 0018 |
| I8 | Drafts left on a shared browser | Namespaced drafts; logout prompt (default: delete); "shared computer" mode. **MVP:** deferred; unsaved drafts stay in the browser's IndexedDB after logout | 0018 |
| I9 | Backup theft | age encryption to an off-instance recipient; plaintext only with an explicit flag | 0017 |
| I10 | Key compromise | Purpose-separated, versioned keys; rotation; compromise runbook | 0005 |
| D1 | Huge files or requests stall the server | Size limits; timeouts; FTS instead of a regex scan. A read of a path with no row hashes it for the rename rules only when it is within the read size limit, and concurrent reads of one path share one pass; a read whose rule-2 hold is due runs a full pass instead, only after the 10 s wait, and concurrent ones share it (ADR-0036); the startup scan hashes outside the vault mutex, so saves don't wait for it | 0003, 0009, 0036 |
| D2 | Watcher event storm | Coalescing; fall back to reconcile; bounded outbox | 0004 |
| D3 | Slow SSE consumers exhaust memory | Per-connection buffer limits → `resync` | arch §5 |
| D4 | Full disk corrupts state | `ENOSPC` → read-only vault, `507`, drafts kept, alert. **MVP:** no read-only mode, `507` or alert. `ENOSPC` fails the operation with a generic `500` (logged as `ENOSPC`, without the path); a save writes a temp file and renames it, so the old note stays whole, and the web app keeps the edit as a draft and retries. **v0.2:** a full disk, I/O error or damage on an `app.db` write puts the vault read-only until a restart: changes get `503`, reads work, `/readyz` says `read-only`, and no transaction is written again. `ENOSPC` on vault files is still the MVP's `500` (no read-only state) until ADR-0033's intents. Login, password change and session revocation stay outside the read-only state on purpose (they write `auth.json`, and an operator must be able to log in); their own failure handling is [#187](https://github.com/joaoheytor/PostelMD/issues/187) | 0003, 0020, 0037 |
| E1 | A viewer writes, or an editor manages members | Service-layer authorization on every request; ≥ 1 owner invariant; table tests | 0006, 0018 |
| E2 | A fork PR runs code on the homelab runners | Public CI on hosted runners only | 0015 |
| E3 | Code execution through runbook blocks | Not supported, by design | 0011 |
| I11 | A sandboxed plugin exfiltrates through iframe self-navigation | Headless plugins (code in a Worker, no document access); a DOM plugin plus data-read needs admin approval with an explicit warning; navigation detection disables the plugin | 0008 |
| E7 | A demoted OIDC admin keeps privileges | `admin_oidc` is authoritative and recomputed; stale-privilege window ≤ the role TTL (1 h) | 0005 |
| E8 | A restore reactivates a suspended account (including an admin), a revoked invite or reset link, or a withdrawn plugin approval | Quarantine trusts no restored identity; an operator-created recovery admin approves accounts individually (admins always individually); pending invites, reset links and setup tokens are purged; plugin safe mode; the recovery identity is disabled afterwards | 0017 |
| E9 | A vault editor changes a CI workflow that runs with the steward's token | Owner-only control files; external changes to them wait for an owner; steward tokens without workflow scope | 0006, 0010 |
| E5 | A plugin spoofs another plugin's identity over RPC | Identity bound to a dedicated MessageChannel port, invalidated on navigation | 0008 |
| E6 | A suspended user's git token keeps being used | Vault-owned credentials with a steward; suspended automatically when the steward loses access | 0010 |
| E4 | A plugin update silently gains capabilities | Approval bound to the capabilities hash; re-approval required | 0008 |

## Residual risks (accepted)
- **Trusted-tier plugins** run with the user's session. Mitigated only by admin approval,
  signatures, capability-bound approval, revocation and safe mode.
- **External-writer race (T5):** narrowed but **possibly undetectable and unrecoverable** for
  uncoordinated writers (POSIX has no mandatory locking). Coordinated writes through
  maintenance mode are safe.
- **Backups with active external writers** can capture torn or stale files. Maintenance mode
  does **not** prevent this, because it stops only PostelMD. Only pausing and draining the
  external writers (manifest `external_writers: paused`) gives a consistent backup (ADR-0017).
- **Plain HTTP on a LAN** (one-container installs) exposes credentials. Mitigated by a
  persistent UI warning, docs and optional self-signed TLS.
- **Single replica.** Short downtime during upgrades is accepted (RTO in ADR-0014).
