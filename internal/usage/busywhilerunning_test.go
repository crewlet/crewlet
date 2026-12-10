package usage_test

import (
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// liveNode is one data node's publisher over its own store, on a clock and a
// set of running segments the test moves.
type liveNode struct {
	t   *testing.T
	p   *usage.Publisher
	own *store.DB
	ev  *events

	mu      sync.Mutex
	now     time.Time
	running []store.RunningSegment
}

func newLiveNode(t *testing.T, node string, fleet *store.DB, seq uint64) *liveNode {
	t.Helper()
	own := openStore(t)
	n := &liveNode{t: t, own: own, ev: &events{t: t, db: own}}
	log := &loopback{t: t, into: fleet, node: node}
	log.seq = seq
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Store: own, Log: log, Estate: fleet.Replicated(), NodeID: node, Caught: caught,
		Generations: unseen, Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory,
		Now: func() time.Time {
			n.mu.Lock()
			defer n.mu.Unlock()
			return n.now
		},
		Running: func() []store.RunningSegment {
			n.mu.Lock()
			defer n.mu.Unlock()
			return append([]store.RunningSegment(nil), n.running...)
		},
	})
	if err != nil {
		t.Fatalf("build %s's publisher: %v", node, err)
	}
	n.p = p
	return n
}

// flushAt publishes the node's days as of now.
func (n *liveNode) flushAt(now time.Time) {
	n.t.Helper()
	n.mu.Lock()
	n.now = now
	n.mu.Unlock()
	if err := n.p.Flush(n.t.Context()); err != nil {
		n.t.Fatalf("flush at %s: %v", now, err)
	}
}

// begin and end move one segment in and out of what the node runs.
func (n *liveNode) begin(seg store.RunningSegment) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.running = append(n.running, seg)
}

func (n *liveNode) end() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.running = nil
}

// segment records one segment's completion as the turn loop writes it: its
// own start and span, and on the ending one the whole turn's tally.
func (n *liveNode) segment(at time.Time, seat, turn string, start time.Time, span time.Duration,
	tally *time.Duration) {
	payload := map[string]any{"agent_id": seat, "agent_handle": "dev", "role": "Dev", "turn_id": turn,
		"started_at": start.UTC(), "ended_at": start.Add(span).UTC(), "duration_ms": span.Milliseconds(),
		"suspended": tally == nil}
	if tally != nil {
		payload["turn"] = map[string]any{"duration_ms": tally.Milliseconds()}
	}
	n.ev.add("turn_completed", at, seat, "Dev", payload)
}

// seatBusy is what the fleet holds of one node's seat-day's busy time.
func seatBusy(t *testing.T, fleet *store.DB, node, day, seat string) time.Duration {
	t.Helper()
	rec, held, err := usage.Applied(t.Context(), fleet.Replicated(),
		usage.Subject{Kind: usage.KindSeat, Node: node, Day: day, Seat: seat})
	if err != nil {
		t.Fatalf("read %s's %s on %s: %v", seat, day, node, err)
	}
	if !held || rec.Turns == nil || rec.Turns.BusyMS == nil {
		return 0
	}
	return time.Duration(*rec.Turns.BusyMS) * time.Millisecond
}

// A RUNNING TURN'S BUSY TIME APPEARS AS IT PASSES, ON THE DAYS IT FALLS ON, AND
// ITS END SETTLES IT TO EXACTLY ITS DURATION: a segment's seconds reach the
// totals at each flush while it runs, the ones before midnight stay on the day
// before, the totals never fall, and once the turn ends on another node the
// totals hold its tally to the millisecond, no second counted twice.
// Mutation: count the running segment on today alone, or a turn's tally on the
// day it ended, and a check fails.
func TestARunningTurnsBusyTimeIsCountedAsItRunsAndSettlesToItsDuration(t *testing.T) {
	t.Parallel()
	fleet := openStore(t)
	a, b := newLiveNode(t, "node-a", fleet, 0), newLiveNode(t, "node-b", fleet, 10_000)
	at := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, time.UTC) }
	start := at(23, 21, 0)
	a.begin(store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev", StartedAt: start})

	var last int64
	rises := func(when string, want time.Duration) {
		t.Helper()
		got := totals(t, fleet).BusyMS
		if got < last {
			t.Fatalf("%s: the busy total fell from %d ms to %d ms", when, last, got)
		}
		if got != want.Milliseconds() {
			t.Errorf("%s: the busy total is %d ms, want %s", when, got, want)
		}
		last = got
	}
	a.flushAt(at(23, 22, 0))
	rises("an hour in", time.Hour)
	a.flushAt(at(23, 23, 30))
	rises("two and a half hours in", 150*time.Minute)

	a.flushAt(at(24, 0, 45))
	rises("past midnight", 225*time.Minute)
	if before, after := seatBusy(t, fleet, "node-a", "2026-09-23", "seat-1"),
		seatBusy(t, fleet, "node-a", "2026-09-24", "seat-1"); before != 3*time.Hour || after != 45*time.Minute {
		t.Errorf("the running segment counts %s and %s on the two days, want 3h0m0s and 45m0s", before, after)
	}

	// THE SEGMENT PARKS at 01:00, its record written a little later, and
	// the turn ends on node-b after a second segment of half an hour.
	first := 4 * time.Hour
	a.end()
	a.segment(at(24, 1, 0).Add(2*time.Second), "seat-1", "t-1", start, first, nil)
	a.flushAt(at(24, 1, 10))
	rises("parked", first)
	whole := first + 30*time.Minute
	b.segment(at(24, 2, 30), "seat-1", "t-1", at(24, 2, 0), 30*time.Minute, &whole)
	b.flushAt(at(24, 2, 31))
	rises("ended", whole)
	if runs := totals(t, fleet).AgentRuns; runs != 1 {
		t.Errorf("the turn ended %d times, want once", runs)
	}
	if before, after := seatBusy(t, fleet, "node-a", "2026-09-23", "seat-1"),
		seatBusy(t, fleet, "node-a", "2026-09-24", "seat-1"); before != 3*time.Hour || after != time.Hour {
		t.Errorf("the parked segment counts %s and %s on the two days, want 3h0m0s and 1h0m0s", before, after)
	}
}

// A NODE THAT STOPS MID-TURN NEITHER LOWERS NOR DOUBLES ITS BUSY TIME: the
// seconds it published while its segment ran stay, a restart that no longer
// runs it publishes no fewer, and the day's later turns fill those seconds
// before adding more, so the day ends at the larger of the two counts and never
// their sum. Mutation: publish the restarted node's derivation unjoined, and
// the total falls.
func TestANodeStoppedMidTurnKeepsWhatItCountedAndCountsNothingTwice(t *testing.T) {
	t.Parallel()
	fleet := openStore(t)
	at := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, time.UTC) }
	a := newLiveNode(t, "node-a", fleet, 0)
	a.begin(store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev", StartedAt: at(10, 0)})
	a.flushAt(at(11, 0))
	if got := totals(t, fleet).BusyMS; got != time.Hour.Milliseconds() {
		t.Fatalf("before the stop the busy total is %d ms, want an hour", got)
	}

	// THE SAME NODE STARTS AGAIN over its own store, running nothing.
	restarted := &liveNode{t: t, own: a.own, ev: a.ev}
	log := &loopback{t: t, into: fleet, node: "node-a"}
	log.seq = 5_000
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Store: a.own, Log: log, Estate: fleet.Replicated(), NodeID: "node-a", Caught: caught,
		Generations: unseen, Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory,
		Now: func() time.Time { return restarted.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	restarted.p = p
	restarted.flushAt(at(11, 30))
	if got := totals(t, fleet).BusyMS; got != time.Hour.Milliseconds() {
		t.Errorf("after the restart the busy total is %d ms, want the hour counted before the stop", got)
	}
	retry := 10 * time.Minute
	restarted.segment(at(11, 50), "seat-1", "t-2", at(11, 40), retry, &retry)
	restarted.flushAt(at(12, 0))
	if got := totals(t, fleet).BusyMS; got != time.Hour.Milliseconds() {
		t.Errorf("the retried turn moved the busy total to %d ms, want the day's larger count, the hour", got)
	}
	retried := 70 * time.Minute
	restarted.segment(at(13, 20), "seat-1", "t-3", at(12, 10), retried, &retried)
	restarted.flushAt(at(13, 30))
	if got := totals(t, fleet).BusyMS; got != (retry + retried).Milliseconds() {
		t.Errorf("a day past what it counted before the stop totals %d ms, want its own %s", got, retry+retried)
	}
}
