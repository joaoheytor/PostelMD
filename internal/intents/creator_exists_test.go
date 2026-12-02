//go:build linux

package intents

import (
	"errors"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	httpapi "github.com/joaoheytor/PostelMD/internal/http"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestACreateOfAnExistingPathBeginsNoIntent: anything at the path (a note with other bytes or
// the same ones, a folder, a symlink, one whose target is gone, a FIFO) is ErrExists before
// any intent (ADR-0050): nothing begun, no temp, the note there and its row untouched.
// Through the API it is the same 409, with the same body, as the MVP's create over a note.
// (The API check lives here: internal/http's tests may not build the store a Saver needs.)
func TestACreateOfAnExistingPathBeginsNoIntent(t *testing.T) {
	cases := []struct {
		name, path, content string
		place               func(e *env)
	}{
		{"a note with other bytes", "notes/a.md", "new", nil},
		{"a note with the same bytes", "notes/a.md", "base", nil},
		{"a folder", "notes", "new", nil},
		{"a symlink", "notes/link.md", "new", func(e *env) { must(e.t, os.Symlink("a.md", filepath.Join(e.dir, "notes", "link.md"))) }},
		{"a dangling symlink", "notes/link.md", "new", func(e *env) {
			must(e.t, os.Symlink("gone.md", filepath.Join(e.dir, "notes", "link.md")))
		}},
		{"a FIFO", "notes/fifo.md", "new", func(e *env) { must(e.t, syscall.Mkfifo(filepath.Join(e.dir, "notes", "fifo.md"), 0o600)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			if c.place != nil {
				c.place(e)
			}
			s, b := e.saver()
			if _, err := s.Create(ctx, c.path, []byte(c.content)); !errors.Is(err, vault.ErrExists) {
				t.Fatalf("Create = %v, want ErrExists", err)
			}
			srv := httptest.NewServer(httpapi.NewNotesAPI(Saving{Vault: e.v, Saver: s}, slog.New(slog.DiscardHandler)))
			defer srv.Close()
			req, err := stdhttp.NewRequestWithContext(ctx, stdhttp.MethodPut, srv.URL+"/api/v1/notes/"+c.path, strings.NewReader(c.content))
			must(t, err)
			req.Header.Set("If-None-Match", "*")
			resp, err := srv.Client().Do(req)
			must(t, err)
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 409 || strings.TrimSpace(string(body)) != `{"error":"already exists"}` {
				t.Fatalf("PUT If-None-Match: * = %d %s; want 409 already exists", resp.StatusCode, body)
			}
			if len(b.created) != 0 {
				t.Fatalf("%d create intents begun; want none", len(b.created))
			}
			if _, open := e.intent(); open {
				t.Fatal("an intent is there")
			}
			e.noTemp()
			if e.read("notes/a.md") != "base" || !reflect.DeepEqual(e.row(), a) {
				t.Fatal("a.md or its row changed")
			}
		})
	}
}

// TestTheLiveRaceVacatesAStaleRow: a.md's row is still on notes/a.md, its file gone; a create
// of notes/a.md passes the check, and an outside writer creates notes/a.md before its rename.
// The create answers ErrExists and its drop frees the path as recovery's does (ADR-0050):
// the row is vacated, so the scan gives the outside file its own ID, not a.md's.
func TestTheLiveRaceVacatesAStaleRow(t *testing.T) {
	e := newEnv(t)
	a := e.row()
	must(t, os.Remove(filepath.Join(e.dir, "notes", "a.md")))
	s, b := e.saver()
	s.afterTemp = func() { e.write("notes/a.md", "other") }
	if _, err := s.Create(ctx, "notes/a.md", []byte("new")); !errors.Is(err, vault.ErrExists) {
		t.Fatalf("Create = %v, want ErrExists", err)
	}
	if len(b.created) != 1 {
		t.Fatal("the create began no intent: the race wasn't reached")
	}
	if _, open := e.intent(); open {
		t.Fatal("the intent is still there")
	}
	e.noTemp()
	if _, there := e.rowAt("notes/a.md"); there {
		t.Fatal("the drop left a.md's row on notes/a.md")
	}
	e.scanPass()
	if now, there := e.rowAt("notes/a.md"); !there || now.ID == a.ID || now.Generation != 1 || string(now.SHA256) != string(sum("other")) {
		t.Fatalf("after the scan, notes/a.md's row %+v (there %v); want its own ID at generation 1, not %s", now, there, a.ID)
	}
}
