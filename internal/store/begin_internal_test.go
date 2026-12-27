package store

import (
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// THE BEGIN ADAPTER HIDES NO INTERFACE OF THE DRIVER'S CONNECTION.
//
// database/sql chooses its exec, query and prepare paths from the OPTIONAL
// interfaces a connection implements, and a wrapper carries only the ones it
// declares — an embedded driver.Conn carries none of them. [beginModeConn]
// forwards the five the pinned driver has today, and the failure mode of a
// driver bump that adds a sixth (a value checker, a session resetter) is
// silent: every statement quietly takes a different path than the driver
// meant, with no error anywhere. This is the tripwire for that, and it is
// written against the DRIVER's own set rather than a list of names, so it
// starts failing the day the driver gains one rather than the day somebody
// thinks to look.
func TestTheBeginAdapterHidesNoInterfaceOfTheDriver(t *testing.T) {
	t.Parallel()
	if err := prepareTursoLibrary(); err != nil {
		t.Fatalf("prepare the driver's library: %v", err)
	}
	drv, err := registeredDriver()
	if err != nil {
		t.Fatalf("resolve the driver: %v", err)
	}

	raw, err := drv.Open(":memory:")
	if err != nil {
		t.Fatalf("open a raw connection: %v", err)
	}
	defer func() { _ = raw.Close() }()
	wrapped, err := (&beginModeDriver{inner: drv, conns: &openConns{}}).Open(":memory:")
	if err != nil {
		t.Fatalf("open a wrapped connection: %v", err)
	}
	defer func() { _ = wrapped.Close() }()

	for name, has := range map[string]func(driver.Conn) bool{
		"ExecerContext":      func(c driver.Conn) bool { _, ok := c.(driver.ExecerContext); return ok },
		"QueryerContext":     func(c driver.Conn) bool { _, ok := c.(driver.QueryerContext); return ok },
		"ConnPrepareContext": func(c driver.Conn) bool { _, ok := c.(driver.ConnPrepareContext); return ok },
		"ConnBeginTx":        func(c driver.Conn) bool { _, ok := c.(driver.ConnBeginTx); return ok },
		"Pinger":             func(c driver.Conn) bool { _, ok := c.(driver.Pinger); return ok },
		"NamedValueChecker":  func(c driver.Conn) bool { _, ok := c.(driver.NamedValueChecker); return ok },
		"SessionResetter":    func(c driver.Conn) bool { _, ok := c.(driver.SessionResetter); return ok },
		"Validator":          func(c driver.Conn) bool { _, ok := c.(driver.Validator); return ok },
	} {
		if has(raw) && !has(wrapped) {
			t.Errorf("the driver's connection implements driver.%s and the begin "+
				"adapter hides it: forward it in begin.go, or database/sql will "+
				"quietly take a different path for every statement", name)
		}
	}
}

// A WRITER THAT LOSES THE RACE FOR THE LOCK LOSES IT HAVING DONE NOTHING, so
// its retry is a wait and not a replay: the lock is taken at BEGIN, before the
// body runs. The other writer holds the lock until a BEGIN has been refused
// it, so the contention is staged and no machine's speed decides the case.
//
// Mutation: begin a write deferred. No BEGIN is refused, and the body meets
// the lock at its first write instead, once per attempt.
func TestAContendedWriteRunsItsBodyOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var holds atomic.Pointer[sql.Tx]
	hooks := &driverHooks{began: func(err error) {
		if classify(err) != causeLockTimeout {
			return
		}
		if other := holds.Swap(nil); other != nil {
			if err := other.Commit(); err != nil {
				t.Errorf("commit the other writer: %v", err)
			}
		}
	}}
	// SHORT: a BEGIN is refused once this has passed, and the case waits for
	// that refusal.
	db, err := OpenNode(ctx, filepath.Join(t.TempDir(), "begin.db"),
		Options{WrapDriver: hooks.wrap, BusyTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{`CREATE TABLE mine (v INTEGER)`, `CREATE TABLE theirs (v TEXT)`} {
		if _, err = db.SQL().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	other, err := db.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	defer func() { _ = other.Rollback() }()
	if _, err = other.ExecContext(ctx, `INSERT INTO theirs (v) VALUES ('first')`); err != nil {
		t.Fatalf("write as the other writer: %v", err)
	}
	holds.Store(other)

	bodies := 0
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		bodies++
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM mine`).Scan(&n); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO mine (v) VALUES (?)`, n)
		return err
	})
	if refused := holds.Load() == nil; err != nil || bodies != 1 || !refused {
		t.Errorf("the write = %v, its body run %d times, its BEGIN refused the lock: %t; "+
			"want it written by one run of its body, after a refusal", err, bodies, refused)
	}
}
