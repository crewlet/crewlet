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
	if out, err := a.uncounted(t.Context(), "c"); err != nil || !out {
		t.Errorf("the trim leaves c out: %v, %v, want it to, though a's rows never come to its eviction", out, err)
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
				if kind == statelog.BadRowMissing || kind == statelog.BadMissing {
					// NOTHING ON THE NODE TELLS whether c holds the row, or what the log lost: c's own row may be beats behind.
					if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) {
						t.Fatalf("a's eviction at a record (%s) that c may be past said %v, want it to ask for %d", kind, err, at.Seq)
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

// A ROW THAT CAN'T BE READ SAYS ONLY WHAT IT SAID LAST, and so does one of a node that can't say where its own rows are: either may be past
// the record by now. Mutations: take the last word of the one; take that of the other.
func TestAPeerWhoseRowSaysOnlyItsLastWordIsEvictedOnlyOnceSomebodyNamesTheRecord(t *testing.T) {
	for _, unread := range []bool{true, false} {
		w, a, at := atBadRecord(t, statelog.BadForged, "")
		a.sync()
		if row := w.register["c"]; unread {
			w.lastSaid = map[string]time.Time{"c": w.log.instant()}
		} else {
			row.unplaced = true
			w.register["c"] = row
		}
		op := w.op()
		if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) {
			t.Fatalf("a's eviction of c, of which only the last word is known (its row can't be read: %v), said %v, want it to ask for %d",
				unread, err, at.Seq)
		}
		evictsPast(t, w, a, statelog.BadForged, at, op, at)
	}
}

// ONE NAME ANSWERS EVERY QUESTION ABOUT ITS RECORD, so the refusal asks them all: here the record is a gate nobody reads, and the node
// that goes is past it. Mutation: ask only what the gate said.
func TestARecordWithTwoQuestionsAsksBoth(t *testing.T) {
	w, a, at := atBadRecord(t, statelog.BadUnknownKey, gateSubject("c"))
	a.sync()
	row := w.register["c"]
	row.seq = at.Seq
	w.register["c"] = row
	op := w.op()
	_, err := a.gates("c", false, op)
	if want := "c had read up to 2, past that record"; !slices.Equal(named(err), []uint64{at.Seq}) || !strings.Contains(err.Error(), want) {
		t.Errorf("over an unread gate of c a's eviction of c said %v, want it to ask for %d and say %q", err, at.Seq, want)
	}
	evictsPast(t, w, a, statelog.BadUnknownKey, at, op, at)
}

// WHOEVER SENDS BACK WHAT THE LAST ANSWER LISTS GETS THERE: each answer lists what was named before too. Mutation: list only what is new.
func TestNamingWhatEachAnswerListsEnds(t *testing.T) {
	w, a, at := atBadRecord(t, statelog.BadForged, gateSubject("c"))
	for range 2 * unreadAtOnce {
		w.bad(statelog.BadForged, gateSubject("c"))
	}
	a.sync()
	op, past := w.op(), []statelog.Position(nil)
	for range 3 {
		_, err := a.gates("c", false, op, past...)
		var refused *statelog.Unavailable
		if !errors.As(err, &refused) {
			break
		}
		past = refused.Name
	}
	evictsPast(t, w, a, statelog.BadForged, at, op, past...)
}

// unreadAtOnce is how many records of who is evicted one refusal names.
const unreadAtOnce = 20

// A GESTURE SENT AGAIN FOR THE SAME OPERATION WRITES NOTHING, however long after: the log holds its gate, which this node never reads, and
// the broker knows the operation for its duplicate window alone. ONCE ANOTHER GATE DECIDED SINCE it isn't done any more, and says so.
// Mutations: write over its own gate; take any gate of its own for the answer.
func TestTheSameEvictionAtABadRecordIsWrittenOnce(t *testing.T) {
	for i, kind := range slices.Concat(badKinds, badKinds) {
		since := "an eviction"
		if i < len(badKinds) {
			since = "a readmission"
		}
		w, a, at := atBadRecord(t, kind, "")
		a.sync()
		op := w.op()
		evictsPast(t, w, a, kind, at, op, at)
		landed := uint64(len(w.log.recs))
		for range 3 {
			w.log.forget()
			res, err := a.gates("c", false, op, at)
			if err != nil || res.Outcome != statelog.OutcomePending || res.Position.Seq != landed || !res.Collapsed || res.StandsAt == nil ||
				uint64(len(w.log.recs)) != landed {
				t.Fatalf("%s: sent again after the duplicate window it ends as %+v, %v, with %d records on the log, want the one at %d and no other",
					kind, res, err, len(w.log.recs), landed)
			}
		}
		if since == "an eviction" {
			evictsPast(t, w, a, kind, at, w.op(), at)
		} else {
			w.log.recs = append(w.log.recs, fleetRecord{gateSubject("c"), w.op(), readmits(w, landed), w.log.instant()})
		}
		w.log.forget()
		var refused *statelog.Unavailable
		if _, err := a.gates("c", false, op, at); !errors.As(err, &refused) || refused.Reason != statelog.ReasonSuperseded ||
			uint64(len(w.log.recs)) != landed+1 {
			t.Errorf("%s: sent again after %s of c it said %v with %d records on the log, want superseded, and %d", kind, since, err,
				len(w.log.recs), landed+1)
		}
	}
}

// readmits is the frame of a readmission of c by a node that hasn't read past the log's first record.
func readmits(w *fleetWorld, end uint64) []byte {
	above := slices.Clone(w.log.recs[1:end])
	w.log.recs = w.log.recs[:1]
	frame := w.gateOf("c", true)
	w.log.recs = append(w.log.recs, above...)
	return frame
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
				if _, err := a.gates("c", false, op, other); !slices.Contains(named(err), at.Seq) {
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
	for _, node := range []string{"c", "nobody"} {
		if got := standsBy(t, a, node); !strings.HasPrefix(got, "out") || !strings.HasSuffix(got, "out") {
			t.Errorf("past the record %s is %s, want it out as the rows say", node, got)
		}
	}
}

// standsBy is where n has node by the log, for a reanchor, and for the trim, which counts one it can't tell of: out, in, or unknown.
func standsBy(t *testing.T, n *fleetNode, node string) string {
	t.Helper()
	word := func(out bool, err error) string {
		switch {
		case err != nil:
			return "unknown"
		case out:
			return "out"
		}
		return "in"
	}
	on, err := n.evictedOn(t.Context(), node)
	gone, goneErr := n.goneOn(t.Context(), true, node)
	left, leftErr := n.uncounted(t.Context(), node)
	return fmt.Sprintf("%s %s %s", word(on[node], err), word(gone[node], goneErr), word(left, leftErr))
}

// A LATER GATE OF THE SAME NODE ENDS WHAT AN UNREAD ONE HIDES, since each says the whole of where that node stands: so the record is
// named once, by whoever evicts that node, and everybody can tell from then on. A gate of another node that was written past it ends
// nothing of that one, and counts for its own. Mutations: leave every unread gate standing; take any later gate for an end.
func TestALaterGateOfItsNodeEndsWhatAnUnreadOneHides(t *testing.T) {
	for _, kind := range []statelog.BadKind{statelog.BadForged, statelog.BadUnreadable, statelog.BadUnknownKey} {
		w := newFleetWorld(t, "a", "b", "c", "d")
		a := w.nodes[0]
		a.opensRoom(1)
		at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(kind, gateSubject("c"))}
		a.runner.ObserveEnd(a.runner.Stance(), at.Seq)
		a.follow(t.Context())
		evicts := func(node string, past ...statelog.Position) {
			t.Helper()
			if res, err := a.gates(node, false, w.op(), past...); err != nil || res.Outcome != statelog.OutcomePending {
				t.Fatalf("%s: a's eviction of %s ended as %+v, %v, want it pending\n%s", kind, node, res, err, strings.Join(w.said, "\n"))
			}
		}
		evicts("b", at)
		for node, want := range map[string]string{"b": "out out out", "c": "unknown unknown in", "d": "in in in"} {
			if got := standsBy(t, a, node); got != want {
				t.Errorf("%s: with b evicted past a gate of c that nobody reads, %s is %s, want %s", kind, node, got, want)
			}
		}
		evicts("c", at)
		for node, want := range map[string]string{"b": "out out out", "c": "out out out", "d": "in in in"} {
			if got := standsBy(t, a, node); got != want {
				t.Errorf("%s: with c evicted after the gate nobody reads, %s is %s, want %s", kind, node, got, want)
			}
		}
		evicts("d") // with nothing to name
	}
}

// A RECORD THAT OPENED A GENERATION CAN SAY WHERE EVERYBODY STANDS, so no gate after it ends what it hides: the eviction lands, and nobody
// can tell who is evicted until that record is read. Mutation: take the later gate for an end of it.
func TestNoGateEndsWhatAnUnreadGenerationRecordHides(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c")
	a := w.nodes[0]
	a.opensRoom(1)
	opens, _ := chatlet.GenerationRecord{}.GenerationSubject(1)
	prefix := chatlet.Domain{}.Stream().SubjectPrefix + "."
	at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(statelog.BadForged, prefix+opens.String())}
	a.runner.ObserveEnd(a.runner.Stance(), at.Seq)
	a.follow(t.Context())
	if res, err := a.gates("c", false, w.op(), at); err != nil || res.Outcome != statelog.OutcomePending {
		t.Fatalf("a's eviction of c past a generation record nobody reads ended as %+v, %v, want it pending", res, err)
	} else if res.Hidden == nil || !res.Hidden.Everybody || res.Hidden.By[0].At.Seq != at.Seq {
		t.Errorf("a's eviction of c says that %+v hides c still, want the generation record at %d, and everybody", res.Hidden, at.Seq)
	}
	for _, node := range []string{"b", "c"} {
		if got := standsBy(t, a, node); got != "unknown unknown unknown" {
			t.Errorf("above a generation record nobody reads %s is %s, want it unknown", node, got)
		}
	}
	if _, err := a.gates("b", false, w.op()); !slices.Equal(named(err), []uint64{at.Seq}) {
		t.Errorf("the next eviction said %v, want it to ask for the generation record at %d again", err, at.Seq)
	}
}

// WHAT A NODE WROTE THAT AN UNREAD GATE MAY HAVE EVICTED MAY APPLY NOWHERE, so it ends nothing and hides its own node as well, until a
// node that counts says where that one stands. Mutations: take its gate for an end; leave its node known.
func TestAGateByANodeWhoseOwnGateIsUnreadEndsNothing(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c")
	a, c := w.nodes[0], w.nodes[2]
	a.opensRoom(1)
	c.sync()
	if _, err := c.gates("b", false, w.op()); err != nil {
		t.Fatal(err)
	}
	byC := w.log.recs[len(w.log.recs)-1]
	w.log.recs = w.log.recs[:len(w.log.recs)-1]
	at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(statelog.BadForged, gateSubject("c"))}
	byC.at = w.log.instant()
	w.log.recs = append(w.log.recs, byC)
	b := w.nodes[1]
	b.standsAbove()
	_, err := b.gates("a", false, w.op(), at)
	if refused, is := errors.AsType[*statelog.Unavailable](err); !is || refused.Reason != statelog.ReasonEvictionUnknown || len(w.log.recs) != int(at.Seq)+1 ||
		!strings.Contains(refused.Detail, "is about c, which evicted this node or took it back, so nobody can tell from here whether what this node writes counts") {
		t.Errorf("b's eviction of a ended as %v with %d on the log, want it sent to another node, over c's gate", err, len(w.log.recs))
	}
	a.runner.ObserveEnd(a.runner.Stance(), uint64(len(w.log.recs)))
	a.follow(t.Context())
	if _, err := a.gates("c", false, w.op(), at); err != nil {
		t.Fatal(err)
	}
	if got := standsBy(t, a, "b"); got != "unknown unknown in" {
		t.Errorf("b, evicted by c after a gate of c that nobody reads, is %s, want it unknown, and counted", got)
	}
	if res, err := a.gates("b", false, w.op(), at); err != nil || res.Hidden != nil {
		t.Fatalf("a's eviction of b ended as %+v, %v, want nothing left that hides b", res, err)
	}
	for _, node := range []string{"b", "c"} {
		if got := standsBy(t, a, node); got != "out out out" {
			t.Errorf("with both evicted by a, %s is %s, want it out", node, got)
		}
	}
}

// sentAway is err as the refusal of a node that a gate it can't read is about, with names as the records to name on the next one, nil for
// any other answer.
func sentAway(err error, names ...uint64) *statelog.Unavailable {
	refused, is := errors.AsType[*statelog.Unavailable](err)
	if !is || refused.Reason != statelog.ReasonEvictionUnknown || !strings.Contains(refused.Detail, "this node itself") ||
		!slices.EqualFunc(refused.Name, names, func(at statelog.Position, seq uint64) bool { return at.Seq == seq }) {
		return nil
	}
	return refused
}

// standsAbove has n know the log to its end and go on as far as it gets.
func (n *fleetNode) standsAbove() {
	n.runner.ObserveEnd(n.runner.Stance(), uint64(len(n.w.log.recs)))
	n.follow(n.w.t.Context())
}

// A NODE THAT A GATE IT CAN'T READ IS ABOUT WRITES NO GATE, whatever is named: what it writes may count nowhere, and would use up the
// operation under which another node ends it. ITS DATABASE MAY BE THE LAST is said there too, since the name that the next one is given
// answers both. Mutations: let it write once the record is named; leave the second question out; name nothing for the next node.
func TestANodeThatAnUnreadGateIsAboutWritesNone(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c")
	a, c := w.nodes[0], w.nodes[2]
	a.opensRoom(1)
	at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: w.bad(statelog.BadForged, gateSubject("c"))}
	a.standsAbove()
	c.standsAbove()
	row := w.register["b"]
	row.seq = at.Seq
	w.register["b"] = row
	op := w.op()
	for _, past := range [][]statelog.Position{nil, {at}} {
		_, err := c.gates("b", false, op, past...)
		if refused := sentAway(err, at.Seq); refused == nil || refused.Uncounted || refused.MayHold != (past == nil) || uint64(len(w.log.recs)) != at.Seq {
			t.Fatalf("with %v named c's eviction of b, beside a gate about c, ended as %v with %d on the log, want it sent to another node, "+
				"nothing written, and what b may hold said", past, err, len(w.log.recs))
		}
	}
	if res, err := a.gates("b", false, op, at); err != nil || res.Outcome != statelog.OutcomePending || res.Hidden != nil {
		t.Fatalf("the same operation on a ended as %+v, %v, want it on the log with nothing left that hides b", res, err)
	}
	if got := standsBy(t, a, "b"); got != "out out out" {
		t.Errorf("after it b is %s, want it out", got)
	}
}

// WHAT A NODE WROTE BEFORE SUCH A GATE COUNTS, so a repeat is answered from its record, with nothing named and nothing written. Mutation:
// refuse it as another one.
func TestAGateFromBeforeAnUnreadOneAnswersItsRepeat(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c")
	c := w.nodes[2]
	w.nodes[0].opensRoom(1)
	w.bad(statelog.BadForged, "") // c stands here, so its own rows never come to what it writes
	c.standsAbove()
	op := w.op()
	first, err := c.gates("b", false, op)
	if err != nil || first.Outcome != statelog.OutcomePending {
		t.Fatalf("c's eviction of b ended as %+v, %v, want it pending", first, err)
	}
	about := w.bad(statelog.BadForged, gateSubject("c"))
	c.standsAbove()
	end := len(w.log.recs)
	if again, err := c.gates("b", false, op); err != nil || again.Position != first.Position || again.Hidden != nil || len(w.log.recs) != end {
		t.Errorf("repeated beside a gate about c it ended as %+v, %v with %d on the log, want the record at %s and %d", again, err, len(w.log.recs),
			first.Position, end)
	}
	if _, err := c.gates("b", false, w.op()); sentAway(err, about) == nil {
		t.Errorf("another operation of c ended as %v, want it sent to another node", err)
	}
}

// A GATE THAT LANDED JUST ABOVE SUCH A ONE USED ITS OPERATION UP, here, and so whoever is asked for the same says that it takes another one.
// WHERE OTHER NODES READ MORE THE FIRST ONE COUNTS for them, and the second changes nothing. Mutation: ask for the names under the same
// operation.
func TestAGateJustAboveAnUnreadOneTakesAnotherOperation(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c", "d")
	a, c, d := w.nodes[0], w.nodes[2], w.nodes[3]
	ring := recordseal.Keyring{ActiveID: "k1", Keys: []recordseal.Key{{ID: "k1", Material: "test-material"}, {ID: "k9", Material: "made-up"}}}
	var err error
	d.holds, err = recordseal.NewVerifier(chatlet.Domain{}.Name(), ring)
	w.must(err)
	d.build()
	a.opensRoom(1)
	c.sync()
	op := w.op()
	if _, err = c.gates("b", false, op); err != nil {
		t.Fatal(err)
	}
	byC := w.log.recs[len(w.log.recs)-1]
	w.log.recs = w.log.recs[:len(w.log.recs)-1]
	if _, err = a.gates("c", false, w.op()); err != nil {
		t.Fatal(err)
	}
	back, err := statelog.OpenRecord(w.verifier, w.gateOf("c", true))
	w.must(err)
	signer, err := recordseal.NewSigner(chatlet.Domain{}.Name(), recordseal.OneKey("k9", "made-up"))
	w.must(err)
	w.letStand = true
	w.log.recs = append(w.log.recs, fleetRecord{gateSubject("c"), w.op(), signer.Seal(back), w.log.instant()})
	at := statelog.Position{Stream: chatlet.Domain{}.Stream().Name, Seq: uint64(len(w.log.recs))}
	byC.at = w.log.instant()
	w.log.recs = append(w.log.recs, byC)
	a.standsAbove()
	d.standsAbove()
	if got := standsBy(t, d, "b") + ", " + standsBy(t, d, "c"); got != "out out out, in in in" || d.runner.Committed().Seq != uint64(len(w.log.recs)) {
		t.Fatalf("to d, which reads them all, b and c are %s at %s, want c's eviction of b to count", got, d.runner.Committed())
	}
	_, err = a.gates("b", false, op)
	refused, is := errors.AsType[*statelog.Unavailable](err)
	if !is || !slices.Equal(named(err), []uint64{at.Seq}) || !refused.Uncounted || !strings.Contains(refused.Detail, "under a fresh operation id") {
		t.Fatalf("asked of a under c's operation it ended as %v, want the record at %d asked for under another one", err, at.Seq)
	}
	if res, err := a.gates("b", false, w.op(), at); err != nil || res.Outcome != statelog.OutcomePending || res.Hidden != nil {
		t.Fatalf("under another operation it ended as %+v, %v, want it on the log with nothing left that hides b", res, err)
	}
	d.standsAbove()
	for _, n := range []*fleetNode{a, d} {
		if got := standsBy(t, n, "b"); got != "out out out" {
			t.Errorf("with both on the log b is %s to %s, want it out", got, n.id)
		}
	}
	if rows := d.rows(); !rows["b"] || rows["c"] || d.runner.Committed().Seq != uint64(len(w.log.recs)) {
		t.Errorf("d's rows have %v evicted at %s, want b alone, as after the first one", rows, d.runner.Committed())
	}
}

// AND ONE ABOVE A GATE ABOUT ITS OWN WRITER is told so by that writer as well. Mutation: send it to another node under the same operation.
func TestAGateOfAHiddenNodeTakesAnotherOperationElsewhere(t *testing.T) {
	w := newFleetWorld(t, "a", "b", "c")
	c := w.nodes[2]
	w.nodes[0].opensRoom(1)
	w.bad(statelog.BadForged, "")
	c.standsAbove()
	op := w.op()
	if _, err := c.gates("b", false, op); err != nil {
		t.Fatal(err)
	}
	byC := w.log.recs[len(w.log.recs)-1]
	w.log.recs = w.log.recs[:len(w.log.recs)-1]
	about := w.bad(statelog.BadForged, gateSubject("c"))
	byC.at = w.log.instant()
	w.log.recs = append(w.log.recs, byC)
	c.standsAbove()
	_, err := c.gates("b", false, op)
	if refused := sentAway(err, about); refused == nil || !refused.Uncounted || !strings.Contains(refused.Detail, "on another data node, under a fresh operation id") {
		t.Errorf("repeated by c it ended as %v, want it sent to another node under another operation", err)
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

// THE ONE PEER THAT HAS WHAT THE LOG LOST MAY BE THE ONE THAT IS EVICTED. Its snapshot would have brought that, and nobody takes it after,
// so the eviction asks, and ends, also over a newer gate of that peer: this node never reads it. With another peer that has it nothing is
// asked. Mutations: go by who applied it whomever the gate evicts; decide by the rows while a snapshot is to come.
func TestEvictingThePeerThatHasWhatTheLogLostAsks(t *testing.T) {
	for _, above := range []bool{false, true} {
		for _, other := range []bool{false, true} {
			w, a, at := atBadRecord(t, statelog.BadMissing, "")
			if above {
				w.log.recs = w.log.recs[:at.Seq-1]
				frame := w.gateOf("c", true)
				w.bad(statelog.BadMissing, "")
				w.log.recs = append(w.log.recs, fleetRecord{gateSubject("c"), w.op(), frame, w.log.instant()})
			}
			has := []string{"c"}
			if other {
				has = append(has, "b")
			}
			for _, id := range has {
				row := w.register[id]
				row.seq = at.Seq
				w.register[id] = row
			}
			a.sync()
			op := w.op()
			if !other {
				if _, err := a.gates("c", false, op); !slices.Equal(named(err), []uint64{at.Seq}) {
					t.Errorf("a's eviction of the only peer that has the record (a newer gate above: %v) said %v, want it to ask for %d", above,
						err, at.Seq)
				}
				evictsPast(t, w, a, statelog.BadMissing, at, op, at)
				continue
			}
			if res, err := a.gates("c", false, op); err != nil || res.Outcome != statelog.OutcomePending || res.StandsAt != nil {
				t.Errorf("a's eviction of one of two peers that have the record (a newer gate above: %v) ended as %+v, %v, want it pending "+
					"until b's snapshot is in", above, res, err)
			}
		}
	}
}

// A NODE THAT EVICTS ITSELF THERE LEAVES NOBODY WHO CAN TAKE THAT BACK, so that asks too, whatever the kind. Mutation: judge it by its
// own row, which lies below the record.
func TestANodeAtABadRecordIsAskedBeforeItEvictsItself(t *testing.T) {
	for _, kind := range badKinds {
		w, a, at := atBadRecord(t, kind, "")
		a.sync()
		before := len(w.log.recs)
		if _, err := a.gates("a", false, w.op()); !slices.Equal(named(err), []uint64{at.Seq}) || len(w.log.recs) != before {
			t.Errorf("%s: a's eviction of itself said %v and wrote %d records, want it to ask for %d", kind, err, len(w.log.recs)-before, at.Seq)
		}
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
