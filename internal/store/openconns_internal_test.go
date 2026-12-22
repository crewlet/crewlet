package store

import (
	"bytes"
	"database/sql"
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
		if got, want := <-reports, (report{2, closeWaitReport}); got != want {
			t.Errorf("the first report = %+v, want %+v", got, want)
		}
		o.leave()
		if got, want := <-reports, (report{1, 2 * closeWaitReport}); got != want {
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
		<-time.After(closeWaitReport + 1)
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
