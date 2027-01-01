package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// losesItsRows takes node's replicated database away and the snapshots it keeps beside it, as a
// lost volume does. With one left the node may take its rows from it
// ([TestANodeWithASnapshotOfItsOwnNeedsNoReanchor]).
func losesItsRows(t *testing.T, node *config.Bootstrap) {
	t.Helper()
	for _, file := range []string{"", "-wal"} {
		if err := os.Remove(store.ReplicatedPath(node.Store.Path, "") + file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("lose %s's rows: %v", node.Node.ID, err)
		}
	}
	if err := os.RemoveAll(node.Store.SnapshotDirFor()); err != nil {
		t.Fatalf("lose %s's snapshots: %v", node.Node.ID, err)
	}
}

// keepsRows is a copy of node's replicated database as it stands, for [getsRows].
func keepsRows(t *testing.T, node *config.Bootstrap) map[string][]byte {
	t.Helper()
	kept := map[string][]byte{}
	for _, file := range []string{"", "-wal"} {
		body, err := os.ReadFile(store.ReplicatedPath(node.Store.Path, "") + file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("copy %s's rows: %v", node.Node.ID, err)
		}
		kept[file] = body
	}
	return kept
}

// getsRows replaces node's replicated database with a copy of [keepsRows], or an empty one.
func getsRows(t *testing.T, node *config.Bootstrap, kept map[string][]byte) {
	t.Helper()
	losesItsRows(t, node)
	for file, body := range kept {
		if err := os.WriteFile(store.ReplicatedPath(node.Store.Path, "")+file, body, 0o600); err != nil {
			t.Fatalf("give %s its older rows: %v", node.Node.ID, err)
		}
	}
}

// replacedStage is A's reanchor of a restored broker and what B wrote in that generation, with both
// stopped, and copies of their rows from before.
type replacedStage struct {
	divergedBroker

	// older is B's rows from before the lost records, and before A's from before its reanchor.
	older, before map[string][]byte
	// wrote is where B's rows stood on the tracker's log, and findings how many the advisor's held.
	wrote    statelog.Position
	findings int
}

// stageBothInOneGeneration has A open a generation and B take its rows, by the engine's own transfer,
// and write there. B KEEPS A SNAPSHOT from before those writes, on purpose: it takes one whenever a
// peer counts, so a case that loses its rows alone decides nothing.
func stageBothInOneGeneration(t *testing.T) replacedStage {
	t.Helper()
	d := replacedStage{divergedBroker: stageRestoredBroker(t)}
	d.older = keepsRows(t, &d.b)
	loseAlarmsOfA(t, d.divergedBroker)
	d.before = keepsRows(t, &d.a)
	was, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	eb := adoptsTheOffer(t, &d.b, d.cfg, offered, 1)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	waitUntil(t, 60*time.Second, "B to keep a snapshot of generation 1", func() bool {
		kept, found := newestSnapshot(d.b.Store.SnapshotDirFor())
		return found && kept.Domains[worklet.Domain{}.Name()].Generation == 1
	})
	// A LOG B WROTE NOTHING TO says nowhere that it had a part in the generation there, and rows
	// past a log's end evict nobody: so B writes on past what A's older rows had read, on both the
	// logs that lost something. On the advisor's that is the eight alarms and one or two of A's own.
	raiseAlarmsOn(t, eb, d.b.Node.ID, 16)
	for i, last := 0, uint64(0); last <= was.Seq; i++ {
		retitle(t, eb, fmt.Sprintf("op-b-%d", i), "t-1", fmt.Sprintf("edit %d on B", i))
		var err error
		if _, last, err = eb.core.Load().log.Domain(worklet.Domain{}.Name()).log.Bounds(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	retitle(t, eb, "op-b", "t-1", "on B at generation 1")
	eb.core.Load().log.publishPositions(t.Context())
	d.wrote, d.findings = trackerStands(eb), countRows(t, eb, `SELECT COUNT(*) FROM advisor_findings`)
	stopNode(eb, eb.backends)
	return d
}

// A NODE WHOSE DATABASE WAS REPLACED GOES ON in the generation that stands open, once the only
// other node is gone for good and evicted: whichever of them opened it, it has every record the
// log holds, and it is asked first about those that only the replaced database had.
//
// Mutations: abandon the generation an evicted node's row, or its trim floor, stands at, whoever
// opened it; judge the rows by a log with no time left; open another generation where nothing is lost, or none where something is; ask nothing; ask over rows that lost nothing; name no
// other log that asks.
func TestANodeWhoseDatabaseWasReplacedGoesOn(t *testing.T) {
	t.Parallel()
	const empty, older, before = "an empty database", "a copy from before the lost records", "a copy from before the reanchor"
	for name, tc := range map[string]struct {
		opened bool
		rows   string
	}{
		"it opened the generation, " + empty:  {true, empty},
		"it opened the generation, " + older:  {true, older},
		"it opened the generation, " + before: {true, before},
		"it only wrote there, " + empty:       {false, empty},
		"it only wrote there, " + older:       {false, older},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageBothInOneGeneration(t)
			rows := map[string]map[string][]byte{empty: nil, older: d.older, before: d.before}
			left, gone := &d.a, d.b.Node.ID
			if !tc.opened {
				left, gone = &d.b, d.a.Node.ID
			}
			getsRows(t, left, rows[tc.rows])
			e, _ := bootNode(t, left, d.cfg)
			if there, err := livePresences(t.Context(), e.backends.Coord); err != nil ||
				slices.Contains(there, statelog.Presence{NodeID: gone}) {
				t.Fatalf("the premise: %v are there (%v), want %s gone", there, err, gone)
			}
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			waitUntil(t, 20*time.Second, "the replaced rows to stop at the reanchor", func() bool {
				return tc.rows != before && running.runner.Stopped() != nil || tc.rows == before && knowsItWasPassed(t, e, gone)
			})
			res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: gone,
				OpID: statelog.NewOpID(time.Now(), "lost-for-good"), By: gateOperator, Force: true})
			if err != nil || !res.Complete() {
				t.Fatalf("evict %s: %v; not on every log: %s", gone, err, refusedOn(t, e, res))
			}
			// THE GONE ONE LEFT ITS ROW AND A TRIM FLOOR, both at the generation it stood in.
			quietRetention(t, e)
			if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: running.domain.Name(), Generation: 1,
				TrimTo: 1, Floor: 1, RemovedFrom: running.runner.StreamCreatedAt(), At: time.Now().UTC(), By: gone}); err != nil {
				t.Fatalf("publish the floor %s left: %v", gone, err)
			}
			view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil {
				t.Fatal(err)
			}
			// A STATUS THAT HAS NO TIME TO READ THE LOG SAYS SO, never that nothing is to be done.
			short, err := e.ReanchorStatusWithin(t.Context(), running.spec.Name, time.Nanosecond)
			if err != nil || short.Uncounted == "" || short.Case != "" || short.Refusal != "" || short.CreatedAt != view.CreatedAt ||
				view.Uncounted != "" {
				t.Fatalf("in no time the status answers %+v (%v), want it to say that it read nothing", short, err)
			}
			// NOR DOES IT JUDGE THE ROWS' REANCHORS THEN, which can take a walk of the whole log.
			late, err := e.reanchorFacts(t.Context(), running, time.Unix(1, 0))
			if !errors.Is(err, errTimeUp) || !reflect.DeepEqual(late.Reanchors, statelog.JudgedReanchors{}) {
				t.Fatalf("with its time up it judged %+v (%v), want nothing judged", late.Reanchors, err)
			}
			ask := ReanchorRequest{Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			if tc.rows != before {
				_, err := e.Reanchor(t.Context(), ask)
				if !errors.Is(err, statelog.ErrReanchorRefused) || toldOrError(err) != view.Lacking {
					t.Fatalf("the reanchor answers %v and the status asks %q, want both to ask the same", err, view.Lacking)
				}
				for _, want := range []string{"of generation 0", "force flag", gone, "FINAL", advisordomain.Domain{}.Stream().Name} {
					if !strings.Contains(view.Lacking, want) {
						t.Errorf("no %q in what it asks: %q", want, view.Lacking)
					}
				}
				ask.Force = true
			} else if view.Lacking != "" || view.Splitting != "" {
				t.Fatalf("it asks %q and refuses with %q over rows that hold all the replaced ones did, after the eviction %+v",
					view.Lacking, view.Splitting, res.Domains)
			}
			// WITH SOMETHING LOST, THE NEXT GENERATION, over the one that stands open.
			goesOnIn := uint32(1)
			if tc.rows != before {
				goesOnIn = 2
			}
			plan, err := e.Reanchor(t.Context(), ask)
			if err != nil || plan.Generation != goesOnIn || plan.Opens != (goesOnIn == 2) || plan.Case != statelog.ReanchorReplaced || view.Case != plan.Case ||
				view.Discards != nil || plan.Then != 0 {
				t.Fatalf("the reanchor answers %+v, %v and the status %+v, want generation %d with nothing discarded", plan, err, view, goesOnIn)
			}
			waitUntil(t, 20*time.Second, "the edit on B to be back", func() bool {
				return countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE id = 't-1' AND title = 'on B at generation 1'`) == 1
			})
			mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
			weighsTheTailOfAnEarlierGeneration(t, e, running)
		})
	}
}

// weighsTheTailOfAnEarlierGeneration is that a peer's row counts by a record of an EARLIER generation than e's own that the log
// lost, and not by one of a later generation. Once that peer is evicted, it doesn't count any more.
//
// Mutations: weigh only who stands beside e's rows; ask who is evicted only of those in e's generation or a later one.
func weighsTheTailOfAnEarlierGeneration(t *testing.T, e *Engine, running *runningLog) {
	t.Helper()
	// WITH NO BEAT MEANWHILE: one that read node-late's row would stop e's applier at that later generation, as it should,
	// and the eviction below would never be applied here.
	s := e.core.Load().log
	s.publishing.Lock()
	defer s.publishing.Unlock()
	for node, gen := range map[string]uint32{"node-early": 0, "node-late": running.runner.Committed().Generation + 1} {
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{running.domain.Name(): {Generation: gen, Seq: 99_999,
				CheckpointStoredAt: time.Now().UTC(), StreamCreatedAt: running.runner.KeyedTo()}}}); err != nil {
			t.Fatalf("publish %s's row: %v", node, err)
		}
	}
	in, err := e.reanchorInputs(t.Context(), running)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Ahead) != 1 || in.Ahead[0].Node != "node-early" || in.Ahead[0].Held == statelog.HeldThere {
		t.Errorf("in generation %d it weighs %+v, want node-early alone, whose record nobody else holds", in.Generation, in.Ahead)
	}
	mustEvict(t, e, "an eviction of the peer behind", "op-early", "node-early")
	if in, err = e.reanchorInputs(t.Context(), running); err != nil || len(in.Ahead) != 0 {
		t.Errorf("with node-early evicted it weighs %+v (%v), want nobody", in.Ahead, err)
	}
}

// A NODE THAT STILL HAS A SNAPSHOT OF ITS OWN from the generation that stands open is asked nothing
// and needs no command, with the other node gone and not evicted: it takes its rows from the
// snapshot, and the log brings what it wrote since.
//
// Mutation: refuse the node's own snapshot.
func TestANodeWithASnapshotOfItsOwnNeedsNoReanchor(t *testing.T) {
	t.Parallel()
	for name, empty := range map[string]bool{"an empty database": true, "a copy from before the lost records": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageBothInOneGeneration(t)
			snapshots := d.b.Store.SnapshotDirFor()
			aside := snapshots + ".aside"
			if err := os.Rename(snapshots, aside); err != nil {
				t.Fatal(err)
			}
			rows := d.older
			if empty {
				rows = nil
			}
			getsRows(t, &d.b, rows)
			if err := os.Rename(aside, snapshots); err != nil {
				t.Fatal(err)
			}
			if kept, found := newestSnapshot(snapshots); !found || kept.Domains[worklet.Domain{}.Name()].Seq >= d.wrote.Seq {
				t.Fatalf("B keeps the snapshot %+v (%v), want one from before its last writes at %v", kept, found, d.wrote)
			}

			e, _ := bootNode(t, &d.b, d.cfg)
			s := e.core.Load().log
			waitUntil(t, 60*time.Second, "B to stand where it stood", func() bool {
				s.publishPositions(t.Context())
				at := trackerStands(e)
				return at.Generation == d.wrote.Generation && at.Seq >= d.wrote.Seq
			})
			waitUntil(t, 20*time.Second, "B's findings to be back", func() bool {
				return countRows(t, e, `SELECT COUNT(*) FROM advisor_findings`) >= d.findings
			})
			if got := taskState(t, e, "t-1").title; got != "on B at generation 1" {
				t.Errorf("the task's title is %q, want B's last one", got)
			}
			for _, running := range s.running() {
				if running.runner.Committed().Seq == 0 {
					continue // it holds no record, so there is no row to judge
				}
				if view, err := e.ReanchorStatus(t.Context(), running.spec.Name); err != nil || view.Case != "" || view.Lacking != "" {
					t.Errorf("%s: the status answers %+v (%v), want nothing to re-anchor and nothing lost", running.spec.Name, view, err)
				}
			}
			mustEvict(t, e, "a write with no command before it", "op-after", "node-after")
		})
	}
}

// refusedOn is each log that res isn't settled on, why, and how far e's rows and that log reach.
func refusedOn(t *testing.T, e *Engine, res GateResult) string {
	t.Helper()
	var out []string
	for _, on := range res.Domains {
		if on.done() {
			continue
		}
		running := e.core.Load().log.Domain(on.Domain)
		first, last, err := running.log.Bounds(t.Context())
		out = append(out, fmt.Sprintf("%s (%s; its rows at %v, the log from %d to %d, %v): %v", on.Domain, on.Outcome,
			running.runner.Committed(), first, last, err, on.Err))
	}
	return strings.Join(out, "; ")
}

// knowsItWasPassed is whether e has found that peer's row stands past its own on every log where it
// does. Each finds it on its own, and until then says only that the log holds other records, on
// which it can evict nobody.
func knowsItWasPassed(t *testing.T, e *Engine, peer string) bool {
	t.Helper()
	s := e.core.Load().log
	s.publishPositions(t.Context())
	row, found, err := e.backends.Fleet.PositionsOf(t.Context(), peer)
	if err != nil || !found {
		t.Fatalf("%s has no row (%v)", peer, err)
	}
	for _, running := range s.running() {
		if row.Domains[running.domain.Name()].Generation > running.runner.Committed().Generation &&
			!errors.Is(running.runner.StreamIdentity(), statelog.ErrGenerationPassed) {
			return false
		}
	}
	return true
}

// ONE DATA NODE, NOBODY TO TAKE ROWS FROM, whose broker was restored twice and whose database is
// then replaced by one from before both: the newest record says both reanchors, so what it wrote
// between them is back with what it wrote after, evictions too. What a restore took and nothing
// holds is named, for each of the two, before the force flag goes on without it.
//
// Mutations: say the newest reanchor alone; ask about its rows alone; leave out the evictions; don't
// ask over which rows this node's own generation was opened.
func TestALoneNodeWhoseDatabaseWasReplacedGoesThroughBothReanchors(t *testing.T) {
	t.Parallel()
	for name, empty := range map[string]bool{"an empty database": true, "a copy from before both": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			var kept map[string][]byte
			if !empty {
				kept = keepsRows(t, &d.b)
			}
			goesOn := func(id, evicts string) string {
				e, back := bootNode(t, &d.a, d.cfg)
				findsItsTrackerElsewhere(t, e)
				reanchorWhatItIsAheadOn(t, e)
				addsATask(t, e, id, "ENG", "written after a reanchor")
				mustEvict(t, e, "an eviction after a reanchor", "op-"+evicts, evicts)
				stopNode(e, back)
				copied := filepath.Join(brokertest.TempDir(t), "copy")
				copyStoppedBroker(t, copied, d.a.Stream.StoreDir)
				return copied
			}
			copied := goesOn("t-a", "node-x")
			keepsATaskAlone(t, &d.a, d.cfg, 1)
			restoreBroker(t, copied, &d.a)
			goesOn("t-a-later", "node-y")

			getsRows(t, &d.a, kept)
			e, _ := bootNode(t, &d.a, d.cfg)
			running := findsItsTrackerElsewhere(t, e)
			if in, err := e.reanchorInputs(t.Context(), running); err != nil || in.OwnOpened != 2 || !in.OwnElsewhere {
				t.Fatalf("its own generation is %d, over other rows: %v (%v), want 2 and true", in.OwnOpened, in.OwnElsewhere, err)
			}
			stream := running.spec.Name
			view, err := e.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != statelog.ReanchorReplaced {
				t.Fatalf("ReanchorStatus = %+v (%v), want the replaced case", view, err)
			}
			ask := ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
			_, err = e.Reanchor(t.Context(), ask)
			for _, want := range []string{"of generation 0", "of generation 1", "force flag"} {
				if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), want) {
					t.Fatalf("unasked, the reanchor = %v, want it to refuse and say %q", err, want)
				}
			}
			ask.Force = true
			if plan, err := e.Reanchor(t.Context(), ask); err != nil || plan.Generation != 3 || !plan.Opens {
				t.Fatalf("the reanchor = %+v (%v), want it to open generation 3 over the second", plan, err)
			}
			waitUntil(t, 20*time.Second, "both evictions to be back", func() bool {
				return countRows(t, e, `SELECT COUNT(DISTINCT node_id) FROM tracker_evictions WHERE node_id IN ('node-x', 'node-y')`) == 2
			})
			holdsExactly(t, e, "t-a", "t-a-later")
			mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
		})
	}
}

// THE SAME NODE ONCE THE TRIM HAS TAKEN ITS REANCHOR'S OWN RECORD: the floor that it published, and what it wrote
// since, say that it stood in that generation. So the force flag alone goes on over it, with every record left.
//
// Mutations: leave the floor unread, or the generations that the log's records are stamped with.
func TestALoneNodeGoesOnOverAReanchorWhoseRecordATrimTook(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	e, back := bootNode(t, &d.a, d.cfg)
	running := findsItsTrackerElsewhere(t, e)
	reanchorWhatItIsAheadOn(t, e)
	quietRetention(t, e)
	_, opened, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	addsATask(t, e, "t-a", "ENG", "written after the reanchor")
	if err = running.log.Purge(t.Context(), opened+1); err != nil {
		t.Fatal(err)
	}
	if err = coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: running.domain.Name(), Generation: 1,
		TrimTo: opened + 1, Floor: opened + 1, Removed: opened + 1, RemovedFrom: running.runner.StreamCreatedAt(),
		At: time.Now().UTC(), By: d.a.Node.ID}); err != nil {
		t.Fatal(err)
	}
	stopNode(e, back)

	getsRows(t, &d.a, nil)
	e, _ = bootNode(t, &d.a, d.cfg)
	running = e.core.Load().log.Domain(worklet.Domain{}.Name())
	stream := running.spec.Name
	var view ReanchorView
	waitUntil(t, 20*time.Second, "the empty rows to be told of the reanchor before", func() bool {
		view, err = e.ReanchorStatus(t.Context(), stream)
		return err == nil && view.Case == statelog.ReanchorReplaced
	})
	ask := ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}
	_, err = e.Reanchor(t.Context(), ask)
	for _, want := range []string{"newest backup", "force flag"} {
		if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), want) {
			t.Fatalf("unasked, the reanchor = %v, want it to refuse and say %q", err, want)
		}
	}
	ask.Force = true
	if plan, err := e.Reanchor(t.Context(), ask); err != nil || plan.Generation != 2 || plan.OpenerGone != 1 || plan.Discarded != nil {
		t.Fatalf("the reanchor = %+v (%v), want generation 2 over the first with nothing on the log dropped", plan, err)
	}
	waitUntil(t, 20*time.Second, "the task to be back", func() bool {
		return countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE id = 't-a'`) == 1
	})
}
