//go:build linux

package intents

import (
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestRestoreFromHistoryIsASave: Saving's Save and Restore both go through the Saver (ADR-0033:
// a restore from history is a save of the version's bytes, by the save's steps), so each
// begins an intent and bumps the row.
func TestRestoreFromHistoryIsASave(t *testing.T) {
	e := newEnv(t)
	_, err := e.v.EnableGit()
	must(t, err)
	_, err = e.v.ImportInitial(ctx, "Ada", "ada@example.invalid")
	must(t, err)
	hist, err := e.v.History("notes/a.md", 1)
	must(t, err)
	before := e.row()
	s, b := e.saver()
	sv := Saving{Vault: e.v, Saver: s}
	_, err = sv.Save(ctx, "notes/a.md", vault.RevOf([]byte("base")), []byte("new"))
	must(t, err)
	s.newOpID = func() (string, error) { return "fedcba9876543210fedcba9876543210", nil }
	rev, err := sv.Restore(ctx, "notes/a.md", hist[0].Commit, vault.RevOf([]byte("new")))
	must(t, err)
	if rev != vault.RevOf([]byte("base")) || e.read("notes/a.md") != "base" {
		t.Fatalf("Restore = %s; a.md holds %q", rev, e.read("notes/a.md"))
	}
	if r := e.row(); len(b.got) != 2 || r.Generation != before.Generation+2 || string(r.SHA256) != string(sum("base")) {
		t.Fatalf("intents %d, row %+v; want the save and the restore each under an intent", len(b.got), r)
	}
}
