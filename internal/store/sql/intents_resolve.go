//go:build linux

package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

var (
	// ErrIntentOpen: the intent is open, so the start's recovery owns it; only a flagged one is
	// the operator's to resolve. Nothing was changed.
	ErrIntentOpen = errors.New("sql: the intent is open, so the next start's recovery ends it; only a flagged intent can be resolved")
	// ErrResolveKind: the intent isn't a save, a create or a move, the kinds this build can
	// end safely (ADR-0044, ADR-0045, ADR-0046). Nothing was changed.
	ErrResolveKind = errors.New("sql: this kind of intent can't be resolved by this build; see the runbook (Flagged intents: list and resolve)")
)

// Resolvable reports whether this build's resolve ends a flagged intent of kind (ADR-0044):
// a save or a create, which began nothing but the intent's row and its temp (a create's file
// is the scan's once the intent is gone and its destination vacated: ADR-0045), or a move,
// which began nothing but its row and whose rows' completion never ran (ADR-0046: its
// destination vacated too). Delete and restore began a trash record as well; each later
// slice extends resolve for its kind with that kind's rule.
func Resolvable(kind string) bool {
	return kind == IntentSave || kind == IntentCreate || kind == IntentMove
}

// ValidOpID reports whether opID has the format kind's op IDs have (32 lower-case hex digits,
// or a delete's trash stamp) and no control character, which a terminal would act on; list
// prints one that hasn't as <invalid op ID>.
func ValidOpID(kind, opID string) bool {
	return checkOpID(kind, opID) == nil && !strings.ContainsFunc(opID, unicode.IsControl)
}

// Resolve ends a flagged intent: the operator decided (ADR-0044, postelmd intents resolve).
// Its row goes: a save, a create or a move, the Resolvable kinds, began nothing else. A
// create's or a move's destination is also freed (freeDestination), in the same transaction. The paths it names are
// the scan's again. A bad op ID is ErrBadIntent, an open intent ErrIntentOpen, another
// kind ErrResolveKind, no intent ErrNoIntent; none changes anything. The caller handles the
// intent's temp first.
func (db *DB) Resolve(ctx context.Context, opID string, now time.Time) error {
	if !ValidOpID(IntentDelete, opID) {
		return fmt.Errorf("%w: no intent has an op ID like that", ErrBadIntent)
	}
	return db.intentTx(ctx, "resolve", func(tx *sql.Tx) error {
		var kind, state, payload string
		err := tx.QueryRowContext(ctx, "SELECT kind, state, payload FROM intents WHERE op_id = ?", opID).Scan(&kind, &state, &payload)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w (no intent has that op ID)", ErrNoIntent)
		case err != nil:
			return fmt.Errorf("sql: read an intent: %w", err)
		case !ValidOpID(kind, opID):
			return fmt.Errorf("%w: a %s op ID", ErrBadIntent, kind)
		case !Resolvable(kind):
			return ErrResolveKind
		case state != "flagged":
			return ErrIntentOpen
		}
		if err := freeDestination(ctx, tx, Intent{OpID: opID, Kind: kind, payload: []byte(payload)}, now); err != nil {
			return err
		}
		return staleAs(one(ctx, tx, "resolve an intent", "DELETE FROM intents WHERE op_id = ? AND state = 'flagged'", opID), ErrNoIntent)
	})
}

// freeDestination vacates every row on a flagged create's or move's destination, and under a
// move's, and releases every hold there (freeTree), as CompleteCreate and CompleteMove do, so
// the scan never takes the file there as the change of a row whose file went: it gives it its
// own ID, or a moved file's ID by rule 1 (ADR-0045, ADR-0046). A vacated row stays suspect:
// if its file is in fact there, the scan's rules 1 and 2 match it back. A move's source is
// left as it is: the move never changed a row there. A save has no destination.
func freeDestination(ctx context.Context, tx *sql.Tx, in Intent, now time.Time) error {
	var root BytePath
	switch in.Kind {
	case IntentCreate:
		var p CreateIntent
		if err := in.Decode(&p); err != nil {
			return err
		}
		root = p.Path
	case IntentMove:
		var p MoveIntent
		if err := in.Decode(&p); err != nil {
			return err
		}
		root = p.To
	default:
		return nil
	}
	return freeTree(ctx, tx, string(root), now)
}
