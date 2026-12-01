package http

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// Trash is what the trash API needs from the vault (ADR-0024). *vault.Vault implements it.
type Trash interface {
	ListTrash(max int) ([]vault.TrashItem, bool, error)
	RestoreTrashed(ctx context.Context, id, folder, name string) (string, error)
}

// maxTrash bounds the trash listing: the newest items, as many as a person reads through.
const maxTrash = 1_000

// TrashAPI serves:
//
//	GET  /api/v1/trash               the newest items, {items: [{id, name, kind, deletedAt,
//	                                 size, removesAt}], truncated}; the purge removes each
//	                                 within the hour after its removesAt
//	POST /api/v1/trash/{id}/restore  {folder, name}: move the item back; never replaces
//	                                 anything (409). The id is a trash entry's name;
//	                                 410 when no such item is in the trash; 409
//	                                 {code: "trash-busy"} while it is being moved into
//	                                 or out of the trash.
//	DELETE /api/v1/trash/{id}        remove the item for good (ADR-0049): 204 once it is
//	                                 gone; 410 and 409 trash-busy as for a restore.
//	DELETE /api/v1/trash             remove every item for good: {purged, busy}.
type TrashAPI struct {
	trash Trash
	notes *NotesAPI // for its error mapping
	log   *slog.Logger
}

func (a *TrashAPI) register(mux *stdhttp.ServeMux) {
	mux.HandleFunc("GET /api/v1/trash", a.list)
	mux.HandleFunc("POST /api/v1/trash/{id}/restore", a.restore)
	mux.HandleFunc("DELETE /api/v1/trash/{id}", a.purge)
	mux.HandleFunc("DELETE /api/v1/trash", a.empty)
}

func (a *TrashAPI) list(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	items, truncated, err := a.trash.ListTrash(maxTrash)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, stdhttp.StatusOK, map[string]any{"items": items, "truncated": truncated})
}

func (a *TrashAPI) restore(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	var req struct {
		Folder string `json:"folder"` // "" for the vault root
		Name   string `json:"name"`   // "" for the item's own name
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := a.trash.RestoreTrashed(r.Context(), r.PathValue("id"), req.Folder, req.Name)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, stdhttp.StatusOK, map[string]string{"path": p})
}

// fail answers with plain messages the web app shows as they are. An unexpected error is
// logged without the paths it may quote: trashed names are user content (CLAUDE.md rule 15).
func (a *TrashAPI) fail(w stdhttp.ResponseWriter, r *stdhttp.Request, err error) {
	switch {
	case errors.Is(err, vault.ErrNotInTrash):
		// Gone, not Not Found: the app tells it from a missing folder by the status alone.
		writeError(w, stdhttp.StatusGone, "that item is no longer in the trash")
	case errors.Is(err, vault.ErrTrashBusy):
		// Its own code: the app tells it from the name clash's 409, which a new name answers.
		writeJSON(w, stdhttp.StatusConflict, map[string]string{"code": "trash-busy",
			"error": "that item is still being moved to the trash, or out of it; it can't be restored now"})
	case errors.Is(err, vault.ErrNameHasSlash):
		writeError(w, stdhttp.StatusBadRequest, "a name can't contain /")
	case errors.Is(err, vault.ErrNotFound):
		writeError(w, stdhttp.StatusNotFound, "that folder doesn't exist")
	case errors.Is(err, vault.ErrExists):
		writeError(w, stdhttp.StatusConflict, "something with that name is already there; choose another name")
	case errors.Is(err, vault.ErrNameTooLong), errors.Is(err, vault.ErrBusy), errors.Is(err, vault.ErrReadOnly),
		errors.Is(err, context.Canceled):
		a.notes.fail(w, r, err)
	default:
		a.log.Error("trash API", "route", r.Pattern, pathless(err))
		writeError(w, stdhttp.StatusInternalServerError, "internal error")
	}
}
