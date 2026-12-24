package chatlet_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fleetOf is nodes a, b, c and then more, which all applied one short history.
func fleetOf(t *testing.T, more ...string) (w *fleetWorld, a, b, c *fleetNode) {
	t.Helper()
	w = newFleetWorld(t, append([]string{"a", "b", "c"}, more...)...)
	w.nodes[0].takes("z0", false)
	for _, n := range w.nodes {
		n.sync()
	}
	return w, w.nodes[0], w.nodes[1], w.nodes[2]
}

// deleted is the log deleted and built again under every node.
func (w *fleetWorld) deleted() {
	w.say("  THE LOG IS DELETED AND BUILT AGAIN")
	w.log.rebuild()
	for _, m := range w.nodes {
		m.build()
	}
}

func (w *fleetWorld) fails(format string, args ...any) {
	w.t.Helper()
	w.say(format, args...)
	w.t.Fatalf("%s", strings.Join(w.said, "\n"))
}

// agrees fails the case where two nodes read who is evicted otherwise, or a gate that was
// answered as taken applies nowhere.
func (w *fleetWorld) agrees() {
	w.t.Helper()
	w.say("    %s", w.line())
	if found := w.judge(); len(found) > 0 {
		w.fails("%s", strings.Join(found, "\n"))
	}
}

// takes is n's gate on node, which has to be taken, and answers it.
func (n *fleetNode) takes(node string, readmit bool) statelog.Result {
	n.w.t.Helper()
	res, err := n.gates(node, readmit, n.w.op())
	if err != nil || res.Outcome != statelog.OutcomeApplied && res.Outcome != statelog.OutcomePending {
		n.w.fails("%s's gate on %s is %s (%v), want it taken", n.id, node, res.Outcome, err)
	}
	return res
}

// refusedGate is n's gate on node, which has to be refused for reason, saying says.
func (n *fleetNode) refusedGate(node string, reason statelog.Reason, says ...string) {
	n.w.t.Helper()
	_, err := n.gates(node, false, n.w.op())
	var no *statelog.Unavailable
	if !errors.As(err, &no) || no.Reason != reason {
		n.w.fails("%s's gate on %s answers %v, want it refused as %s", n.id, node, err, reason)
	}
	n.says(no.Detail, says...)
}

func (n *fleetNode) says(text string, says ...string) {
	n.w.t.Helper()
	for _, want := range says {
		if !strings.Contains(text, want) {
			n.w.fails("%s is told %q, want %q in it", n.id, text, want)
		}
	}
}

// goesOn is n's re-anchor, which has to be done, and the applier after it.
func (n *fleetNode) goesOn(force bool) {
	n.w.t.Helper()
	if err := n.reanchors(force); err != nil {
		n.w.fails("%s can't re-anchor: %v", n.id, err)
	}
	n.sync()
}

// staysOut is n's re-anchor, which has to be refused, saying says.
func (n *fleetNode) staysOut(force bool, says ...string) {
	n.w.t.Helper()
	err := n.reanchors(force)
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		n.w.fails("%s re-anchors (%v), want it refused", n.id, err)
	}
	n.says(err.Error(), says...)
}

func (n *fleetNode) runs() {
	n.w.t.Helper()
	if err := n.runner.Stopped(); err != nil {
		n.w.fails("%s has stopped: %v", n.id, err)
	}
}

// adoptsFrom is n taking the rows of a peer it counts, by itself.
func (n *fleetNode) adoptsFrom(peer string) {
	n.w.t.Helper()
	n.beat(true, map[string]bool{peer: true})
	if at := n.stands(); !at.live || at.stopped {
		n.w.fails("%s didn't take %s's rows", n.id, peer)
	}
}

// AN EVICTION THE DELETED LOG HELD COUNTS ON THE NEW ONE for the node it evicted too, which
// was away and never read it: the generation record carries it. That node evicts nobody and
// re-anchors past nobody, whoever is up, and is told the one way out.
func TestAnEvictionTheDeletedLogHeldKeepsItsNodeOut(t *testing.T) {
	t.Parallel()
	for name, alone := range map[string]bool{"while the others are down": true, "while they write on": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.takes("c", false)
			b.sync()
			w.deleted()
			a.goesOn(false)
			b.adoptsFrom("a")
			if !alone {
				a.takes("z1", false)
			}
			const out = "this node was evicted before"
			c.sync()
			c.staysOut(false)
			c.staysOut(true)
			c.refusedGate("a", statelog.ReasonEvicted, out, "on a node that isn't evicted there")
			c.refusedGate("b", statelog.ReasonEvicted, out)
			c.staysOut(false)
			w.say("  a starts again")
			a.build()
			a.takes("z2", false)
			a.sync()
			a.runs()
			b.sync()
			b.runs()
			w.agrees()
			// READMITTED BY ONE THAT COUNTS, it takes their rows and counts.
			a.takes("c", true)
			c.adoptsFrom("a")
			c.takes("z3", false)
			a.sync()
			w.agrees()
		})
	}
}

// THE ORDER ON THE NEW LOG DECIDES where the node evicted on the deleted one writes first:
// its eviction of the other comes before that one's record could carry its own.
func TestTheFirstEvictionOnTheNewLogDecides(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.takes("c", false)
	w.deleted()
	c.takes("a", false)
	a.sync()
	a.staysOut(false, "c evicted this node", "crewlet retention readmit a")
	a.staysOut(true, "c evicted this node")
	a.refusedGate("z1", statelog.ReasonEvicted, "c evicted this node")
	c.goesOn(false)
	a.staysOut(false)
	b.adoptsFrom("c")
	w.agrees()
}

// A NODE EVICTED WHILE IT RE-ANCHORS STOPS THERE, with nothing committed: its record opens a
// generation on no node, and the one that evicted it goes on past the number.
func TestANodeEvictedWhileItReanchorsStopsThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ first bool }{"before its record": {true}, "behind it": {false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			w.deleted()
			evict := func() { c.takes("a", false) }
			if tc.first {
				w.log.before = evict
			}
			in, err := a.inputs(t.Context())
			w.must(err)
			deps := a.reanchorDeps(a.stream(), fleetReset{})
			if !tc.first {
				deps.Stream = fleetBehind{a.stream(), evict}
			}
			_, err = statelog.Reanchor(t.Context(), deps, in, fleetGuard(in, false))
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("a re-anchors though c evicted it: %v", err)
			}
			a.says(err.Error(), "c evicted this node", "is open at sequence", "nothing else is committed")
			if at := a.stands(); at.live {
				w.fails("a's rows are the new log's: %s", w.line())
			}
			a.staysOut(false, "c evicted this node")
			c.goesOn(false)
			b.adoptsFrom("c")
			w.agrees()
			c.takes("a", true)
			a.adoptsFrom("c")
			a.takes("z1", false)
			w.agrees()
		})
	}
}

// fleetBehind is a log on which behind happens right after each record lands.
type fleetBehind struct {
	fleetStream
	behind func()
}

func (f fleetBehind) Append(ctx context.Context, subject, id string, expect *uint64, body []byte) (uint64, bool, error) {
	seq, dup, err := f.fleetStream.Append(ctx, subject, id, expect, body)
	f.behind()
	return seq, dup, err
}

// fleetStops is a consumer that fails once: the process gone between the record and the
// checkpoint.
type fleetStops struct{ stopped bool }

func (f *fleetStops) Reset(context.Context, uint64) error {
	if f.stopped {
		return nil
	}
	f.stopped = true
	return errors.New("the process was killed")
}

// A REANCHOR THAT STOPPED PAST ITS RECORD IS FINISHED BY RUNNING IT AGAIN: every eviction is
// on the log by then, in the one record, and nothing is written twice.
func TestAReanchorStoppedPastItsRecordIsFinishedByAnother(t *testing.T) {
	t.Parallel()
	w, a, _, _ := fleetOf(t, "d")
	a.takes("c", false)
	a.takes("d", false)
	w.deleted()
	consumer := &fleetStops{}
	for run := range 2 {
		in, err := a.inputs(t.Context())
		w.must(err)
		_, err = statelog.Reanchor(t.Context(), a.reanchorDeps(a.stream(), consumer), in, fleetGuard(in, false))
		if (err != nil) != (run == 0) || len(w.log.recs) != 1 {
			w.fails("run %d answers %v with %d records on the log, want one record and the second run to finish",
				run, err, len(w.log.recs))
		}
		if out, readErr := w.nodes[2].evictedOn(t.Context(), "a", "c", "d"); readErr != nil || out["a"] || !out["c"] || !out["d"] {
			w.fails("after run %d the log evicts %v (%v), want c and d", run, out, readErr)
		}
	}
	a.build()
	a.sync()
	w.agrees()
}

// A RECORD CARRIES NOTHING ITS LOG SAYS BY ITSELF: every reader passes over such a one, and a
// record that carries any waits for the nodes of an older build.
func TestAReanchorCarriesNoEvictionTheNewLogSpeaksOf(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.takes("c", false)
	w.deleted()
	b.takes("c", true)
	a.goesOn(false)
	_, payload, _, _, err := w.standing().At(t.Context(), uint64(len(w.log.recs)))
	w.must(err)
	says, err := chatlet.GenerationRecord{}.GenerationDecided(payload)
	w.must(err)
	if on := says.Gates.Evicted; len(on) != 1 || on[0].Node != "z0" {
		w.fails("a's record carries %v, want z0 alone: b readmitted c on this log", on)
	}
	c.adoptsFrom("a")
	c.takes("z1", false)
	w.agrees()
}

// A READMISSION THE DELETED LOG HELD COUNTS ON THE NEW ONE, over the rows of a node that
// never read it: once somebody re-anchored it, the log alone says who is evicted.
func TestAReadmissionTheDeletedLogHeldCounts(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	c.takes("a", false)
	a.sync()
	b.sync()
	c.takes("a", true)
	a.sync()
	w.deleted()
	c.goesOn(false)
	a.adoptsFrom("c")
	a.takes("z1", false)
	w.say("  c is lost, a runs on, b is back")
	b.sync()
	b.staysOut(false, `"a" and "c" have already re-anchored`)
	if res := b.takes("c", false); !res.AfterReanchor {
		w.fails("b's eviction of c isn't said to wait for its re-anchor or a snapshot: %+v", res)
	}
	b.staysOut(false, `"a" has already re-anchored`)
	b.takes("z2", false)
	a.sync()
	a.runs()
	b.adoptsFrom("a")
	w.agrees()
}

// THE OPENER'S ROWS CAN HAVE MISSED A READMISSION, and then its record evicts a node that is
// alive. That one stops and is told to be readmitted by a node that counts, and everything it
// was answered as taken applies.
func TestAnOpenerThatMissedAReadmissionStopsTheNodeItReadmits(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	c.takes("a", false)
	b.sync()
	c.takes("a", true)
	a.sync()
	a.takes("z1", false)
	w.deleted()
	a.takes("z2", false)
	b.staysOut(false, "c reached 3")
	b.goesOn(true)
	a.sync()
	if a.runner.Stopped() == nil {
		w.fails("a follows a log its node is evicted from")
	}
	const told = "this node was evicted before"
	a.refusedGate("z3", statelog.ReasonEvicted, told)
	a.staysOut(false)
	a.staysOut(true)
	w.agrees()
	b.takes("a", true)
	a.adoptsFrom("b")
	a.takes("z4", false)
	b.sync()
	w.agrees()
}

// A NODE'S OWN RECORD CAN MAKE ITS READMISSION VOID, with the generation it was written in,
// and then it would stand evicted by the gate before that. It's told so before it opens one.
func TestAReadmissionItsOwnReanchorMakesVoidKeepsANodeOut(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	c.takes("b", false)
	a.goesOn(false)
	a.takes("b", true)
	w.say("  a is gone for good")
	c.takes("a", false)
	b.sync()
	b.staysOut(false, "c evicted this node", "crewlet retention readmit b")
	c.goesOn(false)
	c.takes("b", true)
	b.adoptsFrom("c")
	w.agrees()
}

// THE NEXT REANCHOR BRINGS ON WHAT THE LAST ONE DID, whose record it makes void: the node
// evicted on the deleted log stays out through both.
func TestASecondReanchorCarriesWhatTheFirstBrought(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t, "d")
	d := w.nodes[3]
	a.takes("d", false)
	w.deleted()
	a.goesOn(false)
	w.say("  a is gone for good")
	b.takes("a", false)
	b.goesOn(false)
	d.sync()
	d.staysOut(false)
	d.refusedGate("b", statelog.ReasonEvicted, "this node was evicted before")
	w.agrees()
}

// A NODE THAT NEVER READ ITS OWN READMISSION COUNTS on a log somebody re-anchored since, though
// its rows still hold it evicted: the first record there carries no eviction of it.
func TestANodeWhoseRowsMissedItsReadmissionWritesOnTheNewLog(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	c.takes("b", false)
	b.sync()
	c.takes("b", true)
	a.sync()
	w.deleted()
	b.refusedGate("c", statelog.ReasonEvicted)
	c.goesOn(false)
	b.takes("z1", false)
	b.adoptsFrom("c")
	w.agrees()
}

// ON A LOG THAT LOST ITS BEGINNING since it was built again, an eviction by a node left behind
// releases nobody: whether that one stood there can't be told, and here it didn't.
func TestAnEvictionNobodyCanPlaceReleasesNobody(t *testing.T) {
	t.Parallel()
	trimmed := func(t *testing.T) (w *fleetWorld, a, d *fleetNode) {
		w, a, b, _ := fleetOf(t, "d")
		d = w.nodes[3]
		w.deleted()
		a.goesOn(false)
		w.log.before = func() { a.takes("b", false) }
		if _, err := b.gates("a", false, w.op()); err == nil {
			w.fails("b's eviction of a is taken though a evicted b first")
		}
		a.takes("z1", false)
		a.takes("z2", false)
		w.agrees()
		w.log.first = 3
		w.say("  THE TRIM REMOVES 1 AND 2")
		return w, a, d
	}
	t.Run("the peer counts", func(t *testing.T) {
		t.Parallel()
		w, a, d := trimmed(t)
		d.sync()
		d.staysOut(false, `The eviction of "a" there`, "on a node at its newest generation", "force flag",
			"what they were told is applied")
		d.refusedGate("z3", statelog.ReasonWrongStream, "at that log's newest generation", "-force")
		w.agrees()
		a.sync()
		a.runs()
	})
	// THE WAY ON WHERE NOBODY COUNTED IS LEFT, over the force flag alone. The peer it goes past
	// takes these rows when it comes back.
	t.Run("the force flag goes past it", func(t *testing.T) {
		t.Parallel()
		w, a, d := trimmed(t)
		d.goesOn(true)
		d.takes("z3", false)
		a.sync()
		if a.runner.Stopped() == nil {
			w.fails("a follows the log past d's generation")
		}
		a.staysOut(false)
		d.takes("a", true)
		a.adoptsFrom("d")
		a.takes("z4", false)
		d.sync()
		d.runs()
		w.agrees()
	})
}

// A GATE WRITTEN IN A GENERATION SOMEBODY RE-ANCHORED PAST applies to nobody, and a node left
// behind reads that off the record that opened the next: it says which its rows went through.
func TestAGateOfAnAbandonedGenerationCountsForNobody(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	a.goesOn(false)
	a.takes("b", false)
	w.say("  a is gone for good")
	c.takes("a", false)
	b.sync()
	b.staysOut(false, "a evicted this node")
	b.staysOut(true, "a evicted this node")
	c.goesOn(false)
	b.adoptsFrom("c")
	b.takes("z1", false)
	c.sync()
	w.agrees()
	w.say("  c is gone, b runs on, d is back")
	d.sync()
	d.staysOut(false, `"b" and "c" have already re-anchored`)
	d.takes("c", false)
	d.staysOut(false, `"b" has already re-anchored`)
	d.takes("z2", false)
	b.takes("z3", false)
	b.runs()
	w.agrees()
}

// AN OPERATION THE LOG HOLDS IS NEVER WRITTEN AGAIN, however long ago it was: past the
// broker's duplicate window a repeat would land over what was decided since, whichever clock
// minted it.
func TestAGateSentAgainPastTheDuplicateWindowIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t)
	w.deleted()
	op := w.op()
	if _, err := c.gates("a", false, op); err != nil {
		w.fails("c's eviction of a: %v", err)
	}
	b.takes("a", true)
	w.log.forget()
	on := len(w.log.recs)
	_, err := c.gates("a", false, op)
	var no *statelog.Unavailable
	if !errors.As(err, &no) || len(w.log.recs) != on {
		w.fails("the same eviction again answers %v with %d records more, want it refused over b's readmission",
			err, len(w.log.recs)-on)
	}
	w.agrees()
}
