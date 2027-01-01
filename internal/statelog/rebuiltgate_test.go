package statelog_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fencedProbe is the probe domain whose evictions are gates and are read off its log.
type fencedProbe struct {
	gatingDomain
	probeGates
}

func (fencedProbe) EvictionSubject(node string) statelog.Subject {
	return statelog.Subject{Kind: "eviction", ID: node}
}

func (fencedProbe) Evicts(payload []byte) (statelog.NodeGate, error) {
	var record struct {
		Body   string
		Stands *statelog.PeerStands
	}
	err := json.Unmarshal(payload, &record)
	return statelog.NodeGate{By: "ops", Evicts: record.Body == "evict", Stands: record.Stands}, err
}

// newOp is an operation id minted ago before now.
func newOp(ago time.Duration, name string) string {
	return statelog.NewOpID(time.Now().Add(-ago), name)
}

// leftBehind is node-a's publisher on a log built again under its rows, over a real broker,
// with the records another node already put there.
func leftBehind(t *testing.T, there ...gateLine) *harness {
	t.Helper()
	return leftBehindOn(t, newHarnessFor(t, fencedProbe{}), there...)
}

// leftBehindOn is [leftBehind] over a harness already built.
func leftBehindOn(t *testing.T, h *harness, there ...gateLine) *harness {
	t.Helper()
	h.gen.Store(7)
	h.applier.rebuilt()
	for i, l := range there {
		h.theirs(newOp(0, fmt.Sprint("theirs-", i)), l)
	}
	return h
}

// theirs puts l on the log as its writer's own append would, and answers its sequence.
func (h *harness) theirs(opID string, l gateLine) uint64 {
	h.t.Helper()
	subject, body := statelog.Subject{Kind: "eviction", ID: l.node}, "readmit"
	if l.evicts {
		body = "evict"
	}
	payload := evictionRecord(statelog.Stamp{Writer: l.writer, Gen: l.gen}, subject,
		statelog.ScopeSet{Paths: []string{subject.String()}}, opID, body)
	seq, _, err := h.log.Append(h.t.Context(), probePrefix+"."+subject.String(), opID, nil,
		testSigner(h.t, fencedProbe{}).Seal(payload))
	if err != nil {
		h.t.Fatalf("%s's gate on %s: %v", l.writer, l.node, err)
	}
	return seq
}

// evicts is this node's eviction of node under opID.
func (h *harness) evicts(node, opID string) (statelog.Result, error) {
	h.t.Helper()
	return h.gate(node, opID, "evict", evictionRecord)
}

// beforeAppend runs land as this node's next append leaves for the broker.
func (h *harness) beforeAppend(land func()) {
	h.appends.mu.Lock()
	defer h.appends.mu.Unlock()
	h.appends.before = land
}

// stands requires the gate on the log at want, applied here only once it is re-anchored.
func stands(t *testing.T, what string, res statelog.Result, err error, want uint64) {
	t.Helper()
	if err != nil || res.Outcome != statelog.OutcomePending || !res.AfterReanchor || res.Position.Seq != want {
		t.Fatalf("%s = %+v, %v, want it pending a reanchor at %d", what, res, err, want)
	}
}

// refused requires a refusal for reason whose words hold every one of says, and how many
// records the log ends with.
func (h *harness) refused(what string, err error, reason statelog.Reason, last uint64, says ...string) *statelog.Unavailable {
	h.t.Helper()
	var refusal *statelog.Unavailable
	if !errors.As(err, &refusal) || refusal.Reason != reason {
		h.t.Fatalf("%s = %v, want it refused as %s", what, err, reason)
	}
	for _, want := range says {
		if !strings.Contains(refusal.Detail, want) {
			h.t.Errorf("%s says %q, want %q", what, refusal.Detail, want)
		}
	}
	if _, end, err := h.log.Bounds(h.t.Context()); err != nil || end != last {
		h.t.Errorf("after %s the log ends at %d (%v), want %d", what, end, err, last)
	}
	return refusal
}

// A NODE LEFT BEHIND ON A LOG BUILT AGAIN EVICTS A PEER, against what that log holds.
//
// Its rows can be anchored on the same subject by a sequence of the deleted stream, and are
// at a generation of it. The record is arbitrated on the live subject and carries generation
// 0, which no later reanchor of that log abandons.
//
// Mutations: stamp the rows' generation; expect the rows' anchor; expect nothing at all;
// answer `applied`.
func TestANodeLeftBehindEvictsAPeerOnALogBuiltAgain(t *testing.T) {
	t.Parallel()
	for name, there := range map[string][]gateLine{
		"nothing on its subject": nil,
		"taken back once before": {evictsNode("node-c", "node-x"), readmitsNode("node-c", "node-x")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := leftBehind(t, there...)
			h.anchorAt(statelog.Subject{Kind: "eviction", ID: "node-x"}, 40)
			want := uint64(len(there)) + 1
			res, err := h.evicts("node-x", newOp(0, "evict-x"))
			stands(t, "the eviction", res, err, want)
			_, payload, _, _, err := h.deps.Records.At(t.Context(), want)
			if err != nil {
				t.Fatalf("read the record back: %v", err)
			}
			env, err := fencedProbe{}.Envelope(payload)
			if err != nil || env.Gen != 0 || env.Writer != "node-a" {
				t.Errorf("the record is stamped %d by %s (%v), want 0 by node-a", env.Gen, env.Writer, err)
			}
		})
	}
}

// AN ORDINARY WRITE IS STILL REFUSED THERE, with nothing appended.
//
// Mutation: let every write through the gate's path.
func TestALogBuiltAgainTakesNothingButGates(t *testing.T) {
	t.Parallel()
	h := leftBehind(t)
	_, err := h.write(probeSubject("a"), newOp(0, "write"), "decided from these rows")
	h.refused("an ordinary write", err, statelog.ReasonWrongStream, 0)
}

// A NODE THAT DOESN'T STAND ON THE LIVE LOG WRITES NO GATE THERE: every node on it would
// drop the record. The refusal says who evicted it, or that nobody can tell any more, and
// where to go; a gate its writer had no right to write puts nobody out.
//
// Mutations: ask this node's rows alone; take the last record's word; take a log that lost
// its beginning for one that says nothing.
func TestANodeEvictedOnTheLiveLogWritesNoGateThere(t *testing.T) {
	t.Parallel()
	const elsewhere = "on a node that isn't evicted there"
	out := leftBehind(t, evictsNode("node-c", "node-a"))
	_, err := out.evicts("node-x", newOp(0, "evict-x"))
	refusal := out.refused("a gate from a node evicted there", err, statelog.ReasonEvicted, 1,
		"node-c evicted this node", "sequence 1", elsewhere)
	if refusal.Landed() || !errors.Is(refusal, statelog.ErrStreamRecreated) {
		t.Errorf("the refusal %+v reads as one of a record that landed, or of these rows", refusal)
	}

	void := leftBehind(t, evictsNode("node-b", "node-c"), evictsNode("node-c", "node-a"))
	res, err := void.evicts("node-x", newOp(0, "evict-x"))
	stands(t, "a gate from a node only an evicted one evicted", res, err, 3)

	trimmed := leftBehind(t, evictsNode("node-b", "node-c"), evictsNode("node-b", "node-d"))
	if err := trimmed.log.Purge(t.Context(), 2); err != nil {
		t.Fatalf("trim the log: %v", err)
	}
	_, err = trimmed.evicts("node-x", newOp(0, "evict-x"))
	trimmed.refused("a gate on a log that lost its beginning", err, statelog.ReasonWrongStream, 2,
		"no longer holds its first records", "at that log's newest generation", "`-force`")

	rows := leftBehind(t)
	rows.fence.mu.Lock()
	rows.fence.evicted = true
	rows.fence.mu.Unlock()
	_, err = rows.evicts("node-x", newOp(0, "evict-x"))
	rows.refused("a gate from a node its own rows evict", err, statelog.ReasonEvicted, 0)
}

// TWO NODES LEFT BEHIND EVICT EACH OTHER AT ONE MOMENT, and one of them stands: the first
// on the log. The other's record lands and applies nowhere, which its own answer says.
//
// Mutation: answer an acknowledged append without reading the log again.
func TestOfTwoNodesEvictingEachOtherTheFirstOnTheLogStands(t *testing.T) {
	t.Parallel()
	first := leftBehind(t)
	op := newOp(0, "evict-b")
	res, err := first.evicts("node-b", op)
	stands(t, "the first eviction", res, err, 1)
	first.theirs(newOp(0, "evict-a"), gateLine{writer: "node-b", node: "node-a", evicts: true})
	_, err = first.evicts("node-b", op)
	first.refused("the first one, asked again once node-b wrote", err, statelog.ReasonSuperseded, 2,
		"node-b has gone on since", "Stop it, then evict it again")
	res, err = first.evicts("node-c", newOp(0, "evict-c"))
	stands(t, "and its next", res, err, 3)

	second := leftBehind(t)
	second.beforeAppend(func() {
		second.theirs(newOp(0, "evict-a"), gateLine{writer: "node-b", node: "node-a", evicts: true})
	})
	_, err = second.evicts("node-b", newOp(0, "evict-b"))
	refusal := second.refused("the second eviction", err, statelog.ReasonEvicted, 2, "applies nowhere")
	if !refusal.Landed() || refusal.Position.Seq != 2 || refusal.CopyWriter != "" {
		t.Errorf("the refusal is %+v, want this node's own record at 2, dropped", refusal)
	}
}

// TWO NODES THAT ASK WHAT THEY HAD READ EVICT EACH OTHER, on the log they both stand on: the first one there decides, as
// between two left behind, though neither node's rows have read it.
//
// Mutation: judge the gate of a node that asks by its rows.
func TestOfTwoNodesThatAskTheFirstEvictionOnTheLogStands(t *testing.T) {
	t.Parallel()
	first := newHarnessFor(t, fencedProbe{})
	first.applier.asks()
	if res, err := first.evicts("node-b", newOp(0, "evict-b")); err != nil || res.Position.Seq != 1 {
		t.Fatalf("the first eviction = %+v (%v), want it on the log", res, err)
	}

	second := newHarnessFor(t, fencedProbe{})
	second.applier.asks()
	second.applier.auto = false // its rows never come to either record
	second.beforeAppend(func() {
		second.theirs(newOp(0, "evict-a"), gateLine{writer: "node-b", node: "node-a", evicts: true})
	})
	_, err := second.evicts("node-b", newOp(0, "evict-b"))
	second.refused("the second eviction", err, statelog.ReasonEvicted, 2, "applies nowhere")
}

// THE SAME REQUEST AGAIN IS THE SAME EVICTION, and never undoes what was decided after it.
//
// The broker answers a repeat inside its duplicate window with the first record, whatever
// stands since; past the window it would store the request afresh, so the log is asked for
// the operation, and no clock: the operation's own can be anywhere.
//
// Mutations: answer a repeat with the first record whatever followed it; ask a clock.
func TestAGateSentAgainOnALogBuiltAgain(t *testing.T) {
	t.Parallel()
	h := leftBehind(t)
	op := newOp(0, "evict-x")
	res, err := h.evicts("node-x", op)
	stands(t, "the eviction", res, err, 1)
	res, err = h.evicts("node-x", op)
	stands(t, "the eviction, asked again", res, err, 1)
	if !res.Collapsed {
		t.Error("a repeat doesn't say its own record was never stored")
	}
	h.theirs(newOp(0, "back"), readmitsNode("node-c", "node-x"))
	_, err = h.evicts("node-x", op)
	h.refused("an eviction repeated after a readmission", err, statelog.ReasonSuperseded, 2,
		"a readmission from node-c", "sequence 2", "fresh operation id")

	// A FRESH ONE is written whatever the clocks say of the two.
	res, err = h.evicts("node-x", newOp(time.Hour, "evict-x-anew"))
	stands(t, "a fresh eviction after a readmission", res, err, 3)
}

// ONE REQUEST IS ONE EVICTION ON EITHER BROKER, though the two check in different orders
// (package doc, "Retry is three layers"): a lone one the expectation first, so a copy that
// landed meanwhile refuses this one, and a cluster the message id, so it answers with it.
//
// Mutation: read the log again only where the expectation was refused, or only where it wasn't.
func TestARepeatOnALogBuiltAgainIsOneEvictionOnEitherBroker(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		open    func(t *testing.T) *harness
		idFirst bool
	}{
		"one member": {open: func(t *testing.T) *harness { return newHarnessFor(t, fencedProbe{}) }},
		"three members": {idFirst: true, open: func(t *testing.T) *harness {
			c := jetstreamtest.StartCluster(t, 3, js.Config{StoreMaxBytes: brokertest.StoreMaxBytes})
			return harnessOver(t, fencedProbe{}, c.Client(t, 0), nil)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := leftBehindOn(t, tc.open(t))
			op := newOp(0, "evict-x")
			first := gateLine{writer: "node-a", node: "node-x", evicts: true}
			h.beforeAppend(func() { h.theirs(op, first) })
			res, err := h.evicts("node-x", op)
			stands(t, "an eviction whose first copy landed meanwhile", res, err, 1)
			if !res.Collapsed {
				t.Error("it doesn't say its own record was never stored")
			}

			// WHICH CHECK CAME FIRST, on the broker itself.
			stale := uint64(0)
			seq, duplicate, err := h.log.Append(t.Context(),
				probePrefix+"."+statelog.Subject{Kind: "eviction", ID: "node-x"}.String(), op, &stale, []byte("again"))
			if idFirst := err == nil && duplicate && seq == 1; idFirst != tc.idFirst {
				t.Errorf("a repeat expecting an empty subject = %d, %v, %v; want the message id checked first: %v",
					seq, duplicate, err, tc.idFirst)
			}

			h.theirs(newOp(0, "back"), readmitsNode("node-c", "node-x"))
			_, err = h.evicts("node-x", op)
			h.refused("the eviction repeated after a readmission", err, statelog.ReasonSuperseded, 2, "node-c")
		})
	}
}

// A LOST RACE NAMES THE GATE THAT WON, and an unanswered append is read off the log.
//
// Mutations: retry a refused expectation; read no answer as nothing stored.
func TestAGateThatLostItsRaceOrItsAnswer(t *testing.T) {
	t.Parallel()
	h := leftBehind(t)
	h.beforeAppend(func() { h.theirs(newOp(0, "theirs"), evictsNode("node-c", "node-x")) })
	_, err := h.evicts("node-x", newOp(0, "evict-x"))
	h.refused("an eviction another node's came before", err, statelog.ReasonSuperseded, 1,
		"an eviction from node-c", "sequence 1")

	for name, landed := range map[string]bool{"stored": true, "not stored": false} {
		lost := leftBehind(t)
		lost.appends.fail(errors.New("no response from stream"), !landed)
		op := newOp(0, "evict-x")
		res, err := lost.evicts("node-x", op)
		if landed {
			stands(t, "an unanswered eviction the log holds", res, err, 1)
			continue
		}
		if err != nil || res.Outcome != statelog.OutcomeUnknown || res.OpID != op {
			t.Fatalf("an unanswered eviction %s = %+v, %v, want it unknown", name, res, err)
		}
		res, err = lost.evicts("node-x", op)
		stands(t, "and asked again", res, err, 1)
	}
}

// ANOTHER NODE'S COPY OF THE REQUEST answers for it only while that node stands: one written
// in a generation goes with it, once its writer is evicted.
//
// Mutation: take any record under the operation's id for the answer.
func TestAnotherNodesCopyOfAGateOnALogBuiltAgain(t *testing.T) {
	t.Parallel()
	h := leftBehind(t)
	op := newOp(0, "evict-x")
	h.theirs(op, evictsNode("node-c", "node-x"))
	res, err := h.evicts("node-x", op)
	stands(t, "a copy whose writer stands", res, err, 1)
	h.theirs(newOp(0, "evict-c"), evictsNode("node-d", "node-c"))
	_, err = h.evicts("node-x", op)
	refusal := h.refused("a copy whose writer is evicted", err, statelog.ReasonEvicted, 2, "node-c")
	if refusal.CopyWriter != "node-c" || refusal.RetryAfter == 0 || !refusal.Landed() {
		t.Errorf("the refusal is %+v, want node-c's copy and when to come back", refusal)
	}
}

// THE SAME EVICTION ASKED AGAIN ANSWERS WHAT IT DID beside a row that can't be read, which shows nothing against it, whether or not the
// record names where the node stood. A register that doesn't answer is still an error where there is a place to hold the row to.
//
// Mutations: fail the repeat over that row; read the row though the record names no place; pass over a register that doesn't
// answer; hold what a damaged node last read to the very place named.
func TestAnEvictionIsAnsweredAgainBesideARowThatCantBeRead(t *testing.T) {
	t.Parallel()
	h := leftBehind(t)
	at := statelog.PeerStands{Generation: 7, Seq: 9, StoredAt: reanchorCreated.Add(9 * time.Second)}
	reads := func(err error) {
		h.peers = func(context.Context, string) (statelog.PeerStands, error) { return at, err }
	}
	unread, silent := fmt.Errorf("the row: %w", coord.ErrPositionsUnreadable), errors.New("the register doesn't answer")

	named := newOp(0, "evict-b")
	reads(nil)
	res, err := h.evicts("node-b", named)
	stands(t, "the eviction of a node whose row reads", res, err, 1)
	reads(unread)
	res, err = h.evicts("node-b", named)
	stands(t, "the same one, its row gone bad", res, err, 1)
	at = statelog.PeerStands{Generation: 7, Seq: 8, StoredAt: reanchorCreated.Add(8 * time.Second), LastRead: true}
	reads(nil)
	res, err = h.evicts("node-b", named)
	stands(t, "the same one, its node damaged since, which had read no further", res, err, 1)
	reads(silent)
	if _, err = h.evicts("node-b", named); !errors.Is(err, silent) {
		t.Errorf("beside a register that doesn't answer the same one = %v, want that it says so", err)
	}

	unnamed := newOp(0, "evict-c")
	reads(unread)
	res, err = h.evicts("node-c", unnamed)
	stands(t, "the eviction of a node whose row can't be read", res, err, 2)
	reads(silent)
	res, err = h.evicts("node-c", unnamed)
	stands(t, "the same one, which has no place to hold a row to", res, err, 2)

	// Its damage hides that it read on, and the log doesn't.
	h.theirs(newOp(0, "evict-d"), evictsNode("node-b", "node-d"))
	reads(nil)
	_, err = h.evicts("node-b", named)
	if refusal, refused := errors.AsType[*statelog.Unavailable](err); !refused || refusal.Reason != statelog.ReasonSuperseded {
		t.Errorf("once the damaged node wrote after it, the same one = %v, want %s", err, statelog.ReasonSuperseded)
	}
}
