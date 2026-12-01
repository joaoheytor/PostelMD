//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
)

// call logs in to r and sends method to path, returning the status and the body.
func call(t *testing.T, r *running, method, path string) (int, []byte) {
	t.Helper()
	login := post(t, r.origin+"/api/v1/session", `{"password":"`+scanPassword+`"}`)
	if login.StatusCode != http.StatusNoContent {
		t.Fatalf("login = %d", login.StatusCode)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, r.origin+path, nil)
	must(t, err)
	for _, c := range login.Cookies() {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	must(t, err)
	return resp.StatusCode, b
}

// tombstoneOf reads id's tombstone in data's app.db (the server stopped).
func tombstoneOf(t *testing.T, data, id string) sqlstore.Tombstone {
	t.Helper()
	db, err := sqlstore.Open(context.Background(), filepath.Join(data, ".postelmd"), slog.New(slog.DiscardHandler))
	must(t, err)
	defer func() { _ = db.Close() }()
	ts, err := db.TombstoneByID(context.Background(), id)
	if err != nil {
		t.Fatalf("%s's tombstone: %v", id, err)
	}
	return ts
}

// TestServeDeletesUnderAnIntent: at format 2 a delete runs under an intent (ADR-0033): its
// completion tombstones each deleted file's ID at once, as trashed, and the trash list reads
// the item from its record, with the date the purge removes it. The MVP's delete leaves the
// rows to the scan, which tombstones them only later and as missing, and its list reads the
// trash folder, which knows no removal date.
func TestServeDeletesUnderAnIntent(t *testing.T) {
	data := v01Data(t, false)
	notes := vaultOf(data)
	must(t, os.Mkdir(filepath.Join(notes, "dir"), 0o700))
	for p, b := range map[string]string{"dir/b.md": "B", "dir/c.md": "C"} {
		must(t, os.WriteFile(filepath.Join(notes, p), []byte(b), 0o600))
	}
	start(t, data).shutdown(t) // the first upgrade: every file gets its ID
	ids := map[string]string{}
	for _, p := range []string{"a.md", "dir/b.md", "dir/c.md"} {
		if ids[p] = idOf(t, data, p); ids[p] == "" {
			t.Fatalf("%s has no ID after the upgrade", p)
		}
	}
	r := start(t, data)
	for _, p := range []string{"/api/v1/notes/a.md", "/api/v1/folders/dir"} {
		if code, b := call(t, r, http.MethodDelete, p); code != http.StatusOK {
			t.Fatalf("delete %s = %d %s", p, code, b)
		}
	}
	code, b := call(t, r, http.MethodGet, "/api/v1/trash")
	r.shutdown(t)
	var list struct {
		Items []struct {
			Name      string     `json:"name"`
			Kind      string     `json:"kind"`
			DeletedAt time.Time  `json:"deletedAt"`
			RemovesAt *time.Time `json:"removesAt"`
		} `json:"items"`
	}
	must(t, json.Unmarshal(b, &list))
	if code != http.StatusOK || len(list.Items) != 2 || list.Items[0].Name != "dir" || list.Items[1].Name != "a.md" {
		t.Fatalf("trash = %d %s; want dir, then a.md", code, b)
	}
	for _, it := range list.Items {
		if it.RemovesAt == nil || !it.RemovesAt.Equal(it.DeletedAt.Add(7*24*time.Hour)) {
			t.Fatalf("%s removes at %v; want 7 days after its delete, %v", it.Name, it.RemovesAt, it.DeletedAt)
		}
	}
	for p, id := range ids {
		if ts := tombstoneOf(t, data, id); ts.Reason != "trashed" || ts.LastPath != p {
			t.Fatalf("%s's tombstone %+v; want it trashed at its path", p, ts)
		}
	}
}
