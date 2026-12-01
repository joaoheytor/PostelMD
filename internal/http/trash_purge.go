package http

import (
	"context"
	"errors"
	stdhttp "net/http"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TrashPurger is what removing items from the trash for good needs (ADR-0033's Purge,
// ADR-0049): the vault the API serves once its file IDs are assigned, whose trash has records
// (intents.Saving). The MVP's vault has none, so its trash can't be emptied through the API:
// both routes answer 404 there.
type TrashPurger interface {
	PurgeTrashed(ctx context.Context, id string) error
	EmptyTrash(ctx context.Context) (purged, busy int, err error)
}

// purge serves DELETE /api/v1/trash/{id}: the item is removed for good, and 204 answers once
// it and its record are gone. 410 when no such item is in the trash; 409 {code: "trash-busy"}
// while it is being moved into or out of the trash, or purged.
func (a *TrashAPI) purge(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	p, ok := a.trash.(TrashPurger)
	if !ok {
		writeError(w, stdhttp.StatusNotFound, "not found")
		return
	}
	if err := p.PurgeTrashed(r.Context(), r.PathValue("id")); err != nil {
		a.failPurge(w, r, err)
		return
	}
	w.WriteHeader(stdhttp.StatusNoContent)
}

// empty serves DELETE /api/v1/trash: every item in the trash is removed for good, and 200
// answers once they are gone, with {purged, busy}: how many this call removed, and how many a
// restore or another purge took first (a restore's stay; another purge's go all the same; the
// list shows what is still there).
func (a *TrashAPI) empty(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	p, ok := a.trash.(TrashPurger)
	if !ok {
		writeError(w, stdhttp.StatusNotFound, "not found")
		return
	}
	purged, busy, err := p.EmptyTrash(r.Context())
	if err != nil {
		a.failPurge(w, r, err)
		return
	}
	writeJSON(w, stdhttp.StatusOK, map[string]int{"purged": purged, "busy": busy})
}

// failPurge is fail, with the trash-busy message of a purge.
func (a *TrashAPI) failPurge(w stdhttp.ResponseWriter, r *stdhttp.Request, err error) {
	if errors.Is(err, vault.ErrTrashBusy) {
		writeJSON(w, stdhttp.StatusConflict, map[string]string{"code": "trash-busy",
			"error": "that item is still being moved to the trash, or out of it; it can't be deleted now"})
		return
	}
	a.fail(w, r, err)
}
