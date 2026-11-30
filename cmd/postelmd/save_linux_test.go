//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// saveNote logs in to r and saves content over note p, whose bytes are base, returning the
// status.
func saveNote(t *testing.T, r *running, p, base, content string) int {
	t.Helper()
	sum := sha256.Sum256([]byte(base))
	return putNote(t, r, p, "If-Match", `"`+hex.EncodeToString(sum[:])+`"`, content)
}

// createNote logs in to r and creates note p holding content (If-None-Match: *), returning
// the status.
func createNote(t *testing.T, r *running, p, content string) int {
	t.Helper()
	return putNote(t, r, p, "If-None-Match", "*", content)
}

func putNote(t *testing.T, r *running, p, header, value, content string) int {
	t.Helper()
	login := post(t, r.origin+"/api/v1/session", `{"password":"`+scanPassword+`"}`)
	if login.StatusCode != http.StatusNoContent {
		t.Fatalf("login = %d", login.StatusCode)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, r.origin+"/api/v1/notes/"+p, strings.NewReader(content))
	must(t, err)
	req.Header.Set(header, value)
	for _, c := range login.Cookies() {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestServeSavesUnderAnIntent: at format 2 a save bumps its file's generation (it ran under
// an intent, ADR-0033), and a file the scan never saw saves too: the handler's read hook
// gives it its ID first.
func TestServeSavesUnderAnIntent(t *testing.T) {
	data := v01Data(t, false)
	notes := vaultOf(data)
	start(t, data).shutdown(t) // the first upgrade: a.md at generation 1
	r := start(t, data)
	must(t, os.WriteFile(filepath.Join(notes, "later.md"), []byte("later"), 0o600)) // after the startup scan
	base, err := os.ReadFile(filepath.Join(notes, "a.md"))                          //nolint:gosec // G304: the test's own data
	must(t, err)
	for p, b := range map[string]string{"a.md": string(base), "later.md": "later"} {
		if code := saveNote(t, r, p, b, "saved"); code != http.StatusNoContent {
			t.Fatalf("PUT %s = %d", p, code)
		}
	}
	r.shutdown(t)
	if a, l := generationOf(t, data, "a.md"), generationOf(t, data, "later.md"); a != 2 || l != 2 {
		t.Fatalf("a.md at generation %d, later.md at %d; want 2 each (an ID, then a save)", a, l)
	}
	if b, err := os.ReadFile(filepath.Join(notes, "later.md")); err != nil || string(b) != "saved" { //nolint:gosec // G304: the test's own data
		t.Fatalf("later.md = %q, %v", b, err)
	}
}

// idOf is the ID on path p in data's database, "" for none.
func idOf(t *testing.T, data, p string) string {
	t.Helper()
	db, err := sqlstore.Open(context.Background(), filepath.Join(data, ".postelmd"), slog.New(slog.DiscardHandler))
	must(t, err)
	defer func() { _ = db.Close() }()
	f, err := db.FileByPath(context.Background(), p)
	if err != nil {
		return ""
	}
	return f.ID
}

// TestServeCreatesUnderAnIntent: at format 2 a create runs under an intent (ADR-0033): its
// completion gives the file a new ID at generation 1, and vacates the row a file deleted
// outside PostelMD left on that path, where the MVP's create would leave the old ID to the
// scan, which records the new bytes as that file's change.
func TestServeCreatesUnderAnIntent(t *testing.T) {
	data := v01Data(t, false)
	notes := vaultOf(data)
	start(t, data).shutdown(t) // the first upgrade: a.md at generation 1
	old := idOf(t, data, "a.md")
	r := start(t, data)
	must(t, os.Remove(filepath.Join(notes, "a.md")))
	for _, p := range []string{"a.md", "fresh.md"} {
		if code := createNote(t, r, p, "created"); code != http.StatusCreated {
			t.Fatalf("PUT %s = %d", p, code)
		}
	}
	if code := createNote(t, r, "fresh.md", "again"); code != http.StatusConflict {
		t.Fatalf("a second create of fresh.md = %d, want 409", code)
	}
	r.shutdown(t)
	if id := idOf(t, data, "a.md"); old == "" || id == "" || id == old || generationOf(t, data, "a.md") != 1 {
		t.Fatalf("a.md's ID %q at generation %d, before %q; want a new ID at generation 1", id, generationOf(t, data, "a.md"), old)
	}
	if generationOf(t, data, "fresh.md") != 1 {
		t.Fatalf("fresh.md at generation %d, want 1", generationOf(t, data, "fresh.md"))
	}
}
