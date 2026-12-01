package http

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// purgingTrash is a trash with records: each purge answers err, and the trash empties into
// purged and busy.
type purgingTrash struct {
	refusingTrash
	err          error
	purged, busy int
	purgedID     *string
}

func (p purgingTrash) PurgeTrashed(_ context.Context, id string) error {
	*p.purgedID = id
	return p.err
}

func (p purgingTrash) EmptyTrash(context.Context) (int, int, error) { return p.purged, p.busy, p.err }

func serveTrash(t Trash, method, path string) *httptest.ResponseRecorder {
	log := slog.New(slog.DiscardHandler)
	mux := stdhttp.NewServeMux()
	(&TrashAPI{trash: t, notes: &NotesAPI{log: log}, log: log}).register(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

// TestThePurgeRoutesAnswer: DELETE /api/v1/trash/{id} answers 204 once the item is gone, 410
// when no such item is in the trash, and 409 with the code trash-busy and a purge's message
// while it is being moved into or out of the trash or purged; DELETE /api/v1/trash answers
// 200 with how many it purged and how many were busy (ADR-0049). The MVP's vault, which has no
// trash records, answers 404 to both.
func TestThePurgeRoutesAnswer(t *testing.T) {
	var id string
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{nil, stdhttp.StatusNoContent, ""},
		{vault.ErrNotInTrash, stdhttp.StatusGone, "no longer in the trash"},
		{vault.ErrTrashBusy, stdhttp.StatusConflict, `"code":"trash-busy"`},
		{vault.ErrReadOnly, stdhttp.StatusServiceUnavailable, ""},
	} {
		w := serveTrash(purgingTrash{err: c.err, purgedID: &id}, "DELETE", "/api/v1/trash/20261118T090000.000000000Z")
		busy := errors.Is(c.err, vault.ErrTrashBusy)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) || busy != strings.Contains(w.Body.String(), "can't be deleted now") ||
			id != "20261118T090000.000000000Z" {
			t.Fatalf("purge answering %v = %d %s (id %q)", c.err, w.Code, w.Body.String(), id)
		}
	}
	if w := serveTrash(purgingTrash{purged: 3, busy: 1, purgedID: &id}, "DELETE", "/api/v1/trash"); w.Code != stdhttp.StatusOK ||
		strings.TrimSpace(w.Body.String()) != `{"busy":1,"purged":3}` {
		t.Fatalf("empty = %d %s", w.Code, w.Body.String())
	}
	if w := serveTrash(purgingTrash{err: vault.ErrTrashBusy, purgedID: &id}, "DELETE", "/api/v1/trash"); w.Code != stdhttp.StatusConflict {
		t.Fatalf("empty failing = %d %s", w.Code, w.Body.String())
	}
	// A removal that fails (EmptyTrash's real failure, an I/O error) is a 500 that names no path.
	broken := errors.New("remove .postelmd-trash/x/notes: input/output error")
	for _, path := range []string{"/api/v1/trash/20261118T090000.000000000Z", "/api/v1/trash"} {
		w := serveTrash(purgingTrash{err: broken, purged: 1, purgedID: &id}, "DELETE", path)
		if w.Code != stdhttp.StatusInternalServerError || strings.Contains(w.Body.String(), "postelmd-trash") {
			t.Fatalf("DELETE %s failing = %d %s", path, w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/api/v1/trash/x", "/api/v1/trash"} {
		if w := serveTrash(refusingTrash{}, "DELETE", path); w.Code != stdhttp.StatusNotFound {
			t.Fatalf("DELETE %s on the MVP's vault = %d %s", path, w.Code, w.Body.String())
		}
	}
}
