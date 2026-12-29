package chatlet_test

import (
	"slices"
	"strings"
	"testing"
)

// goesOnAsking is n's re-anchor that asks for the discard flag alone, saying says, and is done with it.
func (n *fleetNode) goesOnAsking(says ...string) {
	n.w.t.Helper()
	n.staysOutUnasked(append(says, "discard flag")...)
	if _, err := n.reanchorsAs(false, false, true); err != nil {
		n.w.fails("%s can't re-anchor with the discard flag: %v", n.id, err)
	}
	n.sync()
}

// A RECORD GIVEN UP ONCE IS ASKED ABOUT AGAIN WHEN A RESTORE BRINGS IT BACK, however these rows came to lack it: the restore
// may be the one that was meant to. WHILE THE LOG HOLDS THE RECORD THAT SAYS SO nobody is asked again, neither the node that
// answered nor one that took its rows.
//
// Mutations: pass over what a reanchor's rows went on without, where that one is over and skipped no generation; ask
// although its record stands.
func TestWhatWasGivenUpIsAskedAboutAgainOnceItIsBack(t *testing.T) {
	t.Parallel()
	for name, staged := range map[string]func(a *fleetNode) (back func(), says []string){
		"a trim had taken it": func(a *fleetNode) (func(), []string) {
			w := a.w
			for z := range 3 {
				a.opensRoom(z)
			}
			a.sync()
			whole := w.logCopy()
			w.trimmedTo(2)
			a.replaced(nil)
			a.goesOn(true) // without 1
			w.comesBack(whole, 1, 1)
			a.goesOnAsking("at sequence 1,")
			return func() { w.comesBack(whole, 3, 1) },
				[]string{`holds 1 record by "a" given up when generation`, "at sequence 1,"}
		},
		"it was past the end of another history": func(a *fleetNode) (func(), []string) {
			w := a.w
			for z := range 8 {
				a.opensRoom(z)
			}
			a.sync()
			w.again(7)
			a.goesOn(false) // at 8
			whole := w.logCopy()
			w.again(3)
			a.goesOn(false)
			a.replaced(nil)
			a.goesOn(true)
			w.comesBack(whole, 8, 1)
			a.goesOnAsking("at sequence 8,") // without 4 to 7
			w.comesBack(whole, 3, 1)
			a.goesOnUnasked()
			// Not from 6 on: the rows end at 5 by then, and a node whose next record is there reads on unasked.
			return func() { w.comesBack(whole, 8, 7) },
				[]string{`holds 1 record by "a" given up when generation`, "at sequence 7,"}
		},
	} {
		for who, i := range map[string]int{", and it answered": 0, ", and it took the rows of the one that did": 1} {
			t.Run(name+who, func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, n := w.nodes[0], w.nodes[i]
				back, says := staged(a)
				if n != a {
					n.replaced(a.copied())
				}
				a.opensRoom(20)
				n.sync()
				w.again(len(w.log.recs) - 1)
				n.goesOnUnasked() // the record that gives it up is on the log
				if n != a {
					a.replaced(n.copied())
				}
				back()
				a.staysOutUnasked(append(says, "discard flag")...)
				if plan, err := a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil {
					w.fails("with both flags a's answer is %+v (%v), want what it gives up", plan, err)
				}
			})
		}
	}
}

// WHAT AN EVICTED NODE WROTE BEFORE ITS EVICTION IS ASKED ABOUT where these rows lack it and hold the eviction of another
// history: it was accepted, and nobody who goes on from them applies it. What it wrote after its eviction was refused, and a
// node that was taken back on this log wrote what counts, so neither is asked about.
//
// Mutations: name no evicted writer's; go by the eviction alone, whenever it was; leave a readmission on the log out; name
// what an evicted node wrote behind a reanchor that a trim took, or that is over.
func TestWhatAnEvictedNodeWroteBeforeIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ takenBack bool }{"evicted in another history": {}, "taken back on this one": {true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 5 {
				a.opensRoom(z)
			}
			b.sync()
			if tc.takenBack {
				a.gone(b, false)
				a.gone(b, true)
				b.sync()
			}
			b.opensRoom(5)
			a.sync()
			whole := w.logCopy()
			w.again(1)
			a.goesOn(false)
			a.gone(b, false)
			w.nodes = w.nodes[:1]
			w.comesBack(whole, len(whole.recs), 1)
			a.goesOnUnasked() // its rows hold all of it
			whole = w.logCopy()
			w.again(1)
			a.goesOn(false)
			a.replaced(nil)
			a.goesOn(true) // without all but 1
			w.comesBack(whole, len(whole.recs), 5)
			_, err := a.reanchorsAs(true, false, false)
			if tc.takenBack {
				if err != nil {
					w.fails("b wrote it once it was taken back, and a is asked: %v", err)
				}
				a.sync()
				a.hasRooms("room-0", "room-4", "room-5")
				return
			}
			if err == nil {
				w.fails("a goes on by the force flag alone, without b's room: it holds %v", a.rooms())
			}
			a.says(err.Error(), `holds 1 record by "b" that this node's rows lack`, "stored before the eviction",
				"at sequence 6,", "discard flag")
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil || plan.Discarded == nil || plan.Discarded.Seq != 6 {
				w.fails("with both flags a's answer is %+v (%v), want the record at 6 given up", plan, err)
			}
			a.sync()
			a.hasRooms("room-0", "room-4")
		})
	}
	for name, copied := range map[string]int{"a trim took both reanchors": 1, "it lies where one was": 6} {
		t.Run("it wrote after its eviction, and "+name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 5 {
				a.opensRoom(z)
			}
			b.sync()
			a.gone(b, false)
			b.writesUnread(5) // at 7, not having read that
			w.nodes = w.nodes[:1]
			a.opensRoom(6)
			a.sync()
			whole := w.logCopy()
			w.again(copied)
			a.goesOn(false)
			ends := 8
			if copied == 1 { // Without rows a would be asked about its own room too.
				a.replaced(nil)
				a.goesOn(true)
				ends = 7
			}
			w.comesBack(whole, ends, 7) // a trim took the eviction itself
			if _, err := a.reanchorsAs(true, false, false); err != nil {
				w.fails("b's record was refused by everybody, and a is asked about it: %v", err)
			}
			a.sync()
			if slices.Contains(a.rooms(), "room-5") {
				w.fails("a holds %v, with the room that b opened once it was evicted", a.rooms())
			}
		})
	}
}

// A RECORD IS NAMED ONCE where two reasons leave it out: an earlier reanchor gave it up, and the node that wrote it was evicted
// afterwards.
//
// Mutation: name what an evicted node wrote before whether or not it was given up.
func TestWhatWasGivenUpOfOneThatIsEvictedIsNamedOnce(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for z := range 6 {
		a.opensRoom(z)
	}
	b.opensRoom(6) // at 7
	a.opensRoom(7)
	a.sync()
	w.again(7)
	a.goesOn(false) // at 8
	whole := w.logCopy()
	w.again(3)
	a.goesOn(false)
	w.nodes = w.nodes[:1]
	a.replaced(nil)
	a.goesOn(true)
	w.comesBack(whole, 8, 1)
	a.goesOnAsking("at sequence 8,") // without 4 to 7
	w.comesBack(whole, 3, 1)
	a.goesOnUnasked()
	a.gone(b, false)
	w.comesBack(whole, 8, 7)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("a goes on without b's room and nobody is asked: it holds %v", a.rooms())
	}
	a.says(err.Error(), `holds 1 record by "b" given up when generation`, "at sequence 7,", "discard flag")
	if strings.Contains(err.Error(), "stored before the eviction") {
		w.fails("a is asked twice about b's room: %v", err)
	}
}

// WHAT ONE THAT WAS EVICTED IN ANOTHER HISTORY WROTE IN A GENERATION OF ITS OWN IS NAMED ONCE, as of a generation that this
// reanchor skips. That eviction wasn't made over the generation, so it is asked about.
//
// Mutation: name what an evicted node wrote before whichever generation it is of.
func TestTheGenerationOfOneEvictedInAnotherHistoryIsNamedOnce(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(0)
	b.opensRoom(1) // at 2, and a hasn't read it
	b.sync()
	w.again(1)
	b.goesOn(false) // at 2
	for z := range 3 {
		b.opensRoom(2 + z)
	}
	whole := w.logCopy()
	w.nodes = w.nodes[:1]
	delete(w.register, "b") // which would hold a back
	w.again(1)
	a.gone(b, false) // at 2
	if at := a.runner.Committed().Seq; at != 2 {
		w.fails("a's rows end at %d, want its eviction of b at 2 in them", at)
	}
	w.comesBack(whole, 5, 4)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("a goes on without what b wrote in its generation, and nobody is asked: it holds %v", a.rooms())
	}
	a.says(err.Error(), `holds 2 records by "b" that this node's rows don't, in generations this reanchor skips`, "discard flag")
	if strings.Contains(err.Error(), "stored before the eviction") {
		w.fails("a is asked twice about what b wrote: %v", err)
	}
	if _, err := a.reanchorsAs(true, false, true); err != nil {
		w.fails("a can't go on with both flags: %v", err)
	}
}

// gone is n's eviction of m, or its readmission, which has to land, and n's applier after it.
func (n *fleetNode) gone(m *fleetNode, back bool) {
	n.w.t.Helper()
	if _, err := n.gates(m.id, back, n.w.op()); err != nil {
		n.w.fails("%s can't evict %s, or take it back: %v", n.id, m.id, err)
	}
	n.sync()
}
