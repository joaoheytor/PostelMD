//go:build linux

package intents

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// The interference recovery meets before or after a save's or create's table (ADR-0033,
// "Recovery tables": a payload that doesn't decode, a temp not named by its op ID, any state
// no row names), each flagged: the intent stays for the operator, and what is there stays
// with it. A drop instead would end the intent and remove its temp (#209).

// beginKind begins a save of notes/a.md ("base" to "new") or a create of p holding "new".
func (e *env) beginKind(kind, p string) {
	e.t.Helper()
	if kind == sqlstore.IntentCreate {
		must(e.t, e.db.Begin(ctx, opA, sqlstore.CreateIntent{Path: sqlstore.BytePath(p), NewSHA256: sum("new")}, t0))
		return
	}
	r := e.row()
	must(e.t, e.db.Begin(ctx, opA, sqlstore.SaveIntent{FileID: r.ID, Path: sqlstore.BytePath(p), BaseGeneration: r.Generation,
		BaseSHA256: r.SHA256, NewSHA256: sum("new"), Stat: r.Stat}, t0))
}

// checkFlagged fails unless recovery flagged the one intent and did nothing else: the temp
// still holds temp ("" none), the copies are want, and the totals count one flag.
func (e *env) checkFlagged(t *testing.T, tot Totals, temp string, want map[string]string) {
	t.Helper()
	if tot != (Totals{Flagged: 1}) {
		t.Fatalf("recovery %+v, want one flag", tot)
	}
	if in, open := e.intent(); !open || !in.Flagged {
		t.Fatalf("intent %+v (open %v); want it flagged", in, open)
	}
	if e.exists(e.temp()) != (temp != "") || temp != "" && e.read(e.temp()) != temp {
		t.Fatalf("the temp is there %v; want %q", e.exists(e.temp()), temp)
	}
	if got := e.copies(); len(got) != len(want) || got["temp"] != want["temp"] || got["target"] != want["target"] {
		t.Fatalf("recovery copies %v, want %v", got, want)
	}
}

var savesAndCreates = []string{sqlstore.IntentSave, sqlstore.IntentCreate}

// TestRecoveryFlagsAReservedPath: an intent naming a reserved path (.git here), which no save
// or create writes, is flagged with its temp copied.
func TestRecoveryFlagsAReservedPath(t *testing.T) {
	for _, kind := range savesAndCreates {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			e.beginKind(kind, ".git/x.md")
			e.write(e.temp(), "new")
			e.checkFlagged(t, e.recover(), "new", map[string]string{"temp": "new"})
		})
	}
}

// opIDAs shows the one intent under the op ID id, which no temp can have, and maps it back to
// the real one on the way into the database.
type opIDAs struct {
	Store
	id string
}

func (o opIDAs) Intents(ctx context.Context) ([]sqlstore.Intent, error) {
	all, err := o.Store.Intents(ctx)
	for i := range all {
		all[i].OpID = o.id
	}
	return all, err
}

func (o opIDAs) real(opID string) string {
	if opID == o.id {
		return opA
	}
	return opID
}

func (o opIDAs) Flag(ctx context.Context, opID string) error { return o.Store.Flag(ctx, o.real(opID)) }
func (o opIDAs) Drop(ctx context.Context, opID string) error { return o.Store.Drop(ctx, o.real(opID)) }

// TestRecoveryFlagsAnOpIDThatIsntATempsName: an op ID that names no temp (a path here, which
// the store refuses to begin) is flagged, and the temp the real op ID names stays.
func TestRecoveryFlagsAnOpIDThatIsntATempsName(t *testing.T) {
	for _, kind := range savesAndCreates {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			e.beginKind(kind, "notes/a.md")
			e.write(e.temp(), "new")
			e.wrap = func(s Store) Store { return opIDAs{s, "../" + opA} }
			e.checkFlagged(t, e.recover(), "new", nil)
		})
	}
}

// TestRecoveryFlagsAPayloadThatDoesntDecode: a payload that isn't its kind's (a create's read
// as each other kind, a save's read as a create) is flagged, with nothing copied.
func TestRecoveryFlagsAPayloadThatDoesntDecode(t *testing.T) {
	cases := []struct{ kind, shownAs string }{
		{sqlstore.IntentSave, sqlstore.IntentCreate},
		{sqlstore.IntentCreate, sqlstore.IntentSave},
		{sqlstore.IntentCreate, sqlstore.IntentMove},
		{sqlstore.IntentCreate, sqlstore.IntentDelete},
		{sqlstore.IntentCreate, sqlstore.IntentRestore},
	}
	for _, c := range cases {
		t.Run(c.kind+" as "+c.shownAs, func(t *testing.T) {
			e := newEnv(t)
			e.beginKind(c.kind, "notes/a.md")
			e.write(e.temp(), "new")
			e.wrap = func(s Store) Store { return kindAs{s, c.shownAs} }
			e.checkFlagged(t, e.recover(), "new", nil)
		})
	}
}

// removeOnTempSync removes the file at path once the temp folder's sync is done: the roll
// forward's last vault step before it stats the file (vault.SyncSaved).
type removeOnTempSync struct {
	path string
	on   bool
}

func (*removeOnTempSync) Before(fs.Op) error { return nil }

func (h *removeOnTempSync) After(op fs.Op, err error) {
	if h.on && err == nil && op.Kind == fs.OpSyncDir && op.Path == vault.TmpDir {
		h.on = false
		_ = os.Remove(h.path)
	}
}

// TestRecoveryFlagsAFileGoneWhileRolledForward: the target or created file goes between the
// roll forward's folder syncs and its stat (only an outside writer, while recovery holds the
// instance lock, can do that): the intent is flagged, with nothing left to copy, and no row
// changes.
func TestRecoveryFlagsAFileGoneWhileRolledForward(t *testing.T) {
	for _, kind := range savesAndCreates {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			a := e.row()
			p := "notes/a.md"
			if kind == sqlstore.IntentCreate {
				p = "notes/b.md"
			}
			e.beginKind(kind, p)
			e.write(p, "new") // the rename ran: the roll forward's row, with no temp
			_ = e.v.Close()
			h := &removeOnTempSync{path: filepath.Join(e.dir, p)}
			var err error
			e.v, err = vault.Open(e.dir, fs.WithHook(h))
			must(t, err)
			h.on = true
			e.checkFlagged(t, e.recover(), "", nil)
			if e.exists(p) {
				t.Fatal("the hook didn't remove the file: the test tests nothing")
			}
			if got, _ := e.rowAt("notes/a.md"); got.ID != a.ID || got.Generation != a.Generation || string(got.SHA256) != string(a.SHA256) {
				t.Fatalf("a.md's row %+v changed", got)
			}
			if _, there := e.rowAt("notes/b.md"); there {
				t.Fatal("b.md got a row")
			}
		})
	}
}
