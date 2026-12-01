//go:build linux

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestServePurgesTheTrash: at format 2 the trash can be purged through the API (ADR-0049): one
// item (204, its entry gone from the disk, a second purge 410), then the whole trash (200 with
// how many went), each an audit event that names no path or note; the trash list is then
// empty. The tombstones stay.
func TestServePurgesTheTrash(t *testing.T) {
	data := v01Data(t, false)
	notes := vaultOf(data)
	must(t, os.Mkdir(filepath.Join(notes, "dir"), 0o700))
	must(t, os.WriteFile(filepath.Join(notes, "dir", "b.md"), []byte("B"), 0o600))
	start(t, data).shutdown(t) // the first upgrade: every file gets its ID
	id := idOf(t, data, "a.md")
	r := start(t, data)
	for _, p := range []string{"/api/v1/notes/a.md", "/api/v1/folders/dir"} {
		if code, b := call(t, r, http.MethodDelete, p); code != http.StatusOK {
			t.Fatalf("delete %s = %d %s", p, code, b)
		}
	}
	items := trashIDs(t, r)
	if len(items) != 2 || items[1].Name != "a.md" {
		t.Fatalf("trash %+v; want dir, then a.md", items)
	}
	purge := "/api/v1/trash/" + items[1].ID
	if code, b := call(t, r, http.MethodDelete, purge); code != http.StatusNoContent {
		t.Fatalf("purge = %d %s", code, b)
	}
	if _, err := os.Lstat(filepath.Join(notes, vault.TrashDir, items[1].ID)); !os.IsNotExist(err) {
		t.Fatalf("the purged item's stamp folder: %v; want it gone", err)
	}
	if code, b := call(t, r, http.MethodDelete, purge); code != http.StatusGone {
		t.Fatalf("second purge = %d %s, want 410", code, b)
	}
	if code, b := call(t, r, http.MethodDelete, "/api/v1/trash"); code != http.StatusOK || string(b) != `{"busy":0,"purged":1}`+"\n" {
		t.Fatalf("empty the trash = %d %s", code, b)
	}
	left := trashIDs(t, r)
	r.shutdown(t)
	if len(left) != 0 {
		t.Fatalf("trash %+v; want it empty", left)
	}
	audits := 0
	for _, line := range strings.Split(r.out.String(), "\n") {
		if !strings.Contains(line, `"msg":"audit"`) || !strings.Contains(line, `"event":"trash.`) {
			continue
		}
		audits++
		if strings.Contains(line, "a.md") || strings.Contains(line, "b.md") || strings.Contains(line, `dir`) {
			t.Fatalf("a path reached an audit event: %s", line)
		}
	}
	if audits != 3 { // two items purged, the trash emptied
		t.Fatalf("%d trash audit events, want 3:\n%s", audits, r.out.String())
	}
	if ts := tombstoneOf(t, data, id); ts.Reason != "trashed" {
		t.Fatalf("a.md's tombstone %+v; want it kept", ts)
	}
}

// TestServeResumesAPurgeAtStart: a purge a crash left (its record purging, its entry still
// there) is resumed by the next start's recovery, before the server is ready: the entry and
// the record are gone, and the audit event says recovery purged it. The job then starts once
// the server is ready, and its first round removes an empty stamp folder a crash left.
func TestServeResumesAPurgeAtStart(t *testing.T) {
	data := v01Data(t, false)
	start(t, data).shutdown(t) // the first upgrade
	r := start(t, data)
	if code, b := call(t, r, http.MethodDelete, "/api/v1/notes/a.md"); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, b)
	}
	items := trashIDs(t, r)
	r.shutdown(t)
	ctx := context.Background()
	db, err := sqlstore.Open(ctx, filepath.Join(data, ".postelmd"), slog.New(slog.DiscardHandler))
	must(t, err)
	must(t, db.BeginPurge(ctx, items[0].ID))
	must(t, db.Close())
	// A crash's empty stamp folder no record names: only the job, once ready, removes it.
	leftover := filepath.Join(vaultOf(data), vault.TrashDir, "20200101T000000.000000000Z")
	must(t, os.Mkdir(leftover, 0o700))

	r = start(t, data)
	left := trashIDs(t, r)
	for deadline := time.Now().Add(time.Minute); ; { // a hang guard, not a timing assertion
		if _, err := os.Lstat(leftover); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the purge's job never removed the empty stamp folder")
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.shutdown(t)
	logs := r.out.String()
	if _, err := os.Lstat(filepath.Join(vaultOf(data), vault.TrashDir, items[0].ID)); !os.IsNotExist(err) || len(left) != 0 {
		t.Fatalf("the stamp folder: %v, trash %+v; want both gone", err, left)
	}
	if !strings.Contains(logs, `"msg":"trash purge recovery","resumed":1`) || !strings.Contains(logs, `"trigger":"recovery"`) {
		t.Fatalf("the logs lack the purge's recovery:\n%s", logs)
	}
	db, err = sqlstore.Open(ctx, filepath.Join(data, ".postelmd"), slog.New(slog.DiscardHandler))
	must(t, err)
	defer func() { _ = db.Close() }()
	if recs, err := db.TrashRecords(ctx); err != nil || len(recs) != 0 {
		t.Fatalf("records %+v, %v; want none", recs, err)
	}
}

type trashEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func trashIDs(t *testing.T, r *running) []trashEntry {
	t.Helper()
	code, b := call(t, r, http.MethodGet, "/api/v1/trash")
	var list struct {
		Items []trashEntry `json:"items"`
	}
	if code != http.StatusOK || json.Unmarshal(b, &list) != nil {
		t.Fatalf("trash = %d %s", code, b)
	}
	return list.Items
}
