package chatlet_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// aGenerationLost is a in generation 1 with rooms 2 and 3, of which the log holds nothing since it was restored once more; b, at the log's
// end in generation 0, has evicted it, and c is away.
func aGenerationLost(t *testing.T) (w *fleetWorld, a, b, c *fleetNode) {
	w, a, b, c = fleetOf(t)
	a.opensRoom(1)
	b.sync()
	c.sync()
	w.goesAway(c)
	keep := len(w.log.recs)
	a.opensRoom(2)
	a.sync()
	w.restored(keep)
	a.build()
	a.goesOn(false)
	a.opensRoom(3)
	a.sync()
	w.restored(keep)
	for _, n := range []*fleetNode{a, b} {
		n.build()
		n.sync()
	}
	w.onlyRuns("b")
	b.takes("a", false)
	b.build()
	b.sync()
	return w, a, b, c
}

// A NODE WHOSE GENERATION THE LOG LOST IS TAKEN BACK BEFORE ANYBODY RE-ANCHORS PAST IT, by the flag that the refusal and its own answer name.
// It goes on with what it alone holds, and gives up what was written since only as told to. Or it comes back without its rows, by the other
// way that is named, and b never stops.
//
// Mutation: in [statelog.ReadmissionBound]'s StandsAt call no generation lost, or leave a at its own where the log lost that.
func TestANodeWhoseGenerationTheLogLostIsTakenBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ writes, without bool }{
		"with its rows": {}, "with its rows, and b wrote since": {writes: true}, "without them": {without: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, _ := aGenerationLost(t)
			if tc.writes {
				b.opensRoom(4)
				b.sync()
			}
			_, err := b.gates("a", true, w.op())
			if refused, is := errors.AsType[*statelog.ReadmissionRefusal](err); !is || !refused.Lost() {
				w.fails("b's readmission of a answers %v, want it refused for the generation that the log lost", err)
			}
			_, err = a.reanchorsAs(true, false, true)
			if err == nil {
				w.fails("a re-anchors although it stands evicted")
			}
			a.says(err.Error(), "a generation that the log lost by a restore", "`crewlet retention readmit a -confirm a -force`", "before that one re-anchors")
			if tc.without {
				a.replaced(nil)
				b.takes("a", true)
				a.sync()
				b.sync()
				if !a.up() || !b.up() {
					w.fails("a stands at %+v and b at %+v, want both up", a.stands(), b.stands())
				}
				w.holdsRooms(a, 1)
				return
			}
			b.takesAnyhow("a")
			b.sync()
			if b.up() {
				w.fails("b goes on beside a, which counts again and stands further: %+v", b.stands())
			}
			if asks := a.asksUnflagged(); tc.writes != (asks != "") {
				w.fails("a answers %q without a flag, want a question only where b wrote since", asks)
			}
			if tc.writes {
				if _, err := a.reanchorsAs(false, false, true); err != nil {
					w.fails("told to discard, a can't re-anchor: %v", err)
				}
			}
			a.sync()
			b.adoptsFrom("a")
			for _, n := range []*fleetNode{a, b} {
				if !n.up() {
					w.fails("%s stands at %+v, want it up", n.id, n.stands())
				}
				w.holdsRooms(n, 1, 2, 3)
			}
		})
	}
}

// aGenerationPassed is a fleet in which b opened generation 1 after a restore, d took its rows and wrote room 3 there, and a, still
// in 0, evicted both and went past that into 2, where it wrote room 4. Unlike in [aGenerationLost], the record of 1 is still on the
// log. Whether d's own rows hold an eviction of it, by b, is inRows. c is gone.
func aGenerationPassed(t *testing.T, inRows bool) (w *fleetWorld, a, d *fleetNode) {
	w, a, b, c := fleetOf(t, "d")
	d = w.nodes[3]
	w.goesAway(c)
	a.opensRoom(1)
	b.sync()
	d.sync()
	saved := len(w.log.recs)
	b.opensRoom(2)
	b.sync()
	w.restored(saved)
	b.goesOn(false)
	d.adoptsFrom("b")
	d.opensRoom(3)
	d.sync()
	b.sync()
	if inRows {
		b.takes("d", false)
		d.sync()
	}
	w.onlyRuns("a")
	a.takes("b", false)
	a.takes("d", false)
	if _, _, done := a.goesOnAnyhow(); !done {
		w.fails("a doesn't go on past generation 1")
	}
	a.opensRoom(4)
	a.sync()
	d.sync()
	return w, a, d
}

// WHERE THE RECORD OF ITS GENERATION IS STILL ON THE LOG it is refused alike, and the way that the refusal names is walked to its
// end: d serves and writes again. What d alone held stays behind in the database that was set aside, as the refusal says.
//
// Mutation: permit it with the flag; leave out that the rows set aside may hold what no other node does.
func TestANodeOfAPassedGenerationComesBackAsItsRefusalSays(t *testing.T) {
	t.Parallel()
	for name, inRows := range map[string]bool{"its rows don't hold its eviction": false, "they do": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, d := aGenerationPassed(t, inRows)
			for _, force := range []bool{false, true} {
				_, err := a.readmissible(t.Context(), "d", force)
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is || refused.Forceable() || !refused.Left() {
					w.fails("a's readmission of d, force %v, answers %v, want it refused for good", force, err)
				}
				a.says(refused.Remedy().Detail, "Stop d, move its replicated database and the `-wal` file beside it aside, and KEEP BOTH: "+
					"what only its rows hold is in no node's rows after that, and the newest of it may be in the `-wal` alone. Start it again, let it take the snapshot of a node that is at the log's "+
					"current generation, and readmit it then. That gives up the usage days that only its rows hold and its own event log no longer has")
			}
			d.replaced(nil)
			d.adoptsFrom("a")
			a.takes("d", true)
			for _, n := range []*fleetNode{d, a} {
				n.sync()
			}
			d.opensRoom(5)
			for _, n := range []*fleetNode{d, a} {
				if n.sync(); !n.up() {
					w.fails("%s stands at %+v, want it up", n.id, n.stands())
				}
				w.holdsRooms(n, 1, 4, 5)
			}
		})
	}
}

// ONCE NOBODY COUNTS PAST ITS GENERATION it goes on with its rows, and the way there is the one that the refusals name: a node that
// stopped, or a new one, evicts the one that went past it, which is gone, and readmits it with the flag. For as long as that one
// counts the flag is refused, whoever is asked. What it wrote is given up then, and it takes no part when it comes back after all.
//
// Mutations: ask nobody who counts; go by who asks; count a row that can't be read for nobody, or once its node is evicted; send the
// node that is evicted to no eviction, or don't say what going on from its rows gives up.
func TestAPassedNodeGoesOnWithItsRowsOnceNobodyCountsPastIt(t *testing.T) {
	t.Parallel()
	passed := func(inRows bool) func(*testing.T) (w *fleetWorld, past, back, behind *fleetNode) {
		return func(t *testing.T) (w *fleetWorld, past, back, behind *fleetNode) {
			w, past, back = aGenerationPassed(t, inRows)
			return w, past, back, nil
		}
	}
	lost := func(t *testing.T) (w *fleetWorld, past, back, behind *fleetNode) {
		w, a, b, c := aGenerationLost(t)
		b.goesOn(false)
		b.opensRoom(4)
		b.sync()
		return w, b, a, c
	}
	for name, tc := range map[string]struct {
		history func(*testing.T) (w *fleetWorld, past, back, behind *fleetNode)
		asks    string  // a new node where empty, or the one left behind
		unread  string  // whose row can't be read: it has to be evicted too
		needs   [2]bool // force and discard, as the reanchor takes them
	}{
		"its generation on the log, asked of a new node":      {history: passed(false)},
		"its eviction in its rows too":                        {history: passed(true)},
		"its generation lost, asked of a new node":            {history: lost, needs: [2]bool{false, true}},
		"its generation lost, asked of one that stopped then": {history: lost, asks: "c", needs: [2]bool{false, true}},
		"its generation lost, and a row that can't be read":   {history: lost, unread: "c", needs: [2]bool{true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, past, back, on := tc.history(t)
			if tc.asks == "" {
				on = w.join("e")
			} else {
				w.nodes = append(w.nodes, on)
				on.build()
			}
			w.onlyRuns(on.id, back.id)
			on.sync()
			judged := func(by *fleetNode, force bool) *statelog.ReadmissionRefusal {
				_, err := by.readmissible(t.Context(), back.id, force)
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is {
					w.fails("%s's readmission of %s, force %v, answers %v, want a refusal", by.id, back.id, force, err)
				}
				return refused
			}
			goneFirst := func(id string) string {
				return fmt.Sprintf("If %[1]q is gone for good, evict it first (`crewlet retention evict %[1]s -confirm %[1]s`) and ask here again", id)
			}
			first := goneFirst(past.id)
			for _, by := range []*fleetNode{on, past} {
				for _, force := range []bool{false, true} {
					refused := judged(by, force)
					if says := refused.Remedy().Detail; !refused.Left() || refused.Forceable() || strings.Contains(says, first) != (by == on) {
						w.fails("%s, force %v, is told %s. %s", by.id, force, refused.Tell(), says)
					}
				}
			}
			// WITH BOTH FLAGS nothing is left to ask it about but its own eviction, or, where the log holds its generation, who went past it.
			told := func(says ...string) {
				t.Helper()
				_, err := back.reanchorsAs(true, false, true)
				if !errors.Is(err, statelog.ErrReanchorRefused) {
					w.fails("evicted, %s re-anchors with %v, want it refused", back.id, err)
				}
				back.says(err.Error(), says...)
			}
			if tc.needs[1] {
				told("It can't go on from its rows", fmt.Sprintf("If %q is gone for good, evict it first", past.id))
			} else {
				told(fmt.Sprintf("%q has re-anchored it past this node", past.id))
			}
			on.takes(past.id, false)
			if tc.unread != "" {
				w.damaged = []string{tc.unread}
				if refused := judged(on, true); !refused.Left() || !strings.Contains(refused.Tell(), "can't be read") ||
					!strings.Contains(refused.Remedy().Detail, goneFirst(tc.unread)) {
					w.fails("beside a row that can't be read, %s is told %s. %s", on.id, refused.Tell(), refused.Remedy().Detail)
				}
				on.takes(tc.unread, false)
			}
			if refused := judged(on, false); !refused.Alone() || !refused.Forceable() || !strings.Contains(refused.Remedy().Detail, "THAT GIVES UP FOR GOOD") {
				w.fails("%s evicted, %s is told %s. %s", past.id, on.id, refused.Tell(), refused.Remedy().Detail)
			}
			told("No node that counts is known to stand past its generation any more", "THAT GIVES UP FOR GOOD")
			on.takesAnyhow(back.id)
			back.sync()
			// THE FLAGS IT TAKES ARE THE ONES THAT THE ANSWER NAMES, and no others.
			for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
				_, err := back.reanchorsAs(flags[0], false, flags[1])
				if (err == nil) != (flags == tc.needs) {
					w.fails("%s re-anchors with force %v and discard %v: %v, want it to take %v", back.id, flags[0], flags[1], err, tc.needs)
				}
				if err == nil {
					break
				}
				if flags == [2]bool{} && !strings.Contains(err.Error(), "-discard") {
					w.fails("%s is told %v, want the flag that it takes named", back.id, err)
				}
			}
			back.sync()
			back.opensRoom(5)
			back.sync()
			on.adoptsFrom(back.id)
			for _, n := range []*fleetNode{back, on} {
				if n.sync(); !n.up() {
					w.fails("%s stands at %+v, want it up", n.id, n.stands())
				}
				w.holdsRooms(n, 1, 2, 3, 5)
			}

			// WHO WENT PAST IT COMES BACK AFTER ALL.
			w.onlyRuns(on.id, back.id, past.id)
			past.sync()
			if past.up() {
				w.fails("%s serves at %+v though the others went past it", past.id, past.stands())
			}
			for _, flags := range [][2]bool{{false, false}, {true, false}, {true, true}} {
				_, err := past.reanchorsAs(flags[0], false, flags[1])
				if !errors.Is(err, statelog.ErrReanchorRefused) {
					w.fails("%s re-anchors with force %v and discard %v: %v, want it refused", past.id, flags[0], flags[1], err)
				}
				past.says(err.Error(), fmt.Sprintf("%q and %q have re-anchored it past this node", back.id, on.id), "Adopt a snapshot from one of them",
					"GIVES UP 2 records that the log holds")
			}
			past.sync()
			if res, err := past.gates("z9", false, w.op()); err == nil || res.Outcome == statelog.OutcomeApplied {
				w.fails("%s's eviction of z9 is %v (%v), want it told that it applies nowhere", past.id, res.Outcome, err)
			}
			for _, n := range []*fleetNode{back, on} {
				if n.sync(); !n.up() || n.rows()["z9"] {
					w.fails("%s stands at %+v with %v, want it up and nothing of what %s wrote", n.id, n.stands(), n.rows(), past.id)
				}
				w.holdsRooms(n, 1, 2, 3, 5)
			}
		})
	}
}

// A READMISSION THAT WOULD HELP NOTHING IS REFUSED WITH THE FLAG TOO: a restore took the record that opened a's generation, and b
// went on past it, over rows that never stood there. What a would open over its own makes b's generation void and the readmission
// with it, while the eviction stays. What each answer names in its place takes a back.
//
// Mutation: in [statelog.ReadmissionBound]'s stoodAt answer false for a generation between the two, in Openings read no record past
// the rows, or count a generation below all of them as one that was left.
func TestNothingTakesBackANodeWhoseGenerationTheLogWentOnWithout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then    func(w *fleetWorld, b *fleetNode)
		trimmed bool   // by it
		asks    string // who is asked, "b" where empty
	}{
		"as it stands":                         {},
		"a trim took the record of it":         {trimmed: true, then: func(w *fleetWorld, b *fleetNode) { w.trimmedTo(b.stands().seq) }},
		"asked of one that has still to apply": {asks: "c"},
		"and the log was deleted since": {then: func(w *fleetWorld, b *fleetNode) {
			w.deleted()
			b.takes("a", false) // nothing on this log shows that it was evicted after all that it read
			b.goesOn(false)
			b.sync()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := aGenerationLost(t)
			b.goesOn(false)
			b.opensRoom(4)
			b.sync()
			if tc.then != nil {
				tc.then(w, b)
			}
			asked := b
			if tc.asks != "" {
				asked = c
			}
			for _, force := range []bool{false, true} {
				_, err := asked.readmissible(t.Context(), "a", force)
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is || refused.Forceable() || !refused.Left() {
					w.fails("%s's readmission of a, force %v, answers %v, want it refused for good", asked.id, force, err)
				}
				asked.says(refused.Tell(), "the log went on without that one", "never stood in 1")
				asked.says(refused.Remedy().Detail, "a readmission doesn't take a back with the rows it has", "KEEP BOTH")
			}
			// Beside b, which runs, a hears that it takes b's rows, or how they are kept; once b is down, the way without its own.
			// NEVER THE READMISSION, which is refused.
			for _, runs := range [][]string{{"a", "b"}, {"a"}} {
				w.onlyRuns(runs...)
				for _, flags := range [][2]bool{{false, false}, {true, false}, {true, true}} {
					if tc.trimmed && len(runs) == 1 && flags[1] {
						continue // the trim took the eviction too: both flags together take a on over what b wrote, while b is down
					}
					_, err := a.reanchorsAs(flags[0], false, flags[1])
					if err == nil {
						w.fails("a re-anchors although it stands evicted")
					}
					w.say("a, beside %v, force %v, discard %v, is told %v", runs[1:], flags[0], flags[1], err)
					if strings.Contains(err.Error(), "retention readmit a") {
						w.fails("a is told to be readmitted: %v", err)
					}
					if len(runs) == 1 && flags[1] {
						a.says(err.Error(), "a may not be readmitted", "KEEP BOTH")
					}
				}
			}
			w.onlyRuns("b")

			// THE WAY THAT EACH OF THEM NAMES.
			a.replaced(nil)
			a.adoptsFrom("b")
			b.takes("a", true)
			a.sync()
			b.sync()
			if !a.up() || !b.up() {
				w.fails("a stands at %+v and b at %+v, want both up", a.stands(), b.stands())
			}
			a.opensRoom(5)
			a.sync()
			b.sync()
			w.holdsRooms(b, 1, 4, 5)
			w.holdsRooms(a, 1, 4, 5)
		})
	}
}

// olderThanItsOpening is b, evicted, whose row in the register is from before the generation that it opened, or is none, and a, which went on
// past that one from the rows before it and has written since.
func olderThanItsOpening(t *testing.T, row bool) (w *fleetWorld, a, b *fleetNode) {
	w, a, b, c := fleetOf(t)
	w.goesAway(c)
	a.opensRoom(1)
	a.sync()
	b.sync()
	keep, before := len(w.log.recs), w.register["b"]
	b.opensRoom(2)
	b.sync()
	w.restored(keep)
	w.onlyRuns("b")
	b.build()
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b doesn't open generation 1: %s", said)
	}
	b.opensRoom(3)
	b.sync()
	w.onlyRuns("a")
	a.build()
	a.takes("b", false)
	if said, _, done := a.goesOnAnyhow(); !done || a.stands().gen != 2 {
		w.fails("a stands at %+v, want it in generation 2: %s", a.stands(), said)
	}
	a.opensRoom(4)
	a.sync()
	if delete(w.register, "b"); row {
		w.register["b"] = before
	}
	return w, a, b
}

// NOR WHERE ITS ROW IS FROM BEFORE ITS OWN GENERATION, or is gone: what b opened stands on the log, and by the older row it would go through
// with the flag, by none without it. With a evicted, which went past it, the flag takes it back and says what that gives up.
//
// Mutations: judge it by its row alone; leave out a node with no row.
func TestANodeIsntTakenBackByARowFromBeforeItsGeneration(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]bool{"an older row": true, "no row": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, _ := olderThanItsOpening(t, row)
			for _, force := range []bool{false, true} {
				_, err := a.readmissible(t.Context(), "b", force)
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is || !refused.Left() {
					w.fails("a's readmission of b, force %v, answers %v, want it refused for good", force, err)
				}
				a.says(refused.Tell(), "by the record it opened generation 1 with", "the log went on without that one", `"a" counts and went past it`)
			}
			d := w.join("d")
			d.sync()
			d.takes("a", false)
			_, err := d.readmissible(t.Context(), "b", false)
			refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
			if !is || !refused.Alone() {
				w.fails("d's readmission of b answers %v, want the flag asked for", err)
			}
			d.says(refused.Remedy().Detail, "THAT GIVES UP FOR GOOD what was written in the generations after 1")
			d.takesAnyhow("b")
		})
	}
}

// ONE THAT RUNS WITH AN EMPTY DATABASE SINCE, where no row says any more what it had read, is refused by what it opened too, which it has
// nothing of. It's no dead end: evicted or not it takes a's snapshot by itself, and then it's taken back without the flag.
//
// Mutation: go by the opening whatever its row says.
func TestANodeThatLostWhatItOpenedIsTakenBackOnceItHasTheSnapshot(t *testing.T) {
	t.Parallel()
	w, a, b := olderThanItsOpening(t, false)
	w.onlyRuns("a", "b")
	b.replaced(nil)
	b.publish()
	if at := w.register["b"]; at.stood != (coord.StoodIn{}) || at.gen != 0 {
		w.fails("b's row is %+v, want an empty database's, which says nothing of what it had read", at)
	}
	_, err := a.readmissible(t.Context(), "b", true)
	if refused, is := errors.AsType[*statelog.ReadmissionRefusal](err); !is || !refused.Left() {
		w.fails("a's readmission of b answers %v, want it refused by the generation that b opened", err)
	}
	b.adoptsFrom("a")
	a.takes("b", true)
	b.opensRoom(5)
	b.sync()
	a.sync()
	b.runs()
	w.holdsRooms(a, 1, 4, 5)
}

// WHO OPENED THE GENERATION THAT STANDS OPEN IS IN IT, whatever its row says: no flag takes b back.
//
// Mutation: judge it by its row alone.
func TestWhoOpenedTheOpenGenerationIsTakenBackWithoutTheFlag(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.goesAway(c)
	a.opensRoom(1)
	a.sync()
	b.sync()
	keep, before := len(w.log.recs), w.register["b"]
	b.opensRoom(2)
	b.sync()
	w.restored(keep)
	w.onlyRuns("b")
	b.build()
	if said, _, done := b.goesOnAnyhow(); !done {
		w.fails("b doesn't open generation 1: %s", said)
	}
	a.build()
	a.adoptsFrom("b")
	a.sync()
	w.onlyRuns("a")
	a.takes("b", false)
	w.register["b"] = before
	a.takes("b", true)
	b.build()
	b.sync()
	b.opensRoom(3)
	b.sync()
	a.sync()
	w.holdsRooms(a, 1, 2, 3)
}

// ONE THAT THE LOG WENT THROUGH IS TAKEN BACK: a's generation is the one that b's was opened over, whether or not another lies between
// a's own and b's by now, and what a's rows alone hold goes on.
//
// Mutation: in [statelog.ReadmissionBound]'s stoodAt take every generation below the newest for one that was left.
func TestANodeOfAGenerationThatTheLogWentThroughIsTakenBack(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]bool{"one back": false, "two back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.opensRoom(1)
			b.sync()
			w.goesAway(c)
			keep := len(w.log.recs)
			a.opensRoom(2)
			a.sync()
			b.sync()
			w.restored(keep)
			for _, n := range []*fleetNode{a, b} {
				n.build()
				n.sync()
			}
			d := w.join("d")
			d.sync()
			d.takes("a", false)
			b.sync()
			w.onlyRuns("b", "d")
			b.goesOnAnyhow()
			if again {
				b.opensRoom(4)
				b.sync()
				w.restored(len(w.log.recs) - 1)
				b.build()
				b.goesOn(false)
			}
			b.sync()
			past, err := b.readmissible(t.Context(), "a", true)
			if err != nil || len(past) != 1 || !past[0].Forceable() || past[0].Untold() {
				w.fails("b's readmission of a goes past %v / %v, want the generation alone", past, err)
			}
		})
	}
}

// A NODE IN A LOST GENERATION ISN'T TAKEN BACK WHILE ONE THAT COUNTS STANDS FURTHER ON, whether or not the log holds that one's
// generation: what it wrote there would be void. The refusal names both ways, and both get there. ONE WHOSE ROW CAN'T BE READ may
// stand there too, and to evict it is how somebody says that it's gone.
//
// Mutations: ask who counts only where the log went past the generation; leave out the row that can't be read, or the node that is
// asked; count one that was evicted; forget what a lost generation skipped once the next one was opened over it.
func TestNobodyIsTakenBackIntoALostGenerationBesideOneFurtherOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unread bool // d's row can't be read
		goesOn bool // d comes back and goes on, or is gone for good
	}{
		"which is gone for good":     {},
		"whose row can't be read":    {unread: true},
		"which comes back, first on": {goesOn: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			b.sync()
			d.sync()
			keep := len(w.log.recs)
			lastOne := func(n *fleetNode, lost, wrote int, gen uint32) {
				t.Helper()
				w.onlyRuns(n.id)
				n.opensRoom(lost)
				n.sync()
				w.restored(keep)
				n.build()
				if said, _, done := n.goesOnAnyhow(); !done || n.stands().gen != gen {
					w.fails("%s stands at %+v, want it in generation %d: %s", n.id, n.stands(), gen, said)
				}
				n.opensRoom(wrote)
				n.sync()
				w.restored(keep)
				for _, n := range w.nodes {
					n.build()
				}
			}
			lastOne(a, 2, 3, 1)
			w.onlyRuns("d")
			d.sync()
			d.takes("a", false)
			d.build()
			d.sync()
			lastOne(d, 5, 4, 2)
			w.onlyRuns("b")
			b.sync()
			b.takes("a", false)
			b.build()
			b.sync()
			if tc.unread {
				w.damaged = []string{"d"}
			}
			asks := func(by *fleetNode, force bool) *statelog.ReadmissionRefusal {
				t.Helper()
				_, err := by.readmissible(t.Context(), "a", force)
				refused, is := errors.AsType[*statelog.ReadmissionRefusal](err)
				if !is || !refused.Lost() {
					w.fails("%s's readmission of a, force %v, answers %v, want it refused over the lost generation", by.id, force, err)
				}
				return refused
			}
			first := "If \"d\" is gone for good, evict it first (`crewlet retention evict d -confirm d`) and ask here again"
			for _, force := range []bool{false, true} {
				if refused := asks(b, force); !refused.Left() || refused.Forceable() || !strings.Contains(refused.Remedy().Detail, first) {
					w.fails("b, force %v, is told %s. %s", force, refused.Tell(), refused.Remedy().Detail)
				}
			}
			if tc.goesOn {
				w.damaged = nil
				if refused := asks(d, true); !refused.Left() || strings.Contains(refused.Remedy().Detail, "gone for good") ||
					!strings.Contains(refused.Remedy().Detail, `Re-anchor the log first on "d"`) {
					w.fails("d is told %s. %s", refused.Tell(), refused.Remedy().Detail)
				}
				w.onlyRuns("d")
				d.sync()
				if said, _, done := d.goesOnAnyhow(); !done {
					w.fails("d doesn't go on: %s", said)
				}
				d.sync()
				w.onlyRuns("b", "d")
				b.adoptsFrom("d")
				for _, n := range []*fleetNode{b, d} {
					if n.sync(); !n.up() {
						w.fails("%s stands at %+v, want it up", n.id, n.stands())
					}
					w.holdsRooms(n, 1, 4, 5)
				}
				past, err := b.readmissible(t.Context(), "a", true)
				if refused, is := errors.AsType[*statelog.ReadmissionRefusal](err); !is || !refused.Left() {
					w.fails("with d further on, b's readmission of a by the flag goes past %+v and answers %v", past, err)
				}
				return
			}
			b.takes("d", false)
			b.build()
			b.sync()
			if refused := asks(b, false); refused.Left() || !refused.Forceable() || !strings.Contains(refused.Remedy().Detail, "THAT HAS A PRICE") {
				w.fails("d evicted, b is told %s. %s", refused.Tell(), refused.Remedy().Detail)
			}
			b.takesAnyhow("a")
			w.onlyRuns("a")
			a.sync()
			if said, _, done := a.goesOnAnyhow(); !done {
				w.fails("a doesn't go on: %s", said)
			}
			a.sync()
			w.onlyRuns("a", "b")
			b.adoptsFrom("a")
			for _, n := range []*fleetNode{a, b} {
				if n.sync(); !n.up() {
					w.fails("%s stands at %+v, want it up", n.id, n.stands())
				}
				w.holdsRooms(n, 1, 2, 3)
			}
		})
	}
}
