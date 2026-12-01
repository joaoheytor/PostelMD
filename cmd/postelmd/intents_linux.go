//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/joaoheytor/PostelMD/internal/audit"
	"github.com/joaoheytor/PostelMD/internal/config"
	"github.com/joaoheytor/PostelMD/internal/ids"
	"github.com/joaoheytor/PostelMD/internal/intents"
	"github.com/joaoheytor/PostelMD/internal/store/layout"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// withIntents runs fn on the database, with the server stopped (the instance lock), the
// same way as vault claim: an upgrade under way is refused, and app.db must exist.
func withIntents(cfg config.Config, fn func(ctx context.Context, paths layout.Paths, db *sqlstore.DB) error) error {
	return offline(cfg, func(paths layout.Paths) error {
		ctx := context.Background()
		if err := sqlstore.UpgradeUnderWay(paths.State); err != nil {
			return err
		}
		db, err := sqlstore.OpenExisting(ctx, paths.State, slog.New(slog.DiscardHandler))
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return fn(ctx, paths, db)
	})
}

// intentsList prints every intent (ADR-0033): op ID, kind, state, time, and the folder of its
// recovery copies. An open one is the next start's; a flagged one waits for the operator.
func intentsList(cfg config.Config, stdout io.Writer) error {
	return withIntents(cfg, func(ctx context.Context, paths layout.Paths, db *sqlstore.DB) error {
		all, err := intents.List(ctx, db, paths.State)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			_, err := fmt.Fprintln(stdout, "No intents: no operation is unfinished.")
			return err
		}
		for _, l := range all {
			if _, err := fmt.Fprintln(stdout, listLine(l)); err != nil {
				return err
			}
		}
		return nil
	})
}

// listLine is one intent as intents list prints it.
func listLine(l intents.Listed) string {
	copies := l.Copies
	if copies == "" {
		copies = "-"
	}
	id := l.OpID
	if !sqlstore.ValidOpID(l.Kind, id) {
		id = "<invalid op ID>"
	}
	return fmt.Sprintf("%s  %s  %s  %s  %s", id, printable(l.Kind), l.State, l.At.UTC().Format(time.RFC3339), printable(copies))
}

// printable is s, quoted when it holds a control character, which a terminal would act on.
func printable(s string) string {
	if strings.ContainsFunc(s, unicode.IsControl) {
		return strconv.Quote(s)
	}
	return s
}

// intentsResolve ends the flagged intent cfg.OpID (intents.Resolve, ADR-0044), after the
// vault check a start runs: on a vault the database doesn't name, it would remove a temp that
// isn't the intent's while the real one is swept at the next correct start. Its audit records
// go to stdout, the sink serve uses (ADR-0020), as vault claim's.
func intentsResolve(cfg config.Config, stdout io.Writer) error {
	return withIntents(cfg, func(ctx context.Context, paths layout.Paths, db *sqlstore.DB) error {
		log := slog.New(slog.NewJSONHandler(stdout, nil))
		if err := ids.CheckVault(ctx, db, paths.Vault, buildFormat, log); err != nil {
			return err
		}
		v, err := vault.Open(paths.Vault)
		if err != nil {
			return err
		}
		defer func() { _ = v.Close() }()
		res, err := intents.Resolve(ctx, intents.Recovery{DB: db, Vault: v, State: paths.State, Log: log, Audit: audit.New(log)}, cfg.OpID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, resolvedMessage(res, cfg.OpID))
		return err
	})
}

// resolvedMessage is what intents resolve prints once it has ended the intent opID.
func resolvedMessage(res intents.Resolution, opID string) string {
	msg := fmt.Sprintf("Resolved the %s intent %s: the next scan decides its paths again.", res.Kind, opID)
	switch {
	case res.TempRemoved:
		msg += " Its temp was removed, after its copy was made."
	case res.TempLeft:
		msg += " Its temp isn't a regular file: the next start removes it."
	case res.Kind == sqlstore.IntentDelete && res.Applied:
		msg += " The deleted item is in the trash: it is listed there now, and restorable."
	case res.Kind == sqlstore.IntentDelete:
		msg += " The deleted item isn't in the trash: the delete didn't happen."
	case res.Kind == sqlstore.IntentRestore && res.Applied:
		msg += " The restored item is at its destination: its files have new IDs, and it is no longer in the trash."
	case res.Kind == sqlstore.IntentRestore && res.Nowhere:
		msg += " The restored item is neither in the trash nor at its destination: its trash record is removed, " +
			"and the scan finds it wherever it went."
	case res.Kind == sqlstore.IntentRestore:
		msg += " The restored item is still in the trash: the restore didn't happen; it is listed there, and restorable."
	}
	if res.Copies != "" {
		msg += " Its copies stay in " + res.Copies + " for 7 days from now; the server's purge job removes them then."
	}
	return msg
}
