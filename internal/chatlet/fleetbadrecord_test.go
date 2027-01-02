package chatlet_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// badKinds is each kind of record nobody gets past by waiting.
var badKinds = []statelog.BadKind{statelog.BadForged, statelog.BadUnreadable, statelog.BadUnknownKey, statelog.BadMissing,
	statelog.BadRowMissing}

// bad puts a record of kind on the log, on subject where that isn't empty.
func (w *fleetWorld) bad(kind statelog.BadKind, subject string) uint64 {
	w.t.Helper()
	w.letStand = true
	sealed := func(id, material string, body []byte) []byte {
		signer, err := recordseal.NewSigner(chatlet.Domain{}.Name(), recordseal.OneKey(id, material))
		w.must(err)
		return signer.Seal(body)
	}
	post := applyPostRecord("00000000-0000-7000-8000-00000000dead", "00000000-0000-7000-8000-00000000beef", "hello", "")
	post.OpID, post.Gen, post.Writer = w.op(), 0, "b"
	body, err := chatlet.Encode(post)
	w.must(err)
	on, frame := "bad", w.signer.Seal(body)
	switch kind {
	case statelog.BadForged:
		frame = sealed("k1", "other-material", body)
	case statelog.BadUnreadable:
		frame = w.signer.Seal([]byte("not a record"))
	case statelog.BadMissing:
		on, frame = "", nil
	case statelog.BadUnknownKey:
		gate, err := statelog.OpenRecord(w.verifier, w.gateOf("nobody", false))
		w.must(err)
		frame = sealed("k9", "made-up", gate)
	}
	if subject != "" {
		on = subject
	}
	w.log.recs = append(w.log.recs, fleetRecord{on, w.op(), frame, w.log.instant()})
	w.say("  A BAD RECORD (%s) at %d on %q", kind, len(w.log.recs), on)
	return uint64(len(w.log.recs))
}

// gateOf is the frame of an eviction, or a readmission, of node by one that reads the log as it is.
func (w *fleetWorld) gateOf(node string, readmit bool) []byte {
	from := w.join("peer")
	from.sync()
	_, err := from.gates(node, readmit, w.op())
	w.must(err)
	last := len(w.log.recs) - 1
	frame := w.log.recs[last].frame
	w.log.recs = w.log.recs[:last]
	w.nodes = w.nodes[:len(w.nodes)-1]
	delete(w.register, "peer")
	return frame
}

// atBadRecord is a world with one good record and then one of kind. b and c have applied the good one and are down; a meets both in
// one batch, which is rolled back whole where the second doesn't apply.
func atBadRecord(t *testing.T, kind statelog.BadKind, subject string) (w *fleetWorld, a *fleetNode, at statelog.Position) {
	t.Helper()
	w = newFleetWorld(t, "a", "b", "c")
	a = w.nodes[0]
	a.opensRoom(1)
	w.nodes[1].sync()
	w.nodes[2].sync()
	at = statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(kind, subject)}
	return w, a, at
}

// evictsPast is a's eviction of c, which ends on the log, pending, and says what a stands at.
func evictsPast(t *testing.T, w *fleetWorld, a *fleetNode, kind statelog.BadKind, at statelog.Position, op string, past ...statelog.Position) {
	t.Helper()
	res, err := a.gates("c", false, op, past...)
	if err != nil || res.Outcome != statelog.OutcomePending {
		t.Fatalf("a's eviction of c at a bad record (%s) ended as %q, %v, want it pending on the log\n%s", kind, res.Outcome, err,
			strings.Join(w.said, "\n"))
	}
	if res.StandsAt == nil || res.StandsAt.Kind != kind || res.StandsAt.At.Seq != at.Seq {
		t.Errorf("the answer says a stands at %+v, want the record at %d (%s)", res.StandsAt, at.Seq, kind)
	}
	if out, err := a.evictedOn(t.Context(), "c"); err != nil || !out["c"] {
		t.Errorf("by the log c is evicted: %v, %v, want it evicted", out["c"], err)
	}
}

// named is the records err asks somebody to name, none for any other answer.
func named(err error) []uint64 {
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonNameRecord {
		return nil
	}
	out := make([]uint64, len(refused.Name))
	for i, at := range refused.Name {
		out[i] = at.Seq
	}
	return out
}

// A NODE THAT STANDS AT A RECORD NOBODY TAKES STILL EVICTS THE PEER THAT IS GONE, whatever the log says of that one above the
// record, which the node never reads. Mutations: leave one kind out of what it stands at; decide by the rows.
func TestANodeAtABadRecordEvictsByTheLog(t *testing.T) {
	for _, kind := range badKinds {
		for _, above := range []string{"nothing", "a readmission of c"} {
			t.Run(fmt.Sprintf("%s/%s", kind, above), func(t *testing.T) {
				w, a, at := atBadRecord(t, kind, "")
				if above != "nothing" {
					// Written by a node that had read only what lies below.
					w.log.recs = w.log.recs[:at.Seq-1]
					frame := w.gateOf("c", true)
					w.bad(kind, "")
					w.log.recs = append(w.log.recs, fleetRecord{gateSubject("c"), w.op(), frame, w.log.instant()})
				}
				a.sync()
				op, past := w.op(), []statelog.Position(nil)
				if kind == statelog.BadRowMissing {
					// NOTHING ON THE NODE TELLS A ROW NOBODY HAD FROM ONE ITS DATABASE LOST, so the eviction asks.
					if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) {
						t.Fatalf("a's eviction at a record whose row is missing said %v, want it to ask for %d", err, at.Seq)
					}
					past = append(past, at)
				}
				evictsPast(t, w, a, kind, at, op, past...)
			})
		}
	}
}

// AN EVICTED NODE'S DATABASE IS TAKEN BY NOBODY, so one that had read past the bad record isn't evicted before somebody names
// that record. Nor is one with no row in the register, of which nothing says how far. Mutations: don't look at how far it had read;
// take no row for a node that hadn't read up to there.
func TestAPeerPastTheBadRecordIsEvictedOnlyOnceSomebodyNamesIt(t *testing.T) {
	for _, kind := range []statelog.BadKind{statelog.BadForged, statelog.BadUnreadable, statelog.BadUnknownKey} {
		for _, known := range []bool{true, false} {
			w, a, at := atBadRecord(t, kind, "")
			a.sync()
			row := w.register["c"]
			row.seq = at.Seq
			if w.register["c"] = row; !known {
				delete(w.register, "c")
			}
			op, before := w.op(), len(w.log.recs)
			if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) || len(w.log.recs) != before {
				t.Errorf("%s: a's eviction of c, which had read past the record (the register knows it: %v), said %v and wrote %d records, "+
					"want it to ask for %d", kind, known, err, len(w.log.recs)-before, at.Seq)
				continue
			}
			evictsPast(t, w, a, kind, at, op, at)
		}
	}
}

// A GATE NOBODY CAN READ MAY HAVE TAKEN ITS NODE BACK, so somebody names it, and the eviction lands only right after what was
// read. Mutations: step over it unasked; write without the condition.
func TestAGateNobodyReadsIsNamedBeforeAnEvictionGoesPastIt(t *testing.T) {
	for _, kind := range []statelog.BadKind{statelog.BadForged, statelog.BadUnreadable, statelog.BadUnknownKey} {
		for _, between := range []uint64{0, 1} {
			t.Run(fmt.Sprintf("%s/%d in between", kind, between), func(t *testing.T) {
				w := newFleetWorld(t, "a", "b", "c")
				a := w.nodes[0]
				a.opensRoom(1)
				again := w.gateOf("c", true)
				at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(kind, gateSubject("c"))}
				a.runner.ObserveEnd(a.runner.Stance(), at.Seq)
				a.follow(t.Context())
				op := w.op()
				if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) {
					t.Fatalf("a's eviction over a gate it can't read said %v, want it to ask for %d", err, at.Seq)
				}
				other := statelog.Position{Stream: at.Stream, Seq: at.Seq + 7}
				if _, err := a.gates("c", false, op, other); !slices.Equal(named(err), []uint64{at.Seq}) {
					t.Errorf("a's eviction that names another record said %v, want it to ask for %d still", err, at.Seq)
				}
				if between > 0 {
					w.log.before = func() {
						w.log.mu.Lock()
						defer w.log.mu.Unlock()
						w.log.recs = append(w.log.recs, fleetRecord{gateSubject("c"), "a-gate-between", again, w.log.instant()})
					}
				}
				want := uint64(len(w.log.recs)) + between + 1
				res, err := a.gates("c", false, op, at)
				if err != nil || res.Position.Seq != want {
					t.Errorf("with %d gates of c between what a read and what it wrote it answers %+v, %v, want the last one read and "+
						"its own at %d", between, res, err, want)
				}
				if res.StandsAt == nil || res.StandsAt.Kind != kind {
					t.Errorf("the answer says a stands at %+v, want the record at %d (%s)", res.StandsAt, at.Seq, kind)
				}
			})
		}
	}
}

// EVERY NODE APPLIES SUCH A GATE WHERE IT STANDS: one that could read the bad record at once, and one that reads it once its key
// is back, end with the same rows. Mutation: apply the gate as it is written.
func TestAGateWrittenAtABadRecordLeavesEveryNodeTheSameRows(t *testing.T) {
	w, a, at := atBadRecord(t, statelog.BadUnknownKey, "")
	a.sync()
	evictsPast(t, w, a, statelog.BadUnknownKey, at, w.op())
	if out := a.rows(); out["c"] {
		t.Errorf("a's own rows say c is evicted before a got past the record at %d", at.Seq)
	}
	var err error
	if w.verifier, err = recordseal.NewVerifier(chatlet.Domain{}.Name(), recordseal.Keyring{ActiveID: "k1",
		Keys: []recordseal.Key{{ID: "k1", Material: "test-material"}, {ID: "k9", Material: "made-up"}}}); err != nil {
		t.Fatal(err)
	}
	all := w.join("all")
	all.sync()
	a.build()
	a.sync()
	if at, want := a.runner.Committed().Seq, uint64(len(w.log.recs)); at != want {
		t.Fatalf("with its key back a stands at %d, want the log's end at %d\n%s", at, want, strings.Join(w.said, "\n"))
	}
	if got, want := a.rows(), all.rows(); !maps.Equal(got, want) || !want["c"] || !want["nobody"] {
		t.Errorf("a's rows say who is evicted as %v, and those of a node that read all at once as %v, want the same, c and nobody in it", got, want)
	}
}

// A NODE THAT STANDS THERE IS NEVER TOLD THAT IT GOES ON BY ITSELF, nor of a command that there isn't. Mutations: the old sentence;
// leave the record out of what the reanchor reads.
func TestAReanchorAtABadRecordSaysThatTheNodeStandsThere(t *testing.T) {
	for _, kind := range []statelog.BadKind{statelog.BadMissing, statelog.BadRowMissing} {
		for _, force := range []bool{false, true} {
			_, a, at := atBadRecord(t, kind, "")
			a.sync()
			_, err := a.reanchorsAs(force, false, true)
			if err == nil {
				t.Fatalf("a reanchor at a bad record (%s) went through", kind)
			}
			said := err.Error()
			for _, want := range []string{fmt.Sprintf("%s@0:%d", at.Stream, at.Seq), statelog.KeepAtBadRecord} {
				if !strings.Contains(said, want) {
					t.Errorf("%s, force %v: the refusal reads %q, want %q in it", kind, force, said, want)
				}
			}
			for _, never := range []string{"the applier follows it", "still holds every record", "-void"} {
				if strings.Contains(said, never) {
					t.Errorf("%s, force %v: the refusal reads %q, and %q isn't so there", kind, force, said, never)
				}
			}
		}
	}
}

// WHAT FAILS FOR ANOTHER REASON PASSES OR IS REPAIRED, so only a row that is missing makes such a record. A DATABASE THAT LOST THE
// ROW READS THE SAME, which is why the eviction asks. Mutation: call every failure one.
func TestOnlyAMissingRowMakesARecordNobodyTakes(t *testing.T) {
	_, a, at := atBadRecord(t, statelog.BadRowMissing, "")
	a.sync()
	bad, stands := a.runner.StandsAt()
	if !stands || bad.Kind != statelog.BadRowMissing || bad.At.Seq != at.Seq || bad.Row.ID != "00000000-0000-7000-8000-00000000dead" {
		t.Errorf("at a post into a room nobody has the node stands at %+v, %v", bad, stands)
	}
	if halt, on := a.runner.Retrying(time.Now().Add(time.Hour)); !on || halt.Cause != statelog.StopRowMissing {
		t.Errorf("once it failed for long its alarm is %+v, %v, want the cause %s", halt, on, statelog.StopRowMissing)
	}

	w := newFleetWorld(t, "a")
	a = w.nodes[0]
	a.opensRoom(1)
	a.sync()
	w.letStand, a.fails = true, errors.New("disk I/O error")
	a.opensRoom(2)
	a.sync()
	if bad, stands := a.runner.StandsAt(); stands {
		t.Errorf("at a record that fails on the disk the node stands at %+v, want none", bad)
	}
	if halt, on := a.runner.Retrying(time.Now().Add(time.Hour)); !on || halt.Cause != statelog.StopRetrying {
		t.Errorf("once that failed for long its alarm is %+v, %v, want the cause %s", halt, on, statelog.StopRetrying)
	}
}

// A RECORD THE LOG LOST THAT ANOTHER NODE HAS APPLIED COMES WITH ITS SNAPSHOT, so a node that waits for that stands at no bad record
// and is evicted from as before. Mutation: leave out who applied it.
func TestAHoleAPeerBringsIsNoBadRecord(t *testing.T) {
	w, a, at := atBadRecord(t, statelog.BadMissing, "")
	a.sync()
	if bad, stands := a.runner.StandsAt(); !stands || bad.Kind != statelog.BadMissing || bad.At.Seq != at.Seq {
		t.Errorf("at a record nobody applied a stands at %+v, %v, want the one at %d", bad, stands, at.Seq)
	}
	row := w.register["b"]
	row.seq = at.Seq
	w.register["b"] = row
	a.sync()
	if bad, stands := a.runner.StandsAt(); stands {
		t.Errorf("at a record that b applied a stands at %+v, want none: b's snapshot brings it", bad)
	}
}

// THE RECORD KEEPS WHAT ITS WRITER DIDN'T READ, for whoever reads the log later: where it stood and what somebody named. One decided by
// the rows says nothing. Mutation: leave it out of the record.
func TestAGateSaysWhatItWasDecidedWithout(t *testing.T) {
	past := func(w *fleetWorld) *statelog.GatePast {
		t.Helper()
		body, err := statelog.OpenRecord(w.verifier, w.log.recs[len(w.log.recs)-1].frame)
		w.must(err)
		var rec struct {
			Mutation struct {
				Past *statelog.GatePast `json:"past"`
			} `json:"mutation"`
		}
		w.must(json.Unmarshal(body, &rec))
		return rec.Mutation.Past
	}
	w, a, at := atBadRecord(t, statelog.BadRowMissing, "")
	a.sync()
	evictsPast(t, w, a, statelog.BadRowMissing, at, w.op(), at)
	if got := past(w); got == nil || got.At != at.Seq || got.Kind != statelog.BadRowMissing || !slices.Equal(got.Named, []uint64{at.Seq}) {
		t.Errorf("the record says it was decided without %+v, want the one at %d, named", got, at.Seq)
	}
	w = newFleetWorld(t, "a", "b")
	a = w.nodes[0]
	a.opensRoom(1)
	if _, err := a.gates("b", false, w.op()); err != nil {
		t.Fatal(err)
	}
	if got := past(w); got != nil {
		t.Errorf("an eviction decided by the rows says it was decided without %+v", got)
	}
}
