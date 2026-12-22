package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
)

// A CLOSE THAT KEEPS WAITING SAYS SO, again and again, with how many
// connections it waits for, and still ends only with the last of them.
//
// Mutations, each red: report once alone; wait for nothing.
func TestACloseStillWaitingReportsWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var o openConns
		for range 2 {
			if err := o.enter("x.db"); err != nil {
				t.Fatal(err)
			}
		}
		o.refuse()
		if err := o.enter("x.db"); !errors.Is(err, ErrNoEstate) {
			t.Errorf("a connection opened after the refusal = %v, want ErrNoEstate", err)
		}
		type report struct {
			open   int
			waited time.Duration
		}
		reports, done := make(chan report), make(chan struct{})
		go func() {
			defer close(done)
			defer o.report(func(open int, waited time.Duration) { reports <- report{open, waited} })()
			o.wait()
		}()
		if got, want := <-reports, (report{2, CloseWaitReport}); got != want {
			t.Errorf("the first report = %+v, want %+v", got, want)
		}
		o.leave()
		if got, want := <-reports, (report{1, 2 * CloseWaitReport}); got != want {
			t.Errorf("the second report = %+v, want %+v", got, want)
		}
		select {
		case <-done:
			t.Error("the wait ended with a connection open")
		default:
		}
		o.leave()
		<-done
	})
}

// A PINNED WRITER'S RUNNING TRANSACTION IS WAITED FOR, AND SAID, though the
// close meets it while handing the writer's connection back, before its own
// wait for the count. It is the one connection counted: the pool's idle ones and
// a second writer's, idle too, have ended.
//
// Mutations, each red: start the report after the writers are handed back; end
// the pool's connections after them.
func TestACloseReportsATransactionOnAPinnedWriter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		logging.Configure(slog.LevelWarn, logging.FormatText, &out)
		defer logging.Configure(slog.LevelError, logging.FormatText, io.Discard)
		db, err := openEstate(t.Context(), EstateReplicated, filepath.Join(t.TempDir(), "x.db"), Options{pins: 2})
		if err != nil {
			t.Fatal(err)
		}
		w, err := db.Writer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		idle, err := db.Writer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		release, wrote, closed := make(chan struct{}), make(chan error, 1), make(chan error, 1)
		go func() { wrote <- w.Tx(t.Context(), func(*sql.Tx) error { <-release; return nil }) }()
		synctest.Wait()
		go func() { closed <- db.Close() }()
		// The bubble's clock moves only while everything in it is blocked, so
		// this fires after the close's first report and never beside it.
		<-time.After(CloseWaitReport + 1)
		synctest.Wait()
		if !strings.Contains(out.String(), "store_close_waiting") || !strings.Contains(out.String(), "connections=1") {
			t.Errorf("a close waiting on a pinned writer's transaction said %q, want "+
				"store_close_waiting naming one connection", out.String())
		}
		close(release)
		if err := errors.Join(<-wrote, <-closed, w.Close(), idle.Close()); err != nil {
			t.Errorf("the transaction, the close and the writer's own close: %v", err)
		}
	})
}

// stubDriver opens nothing real: its opens and its statements fail as told.
type stubDriver struct {
	refuseOpen bool
	// failAt is which session statement of a connection fails, from one.
	failAt int
}

var errStub = errors.New("the stub driver's own refusal")

func (d stubDriver) Open(string) (driver.Conn, error) {
	if d.refuseOpen {
		return nil, errStub
	}
	return &stubConn{failAt: d.failAt}, nil
}

type stubConn struct {
	driver.Conn
	failAt, ran int
}

func (c *stubConn) Close() error { return nil }

// QueryContext answers which file it is on, the one thing it is asked.
func (c *stubConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &stubRows{}, nil
}

// stubRows is PRAGMA database_list's answer of a database in memory.
type stubRows struct{ read bool }

func (*stubRows) Columns() []string { return []string{"seq", "name", "file"} }
func (*stubRows) Close() error      { return nil }

func (r *stubRows) Next(row []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	copy(row, []driver.Value{int64(0), "main", ""})
	return nil
}

func (c *stubConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	if c.ran++; c.ran == c.failAt {
		return nil, errStub
	}
	return driver.RowsAffected(0), nil
}

// A CONNECTION THAT NEVER OPENED IS NOT WAITED FOR. One left counted would hold
// every later close of its handle for ever.
//
// Mutations, each red: keep the count of an open the driver refused; leave a
// connection whose session statement failed open.
func TestAConnectionThatFailedToOpenIsNotCounted(t *testing.T) {
	t.Parallel()
	for name, drv := range map[string]stubDriver{
		"the driver refuses the open":       {refuseOpen: true},
		"the first session statement fails": {failAt: 1},
		"a later session statement fails":   {failAt: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := &openConns{}
			c := &connector{drv: &beginModeDriver{inner: drv, conns: o}, path: memoryPath, open: o,
				session: []string{"one", "two", "three"}}
			if _, err := c.Connect(t.Context()); !errors.Is(err, errStub) {
				t.Fatalf("connect = %v, want the driver's refusal", err)
			}
			if o.open != 0 {
				t.Errorf("%d connections are counted open, want none", o.open)
			}
		})
	}
}

// openGate holds every connection it opens, once armed, between the driver's
// open and its caller.
type openGate struct {
	driver.Driver
	held chan struct{}
}

func (g *openGate) wrap(d driver.Driver) driver.Driver { g.Driver = d; return g }

func (g *openGate) Open(name string) (driver.Conn, error) {
	conn, err := g.Driver.Open(name)
	if g.held != nil {
		<-g.held
	}
	return conn, err
}

// A WRITER DRAWN AS ITS HANDLE CLOSES IS HANDED BACK by the close, which would
// otherwise wait for ever on a connection its new owner has no reason to close.
//
// Mutation, red: record the writer once its connection is drawn.
func TestAWriterDrawnAsItsHandleClosesIsHandedBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := &openGate{}
		db, err := openEstate(t.Context(), EstateReplicated, filepath.Join(t.TempDir(), "x.db"),
			Options{pins: 1, WrapDriver: gate.wrap})
		if err != nil {
			t.Fatal(err)
		}
		// Nothing idle, so the writer's connection is one opened for it.
		db.sql.SetMaxIdleConns(0)
		gate.held = make(chan struct{})
		var w *Writer
		drawn, closed := make(chan error, 1), make(chan error, 1)
		go func() {
			var err error
			w, err = db.Writer(t.Context())
			drawn <- err
		}()
		synctest.Wait()
		go func() { closed <- db.Close() }()
		synctest.Wait()
		if len(closed) != 0 {
			t.Error("the close returned with a writer's connection still opening")
		}
		close(gate.held)
		if err := errors.Join(<-drawn, <-closed); err != nil {
			t.Fatalf("the draw and the close: %v", err)
		}
		if err := w.Tx(t.Context(), func(*sql.Tx) error { return nil }); !errors.Is(err, ErrNoEstate) {
			t.Errorf("a transaction on it = %v, want ErrNoEstate", err)
		}
		if err := w.Close(); err != nil {
			t.Errorf("its owner's Close: %v", err)
		}
	})
}

// A CLOSE TAKES A PINNED CONNECTION BETWEEN ATTEMPTS, NEVER UNDER ONE: an
// attempt queued for the write lock, its connection in hand and its BEGIN not
// yet sent, runs to its end, and the next answers ErrNoEstate.
//
// Mutation, red: hand the connection back without the writer's turn.
func TestACloseLetsAPinnedWritersAttemptBegin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db, err := openEstate(t.Context(), EstateReplicated, filepath.Join(t.TempDir(), "x.db"), Options{pins: 1})
		if err != nil {
			t.Fatal(err)
		}
		w, err := db.Writer(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		ahead, wrote, closed := make(chan error, 1), make(chan error, 1), make(chan error, 1)
		go func() { ahead <- db.Tx(t.Context(), func(*sql.Tx) error { <-release; return nil }) }()
		synctest.Wait()
		go func() { wrote <- w.Tx(t.Context(), func(*sql.Tx) error { return nil }) }()
		synctest.Wait()
		go func() { closed <- db.Close() }()
		synctest.Wait()
		close(release)
		if err := <-wrote; err != nil {
			t.Errorf("the attempt the close met = %v, want it to run to its end", err)
		}
		if err := errors.Join(<-ahead, <-closed); err != nil {
			t.Errorf("the transaction ahead of it and the close: %v", err)
		}
		if err := w.Tx(t.Context(), func(*sql.Tx) error { return nil }); !errors.Is(err, ErrNoEstate) {
			t.Errorf("the next transaction = %v, want ErrNoEstate", err)
		}
	})
}

// EVERY CLOSE OF THE REPLICATED ESTATE HOLDS ITS NODE'S SLOT UNTIL THE FILE HAS
// NO READER, so a second one, which finds the slot empty, waits for the first
// rather than answering that nothing reads the file.
//
// Mutations, each red: give the slot's lock back before the close, in each of
// the three.
func TestACloseOfTheReplicatedEstateHoldsItsSlot(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]func(node, replicated *DB) error{
		"the node's close of it":    func(node, _ *DB) error { return node.CloseReplicated() },
		"the node's own close":      func(node, _ *DB) error { return node.Close() },
		"the estate's own handle's": func(_, replicated *DB) error { return replicated.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				node, err := OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"), Options{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = node.Close() }()
				replicated, err := node.OpenReplicated(t.Context(), 1)
				if err != nil {
					t.Fatal(err)
				}
				release, read := make(chan struct{}), make(chan error, 1)
				go func() {
					read <- replicated.Read(t.Context(), func(*sql.Tx) error { <-release; return nil })
				}()
				synctest.Wait()
				closed := make(chan error, 1)
				go func() { closed <- first(node, replicated) }()
				synctest.Wait()
				if node.slot.mu.TryLock() {
					node.slot.mu.Unlock()
					t.Error("the slot is free with a read still on the file")
				}
				close(release)
				if err := errors.Join(<-read, <-closed); err != nil {
					t.Errorf("the read and the close: %v", err)
				}
			})
		})
	}
}

// A FAILED OPEN GIVES THE FILE'S LOCK BACK ONLY ONCE NOTHING READS IT: a
// migration cut short may still be rolling back on a connection of its own.
//
// Mutation, red: close the pool alone.
func TestAFailedOpenWaitsForItsConnections(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.db")
		var counted driver.Driver
		var beside driver.Conn
		refused := errors.New("the migration's own failure")
		hooks := &driverHooks{begin: func(context.Context) (err error) {
			if beside == nil {
				if beside, err = counted.Open(path); err != nil {
					return err
				}
			}
			return refused
		}}
		opened := make(chan error, 1)
		go func() {
			_, err := openEstate(t.Context(), EstateReplicated, path, Options{
				WrapDriver: func(d driver.Driver) driver.Driver { counted = d; return hooks.wrap(d) }})
			opened <- err
		}()
		synctest.Wait()
		if len(opened) != 0 {
			t.Fatalf("the open returned (%v) with a connection still on the file", <-opened)
		}
		if err := beside.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-opened; !errors.Is(err, refused) {
			t.Errorf("the open = %v, want the migration's failure", err)
		}
	})
}
