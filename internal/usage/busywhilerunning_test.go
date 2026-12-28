package usage_test

import (
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
)

// liveSegments is a node's running segments as the engine keeps them: begun,
// frozen at their measured end, and forgotten once counted by their record.
type liveSegments struct {
	mu   sync.Mutex
	runs []store.RunningSegment
}

func (s *liveSegments) Running() []store.RunningSegment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.RunningSegment(nil), s.runs...)
}

func (s *liveSegments) Counted(held []store.RunningSegment, endedBefore time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.runs[:0]
	for _, r := range s.runs {
		gone := !r.EndedAt.IsZero() && r.EndedAt.Before(endedBefore) //fixedwait:stated a segment's end against a day's cut
		for _, h := range held {
			gone = gone || (h.TurnID == r.TurnID && h.StartedAt.Equal(r.StartedAt))
		}
		if !gone {
			kept = append(kept, r)
		}
	}
	s.runs = kept
}

func (s *liveSegments) begin(r store.RunningSegment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, r)
}

func (s *liveSegments) freeze(ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.runs {
		s.runs[i].EndedAt = ended
	}
}

func (s *liveSegments) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs)
}

// liveNode is one data node's publisher over its own store, on a clock and
// running segments the test moves.
type liveNode struct {
	t     *testing.T
	p     *usage.Publisher
	own   *store.DB
	ev    *events
	segs  *liveSegments
	lines *refusalLines
	clock *clock
}

func newLiveNode(t *testing.T, node string, own, fleet *store.DB, seq uint64) *liveNode {
	t.Helper()
	n := &liveNode{t: t, own: own, ev: &events{t: t, db: own}, segs: &liveSegments{},
		lines: &refusalLines{}, clock: &clock{}}
	log := &loopback{t: t, into: fleet, node: node}
	log.seq = seq
	started(t, own, node, time.Time{})
	p, err := usage.NewPublisher(usage.PublisherDeps{
		Fleet: fleettime.New(n.clock.now, nil),
		Store: own, Log: log, Estate: fleet.Replicated(), NodeID: node, Caught: caught,
		Generations: unseen, Zone: func() *time.Location { return time.UTC }, FireHistory: fireHistory, Records: intact(node),
		Now: n.clock.now, Segments: n.segs, Logger: slog.New(slog.NewTextHandler(n.lines, nil)),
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
	n.clock.set(now)
	if err := n.p.Flush(n.t.Context()); err != nil {
		n.t.Fatalf("flush at %s: %v", now, err)
	}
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
// totals at each flush while it runs, those before midnight stay on the day
// before, a tick between its measured end and its record counts it to that end
// and no further, and once the turn ends on another node the totals hold its
// tally to the millisecond, never falling and never logging a short day.
// Mutation: count a frozen segment to the tick, or forget it before its record
// is held, and a check fails.
func TestARunningTurnsBusyTimeIsCountedAsItRunsAndSettlesToItsDuration(t *testing.T) {
	t.Parallel()
	fleet := openStore(t)
	a, b := newLiveNode(t, "node-a", openStore(t), fleet, 0), newLiveNode(t, "node-b", openStore(t), fleet, 10_000)
	at := func(d, h, m int) time.Time { return time.Date(2026, 9, d, h, m, 0, 0, time.UTC) }
	start := at(23, 21, 0)
	a.segs.begin(store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev", StartedAt: start})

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

	// THE SEGMENT PARKS at its measured end, 01:00; a tick runs while its
	// record is still on its way, and the record lands after it.
	first := 4 * time.Hour
	a.segs.freeze(at(24, 1, 0))
	a.flushAt(at(24, 1, 2))
	rises("measured, not yet recorded", first)
	if a.segs.count() != 1 {
		t.Fatal("a segment whose record the store does not hold yet was forgotten")
	}
	a.segment(at(24, 1, 3), "seat-1", "t-1", start, first, nil)
	a.flushAt(at(24, 1, 10))
	rises("parked", first)
	if a.segs.count() != 0 {
		t.Error("a segment whose record the store holds is still counted as running")
	}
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
	if got := a.lines.said("usage_rederive_short"); got != 0 {
		t.Errorf("node-a said usage_rederive_short %d times; its days never derived below what it counted", got)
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
	fleet, own := openStore(t), openStore(t)
	at := func(h, m int) time.Time { return time.Date(2026, 9, 23, h, m, 0, 0, time.UTC) }
	a := newLiveNode(t, "node-a", own, fleet, 0)
	a.segs.begin(store.RunningSegment{TurnID: "t-1", AgentID: "seat-1", Handle: "dev", Role: "Dev",
		StartedAt: at(10, 0)})
	a.flushAt(at(11, 0))
	if got := totals(t, fleet).BusyMS; got != time.Hour.Milliseconds() {
		t.Fatalf("before the stop the busy total is %d ms, want an hour", got)
	}

	// THE SAME NODE STARTS AGAIN over its own store, running nothing.
	restarted := newLiveNode(t, "node-a", own, fleet, 5_000)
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
