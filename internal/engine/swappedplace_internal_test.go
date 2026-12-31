package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// atLine runs do inside the write of the first line that holds a mark, so a case acts at that
// very point of what it drives.
type atLine struct {
	mark []byte
	once sync.Once
	do   func()
	next io.Writer
}

func (w *atLine) Write(p []byte) (int, error) {
	if bytes.Contains(p, w.mark) {
		w.once.Do(w.do)
	}
	return w.next.Write(p)
}

// onLine has do run as the process says line, and answers whether it has. The log is the
// process's, so no such case runs beside another.
func onLine(t *testing.T, line string, do func()) (said func() bool) {
	t.Helper()
	ran := false
	logging.Configure(slog.LevelInfo, logging.FormatJSON,
		&atLine{mark: []byte(`"` + line + `"`), do: func() { ran = true; do() }, next: &stopLineBuffer{}})
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	return func() bool { return ran }
}

// standWhereTheirRowsDo holds every log's runner to the file that is open now.
func standWhereTheirRowsDo(t *testing.T, s *stateLog) {
	t.Helper()
	for _, running := range s.running() {
		at, _, _, err := statelog.CursorFor(t.Context(), s.estate().Reader(), running.spec.Name)
		if err != nil || running.runner.Reached() != at {
			t.Errorf("%s: its runner says %s over rows at %s (%v)", running.spec.Name, running.runner.Reached(), at, err)
		}
	}
}

// swapRig is a node about to put a file in place that ends before the last page it wrote, on a
// log that asked for no such thing.
type swapRig struct {
	e     *Engine
	back  *Backends
	s     *stateLog
	older string // the copy, from before that page
	page  string
	first string // a page the copy has
	own   statelog.Position
}

func (n *swapRig) read(t *testing.T) error {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := n.e.Pages().Get(ctx, n.page, statelog.FloorAt(statelog.ReadSession, n.own))
	return err
}

// putsBack puts the copy in place as an install that didn't get to open it leaves it: the file
// closed, every applier halted.
func (n *swapRig) putsBack(t *testing.T) {
	t.Helper()
	if err := store.QuiesceCopy(t.Context(), n.older); err != nil {
		t.Fatal(err)
	}
	n.s.haltAppliers()
	if err := errors.Join(n.back.Store.CloseReplicated(),
		store.AdoptFile(t.Context(), n.back.Store.ReplicatedFile(), n.older)); err != nil {
		t.Fatal(err)
	}
}

// NO LOG CLAIMS MORE THAN THE ROWS IN PLACE, from the moment others can read them: a snapshot
// taken for one log puts a healthy one back too. Right as the file is in, before any reader's
// consumer is moved, a read naming the caller's own last write is `behind` and never answers
// that there is none; an operation sent again under its id is not called one that left no row;
// and a wait begun there ends once the rows hold what it is for, neither before nor never.
//
// Mutation: open the file without [statelog.TakePlaces], and in each case the page is missing.
func TestNoLogClaimsMoreThanTheRowsASwapPutInPlace(t *testing.T) {
	for way, line := range map[string]string{"an install": "statelog_adopted", "a reopen": "statelog_estate_restored"} {
		t.Run(way, func(t *testing.T) {
			e, back, q := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
			quietHeartbeat(n.s)
			jane, kb := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}, e.PagesStore()
			n.first = createEventually(t, kb, jane, doclet.NewPage{Container: "HOME", Title: "Before the copy", Body: "a"})
			if _, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), n.older); err != nil {
				t.Fatalf("copy the replicated estate: %v", err)
			}
			jane.OpKey = statelog.NewOpID(time.Now(), "remark")
			remark, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"})
			if err != nil {
				t.Fatal(err)
			}
			n.page = createEventually(t, kb, doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman},
				doclet.NewPage{Container: "HOME", Title: "After the copy", Body: "b"})
			pages := n.s.Domain(doclet.Domain{}.Name())
			n.own = pages.runner.Reached()
			if err := n.read(t); err != nil {
				t.Fatalf("beforehand the page is %v", err)
			}

			waited := make(chan error, 1)
			in := onLine(t, line, func() {
				standWhereTheirRowsDo(t, n.s)
				if pages.runner.Reached().Packed() >= n.own.Packed() {
					t.Errorf("the rows in place reach %s, so nothing here is under test", pages.runner.Reached())
				}
				go func() {
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					defer cancel()
					waited <- pages.runner.WaitReached(ctx, n.own)
				}()
				var refused *statelog.Refused
				if err := n.read(t); !errors.As(err, &refused) || refused.Code != statelog.RefuseBehind {
					t.Errorf("a read of the caller's own page = %v, want %s", err, statelog.RefuseBehind)
				}
				if _, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"}); err != nil &&
					strings.Contains(err.Error(), "wrote no") {
					t.Errorf("the remark sent again = %v", err)
				}
				select {
				case err := <-waited:
					t.Errorf("a wait for %s ended over rows at %s (%v)", n.own, pages.runner.Reached(), err)
					waited <- err // asked for again below
				default:
				}
			})
			if way == "an install" {
				running, at, last := pushBelowTheFloor(t, e, q)
				standUpDonor(t, e, q, n.older, statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: last},
					running.runner.KeyedTo())
				err = e.rejoin(n.s.run, n.s)
			} else {
				n.putsBack(t)
				err = n.s.restoreEstate(n.s.run)
			}
			if err != nil || !in() {
				t.Fatalf("%s = %v, and the line was said: %v", way, err, in())
			}
			if err := <-waited; err != nil {
				t.Errorf("a wait begun in between = %v, want it over once the rows are there", err)
			}
			if err := n.read(t); err != nil {
				t.Errorf("read again to the end of its log, the page is %v", err)
			}
			again, _, err := kb.Comment(t.Context(), jane, n.first, doclet.NewComment{Body: "said once"})
			if err != nil || again.ID != remark.ID {
				t.Errorf("the remark sent again afterwards = %+v (%v), want the one it was", again, err)
			}
		})
	}
}

// A NODE THAT GOES BACK TO ITS OWN SNAPSHOT is the third way: the log that had read further
// than the snapshot, and is asked nothing, stands where its rows do right as the file is in.
func TestNoLogClaimsMoreThanTheNodesOwnSnapshot(t *testing.T) {
	n := readsPastACopy(t, "before-the-snapshot")
	other, tracker, stream := iamdomain.Domain{}.Name(), worklet.Domain{}.Name(), worklet.Domain{}.Stream().Name
	e, back := bootNode(t, &n.node, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	for _, op := range []string{"one", "two", "three"} {
		writesIdentity(t, e, op)
	}
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
	n.trackerBack(t)
	n.drops(t, false)
	e, _ = bootNode(t, &n.node, n.cfg)
	s := e.core.Load().log
	for _, domain := range []string{tracker, other} {
		waitUntil(t, 20*time.Second, "the loop to read "+domain+" to its end", s.Domain(domain).runner.Drained)
	}
	at := s.Domain(other).runner.Reached()
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatal(err)
	}
	in := onLine(t, "statelog_adopted", func() {
		standWhereTheirRowsDo(t, s)
		if now := s.Domain(other).runner.Reached(); now.Packed() >= at.Packed() {
			t.Errorf("the other log stands at %s as at %s before, so nothing here is under test", now, at)
		}
	})
	if _, err = e.AdoptOwnSnapshot(t.Context(), OwnSnapshotRequest{Stream: stream, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)}); err != nil || !in() {
		t.Fatalf("it went back = %v, and the line was said: %v", err, in())
	}
}

// A FILE THAT CAN'T SAY WHERE ONE LOG STANDS STAYS CLOSED to everybody, and is opened by a
// later try, as one that couldn't be opened at all is.
//
// Mutation: open it all the same, and reads are answered over a place nobody knows.
func TestAFileWithoutAReadablePlaceStaysClosed(t *testing.T) {
	e, back, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
	quietHeartbeat(n.s)
	jane := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}
	n.page = createEventually(t, e.PagesStore(), jane, doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
	pages := n.s.Domain(doclet.Domain{}.Name())
	n.own = pages.runner.Reached()
	if _, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), n.older); err != nil {
		t.Fatal(err)
	}
	set := func(path, to string) {
		t.Helper()
		db, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(db.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `UPDATE statelog_cursor SET generation = `+to+` WHERE stream = ?`, pages.spec.Name)
			return err
		}), db.Close()); err != nil {
			t.Fatal(err)
		}
	}
	set(n.older, `'g' || generation`)
	n.putsBack(t)
	stood := map[string]statelog.Position{}
	for _, running := range n.s.running() {
		stood[running.spec.Name] = running.runner.Reached()
	}
	if err := n.s.restoreEstate(n.s.run); !errors.Is(err, statelog.ErrEstateNotRestored) ||
		!strings.Contains(err.Error(), pages.spec.Name) || n.s.estateOpen() {
		t.Fatalf("= %v with the file open: %v, want %v naming %s and it closed", err, n.s.estateOpen(),
			statelog.ErrEstateNotRestored, pages.spec.Name)
	}
	if err := n.read(t); err == nil {
		t.Fatal("a read was answered with no file open")
	}
	for _, running := range n.s.running() {
		if at := running.runner.Reached(); at != stood[running.spec.Name] {
			t.Errorf("%s went from %s to %s in a file that isn't open", running.spec.Name, stood[running.spec.Name], at)
		}
	}
	set(back.Store.ReplicatedFile(), `CAST(substr(generation, 2) AS INTEGER)`)
	if err := n.s.restoreEstate(n.s.run); err != nil {
		t.Fatalf("the next try = %v", err)
	}
	waitUntil(t, 20*time.Second, "the page to be read again", func() bool { return n.read(t) == nil })
}
