//go:build linux

package sql

import (
	"context"
	"errors"
	"testing"
)

// TestDropCreate (ADR-0050): the row on the destination stays only when the file there is its
// own by both signals, (device, inode) and hash; otherwise it is vacated, keeping its ID and
// generation. Either way the intent ends.
func TestDropCreate(t *testing.T) {
	cases := []struct {
		name    string
		hash    func(File) []byte
		stat    func(File) FileStat
		vacated bool
	}{
		{"both agree", func(f File) []byte { return f.SHA256 }, func(f File) FileStat { return f.Stat }, false},
		{"another hash", func(File) []byte { return sum(9) }, func(f File) FileStat { return f.Stat }, true},
		{"another inode", func(f File) []byte { return f.SHA256 }, func(f File) FileStat { s := f.Stat; s.Inode++; return s }, true},
		{"another device", func(f File) []byte { return f.SHA256 }, func(f File) FileStat { s := f.Stat; s.Device++; return s }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, rows := assigned(t)
			ctx := context.Background()
			a := rows["a.md"]
			must(t, db.Begin(ctx, opA, CreateIntent{Path: "a.md", NewSHA256: sum(5)}, t0))
			must(t, db.DropCreate(ctx, opA, c.hash(a), c.stat(a), t0))
			if in, err := db.Intents(ctx); err != nil || len(in) != 0 {
				t.Fatalf("intents %v (%v); want the create ended", in, err)
			}
			got, err := db.FileByID(ctx, a.ID)
			must(t, err)
			if got.Displaced() != c.vacated || got.Generation != a.Generation || (c.vacated && got.DisplacedFrom != "a.md") {
				t.Fatalf("a.md's row %+v; want vacated %v, its generation kept", got, c.vacated)
			}
		})
	}
}

// TestDropCreateRefusesAnotherKind: DropCreate ends only an open create; a save's intent is
// ErrNoIntent, and nothing changes.
func TestDropCreateRefusesAnotherKind(t *testing.T) {
	db, rows := assigned(t)
	ctx := context.Background()
	a := rows["a.md"]
	must(t, db.Begin(ctx, opA, aSave(a), t0))
	if err := db.DropCreate(ctx, opA, sum(9), FileStat{Inode: 90}, t0); !errors.Is(err, ErrNoIntent) {
		t.Fatalf("DropCreate of a save = %v, want ErrNoIntent", err)
	}
	if in, _ := db.Intents(ctx); len(in) != 1 {
		t.Fatal("the save's intent went")
	}
	if got, _ := db.FileByID(ctx, a.ID); got.Displaced() {
		t.Fatal("a refused DropCreate vacated a row")
	}
}
