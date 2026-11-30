package http

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// busyTrash refuses every restore as an item being moved into or out of the trash.
type busyTrash struct{}

func (busyTrash) ListTrash(int) ([]vault.TrashItem, bool, error) { return nil, false, nil }
func (busyTrash) RestoreTrashed(context.Context, string, string, string) (string, error) {
	return "", vault.ErrTrashBusy
}

// TestARestoreOfABusyItemIs409: an item whose trash record is being deleted, restored or
// purged (ADR-0033) answers 409 with a plain message, not the clash's "choose another name".
func TestARestoreOfABusyItemIs409(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	mux := stdhttp.NewServeMux()
	(&TrashAPI{trash: busyTrash{}, notes: &NotesAPI{log: log}, log: log}).register(mux)
	req := httptest.NewRequest("POST", "/api/v1/trash/x/restore", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != stdhttp.StatusConflict || !strings.Contains(w.Body.String(), "can't be restored now") {
		t.Fatalf("restore of a busy item = %d %s", w.Code, w.Body.String())
	}
}
