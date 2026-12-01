//go:build linux

package intents

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joaoheytor/PostelMD/internal/store/fs"
	sqlstore "github.com/joaoheytor/PostelMD/internal/store/sql"
	"github.com/joaoheytor/PostelMD/internal/vault"
)

// v01Stamp is the stamp folder of an item deleted under v0.1, 30 days before the upgrade.
const v01Stamp = "20261019T090000.000000000Z"

// dueEnv is a move env whose upgrade at t0 imported v01Stamp/v01.md, deleted 30 days before,
// and in which keep.md was deleted at t0 (stampA) and the folder other a second later (stampB).
func dueEnv(t *testing.T) *env {
	t.Helper()
	files := map[string]string{vault.TrashDir + "/" + v01Stamp + "/v01.md": "v01"}
	for p, c := range moveFiles {
		files[p] = c
	}
	e := newEnvImporting(t, files, []sqlstore.TrashImport{{OpID: v01Stamp, Name: "v01.md", Kind: "file", DeletedAt: t0.Add(-30 * 24 * time.Hour)}})
	s, _ := e.deleter()
	_, err := s.Delete(ctx, "keep.md")
	must(t, err)
	s.now = func() time.Time { return t0.Add(time.Second) }
	_, err = s.Delete(ctx, "other")
	must(t, err)
	return e
}

// TestTheJobPurgesWhatIsDue: a round purges each trashed record once its clock plus 7 days has
// passed, and nothing before: an item deleted under v0.1 a month before the upgrade survives
// the first v0.2 hour (its clock starts at the import, ADR-0031), and goes with the items
// deleted at the upgrade's time, at exactly the removesAt the list showed.
func TestTheJobPurgesWhatIsDue(t *testing.T) {
	e := dueEnv(t)
	items, _, err := NewSaver(e.db, e.v).ListTrash(ctx, 10)
	must(t, err)
	removes := map[string]time.Time{}
	for _, it := range items {
		removes[it.ID] = *it.RemovesAt
	}
	week := 7 * 24 * time.Hour
	for _, step := range []struct {
		at   time.Duration
		left []string
	}{
		{time.Hour, []string{v01Stamp, stampA, stampB}},
		{week - time.Millisecond, []string{v01Stamp, stampA, stampB}},
		{week, []string{stampB}},
		{week + time.Second, nil},
	} {
		p := e.purger()
		p.now = func() time.Time { return t0.Add(step.at) }
		tot, err := p.Round(ctx)
		must(t, err)
		recs := e.records()
		if len(recs) != len(step.left) {
			t.Fatalf("at t0+%v: round %+v, records %v; want %v left", step.at, tot, recs, step.left)
		}
		for _, id := range step.left {
			if recs[id].State != "trashed" || !e.exists(vault.TrashDir+"/"+id) {
				t.Fatalf("at t0+%v: %s's record %+v; want it trashed, its entry there", step.at, id, recs[id])
			}
			if !t0.Add(step.at).Before(removes[id]) {
				t.Fatalf("at t0+%v: %s is left though the list said it goes at %v", step.at, id, removes[id])
			}
		}
	}
	if ev := e.audits(t, "trash.purged"); len(ev) != 3 || ev[0]["trigger"] != "schedule" {
		t.Fatalf("audit events %v; want three purges by the schedule", ev)
	}
	e.checkNoNames(t, "v01.md", "other")
}

// TestTheJobRunsNowThenHourlyAndStops: the job's first round runs at once, not an interval
// later; later rounds follow the interval; stop cancels it and waits for it, also while it
// waits for its next round.
func TestTheJobRunsNowThenHourlyAndStops(t *testing.T) {
	for _, every := range []time.Duration{time.Hour, time.Millisecond} {
		e := newMoveEnv(t)
		p := e.purger()
		p.every = every
		rounds := make(chan struct{}, 8)
		p.afterRound = func() {
			select {
			case rounds <- struct{}{}:
			default:
			}
		}
		stop := p.Start(ctx)
		t.Cleanup(stop) // a second call is a no-op: cancel and Wait are idempotent
		want := 1
		if every < time.Hour {
			want = 3
		}
		for i := range want {
			select {
			case <-rounds:
			case <-time.After(hangGuard):
				t.Fatalf("every %v: round %d never ran", every, i+1)
			}
		}
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(hangGuard):
			t.Fatalf("every %v: stop never returned", every)
		}
	}
}

// hangGuard bounds a wait that should end at once: a generous limit against a hang, never a
// timing assertion (CLAUDE.md, Testing conventions).
const hangGuard = time.Minute

// failingRemove is a vault hook that fails a removal in the trash, the first after skip, as an
// EIO or EACCES would.
type failingRemove struct {
	failed bool
	skip   int
}

func (f *failingRemove) Before(op fs.Op) error {
	if op.Kind == fs.OpRemove && strings.HasPrefix(op.Path, vault.TrashDir+"/") && !f.failed {
		if f.skip > 0 {
			f.skip--
			return nil
		}
		f.failed = true
		return errors.New("injected I/O error")
	}
	return nil
}

func (*failingRemove) After(fs.Op, error) {}

// TestTheJobResumesAFailedPurge: a purge whose removal fails leaves its record purging (not
// listed, a restore or a purge of it 409), logs an error without a path, and the next round
// resumes it.
func TestTheJobResumesAFailedPurge(t *testing.T) {
	c := deleteCases[1]
	e, before := trashedEnv(t, c)
	_ = e.v.Close()
	var err error
	e.v, err = vault.Open(e.dir, fs.WithHook(&failingRemove{}))
	must(t, err)
	t.Cleanup(func() { _ = e.v.Close() })
	p := e.purger()
	p.now = func() time.Time { return t0.Add(8 * 24 * time.Hour) }
	tot, err := p.Round(ctx)
	must(t, err)
	if tot.Failed != 1 || e.records()[stampA].State != "purging" || !strings.Contains(e.logs.String(), `"level":"ERROR"`) {
		t.Fatalf("round %+v, record %+v; want the purge failed, its record purging, an error logged", tot, e.records()[stampA])
	}
	if err := p.PurgeTrashed(ctx, stampA); !errors.Is(err, vault.ErrTrashBusy) {
		t.Fatalf("purge of a purging record = %v, want ErrTrashBusy", err)
	}
	tot, err = p.Round(ctx)
	must(t, err)
	if ev := e.audits(t, "trash.purged"); tot.Resumed != 1 || len(ev) != 1 || ev[0]["trigger"] != "resume" {
		t.Fatalf("round %+v, audit events %v; want the purge resumed", tot, ev)
	}
	e.checkPurged(t, c, before)
	e.checkNoNames(t)
}

// TestTheJobSkipsAReadOnlyVault: a read-only vault (ADR-0037) isn't purged: the round changes
// nothing and says so.
func TestTheJobSkipsAReadOnlyVault(t *testing.T) {
	c := deleteCases[0]
	e, _ := trashedEnv(t, c)
	e.v.SetReadOnly()
	p := e.purger()
	p.now = func() time.Time { return t0.Add(8 * 24 * time.Hour) }
	if _, err := p.Round(ctx); !errors.Is(err, vault.ErrReadOnly) {
		t.Fatalf("round on a read-only vault = %v", err)
	}
	if err := p.PurgeTrashed(ctx, stampA); !errors.Is(err, vault.ErrReadOnly) {
		t.Fatalf("purge on a read-only vault = %v", err)
	}
	if n, b, err := p.EmptyTrash(ctx); !errors.Is(err, vault.ErrReadOnly) || n != 0 || b != 0 {
		t.Fatalf("emptying a read-only vault's trash = %d, %d, %v", n, b, err)
	}
	e.checkInTrash(t, c)
	// The job logs it once, however many rounds see it.
	rounds := make(chan struct{}, 8)
	p.every = time.Millisecond
	p.afterRound = func() {
		select {
		case rounds <- struct{}{}:
		default:
		}
	}
	stop := p.Start(ctx)
	t.Cleanup(stop)
	for i := range 3 {
		select {
		case <-rounds:
		case <-time.After(hangGuard):
			t.Fatalf("round %d never ran", i+1)
		}
	}
	stop()
	if n := strings.Count(e.logs.String(), "the trash purge doesn't run"); n != 1 {
		t.Fatalf("the read-only warning logged %d times, want once", n)
	}
	e.checkInTrash(t, c)
}

// TestTheJobExpiresRecoveryCopies: a round removes the recovery/ copies older than 7 days,
// except those of an intent still open or flagged (ADR-0049), and keeps newer ones.
func TestTheJobExpiresRecoveryCopies(t *testing.T) {
	e := newEnv(t)
	e.saveIntent()
	must(t, e.db.Flag(ctx, opA))
	const dropped, fresh = "fedcba9876543210fedcba9876543210", "00000000000000000000000000000001"
	for name, age := range map[string]time.Duration{opA: 30 * 24 * time.Hour, dropped: 7*24*time.Hour + time.Second, fresh: 7*24*time.Hour - time.Second} {
		dir := filepath.Join(e.state, "recovery", name)
		must(t, os.MkdirAll(dir, 0o700))
		must(t, os.WriteFile(filepath.Join(dir, "temp"), []byte("edit"), 0o600))
		must(t, os.Chtimes(dir, t0.Add(-age), t0.Add(-age)))
	}
	tot, err := e.purger().Round(ctx)
	must(t, err)
	if tot.Copies != 1 || len(e.copiesOf(dropped)) != 0 || len(e.copiesOf(opA)) != 1 || len(e.copiesOf(fresh)) != 1 {
		t.Fatalf("round %+v; want only the dropped intent's old copies gone", tot)
	}
}
