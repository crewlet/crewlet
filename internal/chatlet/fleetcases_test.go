package chatlet_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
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
	was := w.log.recs
	w.log.rebuild()
	w.loses(was)
	for _, m := range w.nodes {
		m.build()
	}
}

// restored is the broker brought back from a copy that ends at seq, under every node.
func (w *fleetWorld) restored(seq int) {
	w.say("  THE LOG IS RESTORED FROM A COPY AT %d", seq)
	maps.DeleteFunc(w.log.ids, func(_ string, at uint64) bool { return at > uint64(seq) })
	w.log.clock = w.log.clock.Add(time.Second)
	w.shorten(w.log.recs[:seq], w.log.ids, w.log.first)
}

// reads fails the case unless n reads each of these nodes, and no other of the fleet, evicted.
func (n *fleetNode) reads(evicted ...string) {
	n.w.t.Helper()
	for _, m := range n.w.nodes {
		on, err := n.evictedOn(n.w.t.Context(), m.id)
		if err != nil || on[m.id] != slices.Contains(evicted, m.id) {
			n.w.fails("%s reads %s evicted %v (%v), want only %v", n.id, m.id, on[m.id], err, evicted)
		}
	}
}

func (w *fleetWorld) fails(format string, args ...any) {
	w.t.Helper()
	w.say(format, args...)
	w.t.Fatalf("%s", strings.Join(w.said, "\n"))
}

// agrees fails the case where a node that follows the log reads who is evicted otherwise than
// one that applied it all, or a gate that was answered as taken applies nowhere. What one that
// stands still reads, the case says itself ([fleetNode.reads]).
func (w *fleetWorld) agrees() {
	w.t.Helper()
	w.say("    %s", w.line())
	found := w.judge()
	for _, f := range w.differ() {
		if f.reader.up() {
			found = append(found, f.says)
		}
	}
	if len(found) > 0 {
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

// takesAnyhow is n's readmission of node, forced where that takes it ([fleetNode.readmitsAnyhow]), which has to be taken.
func (n *fleetNode) takesAnyhow(node string) statelog.Result {
	n.w.t.Helper()
	res, err := n.readmitsAnyhow(node)
	return n.wasTaken(node, res, err)
}

// takesOnAnOldRow is n's readmission of node, judged by what node reported before its database was put back: at those rows it
// would be refused. The check is guidance, so every node has to read such a record alike.
func (n *fleetNode) takesOnAnOldRow(node string) statelog.Result {
	n.w.t.Helper()
	if _, err := n.readmissible(n.w.t.Context(), node, true); err == nil {
		n.w.fails("%s may readmit %s as it stands", n.id, node)
	}
	res, err := n.writesGate(node, true, n.w.op())
	return n.wasTaken(node, res, err)
}

func (n *fleetNode) wasTaken(node string, res statelog.Result, err error) statelog.Result {
	n.w.t.Helper()
	if err != nil || res.Outcome != statelog.OutcomeApplied && res.Outcome != statelog.OutcomePending {
		n.w.fails("%s's readmission of %s is %s (%v), want it taken", n.id, node, res.Outcome, err)
	}
	return res
}

// refusedGate is n's gate on node, which has to be refused for reason, saying says. It
// stands on the log only where the answer says that it was dropped there.
func (n *fleetNode) refusedGate(node string, reason statelog.Reason, says ...string) {
	n.w.t.Helper()
	landed, raced := len(n.w.log.recs), n.w.log.before != nil || n.w.log.after != nil
	_, err := n.gates(node, false, n.w.op())
	var no *statelog.Unavailable
	if !errors.As(err, &no) || no.Reason != reason {
		n.w.fails("%s's gate on %s answers %v, want it refused as %s", n.id, node, err, reason)
	}
	if stands := len(n.w.log.recs) != landed; !raced && stands != no.Dropped {
		n.w.fails("%s's gate on %s is refused as %s (dropped %v), and it stands on the log: %v", n.id, node, reason, no.Dropped,
			stands)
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

// goesOnUnread is n's re-anchor, after which its applier hasn't read a record yet.
func (n *fleetNode) goesOnUnread() {
	n.w.t.Helper()
	if err := n.reanchors(false); err != nil {
		n.w.fails("%s can't re-anchor: %v", n.id, err)
	}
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
			// IT TAKES THEIR ROWS, and one that counts readmits it then.
			c.adoptsFrom("a")
			a.takes("c", true)
			c.sync()
			c.takes("z3", false)
			a.sync()
			w.agrees()
		})
	}
}

// THE ORDER ON THE NEW LOG DECIDES where the node evicted on the deleted one writes first:
// its eviction of the other comes before that one's record could carry its own.
//
// Mutation: let a node write a gate on a log that says it is evicted.
func TestTheFirstEvictionOnTheNewLogDecides(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.takes("c", false)
	w.deleted()
	c.takes("a", false)
	a.sync()
	a.staysOut(false, "c evicted this node", "crewlet retention readmit a",
		"start a data node under another id", "is lost if that one has to re-anchor the log first")
	a.staysOut(true, "c evicted this node")
	written := len(w.log.recs)
	if a.refusedGate("z1", statelog.ReasonEvicted, "c evicted this node"); len(w.log.recs) != written {
		w.fails("a's gate landed, though the log says already that a is evicted")
	}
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
			a.adoptsFrom("c")
			c.takes("a", true)
			a.sync()
			a.takes("z1", false)
			w.agrees()
		})
	}
}

// SO DOES ONE ON ROWS OF AN EARLIER GENERATION, whether it goes on in the one that is open or opens the next: nobody judged its
// readmission yet, which may take the force flag there. So the answer leaves that to the command, whose way leads on.
//
// Mutation: name the command as if it took no flag.
func TestANodeEvictedWhileAnOlderCopyGoesOnIsReadmittedByWhatTheCommandSays(t *testing.T) {
	t.Parallel()
	for name, opens := range map[string]bool{"in the open generation": false, "opening the next": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep, kept := len(w.log.recs), a.copied()
			b.opensRoom(2)
			b.sync()
			w.restored(keep)
			w.onlyRuns("b")
			b.build()
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't open generation 1: %s", said)
			}
			w.onlyRuns("a", "c")
			a.build()
			c.build()
			if opens {
				a.takes("b", false)
				c.sync()
			} else {
				a.adoptsFrom("b") // c doesn't, or a would have to take its snapshot
				a.opensRoom(3)
				a.sync()
				a.replaced(kept)
				a.sync()
				a.takes("b", false)
			}
			in, err := a.inputs(t.Context())
			w.must(err)
			deps, evict := a.reanchorDeps(a.stream(), fleetReset{}), func() { c.takes("a", false) }
			if opens {
				deps.Stream = fleetBehind{a.stream(), evict}
			} else {
				evict()
			}
			if _, err = statelog.Reanchor(t.Context(), deps, in, fleetGuard(in, true)); !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("a re-anchors though c evicted it: %v", err)
			}
			a.says(err.Error(), "c evicted this node", "crewlet retention readmit a -confirm a`, whose answer says whether that takes `-force`")
			c.takesAnyhow("a")
			if said, _, done := a.goesOnAnyhow(); !done {
				w.fails("a is readmitted as it was told, and doesn't go on: %s", said)
			}
			a.runs()
			if a.hasRooms("room-1"); !opens {
				a.hasRooms("room-3")
			}
		})
	}
}

// fleetBehind is a log on which behind happens right after each record lands.
type fleetBehind struct {
	fleetStream
	behind func()
}

func (f fleetBehind) AppendAfter(ctx context.Context, subject, id string, end uint64, body []byte) (uint64, bool, error) {
	seq, dup, err := f.fleetStream.AppendAfter(ctx, subject, id, end, body)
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
	b.takesAnyhow("c")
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
	a.adoptsFrom("b")
	b.takes("a", true)
	a.sync()
	a.takes("z4", false)
	b.sync()
	w.agrees()
}

// A NODE'S OWN RECORD COULD MAKE ITS READMISSION VOID, with the generation it was written in,
// and then it would stand evicted by the gate before that. It had a part in that generation, so
// it goes on there and opens none. Over records that don't say their rows, it's told so before.
//
// Mutation: go on only where the node wrote.
func TestAReadmissionItsOwnReanchorMakesVoidKeepsANodeOut(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	c.takes("b", false)
	a.goesOn(false)
	a.takesAnyhow("b")
	w.say("  a is gone for good")
	c.takes("a", false)
	b.sync()
	b.goesOn(false)
	if at := b.stands(); at.gen != 1 {
		w.fails("b stands in generation %d, want the one it was readmitted in", at.gen)
	}
	b.runs()
	w.agrees()
}

func TestAReadmissionAnOlderRecordsReanchorMakesVoidKeepsANodeOut(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	c.takes("b", false)
	a.goesOn(false)
	a.takesAnyhow("b")
	w.say("  a is gone for good")
	c.takes("a", false)
	w.recordsSayNoRows()
	b.sync()
	b.staysOut(false, "c evicted this node", "crewlet retention readmit b")
	c.goesOn(false)
	c.takesAnyhow("b")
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

// A GATE IN FLIGHT WHILE SOMEBODY GOES ON WITHOUT ITS WRITER counts for nobody on a restored log
// either, the node left behind included. For either reason alone: its writer was evicted before it,
// though its generation goes on, or its generation was made void, though its writer counts again.
//
// Mutations: count a gate whose writer was evicted before it; count one of a generation that was made void.
func TestAGateInFlightWhileSomebodyGoesOnWithoutItsWriterCountsForNobody(t *testing.T) {
	t.Parallel()
	for name, void := range map[string]bool{"its writer evicted": false, "its generation void": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			writer, gen, behind := a, uint32(1), []*fleetNode{b, c, w.nodes[3]}
			saved := len(w.log.recs)
			a.takes("z1", false)
			if void { // c never read what a's generation was opened over, so it opens the next
				writer, gen, behind = w.nodes[3], 2, behind[2:]
			}
			for _, n := range behind {
				n.sync()
			}
			w.restored(saved)
			a.goesOn(false)
			if void {
				writer.adoptsFrom("a")
			}
			w.log.before = func() {
				c.sync() // which tells it that a went past it
				c.takes("a", false)
				if void {
					c.takes("d", false)
				}
				c.goesOn(void)
				if void {
					c.takesOnAnOldRow("d")
				}
			}
			res, err := writer.gates("c", false, w.op())
			w.say("  its gate on c, in flight: %s %v", res.Outcome, err)
			if last := w.log.recs[len(w.log.recs)-1]; last.subject != gateSubject("c") {
				w.fails("the log ends with a record of %q, want the gate", last.subject)
			}
			c.sync()
			if at := c.stands(); at.gen != gen {
				w.fails("c went on into generation %d, want %d", at.gen, gen)
			}
			b.reads("a")
			c.reads("a")
			b.staysOut(false)
			w.agrees()
		})
	}
}

// AN EVICTION WRITTEN SINCE A RESTORE STAYS TAKEN when the node whose rows reach furthest
// re-anchors the log, though that one applies nothing else written since: its record says who
// is evicted. So does one the restore took and only those rows hold, whose node may have
// written the other, unaware. Every node reads both, the one that re-anchored first of all.
func TestAnEvictionWrittenSinceARestoreStaysTaken(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("c", false)
	w.restored(saved)
	c.sync()
	d.sync()
	c.takes("a", false)
	c.takes("z1", false)
	in, err := b.inputs(t.Context())
	if err != nil || in.Unheld != nil {
		w.fails("b's reanchor would discard %v (%v), want nothing: evictions stay taken", in.Unheld, err)
	}
	w.log.before = func() { d.takes("z2", false) }
	if err := b.reanchors(false); err != nil {
		w.fails("b can't re-anchor: %v", err)
	}
	for _, n := range []*fleetNode{b, d, a} {
		n.reads("a", "c")
	}
	b.sync()
	d.adoptsFrom("b")
	for _, n := range []*fleetNode{b, d} {
		n.reads("a", "c")
		if rows := n.rows(); !rows["z1"] || !rows["z2"] {
			w.fails("%s's rows hold %v, want z1 and z2 evicted too", n.id, rows)
		}
	}
	b.takesAnyhow("c")
	d.sync()
	d.reads("a")
	w.agrees()
}

// A NODE EVICTED WHILE IT RE-ANCHORS A RESTORED LOG, between what it read and its own record,
// goes no further: every node drops that record. Readmitted, it opens the next generation.
func TestANodeEvictedWhileItReanchorsARestoredLogStops(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	w.log.before = func() { c.takes("b", false) }
	b.staysOut(false, "c evicted this node", "generation 1 is open")
	b.reads("b")
	c.sync()
	b.staysOut(false, "c evicted this node")
	c.staysOut(false, "\"b\" stands on record 2", "retention evict") // b wrote past that eviction
	c.takes("b", false)
	c.goesOn(false)
	b.adoptsFrom("c")
	c.takes("b", true)
	b.sync()
	a.adoptsFrom("c")
	a.reads()
	w.agrees()
}

// A NODE LEFT BEHIND EVICTS THE PEER THAT WENT PAST IT, though that peer evicted it first: going
// on past that peer makes void what it said. An eviction from before the peer's move holds: the
// node's gate then applies nowhere, whoever goes on, and it's told so though it read neither. NOR DOES WHAT IT WROTE SINCE KEEP ANYBODY:
// c goes past d, whose rows hold what they held when c evicted it.
//
// Mutations: judge the gate by the whole log, the peer's word of its writer included; ask the log nothing about the writer; count what
// d had read by its eviction as read since.
func TestAGateOfANodeLeftBehindStandsUnlessItWasEvictedBefore(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	d.sync()
	w.restored(saved)
	c.takes("d", false)
	b.goesOn(false)
	b.takes("c", false)
	w.say("  b is gone for good")
	d.sync() // which tells it that b went past it, and reads no record
	d.refusedGate("z2", statelog.ReasonEvicted, "is d's, which is evicted there")
	d.refusedGate("b", statelog.ReasonEvicted, "is d's, which is evicted there")
	a.reads("c", "d")
	c.takes("b", false)
	a.reads("b", "c", "d")
	c.goesOn(false)
	a.adoptsFrom("c")
	for _, n := range w.nodes {
		n.reads("b", "d")
	}
	if a.rows()["z2"] || a.rows()["z1"] {
		w.fails("a's rows hold %v, want neither d's eviction of z2 nor b's of z1", a.rows())
	}
	w.agrees()
}

// NODES LEFT BEHIND ANSWER EACH OTHER'S GATES, though none of them reads one: a peer readmitted
// by mistake can be evicted again, and an operation asked twice is told what came after it.
func TestNodesLeftBehindAnswerEachOthersGates(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	w.say("  b is gone for good")
	b.takes("a", false)
	b.takes("c", false)
	first := w.op()
	if res, err := c.gates("b", false, first); err != nil {
		w.fails("c's eviction of b is %v (%v), want it taken", res, err)
	}
	a.takes("b", true)
	var refused *statelog.Unavailable
	if _, err := c.gates("b", false, first); !errors.As(err, &refused) || refused.Reason != statelog.ReasonSuperseded {
		w.fails("c's eviction of b asked again is %v, want it superseded by a's readmission", err)
	}
	c.takes("b", false)
	a.reads("a", "b", "c")
	a.goesOn(false)
	a.reads("b")
	c.adoptsFrom("a")
	w.agrees()
}

// AN EVICTION STANDS WHERE A TRIM TOOK AN EARLIER GATE ON THE SAME PEER: a node left behind lands
// it on an empty subject, over what its rows read of the one before. A node that never read that
// far is refused, since what the trim took can hold an eviction of its own.
//
// Mutation: clear the gate without asking where the log begins.
func TestAnEvictionStandsWhereATrimTookTheGateBefore(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	a.takes("b", false)
	a.takes("b", true)
	for _, n := range []*fleetNode{a, b, c} {
		n.sync()
	}
	saved := len(w.log.recs)
	b.takes("z1", false)
	b.sync()
	w.restored(saved)
	b.goesOn(false)
	w.trimmedTo(uint64(saved) + 1)
	w.say("  b is gone for good")
	d.refusedGate("b", statelog.ReasonBelowFloor, "are gone from the log")
	d.runner.ObserveFleetGeneration(1)
	d.refusedGate("b", statelog.ReasonBelowFloor, "are gone from the log")
	c.takes("b", false)
	a.reads("b")
	c.goesOn(false)
	for _, n := range []*fleetNode{a, d} {
		n.adoptsFrom("c")
		n.reads("b")
	}
	w.agrees()
}

// OF TWO GATES ON A GONE PEER AT ONCE, each by a node it left behind, the broker takes one: the
// other is decided again over it, and the last on the log counts on every node.
//
// Mutation: land the eviction whatever the subject holds.
func TestTwoNodesLeftBehindDecideAboutAPeerInTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ readmits, told bool }{
		"both evict it":                         {},
		"one readmits it":                       {readmits: true},
		"both evict it, told they are left":     {told: true},
		"one readmits it, told they are behind": {readmits: true, told: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			saved := len(w.log.recs)
			b.takes("z1", false)
			b.sync()
			w.restored(saved)
			b.goesOn(false)
			w.say("  b is gone for good")
			before := uint64(len(w.log.recs))
			if tc.told {
				a.sync()
				c.sync()
			}
			w.log.before = func() { a.takes("b", tc.readmits) }
			if res := c.takes("b", false); res.Position.Seq != before+2 || len(w.log.recs) != int(before)+2 || res.Rounds != 2 {
				w.fails("c's eviction landed at %s of %d records in round %d, want it decided again after a's at %d",
					res.Position, len(w.log.recs), res.Rounds, before+1)
			}
			a.reads("b")
			c.goesOn(false)
			a.adoptsFrom("c")
			a.reads("b")
			w.agrees()
		})
	}
}

// AN OPERATION ASKED TWICE IS TOLD OF A GATE THE PEER DOESN'T APPLY: the one that came between is
// by a node the peer evicted, and counts for whoever is left behind.
//
// Mutation: go by the peer's word alone.
func TestAReadmissionAskedAgainIsToldOfAnEvictionThePeerDoesntApply(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	w.say("  b is gone for good")
	b.takes("a", false)
	b.takes("c", false)
	c.takes("b", false)
	op := w.op()
	if res, err := c.gates("b", true, op); err != nil {
		w.fails("c's readmission of b is %v (%v), want it taken", res, err)
	}
	a.takes("b", false)
	w.log.forget()
	var refused *statelog.Unavailable
	if _, err := c.gates("b", true, op); !errors.As(err, &refused) || refused.Reason != statelog.ReasonSuperseded {
		w.fails("c's readmission of b asked again is %v, want it superseded by a's eviction", err)
	}
	a.goesOn(false)
	c.adoptsFrom("a")
	w.agrees()
}

// A GATE COUNTS WHERE IT LANDED: an eviction of its writer that comes after it takes nothing back,
// though it's on the log by the time the writer asks what became of its record.
func TestAGateLandedBeforeItsWriterWasEvictedIsTaken(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	w.log.after = func() { a.takes("c", false) }
	c.takes("b", false)
	a.reads("b", "c")
	a.goesOn(false)
	a.reads("b", "c")
	w.agrees()
}

// THE ROWS OF A NODE THAT WENT ON HOLD WHAT STOOD AT ITS RECORD, and nothing written since, which
// they read in its turn.
func TestAReanchoredNodesRowsHoldNothingPastItsRecord(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	w.log.after = func() { c.takes("z2", false) }
	if err := b.reanchors(false); err != nil {
		w.fails("b can't re-anchor: %v", err)
	}
	if rows := b.rows(); !rows["z1"] || rows["z2"] {
		w.fails("b's rows hold %v as it goes on, want z1 and not z2, evicted past its record", rows)
	}
	b.sync()
	if rows := b.rows(); !rows["z2"] {
		w.fails("b's rows hold %v, want z2 evicted too", rows)
	}
	w.agrees()
}

// A GATE THE PEERS DROPPED COUNTS FOR A NODE LEFT BEHIND only until they speak of that node again:
// here they evict it themselves and take it back.
func TestThePeersLaterWordIsOverAGateTheyDropped(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	d.adoptsFrom("b")
	b.takes("c", false)
	c.takes("b", false)
	a.reads("b", "c")
	d.sync()
	d.reads("c")
	d.takes("b", false)
	d.takes("b", true)
	a.reads("c")
	c.reads("c")
	a.staysOut(false)
	b.sync()
	b.runs()
	w.agrees()
}

// AN EVICTION THE PEERS DROPPED LETS NOBODY PAST ONCE THEY WENT ON: c's of b, made while c was
// left behind, survives a second restore, and b, which never counted it, re-anchored since and
// told people that what it wrote is applied. So nobody goes past b, and the others take its rows.
func TestAnEvictionThePeersDroppedLetsNobodyPastAfterASecondRestore(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	b.takes("c", false)
	c.takes("b", false)
	b.sync()
	saved = len(w.log.recs)
	b.takes("z2", false)
	w.restored(saved)
	b.goesOn(false)
	b.reads("c")
	c.staysOut(false, `The eviction of "b" on the log`)
	a.adoptsFrom("b")
	a.reads("c")
	c.adoptsFrom("b")
	b.takes("c", true)
	b.sync()
	c.sync()
	a.sync()
	for _, n := range w.nodes {
		n.reads()
	}
	w.agrees()
}

// WHAT A NODE'S ROWS READ BEFORE A PEER WENT PAST IT ends with its generation, whatever is written
// on that subject since and dropped: the peers alone say where the node it names stands.
func TestAGateItsRowsReadEndsWithItsGeneration(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	saved := len(w.log.recs)
	c.takes("z1", false)
	w.restored(saved)
	c.goesOn(false)
	a.adoptsFrom("c")
	c.takes("d", false)
	a.sync()
	a.reads("d")
	b.takes("a", false)
	b.takes("c", false)
	b.goesOn(false)
	c.refusedGate("d", statelog.ReasonEvicted, "is c's, which is evicted there")
	a.reads("a", "c")
	w.agrees()
}

// THE RECORD OF A RESTORED LOG LEAVES OUT THE GATES OF A GENERATION IT PASSES, those written on that
// log included: the node one of them evicted counts for whoever goes on. C lacks what only b had read.
func TestAReanchorOfARestoredLogSaysNothingOfAPassedGeneration(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	for _, z := range []string{"z1", "z2", "z3", "z4", "z5"} {
		c.takes(z, false)
	}
	b.takes("z6", false)
	w.restored(saved)
	b.goesOn(false)
	b.takes("d", false)
	a.takes("b", false)
	c.goesOn(false)
	if rows := c.rows(); rows["d"] || !rows["b"] || !rows["z5"] {
		w.fails("c's rows hold %v, want b and z5 evicted, and not d", rows)
	}
	for _, n := range []*fleetNode{a, d} {
		n.adoptsFrom("c")
		n.reads("b")
	}
	w.agrees()
}

// NOR DOES IT SAY ITS ROWS WENT THROUGH A GENERATION THEY PASSED, when a restore took both that
// one's record and the record that passed it: a gate written in it since is void there too. That gate was on its way: the check
// before the write passed, then the log was restored, then the write arrived, over nothing else on its subject.
//
// Mutation: say of every earlier generation that the rows went through it.
func TestAPassedGenerationStaysPassedThoughARestoreTookBothRecords(t *testing.T) {
	t.Parallel()
	// judges is d evicting c, after which the log takes no eviction of d from c.
	history := func(t *testing.T, judges bool) (w *fleetWorld, a, b, c, d *fleetNode) {
		w, a, b, c = fleetOf(t, "d")
		d = w.nodes[3]
		saved := len(w.log.recs)
		b.takes("z1", false)
		w.restored(saved)
		b.goesOn(false)
		d.adoptsFrom("b")
		a.takes("b", false)
		a.takes("d", false)
		a.goesOn(false)
		a.takesOnAnOldRow("d")
		for _, z := range []string{"z2", "z3", "z4", "z5"} {
			a.takes(z, false)
		}
		lost := func() {
			w.restored(saved)
			c.takes("z6", false)
			c.takes("z7", false)
		}
		if judges {
			w.log.before = lost // once d's check has passed: after this it's refused
			op := w.op()
			if res, err := d.gates("c", false, op); w.log.recs[len(w.log.recs)-1].id != op {
				w.fails("d's eviction of c, in flight as the log is restored, is %v (%v), want it on the log", res, err)
			}
		} else {
			lost()
		}
		// d is readmitted and hasn't taken a's rows: the eviction of z1 is in its own alone.
		a.staysOut(false, `"d" stands on record 2 of generation 1`)
		return w, a, b, c, d
	}
	t.Run("a goes on past d", func(t *testing.T) {
		t.Parallel()
		w, a, b, c, d := history(t, true)
		a.goesOn(true)
		a.reads("b")
		if res, err := d.gates("c", false, w.op()); err != nil {
			w.fails("d's eviction of c over a's record is %v (%v), want it on the log", res, err)
		}
		c.reads("b")
		b.sync() // which stops it: until it reads a's record it goes by d's eviction of c
		w.agrees()
	})
	t.Run("d is evicted once more", func(t *testing.T) {
		t.Parallel()
		w, a, _, c, _ := history(t, false)
		c.takes("d", false) // a's own rows end past the log, so it takes no eviction from a
		a.goesOn(false)     // no answer names it again
		a.reads("b", "d")
		w.agrees()
	})
}

// THE LATER WORD COUNTS for a node left behind: a peer it evicted, readmitted since by a node
// that stands where that peer does, is in its way again.
func TestAPeerReadmittedPastTheReanchorCountsAgain(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	d.adoptsFrom("b")
	op := w.op()
	if res, err := c.gates("b", false, op); err != nil {
		w.fails("c's eviction of b is %v (%v), want it taken", res, err)
	}
	a.reads("b")
	d.sync()
	d.takes("b", true)
	a.reads()
	c.reads()
	c.staysOut(false)
	var refused *statelog.Unavailable
	if _, err := c.gates("b", false, op); !errors.As(err, &refused) || refused.Reason != statelog.ReasonSuperseded {
		w.fails("c's eviction of b asked again is %v, want it superseded by d's readmission", err)
	}
	b.sync()
	b.runs()
	w.agrees()
}

// A PEER PASSED IN TURN IS OUT BY ITS OWN ACCOUNT: the gate that evicted it holds where it stands,
// though the node that went past it evicted that gate's writer first. So it gives its rows up,
// takes that node's, and counts there.
func TestAPeerPassedInTurnComesBackByTheRowsPastIt(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	a.takes("z1", false)
	w.restored(saved)
	a.goesOn(false)
	a.takes("c", false)
	c.takes("b", false)
	b.refusedGate("a", statelog.ReasonEvicted, "is b's, which counts only among the nodes further on")
	c.staysOut(false, `"a" has re-anchored it past this node`, `The eviction of "a" on the log`)
	c.takes("a", false)
	c.goesOn(false)
	a.reads("a", "b")
	a.adoptsFrom("c")
	c.takes("a", true)
	c.sync()
	a.sync()
	a.runs()
	b.sync()
	for _, n := range w.nodes {
		n.reads("b")
	}
	w.agrees()
}

// A GENERATION'S GATES OUTLIVE ITS RECORD: a restore takes that off the log, and a node that went
// through it evicts the peer past it there. That eviction lets it go on, so it must stand after.
//
// Mutation: make a generation void once its record is off the log, whatever the rows say they went through.
func TestAGateCountsThoughARestoreTookItsGenerationsRecord(t *testing.T) {
	t.Parallel()
	w, a, _, c := fleetOf(t)
	saved := len(w.log.recs)
	a.takes("z1", false)
	w.restored(saved)
	a.goesOn(false)
	c.adoptsFrom("a")
	w.restored(saved)
	a.goesOn(false)
	c.refusedGate("a", statelog.ReasonWrongStream, "Another node may have re-anchored this log meanwhile", "try again in a minute first")
	c.sync() // which tells it that a went past it: until then its rows, which the log lost, evict nobody
	c.takes("a", false)
	c.goesOn(false)
	c.reads("a")
	w.agrees()
}

// ANOTHER NODE'S COPY IS JUDGED BY ITS OWN WRITER: a node evicted since is told that the
// operation it was handed too is on its way, not that it applies nowhere.
func TestACopyIsJudgedByWhoWroteIt(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	c.takes("d", false)
	b.goesOn(false)
	op := w.op()
	for _, n := range []*fleetNode{c, d} {
		if res, err := n.gates("b", false, op); err != nil || res.Outcome != statelog.OutcomePending {
			w.fails("the eviction of b sent through %s is %v (%v), want it pending", n.id, res, err)
		}
	}
	w.agrees()
}

// A NODE IS TAKEN BACK BY ANOTHER ONE LEFT BEHIND, though its rows never read that, and goes on.
func TestANodeReadmittedPastTheReanchorGoesOn(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	a.takes("c", false)
	c.sync()
	b.goesOn(false)
	a.takes("b", false)
	c.staysOut(false, "evicted")
	a.takesAnyhow("c")
	c.goesOn(false)
	a.adoptsFrom("c")
	for _, n := range []*fleetNode{a, c} {
		n.reads("b")
	}
	w.agrees()
}

// A REANCHOR WHOSE RECORD APPLIES NOWHERE IS IN NOBODY'S WAY, though its writer counts again.
func TestADroppedReanchorOfARestoredLogStopsNobody(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	d.sync()
	w.restored(saved)
	w.log.before = func() { c.takes("b", false) }
	b.staysOut(false, "c evicted this node")
	c.sync()
	c.takes("b", true)
	d.goesOn(false)
	for _, n := range []*fleetNode{a, b, c} {
		n.adoptsFrom("d")
		n.reads()
	}
	w.agrees()
}

// WHAT A RESTORE BROUGHT BACK IS NOT APPLIED TWICE: the readmission the log lost stands in the
// rows that go on, over the eviction before it that the log still holds.
func TestAReadmissionARestoreLostStays(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t)
	a.takes("c", false)
	saved := len(w.log.recs)
	a.takes("c", true)
	w.restored(saved)
	b.sync()
	b.reads("c")
	a.goesOn(false)
	b.reads()
	b.adoptsFrom("a")
	for _, n := range []*fleetNode{a, b} {
		n.reads()
	}
	w.agrees()
}

// A LATER REANCHOR LEAVES OUT WHAT WAS EVICTED IN THE GENERATIONS IT PASSES, those a restore
// lost included, and keeps what came from the deleted log.
func TestAReanchorPastARestoredOneKeepsTheDeletedLogsEvictionsAlone(t *testing.T) {
	t.Parallel()
	w, a, _, c := fleetOf(t)
	w.deleted()
	a.goesOn(false)
	a.takes("z1", false)
	saved := len(w.log.recs)
	a.takes("z2", false)
	w.restored(saved)
	a.goesOn(false)
	if rows := a.rows(); !rows["z0"] || !rows["z1"] || !rows["z2"] {
		w.fails("a's rows hold %v, want z0, z1 and z2 evicted", rows)
	}
	c.takes("a", false)
	c.goesOn(false)
	if rows := c.rows(); !rows["z0"] || rows["z1"] || rows["z2"] {
		w.fails("c's rows hold %v, want z0 evicted and neither z1 nor z2", rows)
	}
	w.agrees()
}

// ON A LOG THAT LOST ITS BEGINNING since it was built again, an eviction releases nobody for a
// node left behind: whether its writer stood there can't be told, and here one didn't. For a
// node whose rows went through what is gone, it counts as ever.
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
		w.trims(3)
		w.say("  THE TRIM REMOVES 1 AND 2")
		return w, a, d
	}
	t.Run("the peer counts", func(t *testing.T) {
		t.Parallel()
		w, a, d := trimmed(t)
		a.takes("c", false)
		a.reads("b", "c")
		d.reads()
		d.sync()
		d.staysOut(false, `the eviction of "a" there`, "A snapshot can only come from a node at", "force flag",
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
		a.adoptsFrom("d")
		d.takes("a", true)
		a.sync()
		a.takes("z4", false)
		d.sync()
		d.runs()
		w.agrees()
	})
}

// A GATE WRITTEN IN A GENERATION SOMEBODY RE-ANCHORED PAST applies to nobody, and a node left
// behind reads that off the record that opened the next: it says which its rows went through. C goes
// past that one because it lacks what a's rows held: with the same rows it would go on in it.
func TestAGateOfAnAbandonedGenerationCountsForNobody(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	a.takes("z4", false)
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
	b.takesAnyhow("a")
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

// WHERE THE LOG LOST ITS BEGINNING, a gate whose writer somebody evicted before it is `unknown`: that
// eviction's own writer may have been out by then, so neither "taken" nor "applies nowhere" is known.
func TestAGateAfterAnEvictionNobodyCanPlaceIsUnknown(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	c.takes("d", false)
	w.trims(uint64(saved) + 1)
	w.say("  THE TRIM REMOVES WHAT THE RESTORE LEFT")
	if res, err := d.gates("b", false, w.op()); err != nil || res.Outcome != statelog.OutcomeUnknown {
		w.fails("d's eviction of b is %v (%v), want it unknown", res, err)
	}
	a.reads("d")
	w.agrees()
}

// wentPast fails the case unless the record that opened n's generation names exactly these
// peers as gone past.
func (n *fleetNode) wentPast(peers ...string) {
	w := n.w
	w.t.Helper()
	subject, _ := chatlet.GenerationRecord{}.GenerationSubject(n.stands().gen)
	_, payload, _, held, err := w.standing().At(w.t.Context(),
		w.log.lastOn(chatlet.Domain{}.Stream().SubjectPrefix+"."+subject.String()))
	if w.must(err); !held {
		w.fails("the log holds no record of %s's generation", n.id)
	}
	says, err := chatlet.GenerationRecord{}.GenerationDecided(payload)
	w.must(err)
	var past []string
	for _, g := range says.GivenUp {
		past = append(past, g.Node)
	}
	if slices.Sort(past); !slices.Equal(past, peers) {
		w.fails("%s's record says it went past %v, want %v", n.id, past, peers)
	}
}

// trimmedTo is the trim, up to first.
func (w *fleetWorld) trimmedTo(first uint64) {
	w.trims(first)
	w.say("  THE TRIM REMOVES 1 TO %d", first-1)
}

// A PEER GONE FOR GOOD KEEPS NOBODY OUT where a trim took what lies before its record and left
// that one: the node left behind is told of the force flag, and goes on over it. Nothing is
// written by the refusal, its own record names whom it went past, also one the register has no
// row of, and that peer takes its rows once it's back.
//
// Mutations: weigh no peer's record after the append; look for openers by number, up to the
// first one missing.
func TestAGonePeersRecordATrimLeftKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ again, unlisted bool }{
		"its first":                              {},
		"its first, with no row left":            {unlisted: true},
		"that of a second reanchor":              {again: true},
		"that of a second one, with no row left": {again: true, unlisted: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, _ := fleetOf(t, "d")
			d, gone, past := w.nodes[3], a, []string{"a"}
			w.deleted()
			if tc.again {
				a.goesOn(false)
				b.takes("a", false)
				b.goesOn(false)
				gone, past = b, []string{"a", "b"}
				w.trimmedTo(3)
			} else {
				b.takes("z1", false)
				a.goesOn(false)
				w.trimmedTo(2)
			}
			gone.takes("z2", false)
			gone.sync()
			if tc.unlisted {
				// THE FIRST ONE'S RECORD IS GONE TOO, so nothing says it was ever there.
				delete(w.register, "a")
				delete(w.register, "b")
				past = []string{gone.id}
			}
			landed := len(w.log.recs)
			d.staysOut(false, "already re-anchored", "stop "+words.And(past)+" and re-run here with the force flag")
			d.refusedGate(gone.id, statelog.ReasonWrongStream, "-force")
			if len(w.log.recs) != landed {
				w.fails("a refusal left %d records on the log", len(w.log.recs)-landed)
			}
			d.goesOn(true)
			d.wentPast(past...)
			d.takes("z3", false)
			gone.sync()
			if gone.runner.Stopped() == nil {
				w.fails("%s follows the log past d's generation", gone.id)
			}
			gone.staysOut(false)
			gone.adoptsFrom("d")
			w.agrees()
		})
	}
}

// THE FORCE FLAG GOES PAST THE PEERS IT WEIGHED ALONE: a record of another that stood on the log
// all along refuses the reanchor, before anything is written.
//
// Mutation: weigh every record up to the end the log was read at.
func TestTheForceFlagGoesPastNobodyItDidntWeigh(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	b.takes("z1", false)
	a.goesOn(false)
	w.trimmedTo(2)
	in, err := d.inputs(t.Context())
	w.must(err)
	in.ReanchoredPeers, in.Passed = nil, nil
	landed := len(w.log.recs)
	_, err = statelog.Reanchor(t.Context(), d.reanchorDeps(d.stream(), fleetReset{}), in, fleetGuard(in, true))
	if !errors.Is(err, statelog.ErrReanchorRefused) || len(w.log.recs) != landed {
		w.fails("d goes past a, whom it didn't weigh: %v", err)
	}
	d.says(err.Error(), `"a" opened generation 1`, "Nothing was committed")
}

// WHOM THE FORCE FLAG GOES PAST IS WHO STANDS THERE WHEN IT RUNS, and the record names that
// one, though the refusal the operator read named another.
func TestTheForceFlagNamesThePeerThatCameAfterTheRefusal(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	b.takes("z1", false)
	a.goesOn(false)
	w.trimmedTo(2)
	d.staysOut(false, "stop \"a\" and re-run here with the force flag")
	b.goesOn(true)
	b.wentPast("a")
	d.goesOn(true)
	d.wentPast("a", "b")
	d.takes("z2", false)
	b.sync()
	b.adoptsFrom("d")
	a.sync()
	a.adoptsFrom("d")
	w.agrees()
}

// NOBODY IS GONE PAST WHO RE-ANCHORED WHILE THIS NODE DID, the force flag or not: one that came
// before its record leaves nothing of it on the log, and one that came with it is named, by a
// peer the flag goes past too. Run again, it goes past that one as well.
//
// Mutations: weigh every record on the log; weigh every one of a named peer; look after the
// append alone.
func TestAReanchorMeanwhileStopsOneUnderTheForceFlag(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ named, behind bool }{
		"another's, before the record":      {},
		"another's, with the record":        {behind: true},
		"a named peer's, before the record": {named: true},
		"a named peer's, with the record":   {named: true, behind: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			// D STANDS AT 3 of a log deleted since, and no row of it is left, so the others' next
			// numbers are below the one it opens.
			for range 3 {
				w.deleted()
				d.goesOn(false)
			}
			w.deleted()
			delete(w.register, "d")
			b.takes("z1", false)
			a.goesOn(false)
			w.trimmedTo(2)
			other, meanwhile := c, func() { c.goesOn(true) }
			if tc.named {
				other, meanwhile = a, func() {
					c.goesOn(true)
					a.sync()
					a.takes("c", false)
					a.goesOn(false)
				}
			}
			in, err := d.inputs(t.Context())
			w.must(err)
			if tc.behind {
				w.log.before = meanwhile
			} else {
				meanwhile()
			}
			landed := len(w.log.recs)
			_, err = statelog.Reanchor(t.Context(), d.reanchorDeps(d.stream(), fleetReset{}), in, fleetGuard(in, true))
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("d re-anchors past %s, which came meanwhile: %v", other.id, err)
			}
			d.says(err.Error(), "Nothing was committed")
			if slices.ContainsFunc(w.log.recs[min(landed, len(w.log.recs)):], func(rec fleetRecord) bool {
				return rec.subject == openerSubject+"4"
			}) {
				w.fails("d's record is on the log though what came before it was known")
			}
			named := `"` + other.id + `"`
			if tc.named {
				named = `"c" and "a"` // a's eviction of c is of a generation d's record makes void
			}
			d.says(err.Error(), named+" opened generation", "stop "+named+" and re-run with the force flag")
			d.goesOn(true)
			if at := d.stands(); at.gen != 4 {
				w.fails("d stands at %d, want 4", at.gen)
			}
			d.takes("z2", false)
			for _, n := range []*fleetNode{a, b, c} {
				n.sync()
				n.adoptsFrom("d")
			}
			w.agrees()
		})
	}
}

// A GENERATION OPENED BY A NODE THAT NEVER STOOD IN IT KEEPS NOBODY OUT, on a log built again
// once more under rows of a later generation than its first: the refusal names that node and
// its eviction, not a snapshot nobody has. The others hold what it did, so they go on in the one
// it opened, one after the other.
//
// Mutations: look for openers by number, up to the first one missing; look above this node's
// own number.
func TestAGenerationNobodyStandsInKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	for name, evicted := range map[string]bool{"its opener died": false, "its opener was evicted meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			w.deleted()
			a.goesOn(false)
			b.adoptsFrom("a")
			c.adoptsFrom("a")
			w.deleted()
			if evicted {
				w.log.after = func() { a.takes("b", false) }
				b.staysOut(false, "a evicted this node", "nothing else is committed")
			} else {
				if err := b.reanchorsUntil(false, true); !errors.Is(err, errDied) {
					w.fails("b stops with %v", err)
				}
				a.staysOut(false, "\"b\" has already re-anchored", "retention evict <peer>")
				a.takes("b", false)
			}
			a.goesOn(false)
			if at := a.stands(); at.gen != 2 {
				w.fails("a stands at %d, want 2, which b opened over the same rows", at.gen)
			}
			a.takes("z1", false)
			// A IS GONE TOO, and c, which stood where b did, goes on after both.
			c.staysOut(false, "\"a\" has already re-anchored")
			c.takes("a", false)
			c.goesOn(false)
			c.takes("z2", false)
			a.sync()
			a.adoptsFrom("c")
			b.adoptsFrom("c")
			c.reads("a", "b")
			w.agrees()
		})
	}
}

// A NODE WITH NO ROWS YET READS AN EVICTION THAT A REANCHOR CARRIED onto the log, its own
// included: no record of its own says it there.
//
// Mutation: let one without rows ask for the last gate alone.
func TestANewcomerReadsTheEvictionsAReanchorCarried(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t)
	d := w.join("d")
	a.takes("d", false)
	a.takes("b", false)
	w.deleted()
	a.goesOn(false)
	d.reads("b", "d")
	a.takesAnyhow("d")
	d.reads("b")
	b.reads("b")
}

// A NODE THAT GOES ON ALONE OVER A LOG THAT LOST ITS BEGINNING counts there, though an eviction
// of it by a node left behind is still on it, or its own rows hold one: nobody is left to take
// it back. It keeps every other eviction its rows brought, where the record of the peer that
// had carried them is gone. One written after its record counts, and whoever adopts its rows
// answers as whoever reads the log.
//
// Mutations: let the rows apply the eviction; carry nothing onto a log that lost its beginning;
// carry this node's own.
func TestANodeAloneOnATrimmedLogCountsItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opened, own bool
		first       uint64
		force       bool
	}{
		"evicted there, which nobody re-anchored":        {first: 2, force: true},
		"evicted there, a peer's record on it":           {opened: true, first: 2, force: true},
		"the peer's record gone too":                     {opened: true, first: 4, force: true},
		"by its own rows alone":                          {own: true, first: 3, force: true},
		"by its own rows, and nobody re-anchored":        {own: true, first: 2, force: true},
		"by its own rows, the peer's record on it":       {own: true, opened: true, first: 2, force: true},
		"by its own rows, and the peer's record is gone": {own: true, opened: true, first: 4, force: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, _ := fleetOf(t, "d")
			d := w.nodes[3]
			a.takes("c", false)
			if tc.own {
				a.takes("d", false)
			}
			for _, n := range w.nodes {
				n.sync()
			}
			w.deleted()
			b.takes("z1", false)
			b.takes("d", false)
			if tc.opened {
				a.goesOn(false)
				a.takes("z2", false)
			}
			w.trimmedTo(tc.first)
			if tc.force {
				d.staysOut(false, "force flag")
			}
			d.goesOn(tc.force)
			d.takes("z3", false)
			a.sync()
			for _, n := range []*fleetNode{a, b, d} {
				n.reads("c") // off the log, but for d
			}
			a.adoptsFrom("d")
			b.adoptsFrom("d")
			a.takes("z4", false)
			d.sync()
			b.sync()
			for _, n := range []*fleetNode{a, b, d} {
				n.reads("c")
			}
			w.agrees()
			a.takes("d", false)
			for _, n := range []*fleetNode{a, b, d} {
				n.sync()
				n.reads("c", "d")
			}
			d.refusedGate("z5", statelog.ReasonEvicted)
			w.agrees()
		})
	}
}

// A LOG DELETED AGAIN BEFORE THE NODE THAT RE-ANCHORED IT APPLIED ITS OWN RECORD loses no
// eviction: the rows hold what that record carries as soon as the reanchor stands, and whoever
// asks in that moment is answered as before it.
//
// Mutations: leave the rows empty until the record is applied; hold the evictions from below it.
func TestALogDeletedAgainKeepsTheEvictionsItsNodeHadYetToApply(t *testing.T) {
	t.Parallel()
	for name, applied := range map[string]bool{"applied": true, "not yet": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.takes("c", false)
			a.sync()
			w.deleted()
			a.reads("c")
			if err := a.reanchors(false); err != nil {
				w.fails("a can't re-anchor: %v", err)
			}
			a.reads("c")
			if rows := a.rows(); !applied && !rows["c"] {
				w.fails("a's rows hold %v before it applies its record, want c evicted", rows)
			}
			if applied {
				a.sync()
			}
			b.adoptsFrom("a")
			b.reads("c")
			w.deleted()
			a.reads("c")
			a.goesOn(false)
			a.reads("c")
			c.adoptsFrom("a")
			c.refusedGate("z1", statelog.ReasonEvicted)
			b.adoptsFrom("a")
			w.agrees()
		})
	}
}

// AN EVICTION SAYS A NODE IS GONE AS OF THEN, and a generation it opens later refutes that: whoever
// goes past it on the old one drops what it wrote since, with nobody told.
func TestAnEvictionFromBeforeAPeerCameBackLetsNobodyPast(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]func(w *fleetWorld, a, b *fleetNode){
		"stands": func(_ *fleetWorld, _, b *fleetNode) { b.goesOn(false) },
		"dies":   func(_ *fleetWorld, _, b *fleetNode) { _ = b.reanchorsUntil(false, true) },
		// Its peers drop the readmission, and nothing but the old eviction would be left.
		"stands, then readmitted by one it evicted": func(w *fleetWorld, a, b *fleetNode) {
			b.goesOn(false)
			_, _ = a.gates("b", true, w.op())
		},
		"dies, then readmitted by one it evicted": func(w *fleetWorld, a, b *fleetNode) {
			_ = b.reanchorsUntil(false, true)
			_, _ = a.gates("b", true, w.op())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			saved := len(w.log.recs)
			b.takes("a", false)
			w.restored(saved)
			b.goesOn(false)
			a.takes("b", false)
			a.goesOn(false)
			b.takes("a", false)
			then(w, a, b)
			b.takes("c", false)
			c.staysOut(false, "re-anchored")
			c.takes("b", false)
			if err := c.reanchors(false); err != nil {
				// a stands past c too, evicted by what c's own record makes void.
				c.says(err.Error(), `"a" has already re-anchored`)
				c.takes("a", false)
				c.goesOn(false)
			}
			c.sync()
			c.takes("z9", false)
			w.agrees()
			if err := b.reanchors(false); err == nil {
				w.fails("b goes past c on an eviction from before c came back")
			}
			w.agrees()
		})
	}
}

// leftBehind is a at generation 0 with b past it at 1, over a log that was restored: b evicted a,
// so what a writes of b counts for nobody but a, and b, down since, never reads it.
func leftBehind(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
	t.Helper()
	w, a, b, _ = fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	b.takes("a", false)
	b.sync()
	a.sync()
	a.takes("b", false)
	return w, a, b
}

// A PEER THAT GOES ON IN ITS OWN GENERATION IS BACK: the log, the generation and its record are
// what they were, and what it answered since is told to nobody. A gate it writes and any other
// record count alike, and evicting it again, stopped, does let its peer past.
func TestAPeerThatStartsAgainAfterItsEvictionIsBack(t *testing.T) {
	t.Parallel()
	w, a, b := leftBehind(t)
	b.takes("z9", false)
	a.staysOut(false, `"b" has re-anchored it past this node`, `The eviction of "b" on the log`, "Stop it before you evict again")
	b.sync()
	a.staysOut(false, `The eviction of "b" on the log`)
	a.takes("b", false)
	a.goesOn(false)
	w.agrees()
}

// THE REGISTER SAYS WHAT THE LOG LOST or never held: a peer whose row isn't the one its eviction
// names is another, whichever way it moved. One gone from the register is no longer that one
// either, and an eviction made of a peer with no row matches while it has none.
func TestAnEvictionIsOfThePeerAsTheRegisterHadIt(t *testing.T) {
	t.Parallel()
	w, a, _ := leftBehind(t)
	ctx, named := t.Context(), w.register["b"]
	gone := func(want bool, what string) {
		t.Helper()
		out, err := a.goneOn(ctx, true, "b")
		if err != nil || out["b"] != want {
			w.fails("a goes past b %v (%v) where %s, want %v", out["b"], err, what, want)
		}
	}
	gone(true, "nothing moved")
	for what, move := range map[string]func(*fleetStands){
		"it consumed more":                       func(at *fleetStands) { at.seq++ },
		"its newest record is another":           func(at *fleetStands) { at.stored = at.stored.Add(time.Second) },
		"it stands at a later generation":        func(at *fleetStands) { at.gen++ },
		"it re-anchored and has yet to read it":  func(at *fleetStands) { at.opener = statelog.Opener{Seq: 99, StoredAt: at.stored} },
		"its rows are of a log built since that": func(at *fleetStands) { at.created = at.created.Add(time.Hour) },
		"its disk was lost and it took a peer's older rows": func(at *fleetStands) {
			at.gen, at.seq, at.opener = at.gen-1, at.seq-1, statelog.Opener{}
		},
	} {
		at := named
		move(&at)
		w.register["b"] = at
		gone(false, what)
	}
	delete(w.register, "b")
	gone(false, "its row is gone")
	a.takes("b", false)
	gone(true, "it was evicted without one")
	w.register["b"] = named
	gone(false, "its row is there again")
}

// THE TRIM ALONE ASKS FOR NO SECOND EVICTION: nothing of the peer moved.
func TestATrimAsksForNoSecondEviction(t *testing.T) {
	t.Parallel()
	w, a, _ := leftBehind(t)
	w.trimmedTo(2)
	a.goesOn(false)
	a.takes("z9", false)
	w.agrees()
}

// A PEER THAT WAS READMITTED IS BACK, though it is where it was when it was evicted: it may
// write from there on.
func TestAReadmittedPeerIsBackThoughNothingOfItMoved(t *testing.T) {
	t.Parallel()
	w, a, _ := leftBehind(t)
	a.takes("b", true)
	a.staysOut(false, `"b" has re-anchored it past this node`)
	a.takes("b", false)
	a.goesOn(false)
	w.agrees()
}

// AN EVICTION A REANCHOR CARRIED ALONG SAYS NOT WHERE ITS NODE STOOD: it is older than the log it
// was brought to, and that node can have gone on there since. One made on that log does say it.
func TestACarriedEvictionLetsNobodyPastAPeerThatWentOn(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	a.takes("b", false)
	for _, n := range []*fleetNode{a, c, d} {
		n.sync()
	}
	w.deleted()
	c.goesOn(false)
	b.sync()
	created, _ := w.log.CreatedAt(t.Context())
	w.register["b"] = fleetStands{created: created, gen: 2, seq: 1, stored: created}
	for _, want := range []bool{false, true} {
		if out, err := d.goneOn(t.Context(), true, "b"); err != nil || out["b"] != want {
			w.fails("d goes past b %v (%v), want %v", out["b"], err, want)
		}
		d.takes("b", false)
	}
}

// AN OLD EVICTION DOESN'T RETURN with the generation that took it back: d's own record would make
// c's readmission void, and what c answered since is told to nobody.
func TestAnEvictionTakenBackInAGenerationThatIsPassedLetsNobodyPast(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	d.takes("c", false)
	for _, n := range w.nodes {
		n.sync()
	}
	saved := len(w.log.recs)
	b.takes("z1", false)
	w.restored(saved)
	b.goesOn(false)
	c.adoptsFrom("b")
	b.takes("c", true)
	b.sync()
	c.sync()
	c.takes("z8", false)
	d.takes("b", false)
	d.staysOut(false, `"c"`)
	d.takes("c", false)
	d.goesOn(false)
	w.agrees()
}

// NOR DOES ONE LET ANYBODY PAST A PEER THAT WRITES WHILE THE NODE RE-ANCHORS: its record lands
// below this node's, and it answered it as applied.
func TestAPeerThatWritesWhileANodeGoesPastItStopsThat(t *testing.T) {
	t.Parallel()
	w, a, b := leftBehind(t)
	w.log.before = func() { b.takes("z9", false) }
	err := a.reanchors(false)
	w.log.before = nil
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("a re-anchors (%v) past what b wrote meanwhile", err)
	}
	a.says(err.Error(), "b came back to", "Nothing was committed", "stop it, evict it again")
	a.takes("b", false)
	a.goesOn(false)
	w.agrees()
}

// THE ROWS KNOW OF AN EVICTION A RESTORE TOOK OFF THE LOG, and not of what its node did since:
// b, which never read it, went on past the lost log, so c's rows let nobody past b.
func TestAnEvictionInTheRowsAloneLetsNobodyPastAPeerThatWentOn(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	saved := len(w.log.recs)
	b.takes("z1", false)
	b.sync()
	c.takes("b", false)
	c.sync()
	w.restored(saved)
	b.goesOn(true)
	b.takes("z9", false)
	c.staysOut(false, `"b" has already re-anchored`)
	a.adoptsFrom("b")
	w.agrees()
}

// A READMISSION SENT AGAIN IS REFUSED once a node left behind too evicted that node since: past
// the broker's duplicate window it would land as a new one, and take it back unasked.
//
// Mutations: judge it by what the log says to the peer that re-anchored it; judge it by nothing.
func TestAReadmissionSentAgainAfterAnEvictionIsSuperseded(t *testing.T) {
	t.Parallel()
	w, a, _, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	d.takes("z1", false)
	w.restored(saved)
	d.goesOn(false)
	a.takes("d", false)
	op := w.op()
	if res, err := a.gates("d", true, op); err != nil || res.Outcome != statelog.OutcomePending {
		w.fails("a's readmission of d is %s (%v), want it pending", res.Outcome, err)
	}
	c.takes("d", false)
	w.log.forget()
	_, err := a.gates("d", true, op)
	var no *statelog.Unavailable
	if !errors.As(err, &no) || no.Reason != statelog.ReasonSuperseded {
		w.fails("a's readmission of d, sent again after c evicted it, answers %v", err)
	}
}

// THE SAME OPERATION SAYS SO, rather than answer from a record that no longer lets anybody
// past: the broker would collapse a repeat onto it.
func TestAnEvictionSentAgainAfterItsNodeWentOnIsSuperseded(t *testing.T) {
	t.Parallel()
	w, a, b := leftBehind(t)
	op := w.op()
	for range 2 {
		if res, err := a.gates("b", false, op); err != nil || res.Outcome != statelog.OutcomePending {
			w.fails("a's eviction of b is %s (%v), want it pending and its repeat too", res.Outcome, err)
		}
	}
	b.takes("z9", false)
	_, err := a.gates("b", false, op)
	var no *statelog.Unavailable
	if !errors.As(err, &no) || no.Reason != statelog.ReasonSuperseded {
		w.fails("a's eviction of b, sent again after b went on, answers %v", err)
	}
	a.says(no.Detail, "b has gone on since", "fresh operation id")
}

// A NODE BEHIND THE EVICTION OF ONE THAT CAME BACK takes that one's rows, whether or not it had
// read the eviction: nobody is told that only evicted nodes hold the generation.
func TestANodeBehindTheEvictionOfOneThatCameBackTakesItsRows(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]bool{"read it": true, "never read it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.deleted()
			b.takes("z1", false)
			a.goesOn(false)
			c.adoptsFrom("a")
			a.takes("d", false)
			if read {
				c.sync()
			}
			w.trimmedTo(2)
			d.goesOn(true)
			d.takes("z5", false)
			c.adoptsFrom("d")
			c.runs()
			w.agrees()
		})
	}
}

// "EVICT IT HERE AND RE-RUN" WORKS after the look behind the record: the eviction stands above
// this node's own, and the other's generation is below it.
func TestAPeerThatOpenedALowerGenerationMeanwhileIsEvicted(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	for range 3 {
		w.deleted()
		d.goesOn(false)
	}
	w.deleted()
	delete(w.register, "d")
	b.takes("z1", false)
	in, err := d.inputs(t.Context())
	w.must(err)
	w.log.before = func() { c.goesOn(false) }
	_, err = statelog.Reanchor(t.Context(), d.reanchorDeps(d.stream(), fleetReset{}), in, fleetGuard(in, false))
	w.log.before = nil
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("d re-anchors (%v) over the generation c opened meanwhile", err)
	}
	d.says(err.Error(), "evict c -confirm c")
	d.takes("c", false)
	d.goesOn(false)
	w.agrees()
}

// A RESTORED BROKER'S CLOCK CAN BE BEHIND, and what it stores then looks older than what a node
// read last. The node whose rows go on takes the gates over all the same, by the record itself,
// and one that takes its rows answers as it does.
func TestARestoredBrokersClockBehindLosesNoGate(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"right": 0, "a second behind": -time.Second,
		"three minutes behind": -3 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			c.takes("d", false)
			for _, n := range w.nodes {
				n.sync()
			}
			saved := len(w.log.recs)
			for _, node := range []string{"z1", "z2", "z3"} {
				a.takes(node, false)
			}
			w.log.skew = skew
			w.restored(saved)
			b.takes("c", false)
			b.takes("d", true)
			a.goesOn(false)
			a.reads("c")
			b.adoptsFrom("a")
			b.reads("c")
			w.agrees()
		})
	}
}

// NOR WHERE THE ROWS NO LONGER NAME WHAT THEY READ THERE, since the trim passed it: on a log built
// again, whose first sequences lie below every name left of the deleted one, and on a copy from
// before the last trim.
func TestAClockBehindLosesNoGateBelowWhatTheRowsStillName(t *testing.T) {
	t.Parallel()
	for name, builtAgain := range map[string]bool{
		"a log built again, restored before its first trim": true,
		"a copy from before the last trim":                  false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			for z := range 6 {
				b.opensRoom(z)
			}
			a.sync()
			copied := len(w.log.recs)
			for z := range 4 {
				b.opensRoom(6 + z)
			}
			d.sync()
			trimmed := uint64(copied) + 2
			w.trimmedTo(trimmed + 1)
			d.forgets(trimmed)
			if builtAgain {
				w.deleted()
				d.goesOn(false)
				for _, n := range []*fleetNode{a, b, c} {
					n.adoptsFrom("d")
				}
				copied = len(w.log.recs)
				for _, z := range []string{"y1", "y2", "y3"} {
					d.takes(z, false)
				}
			}
			w.log.skew, w.log.first = -3*time.Minute, 1
			w.restored(copied)
			a.takes("b", false)
			d.goesOn(false)
			d.reads("b")
			a.adoptsFrom("d")
			a.reads("b")
			w.agrees()
		})
	}
}

// NOR DOES A NODE TAKE A PEER'S GENERATION RECORD FOR ONE IT READ, which such a broker put on the
// very sequence its rows stand at: it learns that it was passed, and that the record evicts it.
func TestAPeersRecordAtTheRowsOwnSequenceIsUnread(t *testing.T) {
	t.Parallel()
	w, _, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	saved := len(w.log.recs)
	b.takes("z1", false)
	d.sync()
	c.takes("d", false)
	c.sync()
	w.log.skew = -3 * time.Minute
	w.restored(saved)
	c.goesOn(false)
	d.reads("d")
	d.staysOut(false)
	w.agrees()
}

// AN ATTEMPT THAT DIED BEHIND ITS RECORD, EVICTED SINCE, on a log that lost its beginning: the
// record doesn't say that its node counts, so finishing it takes the force flag, and the next
// generation says it.
func TestAnAttemptThatDiedBeforeItsNodeWasEvictedOpensTheNext(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	e := w.join("e")
	e.sync()
	for _, node := range []string{"z1", "z2", "z3"} {
		e.takes(node, false)
	}
	if err := d.reanchorsUntil(false, true); err == nil {
		w.fails("d's re-anchor didn't stop behind its record")
	}
	e.takes("d", false)
	w.trimmedTo(3)
	d.build()
	d.staysOut(false)
	d.goesOn(true)
	if at := d.stands(); at.gen != 2 {
		w.fails("d stands at %d, want the generation after its first attempt's", at.gen)
	}
	d.takes("z4", false)
	d.sync()
	d.runs()
}

// THE SAME WHERE THE EVICTION LANDED BELOW THE RECORD while the attempt ran, and a trim then took what
// says where its writer stood: it may count, so finishing the attempt would answer it with nothing. Two rules
// hold that, each enough alone: the log no longer has what comes after d's rows, and nobody can place e.
//
// Mutation: drop both.
func TestAnAttemptThatDiedOverAnEvictionNobodyCanPlaceOpensTheNext(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	e := w.join("e")
	e.sync()
	for _, node := range []string{"z1", "z2", "z3"} {
		e.takes(node, false)
	}
	w.log.before = func() { e.takes("d", false) }
	if err := d.reanchorsUntil(false, true); err == nil {
		w.fails("d's re-anchor didn't stop behind its record")
	}
	w.log.before = nil
	w.trimmedTo(4)
	d.build()
	d.staysOut(false)
	d.goesOn(true)
	if at := d.stands(); at.gen != 2 {
		w.fails("d stands at %d, want the generation after its first attempt's", at.gen)
	}
	d.takes("z4", false)
	d.sync()
	d.runs()
}

// NOR IS ONE FINISHED WHOSE RECORD SAYS THAT ITS NODE COUNTS, evicted after it by a node left
// behind: these rows would apply that eviction next, and the node would stop for good. NOR DOES
// THE FORCE FLAG OPEN THE NEXT WHILE e RUNS, which had read what the trim took before that attempt
// and never stood in its generation.
//
// Mutations: ask only whether the record says it; pass who had read what the trim took.
func TestAnAttemptThatDiedOnATrimmedLogBeforeItsNodeWasEvictedOpensTheNext(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	e := w.join("e")
	e.sync()
	for _, node := range []string{"z1", "z2", "z3"} {
		e.takes(node, false)
	}
	w.trimmedTo(3)
	diesAndIsEvicted(w, d, e, true)
}

// THE SAME ON A RESTORED LOG that lost its first records and ends before the node's rows.
func TestAnAttemptThatDiedOnARestoredLogBeforeItsNodeWasEvictedOpensTheNext(t *testing.T) {
	t.Parallel()
	w, a, b, _ := fleetOf(t)
	b.takes("z1", false)
	b.takes("z2", false)
	saved := len(w.log.recs)
	for _, node := range []string{"z3", "z4", "z5", "z6", "z7", "z8"} {
		a.takes(node, false)
	}
	w.restored(saved)
	w.trimmedTo(2)
	diesAndIsEvicted(w, a, b, false)
}

// NEITHER OF TWO THAT STAND ON DIFFERENT LOGS HOLDS MORE THAN THE OTHER, however far each reached: d has what the log before this
// one held, and e what a trim took of this one. Both run and nobody serves, since d's re-anchor didn't finish. Each says that
// either way loses something, and NOTHING IS GONE THAT NO ANSWER NAMED on the way there, whichever node is asked first. The same
// with a second node on each log, c and f, which hold what d and e do: no answer says that anybody alone holds it.
//
// Mutations: compare how far the two reached; leave out what this node's rows hold, or an evicted node's, or those of one
// that is to be evicted; count for the furthest only who holds a record that the log names; leave who had read what the trim
// took out of what the forced one gives up.
func TestRowsOfTwoLogsAreAChoiceWhicheverReachesFurther(t *testing.T) {
	t.Parallel()
	const apart = "the two stand on different logs"
	for name, tc := range map[string]struct{ evicted, more bool }{
		"d counts": {}, "e evicted d": {evicted: true}, "two on each log": {more: true},
	} {
		history := func(t *testing.T) (w *fleetWorld, d, e *fleetNode, runs []*fleetNode) {
			w, _, _, c := fleetOf(t, "d")
			d = w.nodes[3]
			for room := range 10 {
				d.opensRoom(10 + room)
			}
			d.sync()
			c.sync()
			w.deleted()
			e = w.join("e")
			f := w.join("f")
			e.sync()
			for room := range 3 {
				e.opensRoom(room)
			}
			e.sync()
			f.sync()
			w.trimmedTo(3)
			if err := d.reanchorsUntil(true, true); !errors.Is(err, errDied) {
				w.fails("d's re-anchor didn't stop behind its record")
			}
			if tc.evicted {
				e.takes("d", false)
			}
			d.build()
			runs = []*fleetNode{d, e}
			if tc.more {
				runs = append(runs, c, f)
			}
			w.nodes = runs
			w.runsAll(runs)
			d.staysOutBeside("Each way loses something", `gives up what this node's rows hold and those lack, since `+apart,
				`Going on from this node gives up what the rows of "e"`, `hold and this node's lack: stop "`)
			if tc.evicted {
				e.says(e.asksUnflagged(), `readmit "d" here`, "beside what they hold of a different log", "discard flag")
				return w, d, e, runs
			}
			e.staysOutBeside("Each way loses something", `gives up what this node's rows hold and those lack, since `+apart,
				`Going on from this node gives up what the rows of `, `hold and this node's lack: stop "`)
			return w, d, e, runs
		}
		t.Run(name+", and its rows go on", func(t *testing.T) {
			t.Parallel()
			w, d, _, runs := history(t)
			w.onlyRuns("d")
			d.staysOut(false, `"e"`, "had read as far as what the trim removed", "force flag")
			plan, err := d.reanchorsAs(true, false, false)
			w.must(err)
			if !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "e" }) {
				w.fails("d's re-anchor gives up %+v, want what e had read", plan.GivenUp)
			}
			d.sync()
			for _, n := range runs {
				if n != d {
					n.adoptsFrom("d")
				}
				w.holdsRooms(n, 2, 10, 19)
			}
		})
		t.Run(name+", and e's rows go on", func(t *testing.T) {
			t.Parallel()
			w, _, e, runs := history(t)
			w.onlyRuns("e")
			if !tc.evicted {
				e.staysOut(true, "evict d", `what the rows of "d" hold and these lack: they are of a different log`)
				e.takes("d", false)
			}
			e.goesOn(false)
			for _, n := range runs {
				if n != e {
					n.adoptsFrom("e")
				}
				w.holdsRooms(n, 0, 1, 2)
			}
		})
	}
}

// ONCE SOMEBODY RE-ANCHORED FROM THE OLDER LOG ONTO THE NEWER, THE GENERATION DECIDES AGAIN: e's rows went on from what the log
// before this one held, d's among it, so going on with them loses nothing, and no choice is made of it.
//
// Mutation: call any newer log than these rows' own another history.
func TestRowsThatWentOnFromTheOlderLogHoldMore(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d", "e")
	d, e := w.nodes[3], w.nodes[4]
	d.opensRoom(1)
	d.sync()
	e.sync()
	w.deleted()
	w.nodes = []*fleetNode{d, e}
	e.goesOn(false)
	saved := len(w.log.recs)
	e.opensRoom(2)
	e.sync()
	w.restored(saved) // so e, past its end, serves nobody
	e.sync()
	w.onlyRuns("d", "e")
	d.staysOutBeside(`"e" holds more than this node, so go on with those rows`)
	if said := e.asksUnflagged(); strings.Contains(said, "different log") {
		w.fails("e is told of two histories: %s", said)
	}
}

// ROWS OF THE OLDER LOG ARE NAMED THOUGH THESE WENT ON FROM IT, where evicting their node gives them up: d opened the newest
// generation over a room that e never read, and stopped before its rows followed, so they still are those of the log before.
//
// Mutation: leave them to the generation too.
func TestAnAttemptOverTheOlderLogsRowsIsNamedWithThem(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d", "e")
	d, e := w.nodes[3], w.nodes[4]
	d.opensRoom(1)
	d.sync()
	e.sync()
	d.opensRoom(2)
	d.sync()
	w.deleted()
	w.nodes = []*fleetNode{d, e}
	e.goesOn(true)
	d.takes("e", false)
	if err := d.reanchorsUntil(true, true); !errors.Is(err, errDied) {
		w.fails("d's re-anchor didn't stop behind its record: %v", err)
	}
	e.sync()
	e.staysOut(true, "evict d", `what the rows of "d" hold and these lack: they are of a different log`)
}

// diesAndIsEvicted is n's attempt that stops behind its record, n's eviction by m, and n's way on,
// once m is stopped where that one held what a trim took.
func diesAndIsEvicted(w *fleetWorld, n, m *fleetNode, held bool) {
	w.t.Helper()
	if err := n.reanchorsUntil(true, true); !errors.Is(err, errDied) {
		w.fails("%s's re-anchor didn't stop behind its record", n.id)
	}
	m.takes(n.id, false)
	n.build()
	n.staysOut(false)
	if held {
		w.onlyRuns(n.id, m.id)
		n.staysOutBeside("Each way loses something", fmt.Sprintf("Going on from this node gives up what the rows of %q hold and this node's lack", m.id))
		w.runs = nil
	}
	n.goesOn(true)
	if at := n.stands(); at.gen != 2 {
		w.fails("%s stands at %d, want the generation after its first attempt's", n.id, at.gen)
	}
	n.takes("z9", false)
	n.sync()
	n.runs()
}

// A PEER THAT STARTED EMPTY ON THE NEW LOG stands on it at 0 and evicted this node, by a record
// nobody can place since the trim. Its word may count, and it may go on writing: no re-anchor
// goes past it unasked, and that peer's readmission is the way back. Nor where the trim took that
// record too, and nothing on the log says that this node was evicted.
func TestAnEvictionByAPeerAtZeroNobodyCanPlaceIsAskedAbout(t *testing.T) {
	t.Parallel()
	w, _, _, _ := fleetOf(t, "d")
	d := w.nodes[3]
	w.deleted()
	e := w.join("e")
	e.sync()
	e.takes("z1", false)
	e.takes("d", false)
	e.takes("z2", false)
	e.sync()
	w.trimmedTo(2)
	d.staysOut(false, "readmit d -confirm d", "force flag", "what they were told is applied")
	w.trimmedTo(3)
	d.staysOut(false, "an eviction of this node can be among them", "force flag", "what they were told is applied")
	d.goesOn(true)
	d.takes("z3", false)
}

// A COPY FROM BEFORE ITS RECORD IS PUT BACK right after a node went on alone: its rows know of
// a generation the log lost, and it goes on again, whether or not it had read that record.
func TestANodeThatWentOnAloneOutlivesARestoreOfItsRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ applied, opened bool }{
		"its record unread":                       {},
		"its record read":                         {applied: true},
		"its record unread, a peer's on the copy": {opened: true},
		"its record read, a peer's on the copy":   {applied: true, opened: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, _ := fleetOf(t, "d")
			d := w.nodes[3]
			w.deleted()
			b.takes("z1", false)
			b.takes("d", false)
			b.takes("z2", false)
			if tc.opened {
				a.goesOn(false)
			}
			w.trimmedTo(2)
			copied := len(w.log.recs)
			if err := d.reanchors(true); err != nil {
				w.fails("d can't go on alone: %v", err)
			}
			if tc.applied {
				d.sync()
				d.takes("z3", false)
			}
			w.restored(copied)
			d.build()
			d.sync()
			d.goesOn(true)
			d.takes("z4", false)
			d.sync()
			d.runs()
			d.reads()
		})
	}
}

// A STRAY GATE WHERE A LOST EVICTION STOOD IS NOT THAT EVICTION. c evicted b, a restore took the record, and
// a, whose generation b's re-anchor made void, writes a gate on b on the log again. b was never told of c's, so
// it counts, and its eviction of c does: it was told that this is applied. Whatever place a's gate has.
//
// Mutation: take any gate on the node whose end these rows know for the record that they read.
func TestAStrayGateIsNotTheEvictionThatARestoreTook(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ before, after int }{
		"in its place": {}, "one place before it": {before: 1}, "one place after it": {after: 1},
	} {
		for _, meanwhile := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, b evicts c while c re-anchors %v", name, meanwhile), func(t *testing.T) {
				t.Parallel()
				w, a, b, c := fleetOf(t)
				b.opensRoom(1)
				for _, m := range w.nodes {
					m.sync()
				}
				a.opensRoom(2)
				a.sync()
				w.restored(1)
				a.goesOn(false)
				b.sync() // which tells it that a went past it: until then its rows, which the log lost, evict nobody
				if _, err := b.gates("a", false, w.op()); err != nil {
					w.fails("b can't evict a: %v", err)
				}
				b.goesOn(false)
				b.sync()
				c.adoptsFrom("b")
				read := len(w.log.recs)
				for z := range tc.before {
					c.opensRoom(3 + z)
				}
				c.sync()
				c.takes("b", false)
				lost := len(w.log.recs)
				w.restored(read)
				b.sync()
				for z := range tc.after {
					b.opensRoom(5 + z)
				}
				a.refusedGate("b", statelog.ReasonEvicted)
				if at := len(w.log.recs); at != lost-tc.before+tc.after {
					w.fails("a's gate landed at %d and c's stood at %d, want it as the case says", at, lost)
				}
				b.sync()
				evicts := func() { b.takes("c", false) }
				if meanwhile {
					w.log.before = evicts
				} else {
					evicts()
				}
				c.build()
				c.sync()
				c.staysOut(false, "b evicted this node")
				w.log.before = nil
				c.build()
				if c.sync(); c.up() {
					w.fails("c goes on, though b was told that its eviction is applied")
				}
			})
		}
	}
}

// IN A FLEET THAT NEVER EVICTED ANYBODY TOO: a node that goes on alone over an eviction of it
// that its applier reads only later is back by its record's word, whatever its rows list.
func TestANodeThatGoesOnAloneAgainNeedsNoEvictionInItsRows(t *testing.T) {
	t.Parallel()
	for name, evicted := range map[string]bool{"nobody was ever evicted": false, "one was long ago": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "d")
			a, b, d := w.nodes[0], w.nodes[1], w.nodes[2]
			for z := range 3 {
				a.opensRoom(z)
			}
			if evicted {
				a.takes("z0", false)
			}
			for _, n := range w.nodes {
				n.sync()
			}
			w.trimmedTo(2)
			copied := len(w.log.recs)
			b.opensRoom(3)
			b.sync()
			w.restored(copied)
			b.goesOn(false)
			d.takes("b", false)
			d.goesOnUnread()
			w.restored(len(w.log.recs) - 1)
			a.takes("d", false)
			delete(w.register, "a")
			d.staysOut(false, "a evicted this node", "force flag")
			d.goesOn(true)
			d.runs()
			d.reads("b")
			d.takes("z9", false)
		})
	}
}

// A READMISSION ON THE NEW LOG COUNTS BEFORE ANYBODY RE-ANCHORED IT, for the node it readmits
// too, whose rows are of the deleted one and hold it evicted: that is the way back it is told.
func TestANodeReadmittedOnTheNewLogReanchorsIt(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	a.takes("c", false)
	c.sync()
	w.deleted()
	c.staysOut(false, "removed from the fleet")
	c.refusedGate("z1", statelog.ReasonEvicted)
	a.takesAnyhow("c")
	c.takes("z1", false)
	c.goesOn(false)
	c.reads()
	a.adoptsFrom("c")
	b.adoptsFrom("c")
	w.agrees()
}

// pastARestoredLog is c with rows past the end of a log that b, up no longer, re-anchored after
// it was restored: c can neither evict b nor adopt its rows.
func pastARestoredLog(t *testing.T) (w *fleetWorld, a, b, c *fleetNode) {
	t.Helper()
	w, a, b, c = fleetOf(t)
	saved := len(w.log.recs)
	for _, node := range []string{"z1", "z2", "z3", "z4", "z5", "z6"} {
		c.takes(node, false)
	}
	b.sync()
	w.restored(saved)
	b.goesOn(false)
	b.takes("z7", false)
	b.sync()
	c.refusedGate("b", statelog.ReasonWrongStream)
	return w, a, b, c
}

// THE LAST NODE GOES ON PAST A RESTORED LOG under the force flag, which names who it gives up,
// and the one that comes back after all writes nothing beside it and takes its rows.
func TestTheLastNodePastARestoredLogGoesOn(t *testing.T) {
	t.Parallel()
	w, _, b, c := pastARestoredLog(t)
	c.staysOut(false, `"b" has already re-anchored`, "another node that counts is up", `stop "b" and re-run here with the force flag`,
		"what was answered from them as applied")
	c.goesOn(true)
	c.takes("z8", false)
	if res, err := b.gates("z9", false, w.op()); err == nil && res.Outcome == statelog.OutcomeApplied {
		w.fails("b, back at a generation c went past, writes beside it")
	}
	b.sync()
	if err := b.reanchors(true); !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("b, whose rows end below the log's, goes past c in turn: %v", err)
	}
	b.adoptsFrom("c")
	c.sync()
	b.takes("z9", false)
	c.sync()
	w.agrees()
}

// NOR IS A PEER THAT WENT ON MEANWHILE PASSED IN SILENCE on a restored log, and this node isn't
// told to evict it there: that log ends before its rows, so it can evict nobody.
//
// Mutation: ask who opened a generation meanwhile on a log built again alone.
func TestAPeerThatOpenedAGenerationMeanwhileOnARestoredLogIsGonePast(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	copied := len(w.log.recs)
	for _, z := range []string{"z1", "z2", "z3"} {
		b.takes(z, false)
	}
	a.sync()
	c.sync()
	w.restored(copied)
	b.goesOn(false)
	w.restored(copied)
	d.takes("b", false)
	in, err := c.inputs(t.Context())
	w.must(err)
	w.log.before = func() {
		// AS A LISTING FROM BEFORE b'S ROW WAS IN IT: a opens the number below c's.
		row := w.register["b"]
		delete(w.register, "b")
		a.goesOn(false)
		w.register["b"] = row
	}
	_, err = statelog.Reanchor(t.Context(), c.reanchorDeps(c.stream(), fleetReset{}), in, fleetGuard(in, false))
	w.log.before = nil
	if !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("c re-anchors (%v) over the generation a opened meanwhile", err)
	}
	c.says(err.Error(), "evict a -confirm a`) on another node that counts", "re-run with the force flag")
	c.goesOn(true)
	c.takes("z4", false)
	a.sync()
	a.adoptsFrom("c")
	d.adoptsFrom("c")
	w.agrees()
}

// WHERE ANOTHER NODE IS UP, it evicts the peer, and no flag is needed.
func TestANodePastARestoredLogGoesOnOnceAnotherEvictedThePeer(t *testing.T) {
	t.Parallel()
	w, a, b, c := pastARestoredLog(t)
	c.staysOut(false, "evict it there")
	a.takes("b", false)
	c.goesOn(false)
	b.refusedGate("z8", statelog.ReasonEvicted)
	a.adoptsFrom("c")
	c.reads("b")
	w.agrees()
}
