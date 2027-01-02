package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHAT ONLY A NODE BACK FROM BEING DOWN HOLDS IS NEVER REPLACED, in the orders where its
// position doesn't show it: a peer that re-anchored is as far, or further, on another
// history. Each stages one, keeps what B alone acknowledged, and says so on the log.

// stopNode stops a node a case has done with, as what runs one stops it: nobody waits for it.
func stopNode(e *Engine, back *Backends) {
	e.StopInstead()
	e.Stop(context.Background())
	back.Close(context.Background())
}

// retitle writes one acknowledged edit of task on e.
func retitle(t *testing.T, e *Engine, op, task, title string) {
	t.Helper()
	mustApply(t, e, "the edit "+title, func() (worklet.WriteResult, error) {
		return e.native.Load().writer.UpdateTask(t.Context(), op, task, "ENG", worklet.NoIfMatch,
			worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	})
}

// trackerStands is where e's rows stand on the tracker's log.
func trackerStands(e *Engine) statelog.Position {
	return e.core.Load().log.Domain(worklet.Domain{}.Name()).runner.Committed()
}

// trackerEnds is the last record of the tracker's log on the broker of node, which is stopped.
func trackerEnds(t *testing.T, node *config.Bootstrap) uint64 {
	t.Helper()
	back, err := OpenBackends(t.Context(), node, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close(context.Background())
	stream, err := jetStreamOn(t, back).Stream(t.Context(), worklet.Domain{}.Stream().Name)
	if err != nil {
		t.Fatal(err)
	}
	return stream.CachedInfo().State.LastSeq
}

// reanchorsAndOffers boots node on its broker, re-anchors what it is ahead on, and stops it
// with its snapshot ready to offer: what it stood at on the tracker's log before, and that.
func reanchorsAndOffers(t *testing.T, node *config.Bootstrap, cfg *config.Company) (statelog.Position, func(*Backends)) {
	t.Helper()
	e, back := bootNode(t, node, cfg)
	s := e.core.Load().log
	tracker := s.Domain(worklet.Domain{}.Name())
	waitUntil(t, 20*time.Second, node.Node.ID+" to find its tracker past the log", func() bool {
		s.publishPositions(t.Context())
		return tracker.runner.StreamIdentity() != nil
	})
	was := trackerStands(e)
	reanchorWhatItIsAheadOn(t, e)
	s.publishPositions(t.Context())
	offered := snapshotOf(t, e, node.Node.ID)
	stopNode(e, back)
	return was, offered
}

// keepsItsRows boots b with a peer's snapshot on offer, and holds it to its own title of
// task and to saying which log's records keep it from adopting, stopped by cause.
func keepsItsRows(t *testing.T, b *config.Bootstrap, cfg *config.Company, offered func(*Backends), cause statelog.StopCause,
	task, title string) {
	t.Helper()
	e, _ := bootNodeWith(t, b, cfg, offered)
	got := "no such task"
	if countRows(t, e, `SELECT COUNT(*) FROM tracker_tasks WHERE id = ?`, task) > 0 {
		got = taskState(t, e, task).title
	}
	if got != title {
		t.Fatalf("the node holds the task as %q, want %q, which it alone acknowledged: it stands at %s", got, title, trackerStands(e))
	}
	saysItIsKeptOut(t, e.core.Load().log, cause, "the node to say which records keep it from adopting", func(kept string) bool {
		return strings.Contains(kept, "records of "+worklet.Domain{}.Stream().Name+" up to ")
	})
}

// THE BROKER WAS RESTORED TWICE, and the second took the first reanchor's record with it:
// nothing on the log says any more that B left generation 0, nor over what.
//
// Mutation: adopt where the log holds no record of the reanchor.
func TestANodeDownAcrossTwoRestoresKeepsItsRows(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	alone, again := d.b, d.a
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	restoreBroker(t, d.a.Stream.StoreDir, &again)

	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	last := ""
	for i := 0; trackerStands(eb).Seq < d.checkpoint.at.Seq+4; i++ {
		last = fmt.Sprintf("on B alone %d", i)
		retitle(t, eb, fmt.Sprintf("op-b-%d", i), "t-1", last)
	}
	stood := trackerStands(eb).Seq
	stopNode(eb, backB)

	reanchorsAndOffers(t, &d.a, d.cfg)
	ea, backA := bootNode(t, &d.a, d.cfg)
	for i := range 3 {
		retitle(t, ea, fmt.Sprintf("op-a2-%d", i), "t-1", fmt.Sprintf("after the first reanchor %d", i))
	}
	stopNode(ea, backA)
	_, offered := reanchorsAndOffers(t, &again, d.cfg)

	d.b.Stream.StoreDir = again.Stream.StoreDir
	if ends := trackerEnds(t, &d.b); ends >= stood {
		t.Fatalf("the log ends at %d, want it short of B's rows, which end at %d", ends, stood)
	}
	keepsItsRows(t, &d.b, d.cfg, offered, statelog.StopUndecided, "t-1", last)
}

// AN EMPTY BROKER CAME FIRST, and a node with no rows wrote there before the copy was
// restored: its records are on another stream, at positions the peer passed long before.
//
// Mutation: ask by position.
func TestANodeThatWroteOnAnEmptyBrokerKeepsItsRows(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	left := d.left()
	e, back := bootNode(t, &left, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
	for i := range 25 {
		retitle(t, e, fmt.Sprintf("op-a-more-%d", i), "t-1", fmt.Sprintf("more on A %d", i))
	}
	stopNode(e, back)

	fresh := d.b
	fresh.Stream.StoreDir = filepath.Join(brokertest.TempDir(t), "empty")
	losesItsRows(t, &d.b)
	for _, file := range []string{"", "-wal"} { // AND WHAT IT KNOWS ITSELF, or it asks for the records that it had read
		if err := os.Remove(d.b.Store.Path + file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("lose B's own database: %v", err)
		}
	}
	eb, backB := bootNode(t, &fresh, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	at := time.Now().UTC()
	mustApply(t, eb, "B's project", func() (worklet.WriteResult, error) {
		return eb.native.Load().writer.WriteDocument(t.Context(), "op-b-project", worklet.ProjectSubject("ENG"), "",
			worklet.Project{V: worklet.DocumentVersion, Key: "ENG", Name: "Engineering", CreatedAt: at, UpdatedAt: at},
			worklet.ChangeProjectCreated, nil)
	})
	const only = "acknowledged on the empty broker"
	mustApply(t, eb, "B's task", func() (worklet.WriteResult, error) {
		return eb.native.Load().writer.CreateTask(t.Context(), "op-b-create", worklet.Task{V: worklet.DocumentVersion,
			ID: "t-only-b", Project: "ENG", Type: "task", Title: only, Status: worklet.StatusTodo,
			StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
	})
	stood := trackerStands(eb)
	stopNode(eb, backB)

	was, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	if was.Seq < stood.Seq {
		t.Fatalf("A re-anchored at %s, below B's %s, so a position would tell them apart: the premise fails", was, stood)
	}
	keepsItsRows(t, &d.b, d.cfg, offered, statelog.StopUndecidedRebuilt, "t-only-b", only)
}

// THE BROKER WAS RESTORED TWICE AND B WROTE IN BETWEEN: one stream, two histories, and A
// further along its own.
//
// Mutation: compare the positions without the broker's instants.
func TestANodeThatWroteBetweenTwoRestoresKeepsItsRows(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	againA, againB := d.a, d.b
	restoreBroker(t, d.a.Stream.StoreDir, &againA, &againB)

	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	const only = "acknowledged after the first restore"
	retitle(t, eb, "op-b-branch", "t-1", only)
	stood := trackerStands(eb)
	stopNode(eb, backB)

	was, offered := reanchorsAndOffers(t, &againA, d.cfg)
	if was.Seq < stood.Seq {
		t.Fatalf("A re-anchored at %s, below B's %s, so a position would tell them apart: the premise fails", was, stood)
	}
	keepsItsRows(t, &againB, d.cfg, offered, statelog.StopUndecided, "t-1", only)
}

// THE RESTORE TOOK B'S READMISSION AND LEFT ITS EVICTION. The operator's last word was to
// take B back, and B's own rows say so.
//
// Mutation: read an eviction off the log alone.
func TestARestoredEvictionDoesNotGiveUpAReadmittedNodesRows(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	base, left := filepath.Dir(filepath.Dir(d.a.Store.Path)), d.left()
	copyDir := filepath.Join(base, "copy-evicted")

	e, back := bootNode(t, &left, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
	mustApply(t, e, "B's eviction", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), "op-evict-b", d.b.Node.ID)
	})
	stopNode(e, back)
	copyStoppedBroker(t, copyDir, left.Stream.StoreDir)

	e, back = bootNode(t, &left, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
	mustApply(t, e, "B's readmission", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.ReadmitNode(t.Context(), "op-readmit-b", d.b.Node.ID)
	})
	retitle(t, e, "op-a-after", "t-1", "after the readmission")
	stopNode(e, back)

	// B is A at that moment, on a broker of its own that goes on.
	alone := d.b
	alone.Stream.StoreDir = filepath.Join(base, "left-b")
	copyStoppedBroker(t, alone.Stream.StoreDir, left.Stream.StoreDir)
	becomes(t, &d.b, &d.a)
	loseAlarmsOfA(t, d)
	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	last := ""
	for i := range 6 {
		last = fmt.Sprintf("on B alone %d", i)
		retitle(t, eb, fmt.Sprintf("op-b-%d", i), "t-1", last)
	}
	stopNode(eb, backB)

	restoreBroker(t, copyDir, &d.a, &d.b)
	_, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	keepsItsRows(t, &d.b, d.cfg, offered, statelog.StopUndecided, "t-1", last)
}

// becomes gives node the rows of from, whose engine is stopped.
func becomes(t *testing.T, node, from *config.Bootstrap) {
	t.Helper()
	if err := os.RemoveAll(filepath.Dir(node.Store.Path)); err != nil {
		t.Fatalf("empty %s's store: %v", node.Node.ID, err)
	}
	if err := os.CopyFS(filepath.Dir(node.Store.Path), os.DirFS(filepath.Dir(from.Store.Path))); err != nil {
		t.Fatalf("copy %s's store as %s's: %v", from.Node.ID, node.Node.ID, err)
	}
}

// AN ORDINARY RESTORE NEEDS NOBODY: with every node equally far, B adopts by itself. Its
// newest records are long out of every operation ledger, as a sign-in is after an hour, the
// trim passed all but the newest, and the logs end in read barriers.
//
// Mutations: ask the operation ledger; ask for a barrier too; sweep the newest name.
func TestAnOrdinaryRestoreNeedsNobody(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	left := d.left()
	e, back := bootNode(t, &left, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
	quietHeartbeat(e.core.Load().log)
	// A RECORD OF ITS OWN ON A SECOND LOG, before that log's barrier: what a node writes by
	// itself comes when it comes.
	if _, _, err := e.native.Load().pages.EnsureContainer(t.Context(), testActivation, "BOTH", "On both", "held by A and B"); err != nil {
		t.Fatalf("write to the knowledge base: %v", err)
	}
	var swept []string
	for _, running := range e.core.Load().log.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		index, err := statelog.NewReadIndex(running.domain, running.spec, running.log, running.log.Members,
			running.signer, running.reserve, barrierEncoder(running.domain),
			func() uint32 { return running.runner.Committed().Generation }, nil)
		if err != nil {
			t.Fatalf("build %s's read index: %v", running.spec.Name, err)
		}
		at, err := index.Read(t.Context())
		if err != nil {
			t.Fatalf("read %s's end: %v", running.spec.Name, err)
		}
		waitUntil(t, 10*time.Second, running.spec.Name+"'s barrier to be consumed", func() bool {
			return running.runner.Committed().Packed() >= at.Packed()
		})
		if _, err := running.runner.PurgeOps(t.Context(), time.Now().AddDate(1, 0, 0)); err != nil {
			t.Fatalf("empty %s's ledger: %v", running.spec.Name, err)
		}
		if _, err := running.runner.PurgeConsumed(t.Context(), running.runner.Committed()); err != nil {
			t.Fatalf("sweep %s's names: %v", running.spec.Name, err)
		}
		newest, found, err := statelog.NewestConsumed(t.Context(), e.backends.Store.Replicated().Reader(), running.domain)
		if err != nil {
			t.Fatalf("read %s's newest name: %v", running.spec.Name, err)
		}
		if found && newest.Seq < at.Seq {
			swept = append(swept, running.domain.Name())
		}
	}
	if !slices.Contains(swept, worklet.Domain{}.Name()) || !slices.Contains(swept, doclet.Domain{}.Name()) {
		t.Fatalf("%v name a record below a barrier at their end, want the tracker and the knowledge base among them: "+
			"the premise fails", swept)
	}
	was := trackerStands(e)
	stopNode(e, back)
	becomes(t, &d.b, &d.a)

	_, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	eb, _ := adoptsAtBoot(t, &d.b, d.cfg, offered)
	if at := trackerStands(eb); at.Generation != 1 {
		need, err := eb.core.Load().log.replayable(t.Context(), eb.core.Load().log.openLogs())
		t.Fatalf("B stands at %s after %s, want A's generation 1: it asks for %+v and keeps %v (%v)", at, was,
			need.want.Holding, need.kept, err)
	}
	if got := taskState(t, eb, "t-1"); got != d.before {
		t.Errorf("B holds the task as %+v, want A's %+v", got, d.before)
	}
}

// NOR DOES IT ONCE B WAS EVICTED WHILE IT WAS DOWN, and the restore took the eviction off the log with B's last records. A's reanchor
// brings that along, which says nothing of what B held. So B asks for its newest record, A shows it, and B adopts at its first boot.
//
// Mutation: keep a node's rows for such an eviction without asking a donor.
func TestARestoreThatLostAnEvictionNeedsNobody(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	becomes(t, &d.b, &d.a) // as far as A, past the copy
	left := d.left()
	e, back := bootNode(t, &left, d.cfg)
	waitUntil(t, 20*time.Second, "A to admit seats", hydrated(t, e))
	if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: d.b.Node.ID, Force: true,
		OpID: statelog.NewOpID(time.Now(), "while-down"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("A's eviction of B = %+v, %v, want every log to hold it", res, err)
	}
	stopNode(e, back)

	_, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	eb, _ := adoptsAtBoot(t, &d.b, d.cfg, offered)
	running := eb.core.Load().log.Domain(worklet.Domain{}.Name())
	if at := running.runner.Committed(); at.Generation != 1 {
		t.Fatalf("B stands at %s, want A's generation 1", at)
	}
	if out, err := eb.core.Load().log.evictedOn(t.Context(), running.domain, running.spec, running.standing(), []string{d.b.Node.ID}); err != nil ||
		!out[d.b.Node.ID] {
		t.Fatalf("the premise: B is evicted: %v (%v), want it still to be", out, err)
	}
	if got := taskState(t, eb, "t-1"); got != d.before {
		t.Errorf("B holds the task as %+v, want A's %+v", got, d.before)
	}
}

// THE NAMES ARE SWEPT BY WHAT A TRIM WAS LICENSED TO REMOVE. A blocked tick licenses
// nothing and still publishes a floor, where the log starts, and the node it's blocked for
// can be the very one that asks for its newest record.
//
// Mutations: sweep to the floor; sweep the record at the bound too; sweep by a floor of
// another generation, or of another stream; sweep the eviction, which is named for good.
func TestTheNamesOfRecordsAreSweptByWhatATrimLicensed(t *testing.T) {
	t.Parallel()
	e, back, running := trimmedTracker(t)
	last := appendEviction(t, running, "op-evict", "node-gone")
	waitUntil(t, 20*time.Second, "the node to apply it", func() bool { return trackerStands(e).Seq >= last })
	addsAProject(t, e, "NEW")
	addsATask(t, e, "t-1", "NEW", "to be swept")
	addsATask(t, e, "t-2", "NEW", "the last")
	name := running.domain.Name()
	names := func() (seqs []uint64) {
		t.Helper()
		if err := e.backends.Store.Replicated().Reader().Read(t.Context(), func(tx *sql.Tx) error {
			seqs = nil
			rows, err := tx.QueryContext(t.Context(), `SELECT position FROM statelog_consumed
				WHERE stream = ? ORDER BY position`, running.spec.Name)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var packed int64
				if err = rows.Scan(&packed); err != nil {
					return err
				}
				seqs = append(seqs, statelog.Unpack(running.spec.Name, packed).Seq)
			}
			return rows.Err()
		}); err != nil {
			t.Fatalf("read the names: %v", err)
		}
		return seqs
	}
	sweep := func(when string, floor coord.TrimFloor) {
		t.Helper()
		floor.Domain, floor.At, floor.By = name, time.Now().UTC(), "node-a"
		floor.Generation += trackerStands(e).Generation
		if floor.RemovedFrom.IsZero() {
			floor.RemovedFrom = running.runner.StreamCreatedAt()
		}
		if err := coordtest.SetFloor(t.Context(), back.Fleet, floor); err != nil {
			t.Fatalf("%s: publish the floor: %v", when, err)
		}
		if _, err := e.core.Load().log.consumedNames()[name](t.Context()); err != nil {
			t.Fatalf("%s: sweep: %v", when, err)
		}
	}
	all := names()
	if len(all) < 4 || all[0] != last {
		t.Fatalf("the rows name %v, want the eviction at %d, the project and the tasks: the premise fails", all, last)
	}
	before := all[len(all)-2]
	last = all[len(all)-1]
	evicted := all[0]
	sweep("blocked", coord.TrimFloor{Floor: last + 1, BlockedBy: string(statelog.TermApplied)})
	if held := names(); !slices.Equal(held, all) {
		t.Errorf("after a blocked tick whose floor is past them all the rows name %v, want all of %v", held, all)
	}
	sweep("of a log deleted since", coord.TrimFloor{TrimTo: last, Floor: last,
		RemovedFrom: running.runner.StreamCreatedAt().Add(-time.Hour)})
	if held := names(); !slices.Equal(held, all) {
		t.Errorf("after a trim of the log deleted since the rows name %v, want all of %v", held, all)
	}
	sweep("of a log built since", coord.TrimFloor{TrimTo: last, Floor: last,
		RemovedFrom: running.runner.StreamCreatedAt().Add(time.Hour)})
	if held := names(); !slices.Equal(held, all) {
		t.Errorf("after a trim of a log built since the rows name %v, want all of %v", held, all)
	}
	sweep("up to the last", coord.TrimFloor{TrimTo: last, Floor: last})
	if held := names(); !slices.Equal(held, []uint64{evicted, before, last}) {
		t.Errorf("after a trim up to the last record the rows name %v, want it (%d), the one before and the eviction", held, last)
	}
	sweep("past the last", coord.TrimFloor{TrimTo: last + 1, Floor: last + 1})
	newest, found, err := statelog.NewestConsumed(t.Context(), e.backends.Store.Replicated().Reader(), running.domain)
	if err != nil || !found || newest.Seq != last || !slices.Equal(names(), []uint64{evicted, last}) {
		t.Errorf("after a trim past them all the rows name %v, the newest %+v (%v), want the one at %d and the eviction",
			names(), newest, err, last)
	}

	// A PEER RE-ANCHORED THE LOG and its floor is of a generation these rows never reached.
	addsATask(t, e, "t-later", "NEW", "after the trims")
	all = names()
	last = all[len(all)-1]
	sweep("at the next generation", coord.TrimFloor{Generation: 1, TrimTo: last + 1, Floor: last + 1})
	if held := names(); !slices.Equal(held, all) {
		t.Errorf("after a trim at a later generation the rows name %v, want all of %v", held, all)
	}
}
