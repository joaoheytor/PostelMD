//go:build linux

package intents

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// SaveStore is the database a save, a create, a move, a delete or a restore from the trash
// works on: a *sqlstore.DB (tests watch its calls).
type SaveStore interface {
	Intents(ctx context.Context) ([]sqlstore.Intent, error)
	FileByPath(ctx context.Context, path string) (sqlstore.File, error)
	ApplyScan(ctx context.Context, now time.Time, units [][]sqlstore.Change) ([]bool, error)
	Begin(ctx context.Context, opID string, p sqlstore.Payload, now time.Time) error
	Drop(ctx context.Context, opID string) error
	CompleteSave(ctx context.Context, opID string, stat sqlstore.FileStat) error
	CompleteCreate(ctx context.Context, opID string, stat sqlstore.FileStat, now time.Time) (string, error)
	DropCreate(ctx context.Context, opID string, now time.Time) error
	FilesUnder(ctx context.Context, root string) ([]sqlstore.File, error)
	CompleteMove(ctx context.Context, opID string, stats map[string]sqlstore.FileStat, now time.Time) error
	TrashRecords(ctx context.Context) ([]sqlstore.TrashRecord, error)
	BeginDelete(ctx context.Context, opID string, p sqlstore.DeleteIntent, item sqlstore.NewTrashItem, now time.Time) error
	CompleteDelete(ctx context.Context, opID string, now time.Time) error
	BeginRestore(ctx context.Context, opID string, p sqlstore.RestoreIntent, now time.Time) error
	CompleteRestore(ctx context.Context, opID string, files []sqlstore.NewFile, now time.Time) error
}

// Saver saves, creates, moves, deletes and restores notes under intents (ADR-0033's save,
// create, move or rename, delete, and restore from the trash; Create is in creator.go, Move in
// mover.go, Delete in deleter.go, RestoreTrashed in restore.go) once the vault's file IDs are
// assigned.
type Saver struct {
	db  SaveStore
	v   *vault.Vault
	now func() time.Time
	// newOpID makes an op ID; tests fix it. afterTemp, in tests only, runs after the temp is
	// durable, before the re-stat (a create's, before its rename; a move's, which has no temp,
	// after its intent, before its rename).
	newOpID   func() (string, error)
	afterTemp func()
}

// NewSaver returns the saver of v, whose rows are in db.
func NewSaver(db SaveStore, v *vault.Vault) *Saver {
	return &Saver{db: db, v: v, now: time.Now, newOpID: randomOpID}
}

func randomOpID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Save replaces note p with content if it is still at base, as vault.Save does (the same
// answers: a conflict carries the note as it is, equal bytes answer their revision whatever
// the base, a missing note is ErrNotFound and is never created), under an intent and the
// vault mutex from the check to the completion (ADR-0033's save steps 1 to 7). A path with
// no row yet is ErrBusy: the handler's read hook gives a new file its ID first, and the save
// never invents one. An error after the rename leaves the intent open for the next start's
// recovery, which rolls it forward or drops it; any earlier one ends it here. Until then the
// note is the intent's: every save of it is ErrBusy (claimed). Once the mutex is held the
// save no longer follows ctx, so a client that goes away doesn't leave an intent behind.
func (s *Saver) Save(ctx context.Context, p string, base vault.Rev, content []byte) (vault.Rev, error) {
	if len(content) > vault.MaxNoteSize {
		return "", vault.ErrTooLarge
	}
	var rev vault.Rev
	err := s.v.Locked(ctx, func() error {
		var err error
		rev, err = s.save(context.WithoutCancel(ctx), p, base, content)
		return err
	})
	return rev, err
}

func (s *Saver) save(ctx context.Context, p string, base vault.Rev, content []byte) (vault.Rev, error) {
	if err := s.claimed(ctx, p); err != nil {
		return "", err
	}
	cur, st, perm, row, err := s.check(ctx, p)
	if err != nil {
		return "", err
	}
	if bytes.Equal(cur, content) {
		return vault.RevOf(cur), nil
	}
	if vault.RevOf(cur) != base {
		return "", &vault.ConflictError{Current: cur, Rev: vault.RevOf(cur)}
	}
	opID, err := s.newOpID()
	if err != nil {
		return "", err
	}
	newSum := sha256.Sum256(content)
	err = s.db.Begin(ctx, opID, sqlstore.SaveIntent{FileID: row.ID, Path: sqlstore.BytePath(p), BaseGeneration: row.Generation,
		BaseSHA256: row.SHA256, NewSHA256: newSum[:], Stat: fileStat(st)}, s.now())
	if err != nil {
		return "", err
	}
	if err := s.v.WriteTemp(opID, content, perm); err != nil {
		return "", s.drop(ctx, opID, err)
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	now, on, err := s.v.StatPath(p)
	if err != nil {
		return "", s.drop(ctx, opID, err)
	}
	if !on || now != st {
		return "", s.raced(ctx, opID, p)
	}
	if err := s.v.RenameTemp(opID, p); err != nil {
		return "", s.drop(ctx, opID, err)
	}
	if err := s.v.SyncSaved(p); err != nil {
		return "", err
	}
	after, on, err := s.v.StatPath(p)
	if err == nil && !on {
		err = fmt.Errorf("%w: the note went right after its save", vault.ErrNotFound)
	}
	if err != nil {
		return "", err
	}
	if err := s.db.CompleteSave(ctx, opID, fileStat(after)); err != nil {
		return "", err
	}
	return vault.RevOf(content), nil
}

// claimed is ErrBusy when an open or flagged intent names one of paths, a path under one, or
// a path above one: an intent's paths, and everything under them, are the intent's until the
// next start's recovery or the operator ends it (ADR-0033's Common rules), so a save never
// records its bytes as an outside change over it, a create never gives it a row, and a move
// never takes a folder that holds one, nor puts an item over one. While the server runs, only
// an operation that failed and couldn't end its intent (an error after its rename, or a
// failed drop) leaves one. An intent whose payload doesn't decode names no path, as for the
// scan.
func (s *Saver) claimed(ctx context.Context, paths ...string) error {
	in, err := s.db.Intents(ctx)
	if err != nil {
		return err
	}
	for _, i := range in {
		roots, err := i.Roots()
		if err != nil {
			continue
		}
		for _, r := range roots {
			for _, p := range paths {
				if sqlstore.Under(p, r) || sqlstore.Under(r, p) {
					return fmt.Errorf("%w: an unfinished operation holds the note until the next start", vault.ErrBusy)
				}
			}
		}
	}
	return nil
}

// check reads note p and its row (ADR-0033's save step 1). Bytes that differ from the row's
// hash are recorded first as an outside change (generation + 1, its own transaction), so the
// row it returns describes the note as read.
func (s *Saver) check(ctx context.Context, p string) ([]byte, fs.Stat, uint32, sqlstore.File, error) {
	cur, st, perm, err := s.v.ReadForSave(p)
	if err != nil {
		return nil, fs.Stat{}, 0, sqlstore.File{}, err
	}
	row, err := s.db.FileByPath(ctx, p)
	if errors.Is(err, sqlstore.ErrNoFile) {
		err = fmt.Errorf("%w: the file has no ID yet", vault.ErrBusy)
	}
	if err != nil {
		return nil, fs.Stat{}, 0, sqlstore.File{}, err
	}
	row, err = s.recordOutside(ctx, row, cur, st)
	return cur, st, perm, row, err
}

// recordOutside records note bytes b, read with stat st, as an outside change of row when
// they aren't the row's: generation + 1, their hash and stat. A row that changed meanwhile
// (only a writer ignoring the instance lock can do that, since the scan commits under the
// vault mutex) is ErrBusy.
func (s *Saver) recordOutside(ctx context.Context, row sqlstore.File, b []byte, st fs.Stat) (sqlstore.File, error) {
	sum := sha256.Sum256(b)
	if bytes.Equal(row.SHA256, sum[:]) {
		return row, nil
	}
	u := sqlstore.UpdateFile{Row: sqlstore.Row{ID: row.ID, Path: row.Path, Generation: row.Generation}, NewPath: row.Path,
		SHA256: sum[:], Stat: fileStat(st), Bump: true}
	applied, err := s.db.ApplyScan(ctx, s.now(), [][]sqlstore.Change{{u}})
	if err != nil {
		return row, err
	}
	if !applied[0] {
		return row, fmt.Errorf("%w: the file's row changed while it was read", vault.ErrBusy)
	}
	row.Generation, row.SHA256, row.Stat = row.Generation+1, sum[:], fileStat(st)
	return row, nil
}

// drop ends a save or a create that failed before its rename: its temp removed, then the intent dropped
// (ADR-0033's drop). cause is the failure the caller answers.
func (s *Saver) drop(ctx context.Context, opID string, cause error) error {
	if err := s.v.RemoveTemp(opID); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, s.db.Drop(ctx, opID))
}

// raced is the re-stat seeing note p changed after the check (step 4): the temp removed and
// the intent dropped, then the note read again and its change recorded, so the 412 carries
// the note as it is now (a note that went is ErrNotFound). Nothing is copied: the client gets
// that answer and keeps its draft, so ADR-0033's "drop, keeping the temp" is recovery's only,
// for a save that never answered.
func (s *Saver) raced(ctx context.Context, opID, p string) error {
	if err := s.drop(ctx, opID, nil); err != nil {
		return err
	}
	cur, _, _, _, err := s.check(ctx, p)
	if err != nil {
		return err
	}
	return &vault.ConflictError{Current: cur, Rev: vault.RevOf(cur)}
}
