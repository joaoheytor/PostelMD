//go:build linux

package intents

import (
	"context"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Saving is the vault the API serves once its file IDs are assigned: saves, restores from
// history, creates, moves, deletes and restores from the trash go through the Saver, under
// intents (ADR-0033, ADR-0048), the trash list reads the trash records, and purges by hand go
// through the Purger (ADR-0049); everything else is the vault's.
type Saving struct {
	*vault.Vault
	Saver  *Saver
	Purger *Purger
}

// PurgeTrashed is Purger.PurgeTrashed.
func (s Saving) PurgeTrashed(ctx context.Context, id string) error {
	return s.Purger.PurgeTrashed(ctx, id)
}

// EmptyTrash is Purger.EmptyTrash.
func (s Saving) EmptyTrash(ctx context.Context) (purged, busy int, err error) {
	return s.Purger.EmptyTrash(ctx)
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

// Delete is Saver.Delete.
func (s Saving) Delete(ctx context.Context, p string) (string, error) {
	return s.Saver.Delete(ctx, p)
}

// ListTrash is Saver.ListTrash: the list read from the trash records.
func (s Saving) ListTrash(max int) ([]vault.TrashItem, bool, error) {
	return s.Saver.ListTrash(context.Background(), max)
}

// RestoreTrashed is Saver.RestoreTrashed.
func (s Saving) RestoreTrashed(ctx context.Context, id, folder, name string) (string, error) {
	return s.Saver.RestoreTrashed(ctx, id, folder, name)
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
