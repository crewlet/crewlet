package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// unplacedPair is two data nodes that shared a broker, B stopped over a damaged row of its pages that no snapshot may replace by
// itself, and A stopped with one on offer.
type unplacedPair struct {
	a, b    config.Bootstrap
	cfg     *config.Company
	nodeB   string
	backup  string // what a backup of B holds of its replicated database, from before the damage
	offered func(*Backends)
	stopped time.Time // when B had read all that it ever read before the damage
}

const (
	bothsPage = "both hold it"
	ownPage   = "B alone wrote it"
	sincePage = "after the backup"
)

var unplacedJane = doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}

// stageUnplacedPair has B write a page alone, takes its backup, has it write one more, and damages its row. With lost the broker went back to before those
// pages and A wrote on; without it the names of what B's rows consumed are damaged too, so that nothing tells how far they go.
func stageUnplacedPair(t *testing.T, lost bool) unplacedPair {
	t.Helper()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "b", "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatal(err)
	}
	p := unplacedPair{b: b, a: b, cfg: cfg, backup: filepath.Join(t.TempDir(), "backup", "store-replicated.db")}
	p.a.Node.ID = "node-a"
	p.a.Store.Path = filepath.Join(t.TempDir(), "a", "crewlet.db")

	e, back := bootNode(t, &p.b, cfg)
	waitUntil(t, 30*time.Second, "B to admit seats", hydrated(t, e))
	writesPage(t, e, bothsPage)
	p.nodeB = e.core.Load().log.nodeID
	e.core.Load().log.publishPositions(t.Context()) // so the older broker's register has a row of B's, from before what comes
	stopNode(e, back)
	becomes(t, &p.a, &p.b)
	older := filepath.Join(t.TempDir(), "older-stream")
	if err := os.CopyFS(older, os.DirFS(p.b.Stream.StoreDir)); err != nil {
		t.Fatal(err)
	}

	e, back = bootNode(t, &p.b, cfg)
	waitUntil(t, 30*time.Second, "B to admit seats", hydrated(t, e))
	writesPage(t, e, ownPage)
	raiseAlarmsOn(t, e, p.nodeB, 1) // on a second log, whose rows stay whole
	if _, err := e.Backups().Take(t.Context(), filepath.Dir(p.backup)); err != nil {
		t.Fatal(err)
	}
	// ITS OWN DATABASE READS FURTHER THAN THE BACKUP, and stays in its place when that one's rows come back.
	writesPage(t, e, sincePage)
	e.core.Load().log.publishPositions(t.Context())
	file := back.Store.ReplicatedFile()
	stopNode(e, back)
	p.stopped = time.Now()
	stream := doclet.Domain{}.Stream().Name
	execsOnFile(t, file, unplacesRow(stream))
	if lost {
		if err := errors.Join(os.RemoveAll(p.b.Stream.StoreDir), os.CopyFS(p.b.Stream.StoreDir, os.DirFS(older))); err != nil {
			t.Fatal(err)
		}
	} else {
		execsOnFile(t, file, `UPDATE statelog_consumed SET stored_at = 'g' || stored_at WHERE stream = '`+stream+`'`)
	}

	ea, backA := bootNode(t, &p.a, cfg)
	waitUntil(t, 30*time.Second, "A to admit seats", hydrated(t, ea))
	writesPage(t, ea, "A wrote on")
	p.offered = snapshotOf(t, ea, p.a.Node.ID)
	stopNode(ea, backA)
	return p
}

func writesPage(t *testing.T, e *Engine, title string) {
	t.Helper()
	createEventually(t, e.PagesStore(), unplacedJane, doclet.NewPage{Container: "HOME", Title: title, Body: "a"})
	waitApplied(t, e.core.Load().log.Domain(doclet.Domain{}.Name()))
}

// lastsPast waits until an eviction gives up all that B had read.
func (p unplacedPair) lastsPast(t *testing.T) {
	t.Helper()
	waitUntil(t, 2*statelog.UnplacedRoom, "an eviction to give up all that B had read", func() bool {
		return statelog.EvictedAfterAll(time.Now(), p.stopped)
	})
}

func holdsPage(t *testing.T, e *Engine, title string) bool {
	t.Helper()
	return countRows(t, e, `SELECT COUNT(*) FROM pages_heads WHERE title = ?`, title) > 0
}

// servesAgain holds e to taking agents and a write on every log it was kept from, and to a start that does too.
func (p unplacedPair) servesAgain(t *testing.T, e *Engine, back *Backends) {
	t.Helper()
	servesEveryLog(t, "B", e)
	writesPage(t, e, "after all")
	stopNode(e, back)
	e, _ = bootNode(t, &p.b, p.cfg)
	servesEveryLog(t, "B, started again,", e)
	for _, running := range e.core.Load().log.running() {
		if halt, stands := running.runner.Halted(time.Now()); stands {
			t.Errorf("%s is still stopped: %s (%s)", running.spec.Name, halt.Cause, halt.Why)
		}
		if err, asks := running.runner.StreamIdentity(), running.runner.LostRead(); err != nil || asks != nil {
			t.Errorf("%s is still asked about: %v, %+v", running.spec.Name, err, asks)
		}
	}
	writesPage(t, e, "after the start")
	if _, err := writesProject(t, e, "after the start", "AFTER"); err != nil {
		t.Errorf("a write on the tracker's log: %v", err)
	}
	if !holdsPage(t, e, bothsPage) || !holdsPage(t, e, "after all") {
		t.Error("B lacks a page that it held")
	}
}

// putsAside moves B's replicated database and the `-wal` beside it away, and answers where the next one belongs.
func (p unplacedPair) putsAside(t *testing.T) string {
	t.Helper()
	file := store.ReplicatedPath(p.b.Store.Path, p.b.Store.ReplicatedPath)
	for _, beside := range []string{"", "-wal"} {
		if err := os.Rename(file+beside, file+".aside"+beside); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return file
}

// reanchorsWhatIsNamed re-anchors each log that e says it is stopped over, which is none unless some is expected.
func reanchorsWhatIsNamed(t *testing.T, e *Engine, some bool) {
	t.Helper()
	var named, gives []string
	for _, running := range e.core.Load().log.running() {
		halt, stands := running.runner.Halted(time.Now())
		if !stands && running.runner.StreamIdentity() == nil && running.runner.LostRead() == nil {
			continue
		}
		named = append(named, fmt.Sprintf("%s (%s)", running.spec.Name, halt.Cause))
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", running.spec.Name, err)
		}
		// ONE THAT WOULD GIVE RECORDS UP names them first, and no other needs a flag.
		ask := ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
		if view.Discarding != "" {
			gives = append(gives, running.spec.Name)
			if _, err := e.Reanchor(t.Context(), ask); err == nil || !strings.Contains(err.Error(), "discard flag") {
				t.Errorf("the reanchor of %s, which gives records up, ends with %v before anybody said so", running.spec.Name, err)
			}
			ask.Discard = true
		}
		_, err = e.Reanchor(t.Context(), ask)
		if err != nil {
			t.Fatalf("Reanchor of %s: %v", running.spec.Name, err)
		}
	}
	if len(named) > 0 != some || slices.Contains(gives, doclet.Domain{}.Stream().Name) != some {
		t.Errorf("it names %v to re-anchor and %v as giving records up, want some, the pages' among them: %v", named, gives, some)
	}
}

// BOTH WAYS THAT A NODE OVER A DAMAGED ROW NAMES LEAD TO ONE THAT SERVES AND TAKES WRITES, as [statelog.KeepsNoRows] and
// [statelog.EvictOrMoveAside] tell them: a way that can't be walked is worse than none.
//
// Mutation: start over the backup with the peer still offering.
func TestBothWaysOutOfRowsWithoutAPlaceCanBeWalked(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]bool{"nothing tells how far they go": false, "the log lost a record they hold": true} {
		t.Run("the peer's rows, where "+name, func(t *testing.T) {
			t.Parallel()
			p := stageUnplacedPair(t, lost)
			ea, backA := bootNode(t, &p.a, p.cfg)
			waitUntil(t, 30*time.Second, "A to admit seats", hydrated(t, ea))
			p.lastsPast(t)
			if res, err := ea.core.Load().gate.Evict(t.Context(), GateRequest{Node: p.nodeB,
				OpID: statelog.NewOpID(time.Now(), "evict-b"), By: gateOperator, Force: true}); err != nil || !res.Complete() {
				t.Fatalf("evict B: %v, %+v", err, res)
			}
			offered := snapshotOf(t, ea, p.a.Node.ID)
			stopNode(ea, backA)

			e, back := bootNodeWith(t, &p.b, p.cfg, offered)
			waitUntil(t, 60*time.Second, "B to take A's snapshot", func() bool {
				e.core.Load().log.publishPositions(t.Context())
				return adoptions(t, back) > 0 && joinIsOver(e.core.Load().log)
			})
			if holdsPage(t, e, ownPage) == lost {
				t.Errorf("B holds its own page: %v, and the log lost it: %v", !lost, lost)
			}
			// NO NODE READMITS ITSELF, and the two share a broker that one of them runs.
			stopNode(e, back)
			ea, backA = bootNode(t, &p.a, p.cfg)
			waitUntil(t, 30*time.Second, "A to admit seats again", hydrated(t, ea))
			if res, err := ea.core.Load().gate.Readmit(t.Context(), GateRequest{Node: p.nodeB,
				OpID: statelog.NewOpID(time.Now(), "readmit-b"), By: gateOperator}); err != nil || !res.Complete() {
				t.Fatalf("readmit B: %v, %+v", err, res)
			}
			stopNode(ea, backA)
			e, back = bootNode(t, &p.b, p.cfg)
			p.servesAgain(t, e, back)
		})
		t.Run("this node's, from a backup, where "+name, func(t *testing.T) {
			t.Parallel()
			p := stageUnplacedPair(t, lost)
			if err := copyFile(p.putsAside(t), p.backup); err != nil {
				t.Fatal(err)
			}
			e, back := bootNode(t, &p.b, p.cfg)
			waitUntil(t, 30*time.Second, "the beat to have judged every log", func() bool {
				e.core.Load().log.publishPositions(t.Context())
				return !slices.ContainsFunc(e.core.Load().log.running(), func(running *runningLog) bool { return running.unverified.Load() })
			})
			ask := GateRequest{Node: p.a.Node.ID, OpID: statelog.NewOpID(time.Now(), "evict-a"), By: gateOperator, Force: true}
			res, err := e.core.Load().gate.Evict(t.Context(), ask)
			if err != nil || res.Complete() == lost {
				t.Fatalf("evict A: %v, %+v, want it refused only where the log isn't the rows' any more: %v", err, res, lost)
			}
			for _, d := range res.Domains {
				if d.Err != nil && !d.Remedy().Offers(statelog.GateReanchor) {
					t.Errorf("the eviction on %s ends with %v, and doesn't say to re-anchor it first", d.Stream, d.Err)
				}
			}
			reanchorsWhatIsNamed(t, e, lost)
			if res, err = e.core.Load().gate.Evict(t.Context(), ask); err != nil || !res.Complete() {
				t.Fatalf("evict A after the reanchor: %v, %+v", err, res)
			}
			for _, running := range e.core.Load().log.running() {
				lister, is := running.domain.(evictionLister)
				if !is {
					continue
				}
				waitApplied(t, running)
				rows, err := lister.Evictions(t.Context(), back.Store.Replicated().Reader())
				if err != nil || !slices.ContainsFunc(rows, func(row statelog.EvictionRow) bool { return row.NodeID == p.a.Node.ID }) {
					t.Errorf("A isn't evicted on %s: %+v, %v", running.spec.Name, rows, err)
				}
			}
			if !holdsPage(t, e, ownPage) {
				t.Error("B lacks the page that its backup held")
			}
			p.servesAgain(t, e, back)
		})
	}
}

// ONE EVICTED RIGHT AFTER THE LAST RECORD THAT ANYTHING NAMES KEEPS ITS ROWS, since it may have read on by then
// ([statelog.UnplacedRoom]), and says to evict it once more. Evicted so, it takes the peer's rows, and serves once it's readmitted: ALSO A
// LOG THAT THOSE HOLD NOTHING OF, which went on without what its own rows held, and there its peer writes again as well.
//
// Mutations: have an eviction give up whatever the node had read; go by the place that it names, which the next one names again; keep
// what was found of a log that the new rows hold nothing of; have no beat ever judge the new rows.
func TestADamagedNodeEvictedRightAfterItsLastRecordIsEvictedOnceMore(t *testing.T) {
	t.Parallel()
	for name, lacks := range map[string]bool{"its peer's rows": false, "its peer's rows, which hold nothing of the advisor's log": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			isEvictedOnceMore(t, lacks)
		})
	}
}

func isEvictedOnceMore(t *testing.T, lacks bool) {
	t.Helper()
	p, pages, second := stageUnplacedPair(t, true), doclet.Domain{}, advisordomain.Domain{}
	n := &lostRead{node: p.b, aged: p.a, cfg: p.cfg}
	n.node.Node.ID = p.nodeB // which the node took from its host, and a presence has to name
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	waitUntil(t, 30*time.Second, "A to admit seats", hydrated(t, a))
	offersItsRows(t, a) // OF ROWS FROM BEFORE EITHER EVICTION, which B has to find on the log
	onOffer, _ := newestSnapshot(a.core.Load().log.snapshotDir)
	if lacks {
		onOffer = offersNothingOf(t, a, second)
	}
	evicted := evictedAt(t, a, p.nodeB, "evict-b", pages)
	_, read := n.saysEarlier(t, pages, 0)
	n.saysEarlier(t, pages, read.Sub(evicted.Add(time.Millisecond-statelog.UnplacedRoom))) //fixedwait:stated instants of the model's clock

	b, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	s := b.core.Load().log
	beats := func() {
		s.rejoinMu.Lock()
		s.rejoinAfter = time.Time{} // it asks the fleet at each beat
		s.rejoinMu.Unlock()
		a.core.Load().log.publishPositions(t.Context())
		s.publishPositions(t.Context())
	}
	for range 3 {
		beats()
		joinEnds(t, "B", b)
	}
	need, err := s.replayable(t.Context(), s.openLogs())
	if err != nil {
		t.Fatal(err)
	}
	if got, said := adoptions(t, back), statelog.BesidesSaid(need.kept, nil); got > 0 || !strings.Contains(said, "evict it once more") {
		t.Fatalf("B took %d snapshots, and keeps %v: %q; want none, and that it's evicted once more", got, need.kept, said)
	}
	if on := s.Domain(second.Name()).runner; !on.Diverged() {
		t.Fatalf("the advisor's log went on without what B's rows hold, and B finds %v of it", on.StreamIdentity())
	}
	p.lastsPast(t) // or that one is within the room of what the rows name, and asks as well
	evictedAt(t, a, p.nodeB, "evict-b-again", pages)
	takesTheSnapshot(t, "B", b, beats)
	endsItsQuestions(t, "B, on A's rows,", b, beats) // and says so in its row, which the readmission goes by
	if newest, _ := newestSnapshot(a.core.Load().log.snapshotDir); newest.Artifact != onOffer.Artifact {
		t.Fatalf("A offered %s by then, and this case is about %s", newest.Artifact, onOffer.Artifact)
	}
	if res, err := a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: p.nodeB,
		OpID: statelog.NewOpID(time.Now(), "readmit-b"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("readmit B: %v, %+v", err, res)
	}
	endsItsQuestions(t, "B, readmitted,", b, beats)
	servesEveryLog(t, "B, readmitted,", b)
	beats() // A goes by what B's row says of its rows
	if err := a.core.Load().log.Domain(second.Name()).runner.Truncated(); err != nil {
		t.Errorf("beside B, which follows the advisor's log again, A refuses to write to it: %v", err)
	}
	raiseAlarmsOn(t, a, p.a.Node.ID, 1)
	raiseAlarmsOn(t, b, p.nodeB, 1)
	stopNode(b, back)
	b, _ = bootPresent(t, &n.node, n.cfg)
	asksNothing(t, b)
	servesEveryLog(t, "B, started again,", b)
	writesPage(t, b, "after all")
}

// offersNothingOf puts a snapshot on offer that holds what e's newest one does but nothing of domain's log, as one taken before the
// node had read any of it, and names it.
func offersNothingOf(t *testing.T, e *Engine, domain statelog.Domain) statelog.Manifest {
	t.Helper()
	s, dir, apart := e.core.Load().log, t.TempDir(), t.TempDir()
	newest, have := newestSnapshot(s.snapshotDir)
	if !have {
		t.Fatalf("%s offers no snapshot", s.nodeID)
	}
	file := filepath.Join(dir, "rows.db")
	if err := copyFile(file, filepath.Join(s.snapshotDir, newest.Artifact)); err != nil {
		t.Fatal(err)
	}
	db, _ := storetest.OpenEstate(t, filepath.Join(dir, "node.db"), store.Options{ReplicatedPath: file}, 1)
	defer func() { _ = db.Close() }()
	if err := db.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE ? || '\_%' ESCAPE '\'`, domain.Name())
		if err != nil {
			return err
		}
		var clear []string
		for rows.Next() {
			var table string
			if err := rows.Scan(&table); err != nil {
				return errors.Join(err, rows.Close())
			}
			clear = append(clear, `DELETE FROM `+table)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, table := range []string{"statelog_cursor", "statelog_consumed", "statelog_anchor"} {
			clear = append(clear, `DELETE FROM `+table+` WHERE stream = '`+domain.Stream().Name+`'`)
		}
		for _, do := range clear {
			if _, err := tx.ExecContext(t.Context(), do); err != nil {
				return fmt.Errorf("%s: %w", do, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lag := uint64(0)
	var registered []statelog.Registered
	for _, d := range registeredDomains() {
		registered = append(registered, statelog.Registered{Domain: d, Spec: d.Stream(),
			Health: func() statelog.Health { return statelog.Health{Drained: true, Lag: &lag} }})
	}
	snapper, err := statelog.NewSnapshotter(statelog.SnapshotDeps{Domains: registered, File: db.Replicated(), Dir: apart,
		NodeID: s.nodeID, EngineVersion: "v0.0.0-test", Interval: 24 * time.Hour,
		Recipients: func(context.Context) (int, error) { return 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	taken, err := snapper.Take(t.Context())
	if err != nil || taken.Domains[domain.Name()].Seq != 0 {
		t.Fatalf("a snapshot that holds nothing of %s: %+v (%v)", domain.Name(), taken.Domains[domain.Name()], err)
	}
	// BESIDE THE NODE'S OWN, which is too recent for another to be taken there, and the manifest last, as the engine writes it.
	left, err := os.ReadDir(apart)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(left, func(a, b os.DirEntry) int {
		return cmp.Compare(strings.Count(a.Name(), ".json"), strings.Count(b.Name(), ".json"))
	})
	for _, entry := range left {
		if err := copyFile(filepath.Join(s.snapshotDir, entry.Name()), filepath.Join(apart, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
	return taken
}

// AFTER A RESTORE THE REGISTER SAYS WHERE A NODE STOOD BEFORE THAT, so an eviction of it names an earlier place than its rows end at. Made
// within [statelog.UnplacedRoom] after the newest record of those it covers nothing past that place: a node that needs a snapshot keeps
// its rows, and says what ends that. Evicted once more it takes the peer's, also where it didn't run in between, so that the second
// eviction names the same place.
//
// Mutations: let the first eviction cover them; go by the place alone, and a node that stays off is evicted in vain for ever.
func TestAnEvictionSoonAfterANodesNewestRecordIsMadeOnceMore(t *testing.T) {
	t.Parallel()
	advisor := advisordomain.Domain{}
	stream := advisor.Stream().Name
	for name, runs := range map[string]bool{"the node runs in between": true, "it is off until after the second": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := stageUnplacedPair(t, true) // the damaged pages have B ask for a snapshot, and its rows of the advisor's log are whole
			file := store.ReplicatedPath(p.b.Store.Path, p.b.Store.ReplicatedPath)
			evicts := func(op string) (at time.Time, names *statelog.PeerStands) {
				t.Helper()
				e, back := bootNode(t, &p.a, p.cfg)
				waitUntil(t, 30*time.Second, "A to admit seats", hydrated(t, e))
				at = evictedAt(t, e, p.nodeB, op, advisor)
				on := e.core.Load().log.Domain(advisor.Name())
				seq, found, err := on.log.LastSeq(t.Context(), advisordomain.EvictionSubject(p.nodeB).Wire())
				if err != nil || !found {
					t.Fatalf("find the last word on B: %v, %v", found, err)
				}
				_, payload, _, held, err := on.standing().At(t.Context(), seq)
				if err != nil || !held {
					t.Fatalf("read the record at %d: %v, %v", seq, held, err)
				}
				gate, err := advisor.Evicts(payload)
				if err != nil {
					t.Fatal(err)
				}
				p.offered = snapshotOf(t, e, p.a.Node.ID)
				stopNode(e, back)
				return at, gate.Stands
			}
			at, first := evicts("soon")
			if first == nil || first.StreamCreatedAt.IsZero() {
				t.Fatalf("the premise: the first eviction says that B stood at %+v, want a place", first)
			}
			// Its newest record there is as old as it can be for the eviction to be too soon, however long A took to start.
			newest := at.Add(time.Millisecond - statelog.UnplacedRoom).UnixMicro()
			execsOnFile(t, file, fmt.Sprintf(`UPDATE statelog_consumed SET stored_at = %[1]d WHERE stream = '%[2]s' AND position =
				(SELECT MAX(position) FROM statelog_consumed WHERE stream = '%[2]s')`, newest, stream))
			execsOnFile(t, file, fmt.Sprintf(`UPDATE statelog_cursor SET stored_at = %[1]d, newest_stored_at = %[1]d WHERE stream = '%[2]s'`, newest, stream))
			if runs {
				e, back := bootNodeWith(t, &p.b, p.cfg, p.offered)
				s := e.core.Load().log
				held, _, err := statelog.NewestConsumed(t.Context(), s.estate().Reader(), advisor)
				if err != nil || held.Seq <= first.Seq {
					t.Fatalf("the premise: B's rows end at %+v (%v), want them past %+v, which the eviction names", held, err, first)
				}
				need, err := s.replayable(t.Context(), s.openLogs())
				if err != nil {
					t.Fatal(err)
				}
				keeps := slices.ContainsFunc(need.kept, func(l statelog.LostRows) bool { return l.Stream == stream && l.SinceEvicted })
				if said := statelog.BesidesSaid(need.kept, nil); !keeps || !strings.Contains(said, "evict it once more") {
					t.Errorf("B keeps %v and says %q, want the advisor's among them, and that it's evicted once more", need.kept, said)
				}
				if got := adoptions(t, back); got > 0 || !holdsPage(t, e, ownPage) {
					t.Fatalf("B took %d snapshots over records that nobody gave up", got)
				}
				s.publishPositions(t.Context())
				stopNode(e, back)
			}
			p.lastsPast(t) // for the pages, whose rows are damaged
			_, second := evicts("once-more")
			if second == nil || (second.Seq > first.Seq) != runs {
				t.Fatalf("the premise: the evictions say that B stood at %+v and %+v, want further on only where it ran: %v", first, second, runs)
			}
			e, _ := adoptsAtBoot(t, &p.b, p.cfg, p.offered)
			if !holdsPage(t, e, "A wrote on") || holdsPage(t, e, ownPage) {
				t.Error("evicted once more, B doesn't hold what A does")
			}
		})
	}
}

// NO BACKUP IS MADE OF ROWS THAT CAN'T SAY WHERE THEY ARE, whichever row it is: the newest backup's database is what a node
// alone is sent to, and one with the damage in it would bring that back. Nor does a file with it pass for a snapshot.
//
// A BROKEN PAGE AMONG THE RECORDS HELD BACK, which that read doesn't ask for, is found by the check of the finished copy.
//
// Mutations: ask the checkpoint's row alone; leave out the re-anchors, or what the rows left out; check no page of the copy.
func TestNoBackupCarriesADamagedRow(t *testing.T) {
	e, back, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	quietHeartbeat(e.core.Load().log)
	createEventually(t, e.PagesStore(), doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman},
		doclet.NewPage{Container: "HOME", Title: "Kept", Body: "a"})
	stream := doclet.Domain{}.Stream().Name
	damages := besideTheRow()
	damages["their checkpoint"] = unplacesRow(stream)
	repairs := map[string]string{
		"its reanchors":      `DELETE FROM statelog_reanchored WHERE held = '{'`,
		"what they left out": `DELETE FROM statelog_left_out WHERE seq = 'g1'`,
		"their checkpoint":   placesRow(stream),
	}
	for what, damage := range damages {
		execsOnRows(t, back, damage)
		_, err := e.Backups().Take(t.Context(), filepath.Join(t.TempDir(), "backup"))
		if !errors.Is(err, statelog.ErrNoPlace) {
			t.Errorf("%s damaged: a backup = %v, want the refusal that says so", what, err)
		}
		file := filepath.Join(t.TempDir(), "copy.db")
		if _, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), file); err != nil {
			t.Fatal(err)
		}
		if _, err := statelog.CursorsInFile(t.Context(), file); !errors.Is(err, statelog.ErrNoPlace) {
			t.Errorf("%s damaged: a copy of the file = %v, want it to be no snapshot", what, err)
		}
		execsOnRows(t, back, repairs[what])
	}
	if _, err := e.Backups().Take(t.Context(), filepath.Join(t.TempDir(), "backup")); err != nil {
		t.Errorf("once all rows read, a backup = %v, want one", err)
	}

	file := filepath.Join(t.TempDir(), "copy.db")
	made, err := storetest.ReplicatedDB(t, back.Store.Replicated()).Backup(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	whole, roots, size := pagesOf(t, file)
	table := doclet.Domain{}.DeferredTable()
	for broken, page := range map[bool][]byte{false: whole, true: slices.Clone(whole)} {
		if broken {
			clear(page[(roots[table]-1)*size : roots[table]*size])
		}
		if err := errors.Join(os.RemoveAll(file+"-wal"), os.WriteFile(file, page, 0o600)); err != nil {
			t.Fatal(err)
		}
		if err := store.VerifyCopy(t.Context(), file, made.Migrations); broken != (err != nil) {
			t.Errorf("a copy with a broken page of the records held back, %v, is checked with %v", broken, err)
		}
	}
}

// WHAT THIS NODE SAYS IT HAD READ IS TAKEN BEFORE THE LOG'S END, where its rows can't say: a loop that goes on reads records as
// they are weighed, and one that is later than that end would be held for a record the log lost.
//
// Mutation: ask the log first.
func TestWhatADamagedNodeHadReadIsTakenBeforeTheLogsEnd(t *testing.T) {
	t.Parallel()
	e, back, _ := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	holdHeartbeat(t, s)
	quietHeartbeat(s)
	writesPage(t, e, "Kept")
	pages := s.Domain(doclet.Domain{}.Name())
	at := pages.runner.Stance()
	execsOnRows(t, back, unplacesRow(pages.spec.Name))
	rows, err := s.rowsOf(t.Context(), pages.domain, pages.log, func(ctx context.Context) (jetstream.LogStats, error) {
		ends, err := pages.log.Stats(ctx)
		later := coord.StoodIn{StreamCreatedAt: at.KeyedTo, Generation: at.At.Generation, Seq: ends.LastSeq + 1, StoredAt: time.Now().UTC()}
		s.setOwnRead(pages.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: later}) // a beat right after that end
		return ends, err
	})
	if err != nil || rows.unread == nil {
		t.Fatalf("its rows are weighed as %+v (%v), want a place that can't be read", rows, err)
	}
	if rows.untold != nil || rows.cp.At.Seq != at.At.Seq {
		t.Errorf("its rows are weighed up to %d (%v), want %d, which they hold and the log had", rows.cp.At.Seq, rows.untold, at.At.Seq)
	}
}

// A NODE ALONE WHOSE LOGS STILL BEGIN AT THEIR FIRST RECORD needs no backup, as [statelog.UnplacedWays] says: without the damaged
// database it reads them again, and asks about nothing.
func TestANodeAloneReadsItsWholeLogsAgain(t *testing.T) {
	t.Parallel()
	p := stageUnplacedPair(t, false)
	p.putsAside(t)
	e, back := bootNode(t, &p.b, p.cfg)
	reanchorsWhatIsNamed(t, e, false)
	waitUntil(t, 60*time.Second, "B to read its pages again", func() bool {
		return holdsPage(t, e, ownPage) && holdsPage(t, e, sincePage)
	})
	p.servesAgain(t, e, back)
}

// A NODE OVER A DAMAGED ROW OFFERS NO REANCHOR, of any log that claims identity, since each needs the place of all: the line and
// both answers name the log without one and what gives it one. The broker is fine, and nobody is sent to it.
//
// Mutations: say the line as over readable rows; ask only the log that is to be re-anchored, which stops its loop before the
// others' places are asked; read the row some other way.
func TestRowsWithoutAPlaceAreNotOfferedAReanchor(t *testing.T) {
	logs := captureLogs(t)
	p := stageUnplacedPair(t, false)
	e, back := bootNodeWith(t, &p.b, p.cfg, p.offered)
	s := e.core.Load().log
	var said string
	waitUntil(t, 30*time.Second, "B to say that it takes no snapshot", func() bool {
		s.publishPositions(t.Context())
		for _, line := range logs.records(t) {
			if line["msg"] == "statelog_adoption_undecided" {
				said, _ = line["detail"].(string)
			}
		}
		return said != ""
	})
	if !strings.Contains(said, statelog.KeepsNoRows) || strings.Contains(said, "To keep this node's, stop the peer") {
		t.Errorf("the line says %q", said)
	}
	pages, tracker := doclet.Domain{}.Stream().Name, worklet.Domain{}.Stream().Name
	refuses := func(stream, names string, silent bool) {
		t.Helper()
		_, status := e.ReanchorStatus(t.Context(), stream)
		_, verb := e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: "any", Force: true, Discard: true, By: reanchorOperator})
		for what, err := range map[string]error{"its status": status, "the reanchor": verb} {
			told, ok := statelog.Tell(err)
			switch {
			case !ok || !errors.Is(err, statelog.ErrReanchorRefused):
				t.Errorf("%s of %s ends with %v, want a refusal in words", what, stream, err)
			case !strings.Contains(told, names) || strings.Contains(told, "Check the broker") || strings.Contains(told, "Scan error"):
				t.Errorf("%s of %s says %q", what, stream, told)
			case errors.Is(err, statelog.ErrNoPlace) == silent || strings.Contains(told, statelog.UnplacedWays) == silent || strings.Contains(told, "in a minute") != silent:
				t.Errorf("%s of %s, over a store that gave no answer: %v, says %q", what, stream, silent, told)
			}
		}
	}
	loops := applyLoops(s)
	refuses(pages, pages, false)
	refuses(tracker, pages, false)
	if now := applyLoops(s); len(loops) == 0 || !maps.Equal(now, loops) {
		t.Errorf("a refused reanchor stopped a log: %d loops, %d before, want the same ones", len(now), len(loops))
	}
	if _, err := e.ReanchorStatus(t.Context(), usage.Domain{}.Stream().Name); err != nil {
		t.Errorf("the log of the usage, whose reanchor looks at no other: %v", err)
	}
	quietHeartbeat(s)
	waitUntil(t, 30*time.Second, "no join to be under way", func() bool { return joinIsOver(s) })
	if err := back.Store.CloseReplicated(); err != nil {
		t.Fatal(err)
	}
	refuses(pages, "its database didn't answer", true)
}

// WHAT A NODE THAT CAN'T SAY WHERE ITS ROWS ARE HAD READ STILL COUNTS FOR THE OTHERS: a peer refuses a log over the later generation
// that it stood in, and its damage doesn't take that back. This node's own damaged row is no peer that went past it. ONE THAT OPENED A
// GENERATION AND HASN'T CONSUMED ITS RECORD last read in the one before, and the log says whose the new one is.
//
// Mutations: go by the zeros on the row; go by what it had read for this node too; ask the log for unreadable rows alone.
func TestWhereADamagedPeerLastStoodStillCounts(t *testing.T) {
	t.Parallel()
	e, _, _ := engineWithRecords(t)
	s := e.core.Load().log
	holdHeartbeat(t, s)
	quietHeartbeat(s)
	tracker := s.Domain(worklet.Domain{}.Name())
	newest := func(node string, in uint32) uint32 {
		t.Helper()
		stance := tracker.runner.Stance()
		rows := []coord.NodePositions{{NodeID: node, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{
			tracker.domain.Name(): {Unplaced: true, Stood: coord.StoodIn{StreamCreatedAt: stance.KeyedTo,
				Generation: in, Seq: stance.At.Seq + 1, StoredAt: time.Now().UTC()}}}}}
		of := s.fleetGenerations(t.Context(), registerRows{read: rows}, s.readFloors(t.Context()), s.openLogs(), s.statsNow(),
			map[string]uint32{tracker.domain.Name(): tracker.runner.Committed().Generation})[tracker.domain.Name()]
		if of.err != nil {
			t.Fatal(of.err)
		}
		return of.newest
	}
	own := tracker.runner.Committed().Generation
	if at := newest("node-x", own+1); at != own+1 {
		t.Errorf("beside a damaged peer that stood in generation %d the fleet is on %d", own+1, at)
	}
	if at := newest(s.nodeID, own+1); at != own {
		t.Errorf("by its own damaged row the node is passed by generation %d, want its own, %d", at, own)
	}
	if at := newest("node-x", own); at != own {
		t.Errorf("beside a damaged peer that opened no generation the fleet is on %d, want %d", at, own)
	}
	opensNext(t, tracker)
	if at := newest("node-x", own); at != own+1 {
		t.Errorf("beside a damaged peer that opened generation %d and hasn't consumed its record the fleet is on %d", own+1, at)
	}
	if at := newest("node-y", own); at != own {
		t.Errorf("beside a damaged peer that didn't open generation %d the fleet is on %d, want %d", own+1, at, own)
	}
}

// AN EVICTION STANDS AS ITS PEER'S ROW GOES BAD: it names a checkpoint, which a read's barrier had moved past the last record
// consumed, and a damaged row says that record alone. So this node goes on past the peer, unless it had read on since.
//
// Mutations: hold what the peer last read to the very place named; take any damaged peer for one that read nothing since; say of
// the row that it can tell where the rows are.
func TestAnEvictionStandsAsItsPeersRowGoesBad(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	quietRetention(t, e)
	s := e.core.Load().log
	holdHeartbeat(t, s) // The beats below are the only ones: one between a peer's row and its eviction refuses over it for good.
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	mustEvict(t, e, "a write", "op-1", "node-x")
	barrier := barrierOn(t, running)
	waitUntil(t, 20*time.Second, "the barrier to be consumed", func() bool { return running.runner.Committed().Seq >= barrier })
	s.publish(t.Context())
	own, _, err := e.Backends().Fleet.PositionsOf(t.Context(), s.nodeID)
	if err != nil {
		t.Fatal(err)
	}
	later := own.Domains[name]
	if later.Seq < barrier || later.CheckpointStoredAt.IsZero() || later.Stood.Seq == 0 || later.Stood.Seq >= barrier {
		t.Fatalf("behind a barrier at %d this node's row is %+v, want its checkpoint there, with its instant, past what it consumed", barrier, later)
	}
	later.Generation, later.Stood.Generation = later.Generation+1, later.Stood.Generation+1
	opener := later
	opener.Stood.Generation--
	opener.OpenerSeq, opener.OpenerStoredAt = later.Seq+1, later.CheckpointStoredAt.Add(time.Second)
	readOn := later.Stood
	readOn.Seq, readOn.StoredAt = later.Seq+1, later.CheckpointStoredAt.Add(time.Minute)
	for _, tc := range []struct {
		node  string
		named coord.DomainPosition
		last  coord.StoodIn // as it is damaged
		gone  bool
	}{
		{"node-on-a-barrier", later, later.Stood, true},
		{"node-with-an-opener-unread", opener, opener.Stood, true},
		{"node-that-read-on", later, readOn, false}, // the last, since this node refuses over it
	} {
		stands := func(when string, at coord.DomainPosition, want bool) {
			t.Helper()
			if err := e.Backends().Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: tc.node, At: time.Now().UTC(),
				Domains: map[string]coord.DomainPosition{name: at}}); err != nil {
				t.Fatal(err)
			}
			s.publish(t.Context())
			gone, err := s.goneOn(t.Context(), running.domain, running.spec, running.standing(), []string{tc.node}, false)
			if refused := running.runner.StreamIdentity(); err != nil || gone[tc.node] != want || want && refused != nil {
				t.Errorf("%s, %s: it's gone: %v (%v), and this node is refused by %v; want it gone: %v", tc.node, when, gone[tc.node], err, refused, want)
			}
		}
		if err := e.Backends().Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: tc.node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{name: tc.named}}); err != nil {
			t.Fatal(err)
		}
		if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: tc.node, OpID: statelog.NewOpID(time.Now(), tc.node),
			By: gateOperator, Force: true}); err != nil || !res.Complete() {
			t.Fatalf("evict %s: %v %+v", tc.node, err, res)
		}
		stands("its row as the eviction names it", tc.named, true)
		damaged := coord.DomainPosition{Unplaced: true, Stood: tc.last}
		stands("its row damaged", damaged, tc.gone)
		others, _, err := s.othersOn(t.Context(), running, registerRows{read: []coord.NodePositions{{NodeID: tc.node,
			Domains: map[string]coord.DomainPosition{name: damaged}}}}, s.nodeID, func(coord.NodePositions) bool { return false })
		if err != nil || len(others) != 1 || !others[0].Unplaced || !others[0].Evicted {
			t.Errorf("a reanchor has %s as %+v (%v), want it evicted, and as one that can't say where its rows are", tc.node, others, err)
		}
	}
}

// AN EVICTED NODE WITH A DAMAGED ROW IS REFUSED UNTIL IT HAS ANOTHER NODE'S ROWS, with the flag too, and readmitted as they are there: the
// way that its refusal names, walked to its end.
//
// Mutations: publish the zeros alone; judge them.
func TestAnEvictedNodeIsReadmittedOnceItsDamagedRowIsReplaced(t *testing.T) {
	t.Parallel()
	p, pages := stageUnplacedPair(t, true), doclet.Domain{}
	n := &lostRead{node: p.b, aged: p.a, cfg: p.cfg}
	n.node.Node.ID = p.nodeB // which the node took from its host, and a presence has to name
	n.together(t)
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	waitUntil(t, 30*time.Second, "A to admit seats", hydrated(t, a))
	p.lastsPast(t)
	evictedAt(t, a, p.nodeB, "evict-b", pages)
	offersItsRows(t, a)

	holds := &refusingHolds{} // or B takes these rows as it starts
	b, back := bootNodeWith(t, &n.node, n.cfg, func(back *Backends) {
		claimPresences(t, back.Coord, map[string][]string{p.nodeB: {"data"}})
		holds.fleetRegister, back.Fleet = back.Fleet, holds
	})
	b.startDataView(t.Context())
	quietRetention(t, b)
	s := b.core.Load().log
	beats := func() {
		s.rejoinMu.Lock()
		s.rejoinAfter = time.Time{} // it asks the fleet at each beat
		s.rejoinMu.Unlock()
		a.core.Load().log.publishPositions(t.Context())
		s.publishPositions(t.Context())
	}
	waitUntil(t, 60*time.Second, "B to try to take A's snapshot", func() bool {
		beats()
		return holds.asked.Load() > 0
	})
	if adoptions(t, back) > 0 {
		t.Fatal("B took A's snapshot without its hold")
	}
	readmit := func(op string, force bool) (GateResult, error) {
		return a.core.Load().gate.Readmit(t.Context(), GateRequest{Node: p.nodeB, OpID: statelog.NewOpID(time.Now(), op), By: gateOperator, Force: force})
	}
	for _, force := range []bool{false, true} {
		_, err := readmit("early", force)
		if refusal, refused := errors.AsType[*statelog.ReadmissionRefusal](err); !refused || !refusal.Unplaced || refusal.Domain != pages.Name() {
			t.Fatalf("beside its damaged row, forced %v, the readmission of B is answered %v, want it refused over that row", force, err)
		}
	}
	holds.lifted.Store(true)
	waitUntil(t, 60*time.Second, "B to take A's snapshot", func() bool {
		beats()
		return adoptions(t, back) > 0 && joinIsOver(s)
	})
	beats()
	if res, err := readmit("after", false); err != nil || !res.Complete() {
		t.Fatalf("with A's rows the readmission of B is answered %v, %+v", err, res)
	}
}
