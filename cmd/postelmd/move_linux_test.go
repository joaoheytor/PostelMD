//go:build linux

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// moveItem logs in to r and moves from to to (POST /api/v1/move), returning the status.
func moveItem(t *testing.T, r *running, from, to string) int {
	t.Helper()
	login := post(t, r.origin+"/api/v1/session", `{"password":"`+scanPassword+`"}`)
	if login.StatusCode != http.StatusNoContent {
		t.Fatalf("login = %d", login.StatusCode)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.origin+"/api/v1/move",
		strings.NewReader(`{"from":"`+from+`","to":"`+to+`"}`))
	must(t, err)
	req.Header.Set("Content-Type", "application/json")
	for _, c := range login.Cookies() {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestServeMovesUnderAnIntent: at format 2 a move runs under an intent (ADR-0033): its
// completion gives each moved file its new path at once, its ID kept and its generation + 1,
// and vacates the row a file deleted outside PostelMD left on the destination. The MVP's move
// leaves the rows to the scan, which takes the moved file on that path as the deleted file's
// change, and the moved file's own ID is lost.
func TestServeMovesUnderAnIntent(t *testing.T) {
	data := v01Data(t, false)
	notes := vaultOf(data)
	must(t, os.Mkdir(filepath.Join(notes, "dir"), 0o700))
	for p, b := range map[string]string{"dir/b.md": "B", "dir/c.md": "C", "gone.md": "G"} {
		must(t, os.WriteFile(filepath.Join(notes, p), []byte(b), 0o600))
	}
	start(t, data).shutdown(t) // the first upgrade: every file at generation 1
	ids := map[string]string{}
	for _, p := range []string{"a.md", "dir/b.md", "dir/c.md", "gone.md"} {
		if ids[p] = idOf(t, data, p); ids[p] == "" {
			t.Fatalf("%s has no ID after the upgrade", p)
		}
	}
	r := start(t, data)
	must(t, os.Remove(filepath.Join(notes, "gone.md"))) // after the startup scan: its row stays
	for _, m := range [][2]string{{"a.md", "gone.md"}, {"dir", "moved"}} {
		if code := moveItem(t, r, m[0], m[1]); code != http.StatusNoContent {
			t.Fatalf("move %s to %s = %d", m[0], m[1], code)
		}
	}
	if code := moveItem(t, r, "moved", "gone.md"); code != http.StatusConflict {
		t.Fatalf("a move onto a note = %d, want 409", code)
	}
	r.shutdown(t)
	for from, to := range map[string]string{"a.md": "gone.md", "dir/b.md": "moved/b.md", "dir/c.md": "moved/c.md"} {
		if id, g := idOf(t, data, to), generationOf(t, data, to); id != ids[from] || g != 2 {
			t.Fatalf("%s: ID %q at generation %d; want %s's, %q, at generation 2 (gone.md's was %q)", to, id, g, from, ids[from], ids["gone.md"])
		}
	}
}
