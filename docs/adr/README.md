# Architecture Decision Records

Format: a lightweight [MADR](https://adr.github.io/madr/). Copy `0000-template.md`, take the
next number, and open a PR. Statuses: `Proposed` → `Accepted` → (`Deprecated` |
`Superseded by ADR-XXXX`).

**Editing rules**
- **Proposed** ADRs may be edited freely.
- An ADR becomes **Accepted** when the first code that depends on it is merged, and the
  maintainer flips the status in that PR.
- An **Accepted** ADR's *Decision* section is immutable; change the decision by superseding it
  with a new ADR.
- Accepted ADRs may still receive **append-only** entries in a dated `## Clarifications`
  section: dependency rationale (see CLAUDE.md rule 5), links and typo fixes. A clarification
  must never change the decision.

ADR-0012 (license) and ADR-0013 (name) are **Accepted**: the first commit depends on them.
All others are **Proposed** until the code that depends on them is merged.

**MVP:** ADR-0020 defines v0.1 as a subset of this design. Each ADR it narrows has a
"MVP scope" note under its status line.

**ADRs that ADR-0020 narrows stay Proposed** (0003, 0005, 0006, 0014, 0016, …) although
the MVP's code depends on part of them, until the milestone that implements them fully
flips them to Accepted; ADR-0020, which is Accepted, records the subset v0.1 implements, and
each one's "MVP scope" note says which part that is
([#107](https://github.com/joaoheytor/PostelMD/issues/107)). For example, ADR-0003's
conditional saves, per-edit `esid` and drafts are in use, and the v0.2 slice that brings the
ID + generation ETag flips it.

| ADR | Title | Status |
|---|---|---|
| [0001](0001-backend-language.md) | Go backend, TypeScript + CodeMirror 6 frontend | Proposed |
| [0002](0002-storage-files-as-source-of-truth.md) | Files are the source of truth; SQLite for derived data and identity | Proposed |
| [0003](0003-save-protocol.md) | Save protocol: identity, conditional writes, atomic rename | Proposed |
| [0004](0004-change-propagation.md) | Change propagation: watcher + reconciler + SSE | Proposed |
| [0005](0005-auth-providers.md) | Pluggable auth providers, local accounts by default | Proposed |
| [0006](0006-authorization-and-confinement.md) | Vaults, memberships, confinement and reserved paths | Proposed |
| [0007](0007-markdown-and-rendering.md) | Markdown dialect and client-side rendering | Accepted (Mermaid: see 0021) |
| [0008](0008-plugin-architecture.md) | Plugin architecture: two trust tiers, per-plugin isolation, versioned API | Proposed |
| [0009](0009-zero-infra-distribution.md) | Zero-infra contract: one image, one volume, secure first run | Accepted |
| [0010](0010-git-vaults-and-secret-detection.md) | Git-backed vaults and secret detection in core | Proposed |
| [0011](0011-no-executable-blocks.md) | No server-side execution of note content | Proposed |
| [0012](0012-license-apache-2.md) | License: Apache-2.0 with DCO | Accepted |
| [0013](0013-project-name.md) | Project name: PostelMD | Accepted |
| [0014](0014-kubernetes-topology.md) | Single writer: Kubernetes topology and instance lock | Proposed |
| [0015](0015-supply-chain-and-ci.md) | Supply chain, dependencies and CI | Accepted (the `db rollback` command's steps: see 0035) |
| [0016](0016-git-repository-state-and-recovery.md) | Git repository state model and recovery | Proposed |
| [0017](0017-backup-and-restore.md) | Backup and restore consistency | Proposed |
| [0018](0018-account-and-session-lifecycle.md) | Account, session and permission lifecycle | Proposed |
| [0019](0019-ui-shell-framework.md) | UI shell framework: Lit, light DOM, editor in a shadow root | Accepted |
| [0020](0020-mvp-scope.md) | MVP scope: one user, one vault, no database | Accepted (trash: see 0022; draft keys: see 0023; nested repositories: see 0026; save mismatch and temp sweep: see 0027; `412` over a file too large to read: see 0029; a credential change that can't be saved: see 0038; no intents: see 0033) |
| [0021](0021-mermaid-in-a-sandboxed-frame.md) | Mermaid renders in a sandboxed frame, shown as images | Accepted |
| [0022](0022-mvp-trash-layout.md) | The MVP trash keeps each item's name in a folder of its own | Accepted (no intent: see 0033) |
| [0023](0023-a-draft-key-per-note-session.md) | A draft key per note session | Accepted |
| [0024](0024-restore-from-the-trash.md) | Restore from the trash | Accepted (no intent, and the listing's source: see 0033; the old layout only for an imported record: see 0048) |
| [0025](0025-data-format-version.md) | A data format number in /data | Accepted |
| [0026](0026-nested-repositories-in-the-vault.md) | Nested repositories in the vault are left out of commits | Accepted (`.git` match: see 0028) |
| [0027](0027-landed-retries-and-the-adoption-marker.md) | Landed retries and the adoption marker | Accepted (`412` over a file too large to read: see 0029; the marker's content: see 0031; the sweep: see 0033) |
| [0028](0028-dot-git-when-git-folds-case.md) | A nested repository's .git in any letter case when git folds case | Accepted |
| [0029](0029-a-save-over-a-file-too-large-to-read.md) | A save over a file too large to read | Accepted |
| [0030](0030-v02-storage-sqlite.md) | v0.2 storage: SQLite in /data, its driver, migrations and data format 2 | Accepted (damaged database at format 1, follow-up 2's parts: see 0034; the fix for a marker that is a symlink, folder or special file: see 0031; `db rebuild`'s step 2 file list and step 3's "left in place": see 0040; the first upgrade's crash rows and step 1's kept copy: see 0041; the rollback's step 1 file list and step 4's write: see 0043) |
| [0031](0031-v02-file-identity.md) | v0.2 file identity: IDs, generations, renames and tombstones | Accepted |
| [0032](0032-v02-etag-and-api.md) | v0.2 ETag and API: ID + generation + hash, and saves by file ID | Proposed |
| [0033](0033-v02-intents.md) | v0.2 intents: saves, creates and structural operations | Accepted (what a flagged move copies: see 0046; what a flagged delete copies, its roll forward's flag, the trash list's gone entries, and the purge clock of a resolved delete: see 0047; what a flagged restore copies, its roll forward's flag, and the restore's entry: see 0048; emptying the trash by hand, and the recovery copies' expiry: see 0049; the create's steps, and its drop rows with something at the destination: see 0050) |
| [0034](0034-app-db-before-format-2.md) | app.db in serve before data format 2 | Accepted |
| [0035](0035-db-rollback.md) | `postelmd db rollback` and retiring `migrate.intent` | Accepted |
| [0036](0036-the-startup-scan.md) | The startup scan: one transaction per pass, re-checked under the vault mutex | Accepted (a read's full pass after a failed one: see 0037) |
| [0037](0037-the-read-only-state.md) | The read-only state after a database write fault, and a full pass that keeps failing | Accepted |
| [0038](0038-a-credential-change-that-cant-be-saved.md) | A credential change that can't be saved | Accepted (retry rate: see 0039) |
| [0039](0039-a-held-credential-is-retried-at-most-every-five-seconds.md) | A held credential is retried at most every five seconds | Accepted |
| [0040](0040-db-rebuild-and-vault-claim.md) | `db rebuild`, `vault claim` and the identity check: their mechanics | Accepted (step 2's file list, with an upgrade it takes over: see 0041) |
| [0041](0041-the-first-upgrades-intent.md) | The first upgrade's intent and its mechanics | Accepted |
| [0042](0042-the-format-table-at-start.md) | The format table at start, and offline commands run as the state's owner | Accepted |
| [0043](0043-the-rollback-to-v01s-files.md) | The rollback to v0.1: the files it moves and how it writes the format | Accepted |
| [0044](0044-resolving-a-flagged-intent-offline.md) | Resolving a flagged intent offline | Accepted (a create resolved too: see 0045) |
| [0045](0045-resolving-a-flagged-create.md) | Resolving a flagged create | Accepted (a move resolved too: see 0046) |
| [0046](0046-resolving-a-flagged-move.md) | Resolving a flagged move | Accepted (a delete resolved too: see 0047) |
| [0047](0047-resolving-a-flagged-delete.md) | Resolving a flagged delete, what it copies, and the trash list's gone entries | Accepted (a restore resolved too, and a symlink entry gone: see 0048) |
| [0048](0048-resolving-a-flagged-restore.md) | Resolving a flagged restore, and which trash entry a restore takes | Accepted |
| [0049](0049-purging-the-trash.md) | Purging the trash: the job, the API and the recovery copies' expiry | Accepted |
| [0050](0050-a-dropped-create-vacates-a-stale-row.md) | A create checks its destination first, and its drop vacates a stale row there | Accepted |
