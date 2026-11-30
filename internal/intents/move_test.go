//go:build linux

package intents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// TestMoveTable: every state of the source S and the destination D finds the one row of
// ADR-0033's move table it belongs to, for a file and for a folder, judged on the recorded
// device, inode and kind. It covers what no disk can be made to show: a folder at both its
// source and its destination under one inode (folders can't have two names), the same inode
// number on another device, and an item of the other kind under the recorded inode.
func TestMoveTable(t *testing.T) {
	const dev, ino = 7, 42
	item := func(dir bool, device, inode uint64) vault.Item {
		return vault.Item{Present: true, Dir: dir, Stat: fs.Stat{Device: device, Inode: inode}}
	}
	for _, folder := range []bool{false, true} {
		p := sqlstore.MoveIntent{Folder: folder, Device: dev, Inode: ino}
		same, absent, another := item(folder, dev, ino), vault.Item{}, item(folder, dev, ino+1)
		otherDevice, otherKind := item(folder, dev+1, ino), item(!folder, dev, ino)
		forwardBoth := moveForwardUnlink
		if folder {
			forwardBoth = moveFlag
		}
		for _, c := range []struct {
			name string
			S, D vault.Item
			want moveAction
		}{
			{"same, absent", same, absent, moveDrop},
			{"same, another inode", same, another, moveDrop},
			{"same, the inode on another device", same, otherDevice, moveDrop},
			{"same, not the recorded kind", same, otherKind, moveDrop},
			{"absent, same", absent, same, moveForward},
			{"another inode, same", another, same, moveForward},
			{"not the recorded kind, same", otherKind, same, moveForward},
			{"same, same", same, same, forwardBoth},
			{"absent, absent", absent, absent, moveFlag},
			{"absent, another inode", absent, another, moveFlag},
			{"absent, the inode on another device", absent, otherDevice, moveFlag},
			{"another inode, absent", another, absent, moveFlag},
			{"another inode, another inode", another, another, moveFlag},
			{"not the recorded kind, not the recorded kind", otherKind, otherKind, moveFlag},
		} {
			got, why := moveRow(c.S, c.D, p)
			if got != c.want || (got == moveFlag) != (why != "") {
				t.Errorf("folder %v, %s: %v %q, want %v", folder, c.name, got, why, c.want)
			}
		}
	}
}

// TestRecoverAMove: the move table's rows on disk, for a file and for a folder, each state
// built as the crash or the outside writer leaves it, then recovered: the action's outcome
// on the intent, the rows, the vault and the copies, and no path in the logs.
func TestRecoverAMove(t *testing.T) {
	type outcome int
	const (
		drop outcome = iota
		forward
		flag
	)
	cases := []struct {
		name string
		S, D string // "same" (the moved item), "" absent, "another" (another item of the kind), "kind" (of the other kind)
		want outcome
	}{
		{"same, absent", "same", "", drop},
		{"same, another inode", "same", "another", drop},
		{"same, not the recorded kind", "same", "kind", drop},
		{"absent, same", "", "same", forward},
		{"another inode, same", "another", "same", forward},
		{"same, same", "same", "same", forward}, // a file only: a folder can't have two names
		{"absent, absent", "", "", flag},
		{"absent, another inode", "", "another", flag},
		{"another inode, absent", "another", "", flag},
		{"another inode, another inode", "another", "another", flag},
	}
	for _, mc := range moveCases {
		for _, c := range cases {
			if mc.folder && c.S == "same" && c.D == "same" {
				continue // TestMoveTable
			}
			t.Run(mc.name+"/"+c.name, func(t *testing.T) {
				e := newMoveEnv(t)
				before := e.rows()
				e.moveIntent(mc)
				e.buildMove(mc, c.S, c.D)
				tot := e.recover()
				in, open := e.intent()
				switch c.want {
				case drop:
					if tot.Dropped != 1 || open {
						t.Fatalf("recovery %+v; want the move dropped", tot)
					}
					e.checkRowsUnmoved(t, before)
				case forward:
					if tot.RolledForward != 1 || open {
						t.Fatalf("recovery %+v; want the move rolled forward", tot)
					}
					if c.S == "same" && e.exists(mc.from) {
						t.Fatal("the source's second name is still there")
					}
					e.checkMoveOutcome(t, mc, before, true, c.S == "another")
				case flag:
					if tot.Flagged != 1 || !open || !in.Flagged {
						t.Fatalf("recovery %+v; want the move flagged", tot)
					}
					e.checkRowsUnmoved(t, before)
					e.checkMoveCopies(t, mc)
				}
				if l := e.logs.String(); strings.Contains(l, "notes") || strings.Contains(l, "other/") {
					t.Fatalf("a path reached the logs: %s", l)
				}
			})
		}
	}
}

// buildMove puts the source and the destination of mc's begun move in the states S and D
// name (as TestRecoverAMove's cases).
func (e *env) buildMove(mc moveCase, S, D string) {
	e.t.Helper()
	src, dst, away := filepath.Join(e.dir, mc.from), filepath.Join(e.dir, mc.to), filepath.Join(e.dir, "away")
	switch {
	case D == "same" && S == "same":
		must(e.t, os.Link(src, dst))
	case D == "same":
		must(e.t, os.Rename(src, dst))
	case S != "same":
		must(e.t, os.Rename(src, away)) // an outside writer moved it elsewhere
	}
	place := func(p string, folder bool) {
		if folder {
			must(e.t, os.Mkdir(p, 0o700))
			return
		}
		must(e.t, os.WriteFile(p, []byte("outside"), 0o600))
	}
	if S == "another" {
		place(src, mc.folder)
	}
	switch D {
	case "another":
		place(dst, mc.folder)
	case "kind":
		place(dst, !mc.folder)
	}
}

// checkRowsUnmoved fails unless every row is as in before.
func (e *env) checkRowsUnmoved(t *testing.T, before map[string]sqlstore.File) {
	t.Helper()
	after := e.rows()
	for p, b := range before {
		if a, ok := after[p]; !ok || a.ID != b.ID || a.Generation != b.Generation || a.Suspect {
			t.Fatalf("%s's row %+v (there %v), was %+v", p, a, ok, b)
		}
	}
	if len(after) != len(before) {
		t.Fatalf("%d rows, want %d", len(after), len(before))
	}
}

// checkMoveCopies checks a flagged move's copies: each side that is a regular file, as
// "source" and "destination"; a folder has none.
func (e *env) checkMoveCopies(t *testing.T, mc moveCase) {
	t.Helper()
	want := map[string]string{}
	for name, p := range map[string]string{"source": mc.from, "destination": mc.to} {
		if b, err := os.ReadFile(filepath.Join(e.dir, p)); err == nil { //nolint:gosec // G304: the test's own vault
			want[name] = string(b)
		}
	}
	got := e.copies()
	if len(got) != len(want) {
		t.Fatalf("copies %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("copies %v, want %v", got, want)
		}
	}
}

// staleMove's CompleteMove answers as if the rows weren't as the intent recorded.
type staleMove struct{ Store }

func (staleMove) CompleteMove(context.Context, string, map[string]sqlstore.FileStat, time.Time) error {
	return sqlstore.ErrIntentStale
}

// TestARollForwardOfAStaleMoveIsFlagged: a move rolled forward whose completion finds the
// rows not as the intent recorded (ErrIntentStale: only a writer ignoring the instance lock)
// is flagged, its sides copied, nothing rolled forward.
func TestARollForwardOfAStaleMoveIsFlagged(t *testing.T) {
	for _, mc := range moveCases {
		t.Run(mc.name, func(t *testing.T) {
			e := newMoveEnv(t)
			before := e.rows()
			e.moveIntent(mc)
			e.buildMove(mc, "", "same")
			e.wrap = func(s Store) Store { return staleMove{s} }
			if tot := e.recover(); tot.Flagged != 1 || tot.RolledForward != 0 {
				t.Fatalf("recovery %+v; want the move flagged", tot)
			}
			if in, open := e.intent(); !open || !in.Flagged {
				t.Fatal("the intent isn't flagged")
			}
			e.checkRowsUnmoved(t, before)
			e.checkMoveCopies(t, mc)
		})
	}
}
