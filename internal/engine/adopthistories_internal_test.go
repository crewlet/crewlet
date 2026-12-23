package engine

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ONE GENERATION'S NUMBER, TWO OPENERS. Two recoveries can each have a node open generation 1
// from its own rows, so "it went through 1" says nothing without saying whose. Each order
// here has B's own reanchor keep a task no log holds, and A come back from an earlier one.

const (
	onlyOnB      = "t-only-b"
	onlyOnBTitle = "only on B"
)

// keepsATaskAlone has b write a task on a broker of its own, up to past the sequence given,
// and stop: no log the others follow ever holds it.
func keepsATaskAlone(t *testing.T, b *config.Bootstrap, cfg *config.Company, past uint64) {
	t.Helper()
	e, back := bootNode(t, b, cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, e))
	at := time.Now().UTC()
	mustApply(t, e, "the task on B alone", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.CreateTask(t.Context(), "op-only-b", worklet.Task{
			V: worklet.DocumentVersion, ID: onlyOnB, Project: "ENG", Type: "task", Title: onlyOnBTitle,
			Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted, Priority: worklet.PriorityNormal,
			CreatedAt: at, UpdatedAt: at,
		}, nil)
	})
	for i := 0; trackerStands(e).Seq <= past; i++ {
		retitle(t, e, fmt.Sprintf("op-b-%d", i), "t-1", fmt.Sprintf("on B alone %d", i))
	}
	raiseAlarmsOn(t, e, b.Node.ID, 16)
	stopNode(e, back)
}

// writesOnEveryLog boots b at generation 1, has it write there, one record on every log among
// them, and stops it: what evicting a machine that is gone writes.
func writesOnEveryLog(t *testing.T, b *config.Bootstrap, cfg *config.Company) {
	t.Helper()
	e, back := bootNode(t, b, cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, e))
	for i := range 4 {
		retitle(t, e, fmt.Sprintf("op-b1-%d", i), "t-1", fmt.Sprintf("after B's reanchor %d", i))
	}
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: "node-old", OpID: statelog.NewOpID(time.Now(), "evict-old"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict node-old: %v (%+v)", err, res)
	}
	e.core.Load().log.publishPositions(t.Context())
	if at, held := trackerStands(e), taskState(t, e, onlyOnB).title; at.Generation != 1 || held != onlyOnBTitle {
		t.Fatalf("B stands at %s and holds its task as %q: the premise fails", at, held)
	}
	stopNode(e, back)
}

// THE COPY WAS RESTORED TWICE, and each time another node re-anchored. A discards what the
// log holds since the second restore, and is told of nothing else: not of the task B's own
// reanchor kept, so B keeps it.
//
// Mutation: say the number of the generation A stood at, whoever opened it.
func TestARecordOfAnotherOpenersGenerationDecidesNothing(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	alone, first := d.b, d.a
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	restoreBroker(t, d.a.Stream.StoreDir, &first)
	keepsATaskAlone(t, &alone, d.cfg, d.checkpoint.at.Seq+3)

	reanchorsAndOffers(t, &first, d.cfg)
	reanchorsAndOffers(t, &d.b, d.cfg)
	writesOnEveryLog(t, &d.b, d.cfg)

	was, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	if was.Generation != 1 {
		t.Fatalf("A came back at %s, want generation 1 by its own reanchor: the premise fails", was)
	}
	keepsItsRows(t, &d.b, d.cfg, offered, statelog.StopUndecided, onlyOnB, onlyOnBTitle)
}

// THE SECOND RECOVERY STARTED FROM AN EMPTY BROKER, and B re-anchored it first, into 1. A
// came from a generation 1 of its own on the log before, so it goes on only once B is
// evicted ([TestARowOfTheDeletedLogStopsNobodyOnTheNewOne] has the refusal), asks for no
// flag, and takes nothing B wrote: its next reanchor says its rows went through 0 and 2.
//
// Mutations: void only what lies above A's own number; go through a generation by number.
func TestARebuiltLogsOtherOpenerIsVoidOnceItIsEvicted(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	keepsATaskAlone(t, &alone, d.cfg, 0)

	reanchorsAndOffers(t, &d.a, d.cfg)
	empty := filepath.Join(brokertest.TempDir(t), "empty")
	d.a.Stream.StoreDir, d.b.Stream.StoreDir = empty, empty
	reanchorsAndOffers(t, &d.b, d.cfg)
	writesOnEveryLog(t, &d.b, d.cfg)
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	res, err := eb.core.Load().gate.Evict(t.Context(), GateRequest{Node: d.b.Node.ID,
		OpID: statelog.NewOpID(time.Now(), "evict-b"), By: gateOperator, Force: true})
	if err != nil || !res.Complete() {
		t.Fatalf("B's eviction of itself: %v (%+v)", err, res)
	}
	stopNode(eb, backB)

	ea, _ := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	tracker := findsItsTrackerElsewhere(t, ea)
	for _, running := range a.running() {
		if running.runner.StreamIdentity() == nil {
			continue
		}
		view, err := ea.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = ea.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator}); err != nil {
			t.Fatalf("A's reanchor of %s with no flag: %v", running.spec.Name, err)
		}
	}
	waitUntil(t, 20*time.Second, "A to pass the whole log at generation 2", func() bool {
		stats, err := tracker.log.Stats(t.Context())
		at := trackerStands(ea)
		return err == nil && at.Generation == 2 && at.Seq >= stats.LastSeq
	})
	if got := taskState(t, ea, "t-1"); got != d.before {
		t.Errorf("A holds the task as %+v, want its own %+v: B's edits are void", got, d.before)
	}
	enc, err := generationEncoder(tracker.domain)
	if err != nil {
		t.Fatal(err)
	}
	through, err := statelog.WentThrough(t.Context(), a.estate().Reader(), tracker.domain, tracker.spec, enc, tracker.standing(), 2)
	if err != nil || !slices.Equal(through, []uint32{0, 2}) {
		t.Errorf("A's rows went through %v (%v), want 0 and its own 2", through, err)
	}
}

// THE FLOOR AN EVICTED PEER LEFT KEEPS NO NODE FROM STARTING. It re-anchored the log, trimmed
// it and is gone for good, so its generation is not the fleet's: a node with rows of the one
// before comes up on them, which is what the reanchor after an eviction is run on.
//
// Mutation: hold the boot to a floor above the generation the fleet is on.
func TestANodeStartsBesideTheFloorOfAnEvictedPeer(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	e, back := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "node-gone",
		OpID: statelog.NewOpID(time.Now(), "evict-gone"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict the peer: %v (%+v)", err, res)
	}
	// Its own trim publishes this log's floor at its start, over the one below.
	quietRetention(t, e)
	running, before := e.core.Load().log.Domain(worklet.Domain{}.Name()), trackerStands(e)
	if err := back.Fleet.PutFloor(t.Context(), coord.TrimFloor{
		Domain: running.domain.Name(), Generation: before.Generation + 1, TrimTo: 1, Floor: 1,
		RemovedFrom: running.runner.StreamCreatedAt(), At: time.Now().UTC(), By: "node-gone",
	}); err != nil {
		t.Fatalf("publish the floor the peer left: %v", err)
	}
	stopNode(e, back)

	e, _ = bootNode(t, &b, cfg)
	if at := trackerStands(e); at.Generation != before.Generation || at.Seq < before.Seq {
		t.Errorf("the node came up at %s, want its own rows' %s or past it", at, before)
	}
}

// A DISCARD FROM A LATER GENERATION DECIDES ABOUT ONE ITS ROWS WENT THROUGH. A went on from 1
// to 3, and the restore took both openers since off the log. B wrote on at 1, and A discards
// that. Its rows hold all else of B's.
//
// Mutations: name the generation A stood at alone; stop at the first opener that is gone.
func TestADiscardFromALaterGenerationDecidesAboutOneItWentThrough(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	reanchorsAndOffers(t, &d.a, d.cfg)
	becomes(t, &d.b, &d.a)
	second := filepath.Join(t.TempDir(), "second-copy")
	copyStoppedBroker(t, second, d.a.Stream.StoreDir)

	// A GOES ON TO 3, past a generation a node since evicted opened.
	ea, backA := bootNode(t, &d.a, d.cfg)
	running := ea.core.Load().log.Domain(worklet.Domain{}.Name())
	appendGeneration(t, running, 2, []uint32{0, 1}, "node-e", nil)
	appendEviction(t, running, "op-evict-e", "node-e")
	stopNode(ea, backA)
	ea, backA = bootNode(t, &d.a, d.cfg)
	view, err := ea.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ea.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name,
		Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator})
	if err != nil || plan.Generation != 3 {
		t.Fatalf("A re-anchored as %+v (%v), want generation 3", plan, err)
	}
	waitUntil(t, 20*time.Second, "A to stand at 3", func() bool { return trackerStands(ea).Generation == 3 })
	for i := range 3 {
		retitle(t, ea, fmt.Sprintf("op-a3-%d", i), "t-1", fmt.Sprintf("on A at 3, %d", i))
	}
	stopNode(ea, backA)

	restoreBroker(t, second, &d.a, &d.b)
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	for i := range 12 {
		retitle(t, eb, fmt.Sprintf("op-b1-%d", i), "t-1", fmt.Sprintf("on B at 1, %d", i))
	}
	eb.core.Load().log.publishPositions(t.Context())
	if at := trackerStands(eb); at.Generation != 1 {
		t.Fatalf("B stands at %s, want generation 1: the premise fails", at)
	}
	stopNode(eb, backB)

	was, offered := reanchorsAndOffers(t, &d.a, d.cfg)
	if was.Generation != 3 {
		t.Fatalf("A came back at %s, want generation 3: the premise fails", was)
	}
	adoptsTheOffer(t, &d.b, d.cfg, offered, 4)
}
