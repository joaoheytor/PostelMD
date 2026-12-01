package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/joaoheytor/PostelMD/internal/audit"
	"github.com/joaoheytor/PostelMD/internal/auth"
	"github.com/joaoheytor/PostelMD/internal/errattr"
	pmhttp "github.com/joaoheytor/PostelMD/internal/http"
	"github.com/joaoheytor/PostelMD/internal/store/layout"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// instance is what serve opens behind the listener: the database, the auth state, the
// vault, and the startup scan's read hook (nil until file IDs are assigned) with the
// function that stops its background work.
type instance struct {
	db      appDB
	auth    *auth.Service
	vault   *vault.Vault
	ids     pmhttp.IDs
	stopIDs func()
	api     pmhttp.Vault // the vault the API serves: its saves under intents once IDs are assigned
	// stopPurge stops the trash purge's job, which serve starts once ready (ADR-0033).
	stopPurge func()
}

// buildFormat is the data format this build writes (ADR-0025, ADR-0042). The release gate
// (scripts/verify-release-tag.sh) reads this declaration.
const buildFormat = layout.FormatVersion

// dataStart is what the format check found (ADR-0030's step 2).
type dataStart struct {
	format  int  // the data's format; a missing file is 1 (ADR-0042)
	upgrade bool // the first upgrade runs (format 1) or resumes (its intent is there)
}

// geteuid is os.Geteuid; tests replace it to be another user.
var geteuid = os.Geteuid

// checkOwner is the owner check of every command that changes the state with the server
// stopped (ADR-0042), run before layout.Prepare creates any folder.
func checkOwner(dataDir string) error {
	return layout.CheckOwner(dataDir, geteuid())
}

// openInstance runs the startup steps after the listener (ADR-0030's order, as far as this
// build goes): the data format (ADR-0025), app.db with its check, migrations and this start's
// boot UUID, the auth state, go-git's transports, the format table's vault check, the vault
// (adoption check, rename probe) and its git repository, the first upgrade, intent recovery
// and the temp sweep (ADR-0033), then the startup scan's first pass when the vault has file
// IDs (ADR-0031). Nothing is opened before the format check.
func openInstance(ctx context.Context, paths layout.Paths, boot string, log *slog.Logger) (*instance, error) {
	if err := ctx.Err(); err != nil { // stopped while the listener came up
		return nil, err
	}
	start, err := checkDataFormat(paths.State)
	if err != nil {
		return nil, err
	}
	db, err := openAppDB(ctx, paths.State, boot, start, log)
	if err != nil {
		return nil, err
	}
	in := &instance{db: db}
	if in.auth, err = auth.OpenDir(paths.State, audit.New(log), log); err != nil {
		in.close(log, true)
		return nil, err
	}
	installGitTransports()
	// Before the vault opens: opening adopts the folder, writing a marker the table reads.
	if err := checkVaultAtStart(ctx, db, start, paths, log); err != nil {
		in.close(log, true)
		return nil, err
	}
	if in.vault, err = openVault(paths.Vault, log); err != nil {
		in.close(log, true)
		return nil, err
	}
	// Before the upgrade and the scan, the first writes after the boot UUID (ADR-0030's I/O
	// errors, ADR-0037).
	db.OnWriterFault(goReadOnly(in.vault, log))
	if err := firstUpgrade(ctx, db, in.vault, start, paths, log); err != nil {
		in.close(log, true)
		return nil, err
	}
	// After the upgrade (which ends with no intent open), before the sweep (which must spare
	// the temps recovery judges) and before the scan: the scan leaves an intent's paths alone,
	// so with the intents ended first its first pass decides those paths too (ADR-0033).
	if err := recoverIntents(ctx, db, in.vault, paths.State, log); err != nil {
		in.close(log, true)
		return nil, err
	}
	if in.ids, in.stopIDs, err = startIDs(ctx, db, in.vault, paths.Vault, log); err != nil {
		in.close(log, true)
		return nil, err
	}
	in.api = apiVault(db, in.vault, in.ids, paths.State, log)
	return in, nil
}

// goReadOnly is the database's writer fault hook: it puts v read-only and logs it once, as an
// error record without the failed write's text (the writer logs that, pathless; CLAUDE.md
// rule 15).
func goReadOnly(v *vault.Vault, log *slog.Logger) func() {
	return func() {
		if v.SetReadOnly() {
			log.Error("the database couldn't be written, so the vault is read-only: reads work, changes are refused "+
				"until the server restarts (ADR-0030). Check the disk and the state directory, then restart", "event", "read_only")
		}
	}
}

// close stops the purge's job and the scan's background work, then closes what is open. With checkpoint false
// (a split brain: another process may be writing the same database), the database is left
// as it is, unclosed: closing the last connection would checkpoint the WAL into it.
func (in *instance) close(log *slog.Logger, checkpoint bool) {
	if in.stopPurge != nil {
		in.stopPurge()
	}
	if in.stopIDs != nil {
		in.stopIDs()
	}
	if in.vault != nil {
		_ = in.vault.Close()
	}
	if in.auth != nil {
		_ = in.auth.Close()
	}
	if !checkpoint {
		return
	}
	if err := in.db.Close(); err != nil {
		// The WAL replays at the next open; a failed checkpoint loses nothing.
		log.Warn("the database didn't close cleanly", errattr.Pathless(err))
	}
}
