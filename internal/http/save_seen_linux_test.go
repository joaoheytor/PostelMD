//go:build linux

package http

import (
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
