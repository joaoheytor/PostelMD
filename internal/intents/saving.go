//go:build linux

package intents

import (
	"context"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Saving is the vault the API serves once its file IDs are assigned: saves, restores from
// history, creates and moves go through the Saver, under intents (ADR-0033); everything else
// is the vault's.
type Saving struct {
	*vault.Vault
	Saver *Saver
}

// Save is Saver.Save.
func (s Saving) Save(ctx context.Context, p string, base vault.Rev, content []byte) (vault.Rev, error) {
	return s.Saver.Save(ctx, p, base, content)
}

// Create is Saver.Create.
func (s Saving) Create(ctx context.Context, p string, content []byte) (vault.Rev, error) {
	return s.Saver.Create(ctx, p, content)
}

// Move is Saver.Move.
func (s Saving) Move(ctx context.Context, from, to string) error {
	return s.Saver.Move(ctx, from, to)
}

// Restore writes note p's content from commit as a save (ADR-0033: by the save's steps): only
// if the note is still at base, never recreating a deleted note.
func (s Saving) Restore(ctx context.Context, p, commit string, base vault.Rev) (vault.Rev, error) {
	b, err := s.Version(p, commit)
	if err != nil {
		return "", err
	}
	return s.Saver.Save(ctx, p, base, b)
}
