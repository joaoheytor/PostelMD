//go:build linux

package intents

import (
	"errors"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestAnOpenDeleteHoldsItsPaths: while a folder delete's intent is open, and once recovery
// flags it, every path under the folder is the intent's (ADR-0033, its Roots): a create, a
// move and a delete there answer ErrBusy, and the scan leaves the rows under it as they are,
// though a note there changed on disk.
func TestAnOpenDeleteHoldsItsPaths(t *testing.T) {
	dc := deleteCases[1] // the folder "notes"
	for _, flagged := range []bool{false, true} {
		name := "open"
		if flagged {
			name = "flagged"
		}
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			if flagged {
				e.flagDelete(t, dc, "same", "present", "another", false) // another item under its name
			} else {
				e.deleteIntent(dc)
			}
			s, _ := e.deleter()
			for what, err := range map[string]error{
				"create": func() error { _, err := s.Create(ctx, "notes/new.md", []byte("x")); return err }(),
				"move":   s.Move(ctx, "notes/a.md", "a.md"),
				"delete": func() error { _, err := s.Delete(ctx, "notes/a.md"); return err }(),
			} {
				if !errors.Is(err, vault.ErrBusy) {
					t.Fatalf("%s under the deleted folder = %v, want ErrBusy", what, err)
				}
			}
			e.write("notes/a.md", "changed outside")
			e.scanPass()
			e.checkRowsUnmoved(t, before)
			if now, was := e.rows()["notes/a.md"], before["notes/a.md"]; now.Generation != was.Generation {
				t.Fatalf("the scan recorded a change under the deleted folder: %+v, was %+v", now, was)
			}
		})
	}
}
