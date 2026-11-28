//go:build linux

package http

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/vault"
)

// restores is a Git that only records its restores, answering err.
type restores struct {
	Git
	got []string
	err error
}

func (g *restores) Restore(_ context.Context, p, _ string, _ vault.Rev) (vault.Rev, error) {
	g.got = append(g.got, p)
	return vault.RevOf([]byte("R")), g.err
}

// A restore from history is a save (ADR-0033): it calls the read hook first, so a held path
// answers 503 with Retry-After and restores nothing, and a save that is busy (a note an
// unfinished intent holds) answers 503 with Retry-After too.
func TestRestoreOfAHeldPath(t *testing.T) {
	for _, c := range []struct {
		name     string
		ids      *fakeIDs
		err      error
		status   int
		restored int
	}{
		{"held", &fakeIDs{wait: 2 * time.Second}, nil, stdhttp.StatusServiceUnavailable, 0},
		{"not held", &fakeIDs{}, nil, stdhttp.StatusNoContent, 1},
		{"busy", &fakeIDs{}, vault.ErrBusy, stdhttp.StatusServiceUnavailable, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &restores{err: c.err}
			log := slog.New(slog.DiscardHandler)
			mux := stdhttp.NewServeMux()
			(&GitAPI{git: g, notes: &NotesAPI{ids: c.ids, log: log}, log: log}).register(mux)
			srv := httptest.NewServer(mux)
			defer srv.Close()
			h := map[string]string{"Content-Type": "application/json", "If-Match": etag(vault.RevOf([]byte("A")))}
			resp, _ := do(t, srv, call{method: "POST", path: "/api/v1/restore", header: h, body: `{"path":"a.md","commit":"0123456"}`})
			if resp.StatusCode != c.status || len(g.got) != c.restored || len(c.ids.seen) != 1 || c.ids.seen[0] != "a.md" {
				t.Fatalf("POST restore = %d, restores %q, Seen asked about %q; want %d, %d restores", resp.StatusCode, g.got, c.ids.seen, c.status, c.restored)
			}
			if c.status == stdhttp.StatusServiceUnavailable && resp.Header.Get("Retry-After") == "" {
				t.Fatal("a 503 without Retry-After")
			}
		})
	}
}

// A save calls the read hook first (ADR-0033's save step 1): a never-scanned file gets its
// ID before the save looks for its row, and a path held for a rename match answers 503 with
// Retry-After, writing nothing.
func TestSaveOfAHeldPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte("A"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := vault.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	for _, c := range []struct {
		name    string
		ids     *fakeIDs
		status  int
		content string
	}{
		{"held", &fakeIDs{wait: 2 * time.Second}, stdhttp.StatusServiceUnavailable, "A"},
		{"not held", &fakeIDs{}, stdhttp.StatusNoContent, "A2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer((&NotesAPI{notes: v, ids: c.ids, log: slog.New(slog.DiscardHandler)}).mux())
			defer srv.Close()
			req, err := stdhttp.NewRequestWithContext(t.Context(), stdhttp.MethodPut, srv.URL+"/api/v1/notes/a.md", strings.NewReader("A2"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("If-Match", etag(vault.RevOf([]byte("A"))))
			resp, err := stdhttp.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			b, err := os.ReadFile(filepath.Join(dir, "a.md")) //nolint:gosec // G304: the test's own vault
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.status || string(b) != c.content || len(c.ids.seen) != 1 || c.ids.seen[0] != "a.md" {
				t.Fatalf("PUT = %d, a.md %q, Seen asked about %q; want %d, %q", resp.StatusCode, b, c.ids.seen, c.status, c.content)
			}
			if c.status == stdhttp.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "2" {
				t.Fatalf("Retry-After %q", resp.Header.Get("Retry-After"))
			}
		})
	}
}
