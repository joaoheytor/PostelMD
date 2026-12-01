package http

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// refusingTrash refuses every restore with err.
type refusingTrash struct{ err error }

func (refusingTrash) ListTrash(int) ([]vault.TrashItem, bool, error) { return nil, false, nil }
func (t refusingTrash) RestoreTrashed(context.Context, string, string, string) (string, error) {
	return "", t.err
}

// TestARestoreRefusedForAnIntentAnswers: an item whose trash record is being deleted, restored
// or purged (ADR-0033) answers 409 with a plain message and the code trash-busy (ADR-0048), so
// the app tells it from the name clash's 409, which has no code and asks for another name; a
// destination an unfinished intent holds answers 503 with Retry-After, as a save does.
func TestARestoreRefusedForAnIntentAnswers(t *testing.T) {
	for _, c := range []struct {
		err        error
		code       int
		body       string
		retryAfter bool
	}{
		{vault.ErrTrashBusy, stdhttp.StatusConflict, `"code":"trash-busy"`, false},
		{fmt.Errorf("%w: in use", vault.ErrExists), stdhttp.StatusConflict, "choose another name", false},
		{vault.ErrBusy, stdhttp.StatusServiceUnavailable, "", true},
	} {
		t.Run(c.err.Error(), func(t *testing.T) {
			log := slog.New(slog.DiscardHandler)
			mux := stdhttp.NewServeMux()
			(&TrashAPI{trash: refusingTrash{c.err}, notes: &NotesAPI{log: log}, log: log}).register(mux)
			req := httptest.NewRequest("POST", "/api/v1/trash/x/restore", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			busy := errors.Is(c.err, vault.ErrTrashBusy)
			if w.Code != c.code || !strings.Contains(w.Body.String(), c.body) || busy != strings.Contains(w.Body.String(), "trash-busy") ||
				busy != strings.Contains(w.Body.String(), "can't be restored now") ||
				c.retryAfter != (w.Header().Get("Retry-After") != "") {
				t.Fatalf("restore refused with %v = %d %s, Retry-After %q", c.err, w.Code, w.Body.String(), w.Header().Get("Retry-After"))
			}
		})
	}
}
