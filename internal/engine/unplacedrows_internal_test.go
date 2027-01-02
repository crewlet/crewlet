package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// execsOnRows runs each statement on back's replicated file as it is open.
func execsOnRows(t *testing.T, back *Backends, do ...string) {
	t.Helper()
	if err := storetest.ReplicatedDB(t, back.Store.Replicated()).Tx(t.Context(), func(tx *sql.Tx) error {
		for _, one := range do {
			if err := changesRows(t.Context(), tx, one); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// changesRows runs do and refuses it where it changed no row: a log that nobody wrote to has none, and a test over it damages nothing.
func changesRows(ctx context.Context, tx *sql.Tx, do string) error {
	done, err := tx.ExecContext(ctx, do)
	if err != nil || strings.HasPrefix(do, "DROP ") { // which changes the tables, and no row
		return err
	}
	n, err := done.RowsAffected()
	if err == nil && n == 0 {
		err = fmt.Errorf("no row was changed by %s", do)
	}
	return err
}

// unplacesRow is what damages the row that says how far the rows have stream, and placesRow what repairs it.
func unplacesRow(stream string) string {
	return `UPDATE statelog_cursor SET generation = ` + unreadablePlace + ` WHERE stream = '` + stream + `'`
}

func placesRow(stream string) string {
	return `UPDATE statelog_cursor SET generation = ` + readablePlace + ` WHERE stream = '` + stream + `'`
}

// execsOnFile is [execsOnRows] of the replicated file at path, which nobody has open.
func execsOnFile(t *testing.T, path, do string) {
	t.Helper()
	db, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(db.Tx(t.Context(), func(tx *sql.Tx) error {
		return changesRows(t.Context(), tx, do)
	}), db.Close()); err != nil {
		t.Fatal(err)
	}
}

// besideTheRow is what damages each of the rest that the loop of the pages' log goes on from, its checkpoint's row sound. Not
// the records it holds back: no value there can be wrong, so a read of them that fails is the file's ([store.Broken]).
func besideTheRow() map[string]string {
	stream := doclet.Domain{}.Stream().Name
	return map[string]string{
		"its reanchors": `INSERT INTO statelog_reanchored (stream, generation, from_generation, stale_after, opener_seq, opener_stored_at, held)
			VALUES ('` + stream + `', 0, 0, 0, 0, 0, '{')`,
		"what they left out": `INSERT INTO statelog_left_out (stream, seq, generation, kind, subject, writer, op_id, stored_at)
			VALUES ('` + stream + `', 'g1', 0, '', '', '', '', 0)`,
	}
}

// A NODE STARTS BESIDE A DAMAGED ROW, without that one log: it says which and why, serves the others, and takes on agents
// unless they wait for that log. Once the row reads, the log is served again with nobody acting.
//
// Mutations: end the start over the row; let a node take on agents without its pages; keep it from them over its usage;
// never ask the file again.
func TestANodeStartsBesideADamagedRow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		domain statelog.Domain
		agents bool
	}{
		"its pages": {doclet.Domain{}, false},
		"its usage": {usage.Domain{}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			page := createEventually(t, e.PagesStore(), doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman},
				doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
			seedCheckpoint(t, n.back, e.core.Load().log.Domain(c.domain.Name()))
			file := n.back.Store.ReplicatedFile()
			e.StopInstead()
			e.Stop(context.Background())
			if err := n.back.Store.CloseReplicated(); err != nil && !errors.Is(err, store.ErrNoEstate) {
				t.Fatal(err)
			}
			setGenerations(t, file, unreadablePlace, []*runningLog{{spec: c.domain.Stream()}})

			e = n.start(t)
			s := e.core.Load().log
			out := s.Domain(c.domain.Name())
			waitUntil(t, 30*time.Second, "the alarm to name the log", func() bool {
				halt, stands := out.runner.Halted(time.Now())
				return stands && halt.Cause == statelog.StopUnplaced
			})
			waitUntil(t, 30*time.Second, "every other log to be served", func() bool {
				return !slices.ContainsFunc(s.running(), func(log *runningLog) bool {
					return log != out && (log.runner.Lost() != nil || log.reader != nil && readOfLog(t, log) != nil)
				})
			})
			if c.agents {
				waitUntil(t, 30*time.Second, "the node to admit seats", hydrated(t, e))
			} else if hydrated(t, e)() {
				t.Error("the node takes on agents without its pages")
			}

			execsOnRows(t, n.back, placesRow(out.spec.Name))
			waitUntil(t, 60*time.Second, "the node to go on from the row it can read again", func() bool {
				_, err := e.Pages().Get(t.Context(), page, statelog.FloorAt(statelog.ReadSession, statelog.Position{}))
				return out.runner.Lost() == nil && !out.unverified.Load() && err == nil && hydrated(t, e)()
			})
		})
	}
}

// A DATABASE WHOSE PAGES CAN'T BE READ STAYS CLOSED, at a start and under a running node, with nothing written to it: every log
// writes to the tables that a start reads its places from, and the database may end the process over such a page. The start names
// the way on. ONE THAT ONLY COULDN'T BE READ stays closed too, and nobody is told to replace it at once: it may be whole. The pages
// here are blank, over which a write fails and ends nothing, so that a node which opens one is told here.
//
// Mutations: take a broken page for a damaged row, or any failure for a broken page; name the file before its places are read;
// leave the logs marked lost over the file that was opened again.
func TestADatabaseWithABrokenPageStaysClosed(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	writesPage(t, e, "Kept")
	file := n.back.Store.ReplicatedFile()
	s := e.core.Load().log
	stopsAsking(t, s)
	s.haltAppliers()
	if err := n.back.Store.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	// A file that nothing has named yet, as a new one is: an opening writes its name there.
	execsOnFile(t, file, `UPDATE statelog_estate SET instance = '' WHERE id = 1`)
	whole, roots, size := pagesOf(t, file)
	files := map[string][]byte{}
	for _, table := range []string{"statelog_cursor", "statelog_reanchored", "statelog_left_out", doclet.Domain{}.DeferredTable(),
		"statelog_estate"} { // the last is met as the file is named, after the places
		files[table] = slices.Clone(whole)
		clear(files[table][(roots[table]-1)*size : roots[table]*size])
	}
	const unread = "no kind of its own"
	execsOnFile(t, file, `DROP TABLE `+doclet.Domain{}.DeferredTable())
	files[unread], _, _ = pagesOf(t, file)
	for table, broken := range files {
		is, says := statelog.ErrFileBroken, ". "+statelog.ReplacesFile
		if table == unread {
			is, says = statelog.ErrFileUnread, "If it stays so at each start, the file may be damaged. "+statelog.ReplacesFile
		}
		puts := func() {
			t.Helper()
			if err := errors.Join(os.RemoveAll(file+"-wal"), os.WriteFile(file, broken, 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		untouched := func(how string) {
			t.Helper()
			now, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(now, broken) {
				t.Errorf("%s, %s: the file was written to (%v)", table, how, err)
			}
			const header = 32 // what an opening leaves there by itself, before any page
			if wal, err := os.Stat(file + "-wal"); err == nil && wal.Size() > header {
				t.Errorf("%s, %s: %d bytes of pages were written beside the file", table, how, wal.Size()-header)
			}
		}
		puts()
		if err := holdEstate(t.Context(), n.back.Store, &n.boot); !errors.Is(err, is) ||
			!strings.Contains(err.Error(), says) || s.estateOpen() {
			t.Errorf("%s: a start ends with %v, the file open: %v; want it closed and the way on named", table, err, s.estateOpen())
		}
		untouched("at a start")
		puts()
		if err := s.restoreEstate(s.run); !errors.Is(err, is) || s.estateOpen() {
			t.Errorf("%s: a running node ends with %v, the file open: %v; want it closed", table, err, s.estateOpen())
		}
		untouched("under a running node")
	}

	// ONCE THE FILE IS A WHOLE ONE AGAIN every log is back with it, whoever opens it.
	s.haltAppliers()
	if err := errors.Join(os.RemoveAll(file+"-wal"), os.WriteFile(file, whole, 0o600)); err != nil {
		t.Fatal(err)
	}
	s.tellLost(statelog.ErrEstateNotRestored)
	if err := s.restoreEstate(s.run); err != nil {
		t.Fatal(err)
	}
	for _, running := range s.running() {
		if why := running.runner.Lost(); why != nil {
			t.Errorf("%s is out of service over an open file: %v", running.domain.Name(), why)
		}
	}

	// UNDER AN OPEN FILE the log goes without a place, as over a damaged row, so that a peer's snapshot replaces the file.
	path := filepath.Join(t.TempDir(), "broken.db")
	if err := os.WriteFile(path, files["statelog_cursor"], 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if place, err := statelog.PlaceOf(t.Context(), db, doclet.Domain{}); err != nil || !store.Broken(place.Unread) {
		t.Errorf("a broken page reads as %+v, %v; want no place, for the page", place, err)
	}
}

// pagesOf is the bytes of the database at path, which nobody has open, where each of its tables begins, and a page's size.
func pagesOf(t *testing.T, path string) (whole []byte, roots map[string]int64, size int64) {
	t.Helper()
	db, err := store.OpenEstate(t.Context(), store.EstateReplicated, path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	roots = map[string]int64{}
	err = db.Read(t.Context(), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(t.Context(), `PRAGMA page_size`).Scan(&size); err != nil {
			return err
		}
		rows, err := tx.QueryContext(t.Context(), `SELECT name, rootpage FROM sqlite_schema WHERE type = 'table'`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var table string
			var root int64
			if err := rows.Scan(&table, &root); err != nil {
				return err
			}
			roots[table] = root
		}
		return rows.Err()
	})
	if err := errors.Join(err, db.Close(), store.QuiesceCopy(t.Context(), path)); err != nil {
		t.Fatal(err)
	}
	if whole, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	return whole, roots, size
}

// startsHeld is a console that notes, as the loop of log starts, whether a beat has held its rows against the log.
type startsHeld struct {
	log    atomic.Pointer[runningLog]
	before atomic.Bool // it started before one had
}

func (s *startsHeld) Write(p []byte) (int, error) {
	if log := s.log.Load(); log != nil && log.unverified.Load() && bytes.Contains(p, []byte(`"statelog_applier_started"`)) &&
		bytes.Contains(p, []byte(`"`+log.spec.Name+`"`)) {
		s.before.Store(true)
	}
	return len(p), nil
}

// A ROW THAT READS ON A LATER TRY IS HELD AGAINST THE LOG LIKE ANY OTHER before the loop changes anything: the loop alone
// can read it again, so it doesn't wait for a beat to do that, and then it does, with a leader and without one.
//
// Mutations: have the loop wait for the beat before it reads the row, and the row is never read; have it wait for nothing;
// serve the rows once they are read.
func TestARowThatReadsLaterIsHeldAgainstTheLogFirst(t *testing.T) {
	starts := &startsHeld{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, starts)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	for name, led := range map[string]bool{"with a leader": true, "without one": false} {
		t.Run(name, func(t *testing.T) {
			starts.log.Store(nil)
			e, srv, again := engineWithRecords(t)
			pages := e.core.Load().log.Domain(doclet.Domain{}.Name())
			file := e.backends.Store.ReplicatedFile()
			release := func() {}
			if !led {
				release = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(pages.spec.Name), nats.Token(externaltest.Token)).Release
			}
			next := again(func(*config.Bootstrap) { setGenerations(t, file, unreadablePlace, []*runningLog{pages}) })
			s := next.core.Load().log
			out := s.Domain(pages.domain.Name())
			waitUntil(t, 30*time.Second, "the loop to ask for the row again", out.runner.StaysUnplaced)
			starts.log.Store(out)
			s.publishing.Lock() // No beat from here on.
			beats := sync.OnceFunc(s.publishing.Unlock)
			defer beats()
			execsOnRows(t, next.backends, placesRow(out.spec.Name))
			waitUntil(t, 60*time.Second, "the row to be read", func() bool { return out.runner.Lost() == nil })
			at := out.runner.Committed().Seq
			release()
			var refused *statelog.Refused
			if err := readOfLog(t, out); !errors.As(err, &refused) || refused.Code != statelog.RefuseBrokerUnreachable {
				t.Errorf("a read of rows that nobody held against the log ends with %v, want it refused %s", err, statelog.RefuseBrokerUnreachable)
			}
			w := evictedWriters[out.domain.Name()]
			var last uint64
			for _, node := range []string{"a", "b", "c"} {
				waitUntil(t, 30*time.Second, "the log to take a record", func() bool {
					seq, _, err := out.log.Append(t.Context(), out.spec.SubjectPrefix+"."+w.evictionSubject(node), "", nil, out.signer.Seal(w.eviction(t, node)))
					last = max(last, seq)
					return err == nil
				})
			}
			if now := out.runner.Committed().Seq; now != at {
				t.Errorf("the rows went on from %d to %d before a beat had held them against the log", at, now)
			}
			beats()
			waitUntil(t, 60*time.Second, "the log to be served, with what came after", func() bool {
				return out.runner.Committed().Seq >= last && readOfLog(t, out) == nil
			})
			if starts.before.Load() {
				t.Error("the loop went on from the row before a beat had held the rows against the log")
			}
		})
	}
}

// THE LOOP'S WAIT ENDS AS A BEAT HAS HELD THE ROWS, and with the loop, so that a halt gets through.
//
// Mutations: let it through; have it answer nothing to a halt.
func TestTheLoopWaitsForABeatOrAHalt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		wait := func(d *runningLog) (<-chan error, context.CancelFunc) {
			d.heldAgainst = make(chan struct{})
			d.unverified.Store(true)
			ctx, halt := context.WithCancel(t.Context())
			ends := make(chan error, 1)
			go func() { ends <- (&stateLog{}).before(doclet.Domain{}, d.awaitsHeld)(ctx, statelog.Position{}) }()
			synctest.Wait()
			if len(ends) > 0 {
				t.Fatal("the loop goes on before anything held its rows")
			}
			return ends, halt
		}
		held := &runningLog{}
		ends, halt := wait(held)
		held.verified()
		if err := <-ends; err != nil {
			t.Errorf("once held, the loop's start ends with %v", err)
		}
		halt()
		ends, halt = wait(&runningLog{})
		halt()
		if err := <-ends; !errors.Is(err, context.Canceled) {
			t.Errorf("a halt ends the wait with %v, want it said", err)
		}
	})
}

// A PEER'S SNAPSHOT TAKES THE PLACE OF A DATABASE WITH A DAMAGED ROW, at the start and on a running node, with nobody
// acting; the log brings what came after it. So it does where the row is sound and what goes with it can't be read.
//
// Mutations: leave the row, or any that goes with it, out of what the join asks a snapshot for; have no beat ask for one; have a loop
// that fails to load only try again.
func TestANodeWithADamagedRowTakesAPeersSnapshot(t *testing.T) {
	t.Parallel()
	type damage struct {
		do            string
		running, open bool
	}
	cases := map[string]damage{}
	for what, do := range besideTheRow() {
		cases[what+" at the start"], cases[what+" on a running node"] = damage{do: do}, damage{do: do, running: true}
	}
	row := unplacesRow(doclet.Domain{}.Stream().Name)
	cases["at the start"], cases["on a running node"] = damage{do: row}, damage{do: row, running: true}
	cases["under an open file, as the logs start again"] = damage{row, true, true}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := testBootstrap(t)
			b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
			brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
			SeedStore(t, &b)
			cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
			if err != nil {
				t.Fatal(err)
			}
			e, back := bootNode(t, &b, cfg)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			jane := doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}
			var written []string
			writes := func(title string) {
				written = append(written, createEventually(t, e.PagesStore(), jane, doclet.NewPage{Container: "HOME", Title: title, Body: "a"}))
			}
			writes("In the snapshot")
			offered := snapshotOf(t, e, "node-other")
			writes("After it")
			pages := e.core.Load().log.Domain(doclet.Domain{}.Name())
			waitApplied(t, pages)
			file := back.Store.ReplicatedFile()
			stopNode(e, back)
			if c.running {
				e, back = bootNodeWith(t, &b, cfg, offered)
				waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
				before := adoptions(t, back)
				n := &swapRig{e: e, back: back, s: e.core.Load().log, older: filepath.Join(t.TempDir(), "crewlet-replicated.db")}
				// NO BEAT MEANWHILE: one that meets the file closed opens the one that is about to go.
				asks := stopsAsking(t, n.s)
				if c.open {
					n.s.haltAppliers()
					execsOnRows(t, back, c.do)
					n.s.launchAppliers(n.s.run)
				} else {
					damaged(t, n) // a copy, of which nothing is damaged yet
					execsOnFile(t, file, c.do)
					if err := n.s.restoreEstate(n.s.run); err != nil {
						t.Fatal(err)
					}
				}
				asks()
				adoptsAfter(t, e, before)
			} else {
				execsOnFile(t, file, c.do)
				e, _ = adoptsAtBoot(t, &b, cfg, offered)
			}
			defer func() {
				if t.Failed() {
					t.Log(whatWaits(t, e))
				}
			}()
			waitUntil(t, 60*time.Second, "the node to admit seats over the snapshot, with both pages", func() bool {
				for _, page := range written {
					if _, err := e.Pages().Get(t.Context(), page, statelog.FloorAt(statelog.ReadSession, statelog.Position{})); err != nil {
						return false
					}
				}
				return hydrated(t, e)()
			})
		})
	}
}

// damagedLog is a running node whose rows hold three records of its pages' log, about to lose what says how far they go.
type damagedLog struct {
	e       *Engine
	back    *Backends
	s       *stateLog
	pages   *runningLog
	middle  uint64
	newest  statelog.ConsumedRecord
	created time.Time
}

// read has the node's own database say that it read the log up to seq, stored at at.
func (d *damagedLog) read(seq uint64, at time.Time) {
	d.s.setOwnRead(d.pages.spec.Name, statelog.KnownRead{By: statelog.WitnessNode,
		Stood: coord.StoodIn{StreamCreatedAt: d.created, Seq: seq, StoredAt: at}})
}

// WHAT GOES WITH A CHECKPOINT IS PART OF THE PLACE, AND NOT OF HOW FAR THE ROWS GO: without it they need a snapshot, and are
// weighed by the checkpoint as sound rows are. Nobody is told that nothing says how far they go. A DONOR IS ASKED FOR A RECORD THEY
// NAME all the same: a checkpoint can stand on a read's barrier, which no rows name.
//
// Mutations: leave it out of what a place is; or weigh such rows as ones without a checkpoint; ask a donor for that one.
func TestRowsWithoutWhatGoesWithTheirCheckpointAreWeighedByIt(t *testing.T) {
	t.Parallel()
	for what, do := range besideTheRow() {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e, back, _ := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			quietHeartbeat(s)
			pages := s.Domain(doclet.Domain{}.Name())
			createEventually(t, e.PagesStore(), doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}, doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
			waitApplied(t, pages)
			s.haltAppliers()
			end := pages.runner.Committed().Seq
			execsOnRows(t, back, do)
			needs := func(kept ...statelog.LostRows) {
				t.Helper()
				need, err := s.replayable(t.Context(), s.openLogs())
				if err != nil {
					t.Fatalf("the join can't say what it needs: %v", err)
				}
				only := []string{pages.domain.Name()}
				if !slices.Equal(need.behind, only) || !slices.Equal(need.unplaced, only) || !slices.Equal(need.kept, kept) {
					t.Errorf("it is behind on %v, without a place on %v and keeps %v; want the pages alone, and %v kept", need.behind, need.unplaced, need.kept, kept)
				}
			}
			needs()
			// Rows past the log's end say exactly what it lost.
			execsOnRows(t, back, `UPDATE statelog_cursor SET seq = seq + 7 WHERE stream = '`+pages.spec.Name+`'`)
			needs(statelog.LostRows{Stream: pages.spec.Name, From: end + 1, To: end + 7})
			d := &damagedLog{back: back, s: s, pages: pages, created: pages.runner.StreamCreatedAt()}
			d.takesNewest(t)
			d.passes(t)
			need, err := s.replayable(t.Context(), s.openLogs())
			if asked := need.want.Holding[pages.domain.Name()]; err != nil || asked.Seq != d.newest.Seq || !asked.StoredAt.Equal(d.newest.StoredAt) {
				t.Errorf("donors are asked for %+v (%v), want the newest record the rows name, %+v", asked, err, d.newest)
			}
		})
	}
}

// A REJOIN THAT HAS NOTHING TO TAKE LEAVES EVERY LOG RUNNING, whatever made a beat ask.
//
// Mutation: halt the loops before asking what the join needs.
func TestARejoinWithNothingToTakeStartsNoLogAgain(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	stopsAsking(t, s)
	before := applyLoops(s)
	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNothingTaken) {
		t.Errorf("a rejoin of sound rows ends with %v, want %v", err, errNothingTaken)
	}
	if now := applyLoops(s); len(now) == 0 || !maps.Equal(now, before) {
		t.Errorf("it started logs again: %d loops, %d before", len(now), len(before))
	}
}

// A RECORD APPLIED WHILE A JOIN ASKS IS NOT ONE THE LOG LOST: the other logs run on beside the one that needs a snapshot. Counted
// as lost, it kept the node from asking any peer, and had it tell somebody to give up what nothing had taken.
//
// Mutations: read the log's end before the rows; or the rows again beside the end that was read before them.
func TestARecordAppliedBesideAnAskIsNotLost(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	stopsAsking(t, s)
	tracker, logs := s.Domain(worklet.Domain{}.Name()), s.openLogs()
	name, applied := tracker.domain.Name(), 0
	applies := func() {
		t.Helper()
		applied++
		if _, err := writesProject(t, e, fmt.Sprintf("beside-%d", applied), fmt.Sprintf("B%d", applied)); err != nil {
			t.Fatal(err)
		}
		waitApplied(t, tracker)
	}
	applies()
	on, err := s.readsRowsFirst(t.Context(), tracker.domain, logs[name], func(ctx context.Context) (jetstream.LogStats, error) {
		stats, err := logs[name].Stats(ctx)
		applies() // after the log's end was read
		return stats, err
	})
	if err != nil || applied != 2 || on.rows.cp.At.Seq == 0 || on.rows.cp.At.Seq > on.stats.LastSeq {
		t.Errorf("the rows are read at %d beside a log that ends at %d (%v), want them no further than it", on.rows.cp.At.Seq, on.stats.LastSeq, err)
	}
	need, read, fleet, err := s.lacking(t.Context(), logs)
	if err != nil {
		t.Fatal(err)
	}
	applies() // before what was read is judged
	if err := s.undecided(t.Context(), &need, logs, read, fleet); err != nil || len(need.kept)+len(need.lost) != 0 {
		t.Errorf("beside a record that was applied meanwhile the rows are said to hold %v and %v alone (%v), want nothing", need.kept, need.lost, err)
	}
}

// ONCE A BEAT ASKS FOR NOTHING, A PAUSE THAT ASKS FOR NOTHING HAD WIDENED IS OVER: a log that loses its place a minute later is
// asked for at the next beat, not minutes on. One that failed asks widened stays, since no donor came of them.
//
// Mutations: take back only that it was said; or end every pause.
func TestANeedAfterAnAskForNothingWaitsForNoPause(t *testing.T) {
	t.Parallel()
	e, _, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	stopsAsking(t, s)
	for _, nothing := range []bool{false, true} {
		until := time.Now().Add(RejoinRetryCeiling)
		s.rejoinMu.Lock()
		s.tookNothing, s.rejoinPause, s.rejoinAfter = nothing, RejoinRetryCeiling, until
		s.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		s.rejoinMu.Lock()
		said, pause, after := s.tookNothing, s.rejoinPause, s.rejoinAfter
		s.rejoinMu.Unlock()
		if over := pause == 0 && after.IsZero(); said || over != nothing || !nothing && (pause != RejoinRetryCeiling || !after.Equal(until)) {
			t.Errorf("the last ask found nothing to take: %v; after a beat that asks for nothing the pause is %s until %s, said %v; want it over: %v",
				nothing, pause, after, said, nothing)
		}
	}
}

// applyLoops is each log's apply loop that s runs now.
func applyLoops(s *stateLog) map[string]*applierRun {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	return maps.Clone(s.applying)
}

// A DAMAGED ROW OF ONE LOG STOPS NO OTHER, on a node that has nobody to ask: it asks for as long as the row stays damaged, so
// a stop with each ask would be one of every log, again and again, for nothing. Nor do the others' rows count as another node's.
//
// Mutation: halt the loops before the join asks.
func TestAnAskThatNobodyAnswersStopsNoLog(t *testing.T) {
	t.Parallel()
	damages := besideTheRow()
	damages["the row"] = unplacesRow(doclet.Domain{}.Stream().Name)
	for what, do := range damages {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e, back, _ := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			stopsAsking(t, s)
			waitUntil(t, 20*time.Second, "a beat to have judged every log", func() bool {
				s.publishPositions(t.Context())
				return !slices.ContainsFunc(s.running(), func(r *runningLog) bool { return r.unjudged.Load() })
			})
			writesPage(t, e, "before the damage")
			before := applyLoops(s)
			execsOnRows(t, back, do)
			for range 2 {
				if err := e.rejoin(t.Context(), s); !errors.Is(err, errNoDonor) {
					t.Fatalf("a node alone asks and is told %v, want %v", err, errNoDonor)
				}
			}
			if now := applyLoops(s); len(now) == 0 || !maps.Equal(now, before) {
				t.Errorf("it started logs again: %d loops, %d before", len(now), len(before))
			}
			for _, running := range s.running() {
				if running.unjudged.Load() {
					t.Errorf("%s counts as replaced", running.domain.Name())
				}
			}
		})
	}
}

// onHold is a register where happens comes before each trim hold a node writes.
type onHold struct {
	fleetRegister
	happens *atomic.Pointer[func()]
}

func (r onHold) PutHold(ctx context.Context, hold coord.TrimHold) error {
	if happens := r.happens.Load(); happens != nil {
		(*happens)()
	}
	return r.fleetRegister.PutHold(ctx, hold)
}

// A SNAPSHOT THAT NOTHING NEEDS ANY MORE IS NOT INSTALLED: the loops run on while it comes, and the row that it was fetched for
// can read again by then. It would replace every log's rows for nothing.
//
// Mutations: halt the loops before the copy is fetched; or install it without asking again what the rows need.
func TestASnapshotIsNotInstalledOverRowsThatReadAgain(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	register := onHold{n.back.Fleet, new(atomic.Pointer[func()])}
	n.back.Fleet = register
	e, back := n.start(t), n.back
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	stopsAsking(t, s)
	running, at, last := pushBelowTheFloor(t, e, n.q)
	serveAdvancedDonor(t, e, back, n.q, running, at, last, nil)
	s.launchAppliers(s.run)
	// The tracker's log is made sound again as the hold is written, before the copy is fetched: by the peer's rows' place.
	before, ran := applyLoops(s), false
	happens := sync.OnceFunc(func() {
		ran = len(before) > 0 && maps.Equal(applyLoops(s), before)
		execsOnRows(t, back, `UPDATE statelog_cursor SET seq = `+strconv.FormatUint(last, 10)+` WHERE stream = '`+running.spec.Name+`'`)
	})
	register.happens.Store(&happens)
	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNothingTaken) {
		t.Errorf("the rejoin ends with %v, want %v", err, errNothingTaken)
	}
	if got := adoptions(t, back); got != 0 || !ran {
		t.Errorf("it installed %d snapshots, and its loops ran while one came: %v; want none, and true", got, ran)
	}
	if len(applyLoops(s)) != len(before) {
		t.Errorf("%d loops run afterwards, want %d", len(applyLoops(s)), len(before))
	}
}

// A COPY THAT THE TRIM PASSED WHILE IT CAME IS NOT INSTALLED: its pin is asked for, and what it needs is read again once the
// loops have stopped, or the node would stand below the log's beginning again, with every log's rows replaced. Its loops run on.
// TWO READS REFUSE IT, each by itself: of what the copy has to cover, and of the copy's own places ([stateLog.stillUsable]).
//
// Mutation: install the copy by what the log held before the fetch, in both.
func TestACopyThatTheTrimPassedIsNotInstalled(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	register := onHold{n.back.Fleet, new(atomic.Pointer[func()])}
	n.back.Fleet = register
	e, back := n.start(t), n.back
	presentAsDataNode(t, e, e.id)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	stopsAsking(t, s)
	running, at, log, last := appendSubjectsPastTheNode(t, e, n.q, statelog.BarrierKind, statelog.BarrierKind, statelog.BarrierKind)
	cuts := func(first uint64) {
		t.Helper()
		if err := log.Purge(t.Context(), first); err != nil {
			t.Errorf("purge: %v", err)
		}
	}
	cuts(last - 1)
	serveAdvancedDonor(t, e, back, n.q, running, at, last-1, nil)
	s.launchAppliers(s.run)
	before, passed := applyLoops(s), false
	happens := sync.OnceFunc(func() {
		passed = true
		cuts(last + 1) // and with it the record after the copy's last
	})
	register.happens.Store(&happens)
	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNoDonor) {
		t.Errorf("the rejoin ends with %v, want %v", err, errNoDonor)
	}
	if got := adoptions(t, back); got != 0 || !passed {
		t.Errorf("it installed %d snapshots, want none (the trim ran: %v)", got, passed)
	}
	if now := applyLoops(s); len(before) == 0 || len(now) != len(before) {
		t.Errorf("%d loops run afterwards, want %d", len(now), len(before))
	}
	if at := running.runner.Committed().Seq; at >= last-1 {
		t.Errorf("the node stands at %d, want its own rows", at)
	}
}

// stopsAsking is [quietHeartbeat] once what a beat had asked for is over, until what it answers is called.
func stopsAsking(t *testing.T, s *stateLog) (again func()) {
	t.Helper()
	s.rejoinMu.Lock()
	rejoin := s.rejoin
	s.rejoinMu.Unlock()
	quietHeartbeat(s)
	waitUntil(t, 30*time.Second, "what a beat had asked for to be over", func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return !s.rejoining
	})
	return func() {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		s.rejoin = rejoin
	}
}

// whatWaits is what keeps e from admitting seats, log by log.
func whatWaits(t *testing.T, e *Engine) string {
	t.Helper()
	s := e.core.Load().log
	ok, refusal := s.Established(t.Context(), true)
	out := fmt.Sprintf("established: %v (%s); %s", ok, refusal, howItJoined(t, e))
	for _, log := range s.running() {
		read := error(nil)
		if log.reader != nil {
			read = readOfLog(t, log)
		}
		out += fmt.Sprintf("\n%s at %s: lost %v, asks %+v, unjudged %v, unverified %v, drained %v, a read: %v", log.domain.Name(),
			log.runner.Committed(), log.runner.Lost(), log.runner.LostRead(), log.unjudged.Load(), log.unverified.Load(), log.runner.Drained(), read)
	}
	return out
}

// WHAT A JOIN MAKES OF ROWS WHOSE CHECKPOINT CAN'T BE READ: they need a snapshot, and are weighed by the furthest record
// that they, or anything beside them, name. Where the log lost that one, or nothing tells how far they go, somebody decides.
//
// Mutations: go by the rows' names alone; take names that can't be read, or that are gone, for none; ask nobody where the
// log lost the record; ask a donor for nothing over a peer's reanchor; keep an evicted node's rows; give
// them up by an eviction that it may have read on after.
func TestWhatAJoinMakesOfRowsOfNoKnownPlace(t *testing.T) {
	t.Parallel()
	name, stream := doclet.Domain{}.Name(), doclet.Domain{}.Stream().Name
	const names = `UPDATE statelog_consumed SET stored_at = 'g' || stored_at WHERE stream = `
	const forgets = `DELETE FROM statelog_consumed WHERE stream = `
	of := `'` + stream + `'`
	type want struct {
		kept    []statelog.LostRows // To alone where it is told
		lost    bool                // a snapshot has to cover the middle record
		passed  bool
		holding bool // donors are asked for the newest record
		since   bool // which its eviction isn't shown to cover
		needs   bool // a snapshot has to reach what a trim left
		short   bool // one that ends before the middle record is refused
	}
	untold, since := []statelog.LostRows{{Stream: stream, Untold: true}}, []statelog.LostRows{{Stream: stream, Untold: true, SinceEvicted: true}}
	for what, c := range map[string]struct {
		does func(t *testing.T, d *damagedLog) (kept []statelog.LostRows)
		want want
	}{
		"the log holds all": {func(*testing.T, *damagedLog) []statelog.LostRows { return nil }, want{}},
		"a trim took them": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			cutsTo(t, d.back, d.pages.domain, d.newest.Seq+1)
			return nil
		}, want{needs: true}},
		"a trim took them, and nothing says of which log they are": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			cutsTo(t, d.back, d.pages.domain, d.newest.Seq+1)
			d.read(0, time.Time{})
			return nil
		}, want{needs: true, kept: untold, short: true}},
		"the log lost one": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			losesTheRecordAt(t, d.back, d.pages.domain, d.middle)
			return nil
		}, want{lost: true, short: true}},
		"the log lost one that the rows name no more": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			losesTheRecordAt(t, d.back, d.pages.domain, d.middle)
			execsOnRows(t, d.back, forgets+of+` AND position >= `+strconv.FormatUint(d.middle, 10))
			return nil
		}, want{lost: true, short: true}},
		"the node had read further than the log goes": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.read(d.newest.Seq+5, d.newest.StoredAt.Add(time.Minute))
			return []statelog.LostRows{{Stream: stream, From: d.newest.Seq + 1, To: d.newest.Seq + 5}}
		}, want{}},
		"the names can't be read": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			execsOnRows(t, d.back, names+of)
			return nil
		}, want{kept: untold, short: true}},
		"the names are gone": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			execsOnRows(t, d.back, forgets+of)
			return nil
		}, want{kept: untold, short: true}},
		"the names are gone, and what else would say can't be read": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			execsOnRows(t, d.back, forgets+of)
			d.read(0, time.Time{})
			d.s.knowing.Lock()
			d.s.stoodUnread, d.s.readKept = errors.New("damaged"), false
			d.s.knowing.Unlock()
			return nil
		}, want{kept: untold, short: true}},
		"it had read nothing": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			execsOnRows(t, d.back, forgets+of)
			d.read(0, time.Time{})
			return nil
		}, want{}},
		"nobody can tell, and the node is evicted": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.evictsItself(t)
			execsOnRows(t, d.back, names+of)
			d.read(d.newest.Seq-1, d.newest.StoredAt.Add(-statelog.UnplacedRoom-time.Millisecond))
			return nil
		}, want{}},
		"nobody can tell, and it was evicted soon after its last word": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.evictsItself(t)
			execsOnRows(t, d.back, names+of)
			// A millisecond within it: the rows' instant of the eviction is cut to microseconds, and the log's isn't.
			d.read(d.newest.Seq-1, d.newest.StoredAt.Add(time.Millisecond-statelog.UnplacedRoom))
			return nil
		}, want{kept: since, short: true}},
		"nobody can tell, nothing names a record, and it's evicted": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.evictsItself(t)
			execsOnRows(t, d.back, forgets+of)
			d.read(0, time.Time{})
			d.s.knowing.Lock()
			d.s.stoodUnread, d.s.readKept = errors.New("damaged"), false
			d.s.knowing.Unlock()
			return nil
		}, want{}},
		"a peer re-anchored past it": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.passes(t)
			return nil
		}, want{passed: true, holding: true}},
		"a peer re-anchored past it, and the node is evicted": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.evictsItself(t)
			d.passes(t)
			return nil
		}, want{passed: true}},
		"a peer re-anchored past it, and it read on since its eviction": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			d.evictsItself(t)
			w := evictedWriters[name]
			appendRecord(t, d.pages, w.evictionSubject("node-since"), w.eviction(t, "node-since"))
			waitApplied(t, d.pages)
			d.takesNewest(t)
			d.passes(t)
			return nil
		}, want{passed: true, holding: true, since: true}},
		"another log lost what only these rows hold": {func(t *testing.T, d *damagedLog) []statelog.LostRows {
			tracker := d.s.Domain(worklet.Domain{}.Name())
			appendRecord(t, tracker, evictedWriters[tracker.domain.Name()].evictionSubject("gone"), evictedWriters[tracker.domain.Name()].eviction(t, "gone"))
			waitApplied(t, tracker)
			end := tracker.runner.Committed().Seq
			d.s.haltAppliers()
			execsOnRows(t, d.back, `UPDATE statelog_cursor SET seq = seq + 7 WHERE stream = '`+tracker.spec.Name+`'`)
			return []statelog.LostRows{{Stream: tracker.spec.Name, From: end + 1, To: end + 7}}
		}, want{}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e, back, _ := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			d := &damagedLog{e: e, back: back, s: e.core.Load().log}
			quietHeartbeat(d.s)
			d.pages = d.s.Domain(name)
			w := evictedWriters[name]
			for _, node := range []string{"node-first", "node-middle", "node-last"} {
				at := appendRecord(t, d.pages, w.evictionSubject(node), w.eviction(t, node))
				if node == "node-middle" {
					d.middle = at
				}
			}
			waitApplied(t, d.pages)
			stats, err := d.pages.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			d.created = stats.CreatedAt
			d.takesNewest(t)
			kept := c.want.kept
			if named := c.does(t, d); named != nil {
				kept = named
			}
			d.s.haltAppliers()
			execsOnRows(t, back, unplacesRow(stream))

			need, err := d.s.replayable(t.Context(), d.s.openLogs())
			if err != nil {
				t.Fatalf("the join can't say what it needs: %v", err)
			}
			if passed := slices.Equal(need.passed, []string{name}) && len(need.behind) == 0; passed != c.want.passed {
				t.Errorf("it is behind on %v and passed on %v", need.behind, need.passed)
			}
			if !c.want.passed && !slices.Equal(need.behind, []string{name}) || !slices.Equal(need.unplaced, []string{name}) {
				t.Errorf("it is behind on %v, without a place on %v; want the pages alone", need.behind, need.unplaced)
			}
			if !slices.Equal(need.kept, kept) {
				t.Errorf("it keeps %v from a snapshot, want %v", need.kept, kept)
			}
			if lost := need.want.Lost[name]; lost != map[bool]uint64{true: d.middle}[c.want.lost] {
				t.Errorf("a snapshot has to cover what the log lost up to %d, want that said %v of %d", lost, c.want.lost, d.middle)
			}
			var asked statelog.AskedRecord
			if c.want.holding {
				asked.ConsumedRecord = d.newest
			}
			if got := need.want.Holding[name]; got.Seq != asked.Seq || !got.StoredAt.Equal(asked.StoredAt) {
				t.Errorf("donors are asked for %+v, want %+v", got, asked)
			}
			if got := slices.Contains(need.sinceEvicted, name); got != c.want.since {
				t.Errorf("it says to be evicted once more over what donors are asked for: %v, want %v", got, c.want.since)
			}
			if c.want.needs && need.want.Need[name] != d.newest.Seq {
				t.Errorf("a snapshot has to reach %d, want %d, which the trim took", need.want.Need[name], d.newest.Seq)
			}
			short := d.s.weighOnRows(t.Context(), d.pages.domain, d.pages.log, statelog.DomainPosition{Stream: stream, Seq: d.middle - 1})
			if short.unread != nil || (short.refused != nil) != c.want.short {
				t.Errorf("a copy that ends before the middle record is refused over %v (unread %v)", short.refused, short.unread)
			}
		})
	}
}

// A DAMAGED ROW CHANGES NOTHING ABOUT WHICH PEERS COUNT: one that was evicted and stands a generation on is left out while
// the log holds the eviction that names where it stood. Without that record it counts, as for rows that can be read: it may
// have gone on since, and what it answered then is given up by nobody's word but a new eviction's ([statelog.Standings.Gone]).
//
// Mutations: count whom the log evicts; leave a peer out by what the rows alone hold.
func TestADamagedRowCountsAnEvictedPeerAsReadableRowsDo(t *testing.T) {
	t.Parallel()
	domain := doclet.Domain{}
	for name, trimmed := range map[string]bool{"the log holds the eviction": false, "the log was cut past it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, back, _ := bootRejoinNode(t)
			waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
			d := &damagedLog{e: e, back: back, s: e.core.Load().log}
			quietHeartbeat(d.s)
			d.pages = d.s.Domain(domain.Name())
			stats, err := d.pages.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			d.created = stats.CreatedAt
			appendRecord(t, d.pages, evictedWriters[domain.Name()].evictionSubject("node-x"), evictedWriters[domain.Name()].eviction(t, "node-x"))
			waitApplied(t, d.pages)
			d.takesNewest(t)
			d.passes(t)
			waitUntil(t, 60*time.Second, "node-later's eviction to be on every log", func() bool {
				res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "node-later",
					OpID: statelog.NewOpID(time.Now(), "evict-node-later"), By: gateOperator})
				return err == nil && res.Complete()
			})
			waitApplied(t, d.pages)
			d.takesNewest(t)
			if trimmed {
				cutsTo(t, back, domain, d.newest.Seq+1)
			}
			d.s.haltAppliers()
			readable, err := d.s.replayable(t.Context(), d.s.openLogs())
			if err != nil {
				t.Fatal(err)
			}
			execsOnRows(t, back, unplacesRow(d.pages.spec.Name))
			beside, err := d.s.replayable(t.Context(), d.s.openLogs())
			if err != nil {
				t.Fatalf("the join can't say what it needs: %v", err)
			}
			for rows, need := range map[string]joinNeed{"rows that can be read": readable, "a damaged row": beside} {
				if passed := slices.Contains(need.passed, domain.Name()); passed != trimmed || need.want.Generations[domain.Name()] != map[bool]uint32{true: 1}[trimmed] {
					t.Errorf("beside %s the node is passed by node-later: %v, and asks for generation %d; want %v",
						rows, passed, need.want.Generations[domain.Name()], trimmed)
				}
			}
		})
	}
}

// takesNewest is the newest record that the rows name now, which the node's own database says it had read too.
func (d *damagedLog) takesNewest(t *testing.T) {
	t.Helper()
	newest, found, err := statelog.NewestConsumed(t.Context(), d.s.estate().Reader(), d.pages.domain)
	if err != nil || !found {
		t.Fatalf("the rows name %v (%v)", found, err)
	}
	d.newest = newest
	d.read(newest.Seq, newest.StoredAt)
}

// evictsItself has the pages' log evict this node.
func (d *damagedLog) evictsItself(t *testing.T) {
	t.Helper()
	w := evictedWriters[d.pages.domain.Name()]
	appendRecord(t, d.pages, w.evictionSubject(d.s.nodeID), w.eviction(t, d.s.nodeID))
	waitApplied(t, d.pages)
	d.takesNewest(t)
}

// passes has a peer's row say that it stands on the pages' log a generation on.
func (d *damagedLog) passes(t *testing.T) {
	t.Helper()
	if err := d.back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-later", Domains: map[string]coord.DomainPosition{
		d.pages.domain.Name(): {StreamCreatedAt: d.created, Generation: 1, Seq: d.newest.Seq, CheckpointStoredAt: time.Now().UTC()}}}); err != nil {
		t.Fatal(err)
	}
}
