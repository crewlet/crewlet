package engine

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// adoptsTheOffer boots b with a peer's snapshot on offer and holds its tracker to that
// peer's generation, saying what keeps it out where it stays behind.
func adoptsTheOffer(t *testing.T, b *config.Bootstrap, cfg *config.Company, offered func(*Backends), generation uint32) *Engine {
	t.Helper()
	e, _ := bootNodeWith(t, b, cfg, offered)
	s := e.core.Load().log
	var need joinNeed
	defer func() {
		if t.Failed() {
			t.Logf("%s stands at %s: passed %v, keeps %+v, asks for %+v", b.Node.ID, trackerStands(e), need.passed, need.kept,
				need.want.Holding)
		}
	}()
	waitUntil(t, 20*time.Second, fmt.Sprintf("%s to adopt generation %d", b.Node.ID, generation), func() bool {
		s.publishPositions(t.Context())
		need, _ = s.replayable(t.Context(), s.openLogs())
		return trackerStands(e).Generation == generation && joinIsOver(s)
	})
	return e
}

// AN EVICTION GIVES UP WHAT EVERY LOG LOST, those no peer re-anchored too: A has nothing to
// re-anchor on the pages' log, so evicting B is the one decision there can be about the
// pages it alone holds, and the one the alarm names.
//
// Mutation: ask for the eviction only where a peer re-anchored.
func TestAnEvictedNodeGivesUpWhatALogNobodyReanchoredLost(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	const onlyOnB = "written before the restore, on B alone"
	held := func(e *Engine) int {
		return countRows(t, e, `SELECT COUNT(*) FROM pages_containers WHERE purpose = ?`, onlyOnB)
	}
	alone := d.b
	restoreBroker(t, d.a.Stream.StoreDir, &alone)
	eb, backB := bootNode(t, &alone, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	for i := range 5 {
		if _, _, err := eb.native.Load().pages.EnsureContainer(t.Context(), testActivation,
			fmt.Sprintf("ONLY%d", i), "Only on B", onlyOnB); err != nil {
			t.Fatalf("a page write on B: %v", err)
		}
	}
	waitUntil(t, 10*time.Second, "B to hold its pages", func() bool { return held(eb) == 5 })
	stopNode(eb, backB)

	ea, backA := bootNode(t, &d.a, d.cfg)
	reanchorWhatItIsAheadOn(t, ea)
	ea.core.Load().log.publishPositions(t.Context())
	stands := trackerStands(ea).Generation
	kept := snapshotOf(t, ea, d.a.Node.ID)
	stopNode(ea, backA)

	// NOT EVICTED, IT KEEPS THEM, or the eviction below decides nothing.
	eb, backB = bootNodeWith(t, &d.b, d.cfg, kept)
	if n := held(eb); n != 5 || trackerStands(eb).Generation == stands {
		t.Fatalf("B holds %d of its 5 pages at %s with nobody having decided: the premise fails", n, trackerStands(eb))
	}
	stopNode(eb, backB)

	ea, backA = bootNode(t, &d.a, d.cfg)
	res, err := ea.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: d.b.Node.ID, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict B: %v (%+v)", err, res)
	}
	offered := snapshotOf(t, ea, d.a.Node.ID)
	stopNode(ea, backA)
	if n := held(adoptsTheOffer(t, &d.b, d.cfg, offered, stands)); n != 0 {
		t.Errorf("evicted, B holds %d of its pages, want A's rows", n)
	}
}

// A DISCARD DECIDES ABOUT EVERY RECORD IT DISCARDS, wherever its register last had their
// writer: a node reads barriers after its last beat, and stands past the row A read.
//
// Mutation: compare the checkpoint with the register's.
func TestADiscardDecidesTheRowsOfANodeThatReadOnSinceItsLastBeat(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)
	tracker := worklet.Domain{}.Name()
	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	b := eb.core.Load().log
	quietHeartbeat(b)
	b.publishPositions(t.Context())
	rows, _, err := backB.Fleet.ReadablePositions(t.Context())
	i := slices.IndexFunc(rows, func(row coord.NodePositions) bool { return row.NodeID == d.b.Node.ID })
	if err != nil || i < 0 {
		t.Fatalf("B has no row in %+v (%v)", rows, err)
	}
	seq := barrierOn(t, b.Domain(tracker))
	waitUntil(t, 10*time.Second, "B to consume a barrier", func() bool { return trackerStands(eb).Seq >= seq })
	if said := rows[i].Domains[tracker].Seq; said >= seq {
		t.Fatalf("B's row says %d and its barrier is at %d: the premise fails", said, seq)
	}
	stopNode(eb, backB)

	offered, generation := discardsAndOffers(t, d, func(back *Backends) {
		if err := back.Fleet.PutPositions(t.Context(), rows[i]); err != nil {
			t.Fatalf("put B's last row: %v", err)
		}
	})
	adoptsTheOffer(t, &d.b, d.cfg, offered, generation)
}

// SO DOES THE SECOND RUN OF ONE THAT WAS REFUSED: it goes on from the record the first
// opened the generation with, which was written before anybody accepted a loss.
//
// Mutation: read what a discard decided off the peers its record names.
func TestADiscardOnTheSecondRunDecidesTheRowsBelowTheFirstsRecord(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)
	ea, backA := bootNode(t, &d.a, d.cfg)
	appendGeneration(t, ea.core.Load().log.Domain(worklet.Domain{}.Name()), 1, []uint32{0}, d.a.Node.ID, nil)
	stopNode(ea, backA)
	offered, generation := discardsAndOffers(t, d, func(*Backends) {})
	if generation != 1 {
		t.Fatalf("the second run stands at generation %d, want it to go on from the first's 1", generation)
	}
	adoptsTheOffer(t, &d.b, d.cfg, offered, generation)
}

// discardsAndOffers has A re-anchor what it is ahead on, discarding what was written over
// its records, and answers its snapshot and the tracker's generation. before runs once A
// finds itself past the log.
func discardsAndOffers(t *testing.T, d divergedBroker, before func(*Backends)) (func(*Backends), uint32) {
	t.Helper()
	e, back := bootNode(t, &d.a, d.cfg)
	s := e.core.Load().log
	waitUntil(t, 20*time.Second, "A to find its tracker past the log", func() bool {
		s.publishPositions(t.Context())
		return s.Domain(worklet.Domain{}.Name()).runner.StreamIdentity() != nil
	})
	before(back)
	reanchorWhatItIsAheadOn(t, e)
	s.publishPositions(t.Context())
	defer stopNode(e, back)
	return snapshotOf(t, e, d.a.Node.ID), trackerStands(e).Generation
}

// AN ABANDONED GENERATION KEEPS NOBODY OUT. A node since evicted opened generation 2, so A
// re-anchored from 1 to 3 and consumed there every record B did at 1. The log says so, and
// so do A's rows once the log no longer holds them.
//
// Mutations: ask for the record at B's own generation alone; decide by the peers a record
// names alone.
func TestAnAbandonedGenerationKeepsOutNoNodeThatMissesNothing(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	loseAlarmsOfA(t, d)
	tracker := worklet.Domain{}.Name()
	reanchorsAndOffers(t, &d.a, d.cfg)
	becomes(t, &d.b, &d.a)

	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "B to admit seats", hydrated(t, eb))
	last := ""
	for i := range 3 {
		last = fmt.Sprintf("on B at generation 1, %d", i)
		retitle(t, eb, fmt.Sprintf("op-b1-%d", i), "t-1", last)
	}
	newest, found, err := statelog.NewestConsumed(t.Context(), eb.backends.Store.Replicated().Reader(), worklet.Domain{})
	if err != nil || !found || newest.Generation != 1 {
		t.Fatalf("B's newest record is %+v (%v), want one of generation 1", newest, err)
	}
	running := eb.core.Load().log.Domain(tracker)
	appendGeneration(t, running, 2, []uint32{0, 1}, "node-e", nil)
	appendEviction(t, running, "op-evict-e", "node-e")
	eb.core.Load().log.publishPositions(t.Context())
	stopNode(eb, backB)

	ea, backA := bootNode(t, &d.a, d.cfg)
	a := ea.core.Load().log
	a.publishPositions(t.Context())
	view, err := ea.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ea.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name,
		Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator})
	if err != nil || plan.Generation != 3 {
		t.Fatalf("A re-anchored as %+v (%v), want generation 3", plan, err)
	}
	waitUntil(t, 20*time.Second, "A to hold B's last edit at generation 3", func() bool {
		return trackerStands(ea).Generation == 3 && taskState(t, ea, "t-1").title == last
	})
	holds, err := statelog.HoldsConsumed(t.Context(), a.estate().Reader(), a.registered(),
		map[string]statelog.AskedRecord{tracker: {ConsumedRecord: newest, Through: plan.Generation}})
	if err != nil || !holds[tracker] {
		t.Errorf("A's rows hold B's newest record %+v: %v (%v), want it held at a later generation", newest, holds, err)
	}
	a.publishPositions(t.Context())
	offered := snapshotOf(t, ea, d.a.Node.ID)
	stopNode(ea, backA)
	eb = adoptsTheOffer(t, &d.b, d.cfg, offered, 3)
	if got := taskState(t, eb, "t-1").title; got != last {
		t.Errorf("B holds the task as %q after it adopted, want %q", got, last)
	}
}
