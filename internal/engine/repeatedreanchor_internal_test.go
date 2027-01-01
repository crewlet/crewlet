package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A NODE THAT ENDS BEFORE ITS ROWS READ THEIR OWN REANCHOR'S RECORD, over a broker that is
// then restored again from the same copy. Its checkpoint stands on a record every copy of
// the log holds, so only the record above it tells its history from the one another node
// opens in its place, under the same number.

// endsHere is the applier of a process that ends once its reanchor's checkpoint committed.
type endsHere struct{}

func (endsHere) Reanchored(statelog.Checkpoint) error { return nil }

// addsAProject writes a new project on e.
func addsAProject(t *testing.T, e *Engine, key string) {
	t.Helper()
	at := time.Now().UTC()
	mustApply(t, e, "the project "+key, func() (worklet.WriteResult, error) {
		return e.native.Load().writer.WriteDocument(t.Context(), "op-project-"+key, worklet.ProjectSubject(key), "",
			worklet.Project{V: worklet.DocumentVersion, Key: key, Name: "Project " + key, CreatedAt: at, UpdatedAt: at},
			worklet.ChangeProjectCreated, nil)
	})
}

// addsATask writes a new task on e.
func addsATask(t *testing.T, e *Engine, id, project, title string) {
	t.Helper()
	at := time.Now().UTC()
	mustApply(t, e, "the task "+title, func() (worklet.WriteResult, error) {
		return e.native.Load().writer.CreateTask(t.Context(), "op-"+id, worklet.Task{V: worklet.DocumentVersion, ID: id,
			Project: project, Type: "task", Title: title, Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
	})
}

// findsItsTrackerElsewhere waits until e refuses its tracker's rows over the log it is on.
func findsItsTrackerElsewhere(t *testing.T, e *Engine) *runningLog {
	t.Helper()
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	waitUntil(t, 20*time.Second, "the node to find its tracker on another history", func() bool {
		s.publishPositions(t.Context())
		return tracker.runner.StreamIdentity() != nil
	})
	return tracker
}

// reanchorsAndEnds boots node, re-anchors what refuses its rows, its tracker into opens,
// and ends it with each checkpoint committed and no record above one read.
func reanchorsAndEnds(t *testing.T, node *config.Bootstrap, cfg *config.Company, opens uint32) {
	t.Helper()
	e, back := bootNode(t, node, cfg)
	tracker, s := findsItsTrackerElsewhere(t, e), e.core.Load().log
	for _, running := range s.running() {
		if running.runner.StreamIdentity() == nil {
			continue
		}
		s.haltApplier(running.domain.Name())
		in, err := e.reanchorInputs(t.Context(), running)
		if err != nil {
			t.Fatalf("read what %s would be re-anchored from: %v", running.spec.Name, err)
		}
		record, err := generationEncoder(running.domain)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = statelog.Reanchor(t.Context(), statelog.ReanchorDeps{
			Domain: running.domain, Spec: running.spec, Stream: reanchorStreamOf(running), Record: record,
			Consumer: running.consumer, Runner: endsHere{}, Evicted: running.evicted, DB: s.estate(),
			By: reanchorOperator.Name, ByKind: reanchorOperator.Kind, OperatorID: reanchorOperator.OperatorID,
			NodeID: node.Node.ID, PeerGone: running.gonePeer(s), Evictions: running.evictionsOf(s),
			Readers: func(ctx context.Context) (statelog.LogReaders, error) { return e.readersOf(ctx, running) },
		}, in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt), Discard: true}); err != nil {
			t.Fatalf("re-anchor %s: %v", running.spec.Name, err)
		}
	}
	if cp, _, err := statelog.CheckpointOf(t.Context(), s.estate().Reader(), tracker.spec.Name); err != nil ||
		cp.At.Generation != opens || cp.Opener.Seq <= cp.At.Seq {
		t.Fatalf("the node ended at %+v (%v), want its reanchor's record still to read: the premise fails", cp, err)
	}
	stopNode(e, back)
}

// thirdNodesCopy starts node C with no rows on an empty broker, has it write a project and
// a task there, and answers C stopped with a copy of that broker.
func thirdNodesCopy(t *testing.T, d divergedBroker) (config.Bootstrap, string) {
	t.Helper()
	c := d.a
	c.Node.ID = "node-c"
	c.Store.Path = filepath.Join(brokertest.TempDir(t), "c", "crewlet.db")
	c.Stream.StoreDir = filepath.Join(brokertest.TempDir(t), "empty")
	SeedStore(t, &c)
	e, back := bootNode(t, &c, d.cfg)
	waitUntil(t, 20*time.Second, "C to admit seats", hydrated(t, e))
	addsAProject(t, e, "NEW")
	addsATask(t, e, "t-c", "NEW", "on C before the other reanchor")
	stopNode(e, back)
	copied := filepath.Join(brokertest.TempDir(t), "copy-of-new")
	copyStoppedBroker(t, copied, c.Stream.StoreDir)
	return c, copied
}

// refusesUnasked holds a reanchor of e's tracker to refusing without the word, and to
// naming id's record where one is given; it answers what the status said before.
func refusesUnasked(t *testing.T, e *Engine, id string) ReanchorView {
	t.Helper()
	stream := findsItsTrackerElsewhere(t, e).spec.Name
	view, err := e.ReanchorStatus(t.Context(), stream)
	if err != nil || (id != "") != (view.Discards != nil) || id != "" && !strings.Contains(view.Discards.OpID, id) {
		t.Fatalf("ReanchorStatus = %+v (%v), want it to discard %q", view, err, id)
	}
	if _, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt),
		By: reanchorOperator}); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), id) {
		t.Fatalf("unasked, the reanchor = %v, want it to refuse over %q", err, id)
	}
	return view
}

// holdsExactly holds e to those of the staged tasks named, and to none of the others.
func holdsExactly(t *testing.T, e *Engine, ids ...string) {
	t.Helper()
	want := map[string]int{}
	for _, id := range ids {
		want[id] = 1
	}
	for _, id := range []string{onlyOnB, "t-a", "t-a-later", "t-c", "t-c-later"} {
		if got := countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE id = ?`, id); got != want[id] {
			t.Errorf("at %s the rows hold %s %d time(s), want %d", trackerStands(e), id, got, want[id])
		}
	}
}

// B RE-ANCHORS AND ENDS, the broker is restored from the same copy again, A opens the same
// generation there, and B comes back. It never goes on along A's history: it stops, keeps
// what it alone holds, and refuses to discard what was written in A's generation unasked.
// On the operator's word it goes on from where its lost reanchor had it. Then A, whose
// generation B never went through, keeps what A alone holds in turn, and says so.
//
// On a REBUILT log B's rows still lack what C wrote there in the generation before: the
// record right below A's opener is applied, and the one by C right after it is void.
//
// Mutations: judge the log by the record at the checkpoint; send the rebuilt log's
// reanchor to the end; void from the lost generation on; say B went through generation 1.
func TestAReanchorLostToASecondRestoreIsDoneAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rebuilt bool
		which   statelog.ReanchorCase
		writer  string
		holds   []string
	}{
		"a restored log": {false, statelog.ReanchorRestored, "node-a", []string{onlyOnB}},
		"a rebuilt log":  {true, statelog.ReanchorRepeated, "node-c", []string{onlyOnB, "t-c"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			loseAlarmsOfA(t, d)
			alone := d.b
			restoreBroker(t, d.a.Stream.StoreDir, &alone)
			copied := filepath.Join(brokertest.TempDir(t), "copy-again")
			copyStoppedBroker(t, copied, d.a.Stream.StoreDir)
			keepsATaskAlone(t, &alone, d.cfg, 0)
			var c config.Bootstrap
			project := "ENG"
			if tc.rebuilt {
				c, copied = thirdNodesCopy(t, d)
				project = "NEW"
			}

			restoreBroker(t, copied, &d.b)
			reanchorsAndEnds(t, &d.b, d.cfg, 1)

			restoreBroker(t, copied, &d.a, &d.b, &c)
			ea, backA := bootNode(t, &d.a, d.cfg)
			findsItsTrackerElsewhere(t, ea)
			reanchorWhatItIsAheadOn(t, ea)
			tracker := ea.core.Load().log.Domain(worklet.Domain{}.Name())
			waitUntil(t, 20*time.Second, "A to apply the whole log", func() bool {
				stats, err := tracker.log.Stats(t.Context())
				return err == nil && trackerStands(ea).Seq >= stats.LastSeq
			})
			addsATask(t, ea, "t-a", project, "on A since")
			ea.core.Load().log.publishPositions(t.Context())
			offeredA := snapshotOf(t, ea, d.a.Node.ID)
			stopNode(ea, backA)
			if tc.rebuilt {
				ec := adoptsTheOffer(t, &c, d.cfg, offeredA, 1)
				waitUntil(t, 20*time.Second, "C to admit seats", hydrated(t, ec))
				addsATask(t, ec, "t-c-later", "NEW", "on C after the other reanchor")
				stopNode(ec, ec.backends)
			}

			eb, backB := bootNodeWith(t, &d.b, d.cfg, offeredA)
			stream := findsItsTrackerElsewhere(t, eb).spec.Name
			holdsExactly(t, eb, onlyOnB)
			view, err := eb.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != tc.which || view.Discards == nil || view.Discards.Writer != tc.writer {
				t.Fatalf("ReanchorStatus = %+v (%v), want the %s case discarding %s's newest", view, err, tc.which, tc.writer)
			}
			if _, err = eb.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt),
				By: reanchorOperator}); err == nil || !strings.Contains(err.Error(), view.Discards.OpID) {
				t.Fatalf("unasked, B's reanchor = %v, want it to refuse over %s", err, view.Discards.OpID)
			}
			reanchorWhatItIsAheadOn(t, eb)
			s := eb.core.Load().log
			again := s.Domain(worklet.Domain{}.Name())
			waitUntil(t, 20*time.Second, "B to follow the log to its end", func() bool {
				stats, err := again.log.Stats(t.Context())
				return err == nil && trackerStands(eb).Generation == 2 && trackerStands(eb).Seq >= stats.LastSeq
			})
			holdsExactly(t, eb, tc.holds...)
			s.publishPositions(t.Context())
			offeredB := snapshotOf(t, eb, d.b.Node.ID)
			stopNode(eb, backB)

			keepsItsRows(t, &d.a, d.cfg, offeredB, statelog.StopUndecided, "t-a", "on A since")
		})
	}
}

// A NUMBER BETWEEN: A opens 1 where B's lost reanchor had opened it, B does its own again
// into 2, and a second restore keeps A's record and loses B's. A finds nothing wrong and
// goes on writing in 1, which B's next reanchor, into 3, would make void. B names A's
// newest and refuses, though 1 isn't the number it lost.
//
// Mutations: ask about the lost number alone.
func TestARepeatedReanchorAsksAboutANumberBetween(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	keepsATaskAlone(t, &alone, d.cfg, 0)
	_, copied := thirdNodesCopy(t, d)

	restoreBroker(t, copied, &d.b)
	reanchorsAndEnds(t, &d.b, d.cfg, 1)

	restoreBroker(t, copied, &d.a, &d.b)
	ea, backA := bootNode(t, &d.a, d.cfg)
	findsItsTrackerElsewhere(t, ea)
	reanchorWhatItIsAheadOn(t, ea)
	addsATask(t, ea, "t-a", "NEW", "on A since")
	stopNode(ea, backA)
	withA := filepath.Join(brokertest.TempDir(t), "copy-with-a")
	copyStoppedBroker(t, withA, d.a.Stream.StoreDir)

	reanchorsAndEnds(t, &d.b, d.cfg, 2)

	restoreBroker(t, withA, &d.a, &d.b)
	ea, backA = bootNode(t, &d.a, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, ea))
	addsATask(t, ea, "t-a-later", "NEW", "on A after the second restore")
	stopNode(ea, backA)

	eb, _ := bootNode(t, &d.b, d.cfg)
	if view := refusesUnasked(t, eb, "t-a-later"); view.Case != statelog.ReanchorRepeated {
		t.Errorf("the case is %q, want it repeated", view.Case)
	}
	holdsExactly(t, eb, onlyOnB)
	reanchorWhatItIsAheadOn(t, eb)
	tracker := eb.core.Load().log.Domain(worklet.Domain{}.Name())
	waitUntil(t, 20*time.Second, "B to follow the log to its end", func() bool {
		stats, err := tracker.log.Stats(t.Context())
		return err == nil && trackerStands(eb).Generation == 3 && trackerStands(eb).Seq >= stats.LastSeq
	})
	holdsExactly(t, eb, onlyOnB, "t-c")
}

// THE BROKER IS LOST AND BUILT AGAIN, AFTER B RE-ANCHORED THE LOG BUILT BEFORE, and A
// re-anchors the new one into 1 from its own rows. B's rows never went with what A has
// written there, whatever B's own number is: its reanchor refuses, with nothing to pass
// that lets it through.
//
// Mutations: compare A's number with B's on the log itself; on the other logs A re-anchored.
func TestAReanchorRefusesOverAnotherNodesOfALogBuiltAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before func(*testing.T, *config.Bootstrap, *config.Company)
		holds  []string
	}{
		"it re-anchored nothing": {nil, []string{onlyOnB}},
		"it read its record": {func(t *testing.T, node *config.Bootstrap, cfg *config.Company) {
			t.Helper()
			e, back := bootNode(t, node, cfg)
			tracker := findsItsTrackerElsewhere(t, e)
			reanchorWhatItIsAheadOn(t, e)
			waitUntil(t, 20*time.Second, "B to follow the log to its end", func() bool {
				stats, err := tracker.log.Stats(t.Context())
				return err == nil && trackerStands(e).Seq >= stats.LastSeq
			})
			stopNode(e, back)
		}, []string{onlyOnB, "t-c"}},
		"it ended before it read it": {func(t *testing.T, node *config.Bootstrap, cfg *config.Company) {
			t.Helper()
			reanchorsAndEnds(t, node, cfg, 1)
		}, []string{onlyOnB}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			loseAlarmsOfA(t, d)
			alone := d.b
			restoreBroker(t, d.a.Stream.StoreDir, &alone)
			keepsATaskAlone(t, &alone, d.cfg, 0)
			_, copied := thirdNodesCopy(t, d)
			restoreBroker(t, copied, &d.b)
			if tc.before != nil {
				tc.before(t, &d.b, d.cfg)
			}

			empty := filepath.Join(brokertest.TempDir(t), "built-again")
			d.a.Stream.StoreDir, d.b.Stream.StoreDir = empty, empty
			ea, backA := bootNode(t, &d.a, d.cfg)
			findsItsTrackerElsewhere(t, ea)
			reanchorWhatItIsAheadOn(t, ea)
			addsATask(t, ea, "t-a", "ENG", "on A since")
			if at := trackerStands(ea); at.Generation != 1 {
				t.Fatalf("A stands at %s, want generation 1: the premise fails", at)
			}
			stopNode(ea, backA)

			eb, _ := bootNode(t, &d.b, d.cfg)
			stream := findsItsTrackerElsewhere(t, eb).spec.Name
			view, err := eb.ReanchorStatus(t.Context(), stream)
			if err != nil || view.Case != statelog.ReanchorRecreated {
				t.Fatalf("ReanchorStatus = %+v (%v), want the log built again", view, err)
			}
			if !strings.Contains(view.Splitting, d.a.Node.ID) {
				t.Errorf("over the other logs A re-anchored the status says %q, want A named", view.Splitting)
			}
			_, err = eb.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt),
				Force: true, Discard: true, By: reanchorOperator})
			if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), d.a.Node.ID) ||
				!strings.Contains(err.Error(), "evict it here (`crewlet retention evict <peer>") {
				t.Fatalf("over A's reanchor, B's = %v, want it to refuse naming A and the way out", err)
			}
			holdsExactly(t, eb, tc.holds...)
		})
	}
}

// B STANDS AT 2 OF THE LOG THAT WAS DELETED, A at 1 of the one built after, and neither
// number says anything of the other. B publishes no floor over the new log. A goes on
// beside B's row. B, its rows moved aside, takes A's and goes on with them, nobody
// restarted. And with A gone the refusal's other way out keeps B's own rows: B gets them back,
// evicts A from there and re-anchors. An eviction it made over A's rows isn't enough.
//
// Mutations: weigh the open generation by the number B's rows have on the deleted log; count a row,
// whatever stream it is of; let the trim of a node keyed to the deleted
// stream publish.
func TestARowOfTheDeletedLogStopsNobodyOnTheNewOne(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	keepsATaskAlone(t, &alone, d.cfg, 0)
	_, copied := thirdNodesCopy(t, d)
	for gen := uint32(1); gen <= 2; gen++ {
		restoreBroker(t, copied, &d.b)
		reanchorsAndEnds(t, &d.b, d.cfg, gen)
	}
	empty, name := filepath.Join(brokertest.TempDir(t), "built-again"), worklet.Domain{}.Name()
	d.a.Stream.StoreDir, d.b.Stream.StoreDir = empty, empty
	ea, backA := bootNode(t, &d.a, d.cfg)
	findsItsTrackerElsewhere(t, ea)
	reanchorWhatItIsAheadOn(t, ea)
	addsATask(t, ea, "t-a", "ENG", "on A since")
	ea.core.Load().log.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	stopNode(ea, backA)

	eb, backB := bootNode(t, &d.b, d.cfg)
	findsItsTrackerElsewhere(t, eb)
	eb.core.Load().log.publishPositions(t.Context())
	if at := trackerStands(eb); at.Generation != 2 {
		t.Fatalf("B stands at %s, want generation 2: the premise fails", at)
	}
	// ITS TICKS GIVE THE DUTY BACK, and one already past that asks about each log.
	trim := eb.retention.Load()
	if domain, out := trim.copies(t.Context(), name); !out || domain != name {
		t.Errorf("B's copy of the tracker reads as in service (%q), so it would hold the trim's duty", domain)
	}
	shared, err := trim.read(t.Context())
	if err != nil {
		t.Fatalf("read what B's trim counts: %v", err)
	}
	if at, err := trim.domain(t.Context(), eb.core.Load().log.Domain(name), shared); err == nil {
		t.Errorf("over rows of the deleted log B's trim ran, through %s", at)
	}
	if floor, published, err := backB.Fleet.Floor(t.Context(), name); err != nil || published && floor.By == d.b.Node.ID {
		t.Errorf("over rows of the deleted log B published the floor %+v (%v), want none", floor, err)
	}
	file := backB.Store.ReplicatedFile()
	stopNode(eb, backB)

	ea, backA = bootNode(t, &d.a, d.cfg)
	servesItsRows(t, ea, "A, beside B's row")
	addsATask(t, ea, "t-a-later", "ENG", "on A beside B's row")
	stopNode(ea, backA)

	movesRows(t, file, file+".aside")
	eb, backB = bootNodeWith(t, &d.b, d.cfg, offered)
	waitUntil(t, 60*time.Second, "B to take A's rows and follow the log", func() bool {
		eb.core.Load().log.publishPositions(t.Context())
		return trackerStands(eb).Generation == 1 && countRows(t, eb, `SELECT COUNT(*) FROM tracker_tasks WHERE id = 't-a-later'`) == 1
	})
	servesItsRows(t, eb, "B, over A's rows")
	holdsExactly(t, eb, "t-a", "t-a-later")

	res, err := eb.NodeGate().Evict(t.Context(), GateRequest{Node: d.a.Node.ID, OpID: statelog.NewOpID(time.Now(), "evict-a"),
		By: gateOperator, Force: true})
	if err != nil || !res.Complete() {
		t.Fatalf("B's eviction of A over A's rows = %+v (%v), want every log to hold it", res, err)
	}
	stopNode(eb, backB)
	movesRows(t, file, file+".taken")
	movesRows(t, file+".aside", file)
	eb, _ = bootNode(t, &d.b, d.cfg)
	stream := findsItsTrackerElsewhere(t, eb).spec.Name
	// THAT EVICTION IS OF THE GENERATION A OPENED, which this re-anchor gives up along with it.
	if view, err := eb.ReanchorStatus(t.Context(), stream); err != nil || !strings.Contains(view.Splitting, d.a.Node.ID) {
		t.Fatalf("over an eviction B's re-anchor makes void, ReanchorStatus = %+v (%v), want A named", view, err)
	}
	res, err = eb.NodeGate().Evict(t.Context(), GateRequest{Node: d.a.Node.ID, OpID: statelog.NewOpID(time.Now(), "evict-a-again"),
		By: gateOperator, Force: true})
	if err != nil || !res.Complete() {
		t.Fatalf("B's eviction of A from its own rows = %+v (%v), want every log to hold it", res, err)
	}
	// B WENT ON IN A'S GENERATION FOR A WHILE, and its rows of the deleted log, whatever number they carry,
	// don't show that they hold all A's did when it opened that one. So B is asked, and loses nothing the
	// new log holds.
	view, err := eb.ReanchorStatus(t.Context(), stream)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	_, err = eb.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt),
		Discard: true, By: reanchorOperator})
	if !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), "force flag") ||
		!strings.Contains(err.Error(), `"`+d.a.Node.ID+`" stood in that generation`) {
		t.Fatalf("over the rows A's generation was opened over B's re-anchor = %v, want it asked, A named", err)
	}
	reanchorsWhatItIsAheadOn(t, eb, true)
	servesItsRows(t, eb, "B, over its own rows again")
	holdsExactly(t, eb, onlyOnB, "t-a", "t-a-later")
}

// BOTH STAND ON THE LOGS THAT WERE DELETED, B a generation further, and neither has been on
// the new ones. A re-anchors none of them and is sent to B, which re-anchored nothing there
// yet: no snapshot of B's to adopt, and no eviction that would be refused on either node.
//
// Mutations: name B among those that re-anchored the log; send A to evict B there.
func TestAPeerFurtherOnTheDeletedLogsReanchorsThemFirst(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	d.a.Stream.StoreDir = filepath.Join(brokertest.TempDir(t), "built-again")
	e, back := bootNode(t, &d.a, d.cfg)
	findsItsTrackerElsewhere(t, e)
	row := coord.NodePositions{NodeID: d.b.Node.ID, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
	var deleted []*runningLog
	for _, running := range e.core.Load().log.running() {
		if !running.domain.ClaimsIdentity() || !errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated) {
			continue
		}
		stance := running.runner.Stance()
		deleted = append(deleted, running)
		row.Domains[running.domain.Name()] = coord.DomainPosition{Generation: stance.At.Generation + 1,
			Seq: stance.At.Seq, AppliedThrough: stance.At.Seq, StreamCreatedAt: stance.KeyedTo}
	}
	if len(deleted) < 2 {
		t.Fatalf("A holds rows of %d deleted logs, want several: the premise fails", len(deleted))
	}
	if err := back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatalf("publish B's row: %v", err)
	}
	for _, running := range deleted {
		stream := running.spec.Name
		view, err := e.ReanchorStatus(t.Context(), stream)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", stream, err)
		}
		_, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: stream, Confirm: statelog.ConfirmationOf(view.CreatedAt),
			Force: true, Discard: true, By: reanchorOperator})
		if !errors.Is(err, statelog.ErrReanchorRefused) {
			t.Fatalf("A's reanchor of %s = %v, want it refused over B's rows", stream, err)
		}
		for what, said := range map[string]string{"the refusal": toldOrError(err), "the status": view.Splitting} {
			if !strings.Contains(said, d.b.Node.ID+" first. This node then adopts its snapshot by itself") ||
				!strings.Contains(said, string(statelog.StopUndecidedRebuilt)) || strings.Contains(said, "already re-anchored") ||
				!strings.Contains(said, "evict it (`crewlet retention evict "+d.b.Node.ID) {
				t.Errorf("over B's rows of the deleted %s %s says %q, want B to re-anchor first", stream, what, said)
			}
		}
	}
}

// servesItsRows holds e to serving its tracker, over several beats.
func servesItsRows(t *testing.T, e *Engine, who string) {
	t.Helper()
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	waitUntil(t, 30*time.Second, who+" to be up to date", hydrated(t, e))
	for range 4 {
		s.publishPositions(t.Context())
		if verdict := tracker.runner.StreamIdentity(); verdict != nil {
			t.Fatalf("%s refuses its rows: %v", who, verdict)
		}
	}
	if stopped := tracker.runner.Stopped(); stopped != nil {
		t.Fatalf("%s stopped applying: %v", who, stopped)
	}
}

// movesRows is a stopped node's replicated database moved with the `-wal` beside it.
func movesRows(t *testing.T, from, to string) {
	t.Helper()
	for _, end := range []string{"", "-wal"} {
		if err := os.Rename(from+end, to+end); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

// THE SECOND RESTORE LOSES THE RECORD AND NOBODY WRITES IN ITS PLACE. The log ends where, or
// past where, B's rows stand, so nothing at the checkpoint tells. B reads and writes nothing
// over it, and is re-anchored with nothing to discard. It happens twice here, and the case
// is the first one's again: the reanchor done again kept what the lost one rested on.
//
// Mutations: compare the log's end with the checkpoint alone; ask for a discard; say a
// reanchor done again was a restored log's.
func TestAReanchorsRecordLostWithNoneInItsPlaceIsDoneAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rebuilt bool
		which   statelog.ReanchorCase
		holds   []string
	}{
		"a restored log": {false, statelog.ReanchorRestored, []string{onlyOnB}},
		"a rebuilt log":  {true, statelog.ReanchorRepeated, []string{onlyOnB, "t-c"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			alone := d.b
			restoreBroker(t, d.a.Stream.StoreDir, &alone)
			copied := filepath.Join(brokertest.TempDir(t), "copy-again")
			copyStoppedBroker(t, copied, d.a.Stream.StoreDir)
			keepsATaskAlone(t, &alone, d.cfg, 0)
			if tc.rebuilt {
				_, copied = thirdNodesCopy(t, d)
			}
			for opens := range uint32(2) {
				restoreBroker(t, copied, &d.b)
				reanchorsAndEnds(t, &d.b, d.cfg, opens+1)
			}

			restoreBroker(t, copied, &d.b)
			e, _ := bootNode(t, &d.b, d.cfg)
			tracker := findsItsTrackerElsewhere(t, e)
			if h, err := e.core.Load().log.observe(t.Context(), tracker); err != nil || !h.AheadOfLog() {
				t.Errorf("B's health is %+v (%v), want it past the log it lost its reanchor's record from", h, err)
			}
			view, err := e.ReanchorStatus(t.Context(), tracker.spec.Name)
			if err != nil || view.Case != tc.which || view.Discards != nil {
				t.Fatalf("ReanchorStatus = %+v (%v), want the %s case with nothing discarded", view, err, tc.which)
			}
			plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: tracker.spec.Name,
				Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator})
			if err != nil || plan.Generation != 3 {
				t.Fatalf("B's reanchor = %+v (%v), want generation 3", plan, err)
			}
			waitUntil(t, 20*time.Second, "B to follow the log to its end", func() bool {
				stats, err := tracker.log.Stats(t.Context())
				return err == nil && trackerStands(e).Seq >= stats.LastSeq
			})
			holdsExactly(t, e, tc.holds...)
		})
	}
}

// A RESTORE CAN TAKE SEVERAL REANCHORS THE ROWS HAD NOT READ, each of which left the
// checkpoint where it was. The next one does all of them again, from before the first the
// log lost, and a record standing in an earlier one's place tells it as an end below does.
//
// Mutations: go back past the newest alone; past one whose record the log holds.
func TestAReanchorDoesEveryLostOneAgain(t *testing.T) {
	t.Parallel()
	base, node := brokertest.TempDir(t), testBootstrap(t)
	node.Store.Path = filepath.Join(base, "crewlet.db")
	brokertest.StoreIn(&node.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &node)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := bootNode(t, &node, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	at := time.Now().UTC()
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.WriteDocument(t.Context(), "op-project", worklet.ProjectSubject("ENG"), "",
			worklet.Project{V: worklet.DocumentVersion, Key: "ENG", Name: "Engineering", CreatedAt: at, UpdatedAt: at},
			worklet.ChangeProjectCreated, nil)
	})
	addsATask(t, e, "t-1", "ENG", "the rows stand before this one")
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	s.haltApplier(tracker.domain.Name())
	stats, err := tracker.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	storedAt := func(seq uint64) time.Time {
		_, _, stored, ok, err := tracker.log.At(t.Context(), seq)
		if err != nil || !ok {
			t.Fatalf("read the record at %d: %v, %v", seq, ok, err)
		}
		return stored
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := s.estate().Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), statement, args...)
			return err
		}); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
	}
	last, stream := stats.LastSeq, tracker.spec.Name
	exec(`UPDATE statelog_cursor SET generation = 5, seq = ?, stored_at = ? WHERE stream = ?`,
		int64(last-1), store.EncodeTime(storedAt(last-1)), stream)
	exec(`INSERT INTO statelog_reanchored (stream, generation, from_generation, stale_after, opener_seq, opener_stored_at)
		VALUES (?, 3, 1, 0, ?, ?), (?, 5, 3, 0, ?, ?)`, stream, int64(last), store.EncodeTime(storedAt(last)),
		stream, int64(last+1), store.EncodeTime(storedAt(last)))
	repeats := func(from uint32) {
		t.Helper()
		in, err := e.reanchorInputs(t.Context(), tracker)
		if err != nil || in.Repeats == nil || in.Repeats.From != from {
			t.Fatalf("the reanchor would rest on %+v (%v), want one from %d", in.Repeats, err, from)
		}
	}
	repeats(3)
	exec(`UPDATE statelog_reanchored SET opener_stored_at = opener_stored_at + 1000000 WHERE generation = 3`)
	repeats(1)
}

// WHAT A TRIM'S ROW SAYS OF ITS NODE'S GENERATION TELLS REFUSED WRITES FROM ACCEPTED ONES. A trim takes the record of
// this node's reanchor, behind which a write lies that nobody applied, and its rows from right after that reanchor are put
// back. They go on by force alone where the row shows that this log had held the record, and the answer names the write.
// Where it doesn't, it is asked about.
//
// Mutations: the row doesn't name the opener, or the reanchor doesn't read it; the reanchor asks nothing of what lies there.
func TestWhatLiesBehindATrimmedReanchorIsNamed(t *testing.T) {
	t.Parallel()
	for name, shown := range map[string]bool{"the row shows that it was refused": true, "the row doesn't say": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := stageRestoredBroker(t)
			reanchorsAndEnds(t, &d.a, d.cfg, 1)
			node, kept := filepath.Dir(d.a.Store.Path), filepath.Join(t.TempDir(), "kept")
			if err := os.CopyFS(kept, os.DirFS(node)); err != nil {
				t.Fatalf("copy node A's rows: %v", err)
			}

			e, back := bootNode(t, &d.a, d.cfg)
			waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
			tracker := e.core.Load().log.Domain(worklet.Domain{}.Name())
			opener, err := statelog.OpenedOn(t.Context(), back.Store.Replicated().Reader(), tracker.log, tracker.spec.Name)
			if err != nil || opener.Seq == 0 {
				t.Fatalf("read what opened generation 1: %+v (%v)", opener, err)
			}
			refused := repeatsUnread(t, tracker, opener.Seq-1)
			addsATask(t, e, "t-later", "ENG", "in generation 1")
			quietRetention(t, e)
			trimBelow(t, back, tracker, opener.Seq+1)
			row, _, err := back.Fleet.Floor(t.Context(), tracker.domain.Name())
			if err != nil || row.OpenedSeq != opener.Seq || !statelog.SameRecord(row.OpenedAt, opener.StoredAt) || row.LeftAt.IsZero() {
				t.Fatalf("the trim's row is %+v (%v), want the record at %d named, and the one it left", row, err, opener.Seq)
			}
			if !shown {
				row.OpenedSeq, row.OpenedAt = 0, time.Time{}
				if err := coordtest.SetFloor(t.Context(), back.Fleet, row); err != nil {
					t.Fatalf("publish the row without it: %v", err)
				}
			}
			stopNode(e, back)
			if err := errors.Join(os.RemoveAll(node), os.CopyFS(node, os.DirFS(kept))); err != nil {
				t.Fatalf("put node A's rows back: %v", err)
			}

			e, _ = bootNode(t, &d.a, d.cfg)
			quietRetention(t, e)
			view, err := e.ReanchorStatus(t.Context(), tracker.spec.Name)
			if err != nil || view.Case != statelog.ReanchorPassed || (view.Discards == nil) != shown {
				t.Fatalf("ReanchorStatus = %+v (%v), want the passed case, asking about a record: %v", view, err, !shown)
			}
			ask := ReanchorRequest{Stream: tracker.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
				By: reanchorOperator, Force: true}
			plan, err := e.Reanchor(t.Context(), ask)
			if shown {
				if err != nil || plan.Refused == nil || plan.Refused.Records != 1 || plan.Refused.Newest.Seq != refused || plan.Discarded != nil {
					t.Fatalf("by force = %+v (%v), want the write at %d named as refused", plan, err, refused)
				}
				return
			}
			if err == nil || view.Discards.Seq != refused || !strings.Contains(err.Error(), "that it ever held that record") {
				t.Fatalf("by force = %v over %v, want it to ask about the record at %d", err, view.Discards, refused)
			}
			ask.Discard = true
			if plan, err = e.Reanchor(t.Context(), ask); err != nil || plan.Refused != nil || plan.Discarded == nil || plan.Discarded.Seq != refused {
				t.Fatalf("with both flags = %+v (%v), want the record at %d given up", plan, err, refused)
			}
		})
	}
}

// repeatsUnread writes the record at seq on running's log again, as a node that hasn't read what came since, and answers
// where it landed.
func repeatsUnread(t *testing.T, running *runningLog, seq uint64) uint64 {
	t.Helper()
	subject, frame, _, held, err := running.log.At(t.Context(), seq)
	if err != nil || !held {
		t.Fatalf("read the record at %d: %v (%v)", seq, held, err)
	}
	landed, _, err := running.log.Append(t.Context(), subject, "", nil, frame)
	if err != nil {
		t.Fatalf("append the record at %d again: %v", seq, err)
	}
	return landed
}
