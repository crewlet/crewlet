package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	turso "turso.tech/database/tursogo"
)

// TWO HANDLES ON ONE FILE MIGRATE IT ONCE, the second waiting for the first.
//
// Two overlapping runs both apply what neither found in the ledger (the first
// then fails with `table crewlet_events already exists`), so a run holds its
// FILE's lock from before it reads the ledger until its last file commits.
//
// NO WALL CLOCK DECIDES IT: the first handle is held at the BEGIN of its first
// file and the lock the second run would take is asked whether it is free; two
// opens left to race prove nothing. Only then is the second opened and the
// first let go. The lock must be the claim's, shared per file.
//
// Mutation: drop [DB.migrate]'s lock, or take one per handle: it reads free.
func TestTwoHandlesOnOneFileMigrateItOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "shared.db")
	held := newBeginGate(true)
	t.Cleanup(held.open)

	first := openAsync(ctx, path, Options{WrapDriver: held.wrap})
	held.waitReached(t, "the first handle's migration")

	locksHeld.mu.Lock()
	claim := locksHeld.by[path]
	locksHeld.mu.Unlock()
	if claim == nil {
		t.Fatal("the first handle is migrating a file this process holds no claim on")
	}
	if running := claim.migrations(); running.TryLock() {
		running.Unlock()
		t.Fatal("the first handle is part way through migrating the file and is not " +
			"holding the file's claim lock ([fileLock.migrations]) — the lock a " +
			"second handle on the file takes before it reads the ledger")
	}

	second := openAsync(ctx, path, Options{})
	held.open()
	for name, opened := range map[string]chan openResult{"first": first, "second": second} {
		got := <-opened
		if got.err != nil {
			t.Fatalf("the %s handle on one file: %v", name, got.err)
		}
		applied, err := got.db.AppliedMigrations(ctx)
		_ = got.db.Close()
		if err != nil {
			t.Fatalf("the %s handle's ledger: %v", name, err)
		}
		if want := SchemaVersions(EstateNode); !slices.Equal(applied, want) {
			t.Errorf("the %s handle reads the ledger as %v, want the sequence "+
				"applied once: %v", name, applied, want)
		}
	}
}

// TWO FILES MIGRATE AT THE SAME TIME, because nothing about one file's ledger
// can race another's.
//
// The lock is the FILE's: a process-wide one would queue every store a process
// opens behind DDL that cannot race its own. The first file is held at its first
// BEGIN and the second must reach ITS first BEGIN meanwhile. The wait is
// BOUNDED, or a lock wider than one file would hang the package, not fail it.
//
// Mutation: put the process-wide mutex back, and the second run never begins
// inside the bound.
func TestMigrationsOfDifferentFilesRunTogether(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	held, watched := newBeginGate(true), newBeginGate(false)
	t.Cleanup(held.open)

	first := openAsync(ctx, filepath.Join(t.TempDir(), "first.db"), Options{WrapDriver: held.wrap})
	held.waitReached(t, "the first file's migration")
	second := openAsync(ctx, filepath.Join(t.TempDir(), "second.db"), Options{WrapDriver: watched.wrap})

	select {
	case <-watched.reached:
	case <-time.After(migrationStartBound):
		t.Errorf("the second file's migration did not begin within %v while the "+
			"first file's was held: one file's migration is waiting on another's, "+
			"which nothing about either ledger needs", migrationStartBound)
	}
	held.open()
	for name, opened := range map[string]chan openResult{"first": first, "second": second} {
		got := <-opened
		if got.err != nil {
			t.Fatalf("the %s file: %v", name, got.err)
		}
		_ = got.db.Close()
	}
}

// migrationStartBound is how long a run on an idle file may take to reach its
// first migration's BEGIN: a lock, a pool, a ping and one read of an empty
// ledger, which is milliseconds even under the race detector on a saturated
// runner. Ten seconds is the same order of headroom [waitForWaiters] allows
// for the write queue, and short enough that a regression fails here naming
// the cause rather than at the package's timeout.
const migrationStartBound = 10 * time.Second

// openResult is one asynchronous [OpenNode]'s answer.
type openResult struct {
	db  *DB
	err error
}

// openAsync opens a node's store at path on its own goroutine, so a test can
// act while the open is held part way through.
func openAsync(ctx context.Context, path string, opts Options) chan openResult {
	out := make(chan openResult, 1)
	go func() {
		db, err := OpenNode(ctx, path, opts)
		out <- openResult{db: db, err: err}
	}()
	return out
}

// beginGate notes the FIRST transaction a pool begins — on a fresh file, the
// first migration's, since nothing before the migration begins one — and,
// when it holds, keeps that BEGIN from reaching the driver until it is
// opened. Held there, a migration has read its ledger and holds no lock of the
// driver's, so whatever else is running is held by the store's locks alone.
type beginGate struct {
	holds   bool
	reached chan struct{}
	once    sync.Once
	opened  chan struct{}
	release sync.Once
}

func newBeginGate(holds bool) *beginGate {
	return &beginGate{holds: holds, reached: make(chan struct{}), opened: make(chan struct{})}
}

// open lets a held BEGIN through. Idempotent, so a test can register it as a
// cleanup and still open the gate itself.
func (g *beginGate) open() { g.release.Do(func() { close(g.opened) }) }

// waitReached waits for the gated BEGIN, bounded for the reason
// [migrationStartBound] gives.
func (g *beginGate) waitReached(t *testing.T, what string) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(migrationStartBound):
		t.Fatalf("%s did not begin within %v", what, migrationStartBound)
	}
}

func (g *beginGate) wrap(d driver.Driver) driver.Driver {
	return (&driverHooks{begin: g.begin}).wrap(d)
}

// begin is called on every BEGIN, and only the first is noted or held.
func (g *beginGate) begin(ctx context.Context) error {
	first := false
	g.once.Do(func() {
		first = true
		close(g.reached)
	})
	if !first || !g.holds {
		return nil
	}
	select {
	case <-g.opened:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A MIGRATION THAT FAILS SAYS WHICH FILE, AFTER WHICH, AND HOW, in closed values
// beside the driver's words: a report of it may name the failure and nothing of
// the rows that caused it. The driver's mark decides the class, and the volume
// mark's errno: a busy file, a quota spent and a read-only volume are the
// host's, and the page-limit mark ([ErrFull]), which no full disk carries, is
// not. A full volume is the host's too
// (TestAMigrationRefusedOnAFullVolumeIsTheHosts, on a real refusal).
//
// Mutation: read the class off the error's text, count From from the files
// this run applied alone, read ErrFull as the host's or a quota as not, and a
// case goes red.
func TestAFailedMigrationSaysWhichAfterWhichAndHow(t *testing.T) {
	t.Parallel()
	files := SchemaVersions(EstateNode)
	if len(files) < 3 {
		t.Fatalf("the node estate has %d files", len(files))
	}
	// As the driver words it, through the mark every connection passes.
	volume := func(kind string) error {
		return volumeMarkOf("/v/node.db").of(fmt.Errorf("%w: I/O error (pwritev): %s", turso.ErrTursoGeneric, kind))
	}
	for name, c := range map[string]struct {
		refusal error
		want    MigrationFailure
	}{
		"a constraint":       {fmt.Errorf("%w: UNIQUE constraint failed: acme_payroll.salary", turso.ErrTursoConstraint), MigrationConstraint},
		"a statement":        {fmt.Errorf("%w: no such column: jane_doe", turso.ErrTursoGeneric), MigrationStatement},
		"a misuse":           {turso.ErrTursoMisuse, MigrationMisuse},
		"a busy file":        {turso.ErrTursoBusy, MigrationEnvironment},
		"a quota spent":      {volume("quota exceeded"), MigrationEnvironment},
		"a read-only volume": {volume("read-only filesystem or storage medium"), MigrationEnvironment},
		"a page limit":       {fmt.Errorf("%w: page limit", ErrFull), MigrationOther},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var begins atomic.Int32
			hooks := &driverHooks{begin: func(context.Context) error {
				if begins.Add(1) == 3 {
					return c.refusal
				}
				return nil
			}}
			_, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{WrapDriver: hooks.wrap})
			var failed *MigrationError
			if !errors.As(err, &failed) {
				t.Fatalf("open = %v, want a *MigrationError", err)
			}
			if failed.Estate != EstateNode || failed.Version != files[2] || failed.From != migrationNumber(files[1]) ||
				failed.Failure != c.want {
				t.Errorf("failed = %+v, want %s after %d, %s", failed, files[2], migrationNumber(files[1]), c.want)
			}
			if !errors.Is(err, c.refusal) {
				t.Errorf("the driver's error was not kept: %v", err)
			}
		})
	}
}
