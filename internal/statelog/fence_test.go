package statelog_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// zeroReads composes a zero fence from fixed answers.
type zeroReads struct {
	evicted    bool
	evictedErr error
	floor      uint64
	floorErr   error
	ends       statelog.LogEnds
	endsErr    error
}

// fence is the zero fence over these answers, with this node's applier
// standing at whatever committed says.
func (r zeroReads) fence(committed func() statelog.Position) statelog.ZeroFence {
	return statelog.ZeroFence{
		Evicted: func(context.Context) (bool, error) { return r.evicted, r.evictedErr },
		Floor: func(context.Context, uint32) (uint64, error) {
			return r.floor, r.floorErr
		},
		Ends: func(context.Context) (statelog.LogEnds, error) {
			return r.ends, r.endsErr
		},
		Committed: committed,
	}
}

// standingAt is an applier whose committed checkpoint is p, and stays there.
func standingAt(p statelog.Position) func() statelog.Position {
	return func() statelog.Position { return p }
}

// THE ZERO FENCE NAMES EVERY REFUSAL IT MAKES, in the order that makes each
// answer mean what it says, asking each question of the position it is about.
// Every identity-claiming domain's fence runs this one implementation, so the
// rule lives in this table; each domain's tests pin that its fence reaches it.
//
//   - every refusal is an Unavailable naming its reason, never ErrConflict;
//   - a checkpoint PAST the log's end refuses `wrong_stream`, BEFORE the floor
//     check: past a restored log whose floor came from the old history, it
//     would read as below the floor and be sent to adopt, not to re-anchor;
//   - the end is judged on the NODE's checkpoint, which leads the decision's;
//   - below the floor, `below_floor` only when the node's next record is gone
//     from the LOG; one replaying what the log holds is `behind`.
func TestTheZeroFenceNamesEveryRefusal(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	unreadable := errors.New("unreadable")
	onTheLog := statelog.LogEnds{First: 40, Last: 120}

	for name, tc := range map[string]struct {
		reads zeroReads
		// applied is where this node's applier stands; zero reads as the
		// decision's own checkpoint, which is the ordinary state.
		applied uint64
		want    statelog.Reason
		cause   error
		// need is the position a `behind` refusal names.
		need uint64
	}{
		"control: on the log, at the floor, not evicted": {
			reads: zeroReads{floor: 101, ends: onTheLog},
		},
		"control: a checkpoint exactly at the log's end": {
			reads: zeroReads{floor: 40, ends: statelog.LogEnds{First: 40, Last: 100}},
		},
		"evicted": {
			reads: zeroReads{evicted: true, floor: 40, ends: onTheLog},
			want:  statelog.ReasonEvicted,
		},
		"an eviction nobody could read": {
			reads: zeroReads{evictedErr: unreadable, floor: 40, ends: onTheLog},
			want:  statelog.ReasonEvictionUnknown, cause: unreadable,
		},
		"a floor nobody could read": {
			reads: zeroReads{floorErr: unreadable, ends: onTheLog},
			want:  statelog.ReasonFloorUnknown, cause: unreadable,
		},
		"a log nobody could read": {
			reads: zeroReads{floor: 40, endsErr: unreadable},
			want:  statelog.ReasonFloorUnknown, cause: unreadable,
		},
		"a checkpoint one past the log's end": {
			reads: zeroReads{floor: 40, ends: statelog.LogEnds{First: 40, Last: 99}},
			want:  statelog.ReasonWrongStream, cause: statelog.ErrAheadOfLog,
		},
		"past the end AND below a floor from the old history": {
			reads: zeroReads{floor: 150, ends: statelog.LogEnds{First: 40, Last: 90}},
			want:  statelog.ReasonWrongStream, cause: statelog.ErrAheadOfLog,
		},
		// THE DECISION IS ON THE LOG AND THE NODE IS NOT: it decided at
		// 100, applied on to 110, and the log ends at 105. Whatever it
		// appends lands at 106, which its applier has passed.
		"the node past the end though the decision it took is not": {
			reads:   zeroReads{floor: 40, ends: statelog.LogEnds{First: 40, Last: 105}},
			applied: 110,
			want:    statelog.ReasonWrongStream, cause: statelog.ErrAheadOfLog,
		},
		// THE FLOOR IS PUBLISHED BEFORE THE PURGE IT LICENSES, so the log
		// can still hold what a node below the floor lacks.
		"one record below the floor, replaying": {
			reads: zeroReads{floor: 102, ends: onTheLog},
			want:  statelog.ReasonBehind, need: 101,
		},
		"well below the floor, replaying": {
			reads: zeroReads{floor: 110, ends: onTheLog},
			want:  statelog.ReasonBehind, need: 109,
		},
		"below the log's own first sequence": {
			reads: zeroReads{floor: 0, ends: statelog.LogEnds{First: 102, Last: 120}},
			want:  statelog.ReasonBelowFloor,
		},
		"below the log and the floor above it": {
			reads: zeroReads{floor: 110, ends: statelog.LogEnds{First: 105, Last: 120}},
			want:  statelog.ReasonBelowFloor,
		},
		// THE DECISION PREDATES A RECORD THE TRIM HAS SINCE REMOVED, and
		// this node has applied it: the write is refused, because the rows
		// it decided from never saw that record, but nothing is missing
		// from the node — deciding again clears it.
		"a decision below a record the node has since applied and the log dropped": {
			reads:   zeroReads{floor: 0, ends: statelog.LogEnds{First: 105, Last: 120}},
			applied: 110,
			want:    statelog.ReasonBehind, need: 104,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node := cursor
			if tc.applied != 0 {
				node.Seq = tc.applied
			}
			err := tc.reads.fence(standingAt(node)).ClearForZero(t.Context(), cursor)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ClearForZero = %v, want cleared — a fence that refuses "+
						"the healthy node proves nothing about the others", err)
				}
				return
			}
			var refusal *statelog.Unavailable
			if !errors.As(err, &refusal) || refusal.Reason != tc.want {
				t.Fatalf("ClearForZero = %v, want an Unavailable naming %q", err, tc.want)
			}
			if !errors.Is(err, statelog.ErrUnavailable) || errors.Is(err, statelog.ErrConflict) {
				t.Fatalf("ClearForZero = %v: a fence refusal answers ErrUnavailable "+
					"and never ErrConflict, which a caller reads as a colleague "+
					"editing and retries here", err)
			}
			if tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatalf("ClearForZero = %v, which does not answer errors.Is(%v)",
					err, tc.cause)
			}
			switch tc.want {
			case statelog.ReasonWrongStream:
				for _, want := range []string{"at sequence", "ends at", "crewlet retention reanchor"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("the refusal %q does not name %q", err, want)
					}
				}
			case statelog.ReasonBehind:
				want := statelog.Position{Stream: cursor.Stream, Generation: cursor.Generation, Seq: tc.need}
				if refusal.Position != want {
					t.Errorf("the refusal names %s, want %s — the position the write "+
						"needs this node to have applied through, which is what a "+
						"caller retries against", refusal.Position, want)
				}
				if !strings.Contains(refusal.Detail, "clears on its own") {
					t.Errorf("the refusal %q does not say it clears on its own", refusal.Detail)
				}
			case statelog.ReasonBelowFloor:
				if !strings.Contains(refusal.Detail, "gone from the log") {
					t.Errorf("the refusal %q does not say the records are gone from the log",
						refusal.Detail)
				}
			}
		})
	}
}

// THE NODE'S CHECKPOINT IS READ BEFORE THE LOG, never after: read after, a
// record that lands and is applied between the two reads (every few
// milliseconds on a busy company) makes a healthy node look past the end, and
// it refuses its own writes as a restored broker. The staging lands that
// record inside the log read itself.
func TestTheZeroFenceReadsTheNodesCheckpointBeforeTheLog(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	var applied atomic.Uint64
	applied.Store(100)
	fence := zeroReads{floor: 40}.fence(func() statelog.Position {
		return statelog.Position{Stream: cursor.Stream, Generation: cursor.Generation,
			Seq: applied.Load()}
	})
	fence.Ends = func(context.Context) (statelog.LogEnds, error) {
		// THE LOG ENDS AT 100 WHEN ASKED, and a record lands at 101 and is
		// applied before the answer is back.
		defer applied.Store(101)
		return statelog.LogEnds{First: 40, Last: 100}, nil
	}
	if err := fence.ClearForZero(t.Context(), cursor); err != nil {
		t.Fatalf("ClearForZero = %v, want cleared — a node whose applier moved "+
			"between the two reads was judged on a checkpoint read after the end", err)
	}
}

// THE FLOOR AND THE LOG ARE READ AT ONCE, so a write at an expectation of zero
// waits for the slower round trip rather than their sum. Each read here answers
// only once the other has begun, which a fence reading them in turn never
// satisfies; a timing assertion would pass on an idle machine either way.
func TestTheZeroFenceReadsTheFloorBesideTheLog(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	// waitFor is the bound each read waits for the other: long enough that a
	// fence reading both at once never meets it, short enough that one reading
	// them in turn fails the case rather than hanging it.
	const waitFor = 10 * time.Second
	floorBegan, endsBegan := make(chan struct{}), make(chan struct{})
	beside := func(began, other chan struct{}, what string) error {
		close(began)
		select {
		case <-other:
			return nil
		case <-time.After(waitFor):
			return fmt.Errorf("the %s read waited %s for the other read to begin", what, waitFor)
		}
	}
	fence := zeroReads{}.fence(standingAt(cursor))
	fence.Floor = func(context.Context, uint32) (uint64, error) {
		return 40, beside(floorBegan, endsBegan, "floor")
	}
	fence.Ends = func(context.Context) (statelog.LogEnds, error) {
		return statelog.LogEnds{First: 40, Last: 120}, beside(endsBegan, floorBegan, "log")
	}
	if err := fence.ClearForZero(t.Context(), cursor); err != nil {
		t.Fatalf("ClearForZero = %v, want cleared — a fence that reads the floor "+
			"and the log in turn costs every write at zero both round trips", err)
	}
}

// A FENCE MISSING A READ IS A WIRING MISTAKE, and it refuses as one, not as
// a reason (no fleet state produces it): clearing on the reads it has would
// clear a node below the log whenever the trim was blocked.
func TestAZeroFenceMissingARead(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	full := zeroReads{floor: 40, ends: statelog.LogEnds{First: 40, Last: 120}}.
		fence(standingAt(cursor))
	for name, fence := range map[string]statelog.ZeroFence{
		"no eviction read": {Floor: full.Floor, Ends: full.Ends, Committed: full.Committed},
		"no floor":         {Evicted: full.Evicted, Ends: full.Ends, Committed: full.Committed},
		"no log":           {Evicted: full.Evicted, Floor: full.Floor, Committed: full.Committed},
		"no checkpoint":    {Evicted: full.Evicted, Floor: full.Floor, Ends: full.Ends},
	} {
		err := fence.ClearForZero(t.Context(), cursor)
		var refusal *statelog.Unavailable
		if err == nil || errors.As(err, &refusal) {
			t.Errorf("%s: ClearForZero = %v, want a wiring error", name, err)
		}
	}
	if err := full.ClearForZero(t.Context(), cursor); err != nil {
		t.Fatalf("control: the full fence refused %v, so the cases above show "+
			"nothing about a missing read", err)
	}
}

// A CALLER THAT LEFT IS NOT A FLEET EVENT: a read failed by the caller's
// context answers the context's own error, since a shutdown counted as
// `floor_unknown` would read on the refusal counter as a coordination outage.
func TestAZeroFenceAnswersACancelledCallerWithItsOwnError(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, reads := range map[string]zeroReads{
		"the eviction read": {evictedErr: context.Canceled},
		"the floor read":    {floorErr: context.Canceled},
		"the log read":      {endsErr: context.Canceled},
	} {
		err := reads.fence(standingAt(cursor)).ClearForZero(ctx, cursor)
		var refusal *statelog.Unavailable
		if !errors.Is(err, context.Canceled) || errors.As(err, &refusal) {
			t.Errorf("%s cancelled: ClearForZero = %v, want the context's own error", name, err)
		}
	}
}

// A FLOOR THE FENCE COULD NOT READ IS REFUSED WITH THE REMEDY ITS CAUSE HAS:
// a store that does not answer clears by itself, a row that does not read as
// its domain's floor stays until the next trim writes it anew, and a cause that is
// neither (a floor published at another generation) gets neither remedy.
//
// Mutation: end every floor refusal with the coordination clause, or name the
// trim for a store that did not answer, and a case below fails.
func TestAZeroFenceFloorRefusalNamesItsCausesRemedy(t *testing.T) {
	t.Parallel()
	cursor := statelog.Position{Stream: probeStream, Generation: 1, Seq: 100}
	for name, c := range map[string]struct {
		cause   error
		says    string // the remedy the refusal must name
		saysNot []string
	}{
		"a row that is no floor": {
			cause: fmt.Errorf("engine: read tracker's published trim floor: %w",
				fmt.Errorf("%w: the trim floor at floor.tracker does not decode — "+
					"the next trim writes it anew", coord.ErrFloorUnreadable)),
			says:    "it clears once the next trim has written that row anew",
			saysNot: []string{"it clears when coordination answers"},
		},
		"a store that does not answer": {
			cause: fmt.Errorf("engine: read tracker's published trim floor: %w",
				fmt.Errorf("%w: read the trim floor for tracker: %w",
					coord.ErrUnavailable, errors.New("nats: timeout"))),
			says:    "it clears when coordination answers",
			saysNot: []string{"next trim"},
		},
		"a floor at another generation": {
			cause: errors.New("engine: the published floor for tracker is at " +
				"generation 2 and this node is on 1"),
			saysNot: []string{"it clears when coordination answers", "next trim"},
		},
	} {
		err := zeroReads{floorErr: c.cause, ends: statelog.LogEnds{First: 1, Last: 120}}.
			fence(standingAt(cursor)).ClearForZero(t.Context(), cursor)
		var refusal *statelog.Unavailable
		if !errors.As(err, &refusal) || refusal.Reason != statelog.ReasonFloorUnknown {
			t.Errorf("%s: ClearForZero = %v, want a floor_unknown refusal", name, err)
			continue
		}
		if !errors.Is(err, c.cause) {
			t.Errorf("%s: the refusal does not carry its cause %v", name, c.cause)
		}
		if c.says != "" && !strings.Contains(refusal.Detail, c.says) {
			t.Errorf("%s: the refusal says %q, want it to name %q", name, refusal.Detail, c.says)
		}
		for _, not := range c.saysNot {
			if strings.Contains(refusal.Detail, not) {
				t.Errorf("%s: the refusal says %q, which names %q — a remedy "+
					"this cause does not have", name, refusal.Detail, not)
			}
		}
	}
}

// A ZERO-FENCE REFUSAL REACHES THE CALLER AND THE COUNTER UNDER ITS OWN REASON,
// through the publisher, and nothing lands: the refusal counter is an
// operator's only view of which remedy a fleet needs, and a refusal counted as
// `conflict` would also bump the per-kind counter that says an object is
// contended. Driven through a real publisher over a real broker.
func TestAZeroFenceRefusalIsCountedUnderItsOwnReason(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("unreadable")
	onTheLog := statelog.LogEnds{First: 1, Last: 10}

	for name, tc := range map[string]struct {
		reads zeroReads
		want  statelog.Reason
	}{
		"control: the fence clears and the write lands at zero": {
			reads: zeroReads{ends: onTheLog},
		},
		// Fence 0 read the eviction as clear; it landed before the zero
		// fence's own fresh read, which is what that read is for.
		"evicted between fence 0 and the zero fence": {
			reads: zeroReads{evicted: true, ends: onTheLog},
			want:  statelog.ReasonEvicted,
		},
		"replaying up to the floor": {
			reads: zeroReads{floor: 50, ends: statelog.LogEnds{First: 1, Last: 60}},
			want:  statelog.ReasonBehind,
		},
		"below the log": {
			reads: zeroReads{floor: 50, ends: statelog.LogEnds{First: 50, Last: 60}},
			want:  statelog.ReasonBelowFloor,
		},
		"a floor nobody could read": {
			reads: zeroReads{floorErr: unreadable, ends: onTheLog},
			want:  statelog.ReasonFloorUnknown,
		},
		"a log nobody could read": {
			reads: zeroReads{endsErr: unreadable},
			want:  statelog.ReasonFloorUnknown,
		},
		"a checkpoint past the log's end": {
			reads: zeroReads{ends: statelog.LogEnds{First: 1, Last: 5}},
			want:  statelog.ReasonWrongStream,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			// THIS NODE HAS APPLIED THROUGH 10 of a log whose own ends the
			// case composes — the subject below was never written, so the
			// write reaches the zero fence with no append attempted.
			h.applier.advance(statelog.Position{Stream: probeStream, Generation: 1, Seq: 10})
			zero := tc.reads.fence(h.applier.Committed)
			h.fence.zero = &zero

			res, err := h.write(probeSubject("fresh"), "op-1", "hello")
			if tc.want == "" {
				if err != nil || res.Outcome != statelog.OutcomeApplied {
					t.Fatalf("write = %+v, %v; want applied", res, err)
				}
				if got := refusals(h.metrics); len(got) != 0 {
					t.Fatalf("a write that landed counted refusals %v", got)
				}
				return
			}
			var refusal *statelog.Unavailable
			if !errors.As(err, &refusal) || refusal.Reason != tc.want {
				t.Fatalf("write = %v, want an Unavailable naming %q", err, tc.want)
			}
			if errors.Is(err, statelog.ErrConflict) {
				t.Fatalf("write = %v answers ErrConflict — the page and work tools "+
					"tell a model somebody else is editing", err)
			}
			if got := h.appends.appends.Load(); got != 0 {
				t.Fatalf("appended %d time(s) past a fence that refused", got)
			}
			got := refusals(h.metrics)
			if len(got) != 1 || got[string(tc.want)] != 1 {
				t.Fatalf("the refusal counter holds %v, want exactly {%s: 1} — the "+
					"reason label is what tells an operator which remedy applies",
					got, tc.want)
			}
			for _, s := range h.metrics.Read() {
				if s.Name == metrics.StatelogPublishConflicts {
					t.Fatalf("a fence refusal was counted as a conflict on %v — that "+
						"counter says an object is contended", s.Attrs)
				}
			}
		})
	}
}

// A REBUILD OUTRANKS THE ZERO FENCE'S OWN END CHECK: a log rebuilt under a
// node counts from 1 again, so the fence also finds the checkpoint past the
// rebuilt end, and refusing on the end before the publisher asks the identity
// reports the right word, `wrong_stream`, with the wrong cause, which an
// operator acts on differently.
func TestARebuildOutranksTheZeroFencesEndCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.applier.advance(statelog.Position{Stream: probeStream, Generation: 1, Seq: 10})
	zero := zeroReads{ends: statelog.LogEnds{First: 0, Last: 0}}.fence(h.applier.Committed)
	h.fence.zero = &zero
	h.fence.reads = h.applier.rebuilt

	_, err := h.write(probeSubject("fresh"), "op-1", "hello")
	requireWrongStream(t, err)
	if errors.Is(err, statelog.ErrAheadOfLog) {
		t.Fatalf("write = %v names the end rather than the rebuild that put it "+
			"there", err)
	}
	if got := h.appends.appends.Load(); got != 0 {
		t.Fatalf("appended %d time(s) onto a rebuilt log", got)
	}

	// AND WHERE THE IDENTITY FINDS NOTHING, THE FENCE'S OWN REFUSAL
	// STANDS: a concurrent reading may have cleared the shared verdict, and
	// the end check is what keeps the zero branch honest within the call.
	h2 := newHarness(t)
	h2.applier.advance(statelog.Position{Stream: probeStream, Generation: 1, Seq: 10})
	zero2 := zeroReads{ends: statelog.LogEnds{First: 0, Last: 0}}.fence(h2.applier.Committed)
	h2.fence.zero = &zero2
	_, err = h2.write(probeSubject("fresh"), "op-1", "hello")
	if !errors.Is(err, statelog.ErrAheadOfLog) {
		t.Fatalf("write = %v, want the fence's own %v", err, statelog.ErrAheadOfLog)
	}
}

// refusals is the publisher's refusal counter, by reason.
func refusals(rec *metrics.Recorder) map[string]uint64 {
	out := map[string]uint64{}
	for _, s := range rec.Read() {
		if s.Name == metrics.StatelogPublishRefusals && s.Total > 0 {
			out[s.Attrs["reason"]] += s.Total
		}
	}
	return out
}

// ONLY A NODE GATE GOES PAST A FLOOR OF A LATER GENERATION: a peer that re-anchored past this
// node and is gone leaves one for good, and the gate is what ends the wait on it. A floor of
// this node's own generation, one that can't be read and what the log itself lost refuse the
// gate as they do every write.
//
// A DAMAGED ROW is passed alike: the trim writes it anew only once a peer in a later generation is evicted.
//
// Mutations: let every write past it; refuse the gate over it; let the gate past any floor;
// ask it before the log; name no way out.
func TestOnlyANodeGateGoesPastAFloorAhead(t *testing.T) {
	t.Parallel()
	ahead := fmt.Errorf("%w: at 2, and this node is on 1", statelog.ErrFloorAhead)
	whole := statelog.LogEnds{First: 1, Last: 9}
	for name, tc := range map[string]struct {
		reads       zeroReads
		gate, write statelog.Reason
	}{
		"a floor ahead":      {reads: zeroReads{floorErr: ahead, ends: whole}, write: statelog.ReasonFloorUnknown},
		"and the trim's too": {zeroReads{floorErr: ahead, ends: statelog.LogEnds{First: 5, Last: 9}}, statelog.ReasonBelowFloor, statelog.ReasonBelowFloor},
		"its own generation's": {zeroReads{floor: 5, ends: whole}, statelog.ReasonBehind,
			statelog.ReasonBehind},
		"a damaged one": {reads: zeroReads{floorErr: fmt.Errorf("read it: %w", coord.ErrFloorUnreadable), ends: whole},
			write: statelog.ReasonFloorUnknown},
		"a damaged one, and the trim's too": {zeroReads{floorErr: fmt.Errorf("read it: %w", coord.ErrFloorUnreadable),
			ends: statelog.LogEnds{First: 5, Last: 9}}, statelog.ReasonBelowFloor, statelog.ReasonBelowFloor},
		"one that can't be read": {zeroReads{floorErr: errors.New("unreadable"), ends: whole}, statelog.ReasonFloorUnknown,
			statelog.ReasonFloorUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessFor(t, smallGatingDomain{})
			h.applier.auto = true
			fence := tc.reads.fence(standingAt(statelog.Position{Stream: probeStream, Generation: 1}))
			h.fence.zero = &fence
			_, err := h.gate("node-b", "op-gate", "x", evictionRecord)
			requireReason(t, "the gate", err, tc.gate)
			_, err = h.write(probeSubject("a"), "op-write", "x")
			requireReason(t, "the write", err, tc.write)
			if tc.write == statelog.ReasonFloorUnknown && errors.Is(tc.reads.floorErr, statelog.ErrFloorAhead) &&
				!strings.Contains(fmt.Sprint(err), "If none comes, ask `crewlet retention reanchor -stream "+probeStream+"` here before you evict any node") {
				t.Errorf("the write is refused %v, want it to send to the reanchor, which says what ends it", err)
			}
		})
	}
}

// requireReason holds what's err to an Unavailable naming want, or to nil where want is empty.
func requireReason(t *testing.T, what string, err error, want statelog.Reason) {
	t.Helper()
	var refusal *statelog.Unavailable
	if want == "" && err != nil || want != "" && (!errors.As(err, &refusal) || refusal.Reason != want) {
		t.Errorf("%s is answered %v, want %q", what, err, want)
	}
}
