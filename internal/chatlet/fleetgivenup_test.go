package chatlet_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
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

// THE QUESTION NAMES THE LOG ITSELF FIRST while that is whole from its beginning: a node alone, its database moved aside, reads
// all of it there with no flag. Past a trim it names another node.
//
// Mutation: name another node alone.
func TestALogThatIsWholeGivesBackWhatWasGivenUp(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 4 {
		a.opensRoom(z)
	}
	a.sync()
	whole := w.logCopy()
	w.trimmedTo(3)
	a.replaced(nil)
	a.goesOn(true) // without 1 and 2
	w.comesBack(whole, 2, 1)
	a.goesOnAsking("at sequence 2,")
	w.comesBack(whole, 4, 2)
	a.staysOutUnasked("given up when generation", "another data node that isn't evicted", "gives up what only this node's rows hold")
	w.comesBack(whole, 4, 1)
	a.staysOutUnasked("given up when generation", "reads the log from its beginning", "gives up what only this node's rows hold")
	a.startsEmpty()
	if a.sync(); !a.up() {
		w.fails("a, its database moved aside, doesn't go on by the log")
	}
	a.hasRooms("room-0", "room-1", "room-2", "room-3")
}

// breaksAt is a log whose broker stops answering for the record at seq.
type breaksAt struct {
	statelog.StandingLog
	seq uint64
}

func (l breaksAt) At(ctx context.Context, seq uint64) (string, []byte, time.Time, bool, error) {
	if seq == l.seq {
		return "", nil, time.Time{}, false, errors.New("the broker doesn't answer")
	}
	return l.StandingLog.At(ctx, seq)
}

// A COUNT THAT AN ERROR STOPPED SAYS "AT LEAST", so what it found by then isn't taken for all there is.
//
// Mutation: hand it on as it is.
func TestACountThatAnErrorStoppedIsNoWholeOne(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 5 {
		a.opensRoom(z)
	}
	a.sync()
	whole := w.logCopy()
	w.trimmedTo(4)
	a.replaced(nil)
	a.goesOn(true) // without 1 to 3
	w.comesBack(whole, 3, 1)
	a.goesOnAsking("at sequence 3,")
	w.comesBack(whole, 5, 1)
	in, err := a.inputs(t.Context())
	w.must(err)
	if in.Behind.GivenUp.Records != 3 || in.Behind.GivenUp.AtLeast {
		w.fails("a counts %+v, want 3 records given up", in.Behind.GivenUp)
	}
	d := chatlet.Domain{}
	cut, err := statelog.Behind(t.Context(), d, d.Stream(), chatlet.GenerationRecord{}, breaksAt{w.standing(), 2}, in)
	if err == nil || cut.GivenUp.Records != 1 || !cut.GivenUp.AtLeast {
		w.fails("stopped at 2 a counts %+v (%v), want at least 1", cut.GivenUp, err)
	}
}

// WHAT A REANCHOR THAT THE LOG STILL SHOWS LEFT OUT IS NOT ASKED ABOUT, though a later one gave it up as well, whose own
// record a restore took: everybody refused it, or it was asked about when that one was made.
//
// Mutation: go by the reanchors that are over alone.
func TestWhatAReanchorOnTheLogLeftOutIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		writes  func(a, b *fleetNode)
		shorter int
	}{
		"nobody accepted it": {func(a, b *fleetNode) {
			a.goesOn(false)   // at 4
			b.writesUnread(5) // at 5, not having read that
		}, 5},
		"it was asked about then": {func(a, b *fleetNode) {
			b.opensRoom(5) // at 4
			a.goesOnAsking("at sequence 4,")
		}, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 3 {
				a.opensRoom(z)
			}
			b.sync()
			a.opensRoom(3) // at 4
			a.sync()
			w.restored(3)
			a.build()
			a.sync()
			w.nodes = w.nodes[:1]
			delete(w.register, "b")
			tc.writes(a, b)
			a.opensRoom(6) // at 6
			a.sync()
			whole := w.logCopy()
			w.again(tc.shorter)
			a.goesOnAsking(fmt.Sprintf("at sequence %d,", tc.shorter)) // the first reanchor's record may be gone
			w.comesBack(whole, 6, 1)
			a.goesOnUnasked()
			a.hasRooms("room-0", "room-1", "room-2", "room-3", "room-6")
		})
	}
}

// asksOnceMore is n, whose rows hold b evicted by another history than the log's, stopped before it read on from a reanchor
// that the log then loses. That one was made on a copy from record from to record to, and a copy from record back to 9 is on
// the log since: b's records on it are 7 and 9, the second room-5.
func (n *fleetNode) asksOnceMore(b *fleetNode, to int, from, back uint64) {
	w := n.w
	w.t.Helper()
	n.opensRoom(9) // at 6
	n.sync()
	w.restored(5)
	n.build()
	n.sync()
	w.nodes = []*fleetNode{n, b}
	delete(w.register, "c")
	n.goesOn(false) // its record is at 6 now
	b.beat(true, map[string]bool{n.id: true})
	b.opensRoom(8)
	n.opensRoom(6)
	b.opensRoom(5)
	n.sync()
	whole := w.logCopy()
	w.nodes = []*fleetNode{n}
	delete(w.register, b.id)
	w.again(1)
	n.goesOn(false)
	n.gone(b, false)
	n.replaced(nil)
	n.goesOn(true)
	w.comesBack(whole, to, from)
	if plan, err := n.reanchorsAs(true, false, true); err != nil || plan.Case != statelog.ReanchorPassed {
		w.fails("%s re-anchors as %q (%v), want it past what it hasn't read", n.id, plan.Case, err)
	}
	w.nodes = nil
	w.comesBack(whole, 9, back)
	w.nodes = []*fleetNode{n}
	n.build()
}

// goesOnFrom is n's reanchor of case which without a flag, from rows that end at seq.
func (n *fleetNode) goesOnFrom(seq int, which statelog.ReanchorCase) {
	n.w.t.Helper()
	if at := n.stands().seq; at != uint64(seq) {
		n.w.fails("%s stands at %d, want %d", n.id, at, seq)
	}
	if plan, err := n.reanchorsAs(false, false, false); err != nil || plan.Case != which {
		n.w.fails("%s re-anchors as %q without a flag (%v), want %q", n.id, plan.Case, err, which)
	}
}

// WHAT A NODE WROTE THAT THESE ROWS HOLD EVICTED IS ASKED ABOUT where they lack it and nothing on the log proves that it was
// refused: before an eviction of another history, after a readmission that they never read, or right after an eviction that a
// trim took. A node that was taken back on this log wrote what these rows apply, so nobody is asked about that.
//
// Mutations: name no evicted writer's; name what the log proves was refused; go by the instant of the eviction; leave a
// readmission on the log out; name what an evicted node wrote behind a reanchor that a trim took, or that is over; ask again
// where a repeated reanchor had asked nothing.
func TestWhatAnEvictedNodeWroteIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ takenBack, damaged bool }{
		"evicted in another history":                            {},
		"evicted in another history, and its row can't be read": {damaged: true},
		"taken back on this one":                                {takenBack: true},
	} {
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
			if tc.takenBack {
				if _, err := a.reanchorsAs(true, false, false); err != nil {
					w.fails("b wrote it once it was taken back, and a is asked: %v", err)
				}
				a.sync()
				a.hasRooms("room-0", "room-4", "room-5")
				return
			}
			if tc.damaged {
				// EACH OF THE TWO IS ASKED BY ITSELF, for its own flag, and the answer names both.
				w.damaged = []string{"b"}
				a.staysOutUnasked(`by "b" (evicted at `, "at sequence 6,", "discard flag")
				_, err := a.reanchorsAs(false, false, true)
				if err == nil {
					w.fails("a goes on by the discard flag alone, and nobody can say how far b had read")
				}
				a.says(err.Error(), "b's row in the positions register can't be read", "force flag")
				plan, err := a.reanchorsAs(true, false, true)
				if err != nil || plan.Discarded == nil || plan.Discarded.Seq != 6 || !slices.Equal(plan.Unread, w.damaged) {
					w.fails("with both flags a's answer is %+v (%v), want b's record and its row named", plan, err)
				}
				a.sync()
			} else {
				a.goesOnWithoutTheEvicted("at sequence 6,")
			}
			a.hasRooms("room-0", "room-4")
		})
	}
	for name, tc := range map[string]struct {
		copied int
		first  uint64 // of the log that is back: the eviction is at 6
	}{
		"that a trim took, and these rows lack it":            {1, 7},
		"that a trim took, and these rows had read it":        {6, 7},
		"that the log begins with, so that nothing proves it": {1, 6},
	} {
		t.Run("it wrote after an eviction "+name, func(t *testing.T) {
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
			w.again(tc.copied)
			a.goesOn(false)
			ends := 8
			if tc.copied == 1 { // Without rows a would be asked about its own room too.
				a.replaced(nil)
				a.goesOn(true)
				ends = 7
			}
			w.comesBack(whole, ends, tc.first)
			_, err := a.reanchorsAs(true, false, false)
			if tc.copied == 1 {
				if err == nil {
					w.fails("a goes on by the force flag alone, without b's record, and nothing shows that it was refused")
				}
				a.says(err.Error(), `1 record by "b" stored before it`, `hold "b" (evicted at `, "may have been refused",
					"at sequence 7,", "discard flag")
				_, err = a.reanchorsAs(true, false, true)
			}
			if err != nil {
				w.fails("a can't go on: %v", err)
			}
			a.sync()
			if slices.Contains(a.rooms(), "room-5") {
				w.fails("a holds %v, with the room that b opened once it was evicted", a.rooms())
			}
		})
	}
	t.Run("it wrote after an eviction that the log proves", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b")
		a, b := w.nodes[0], w.nodes[1]
		for z := range 5 {
			a.opensRoom(z)
		}
		a.sync()
		w.again(4)
		a.goesOn(false) // its record, at 5, says who counts from there on
		b.adopts(a)
		a.gone(b, false)
		b.writesUnread(5) // at 7, not having read that
		w.nodes = w.nodes[:1]
		whole := w.logCopy()
		w.again(1)
		a.goesOn(false)
		a.replaced(nil)
		a.goesOn(true)
		w.comesBack(whole, 7, 5)
		if _, err := a.reanchorsAs(true, false, false); err != nil {
			w.fails("everybody refused b's record, and a is asked: %v", err)
		}
		a.sync()
		if slices.Contains(a.rooms(), "room-5") {
			w.fails("a holds %v, with the room that b opened once it was evicted", a.rooms())
		}
	})
	t.Run("a repeated reanchor names it once, though these rows went on without it", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b")
		a, b := w.nodes[0], w.nodes[1]
		for z := range 5 {
			a.opensRoom(z)
		}
		b.sync()
		a.asksOnceMore(b, 9, 8, 1)
		a.staysOutUnasked("again that a trim had removed", "at sequence 9,")
		in, err := a.inputs(t.Context())
		if w.must(err); in.Behind.Evicted.Records != 1 || in.Behind.Evicted.Newest.Seq != 9 {
			w.fails("a's rows end at %d, and it asks about %+v as an evicted node's, want 9 alone", in.Position, in.Behind.Evicted)
		}
	})
	for name, stands := range map[string]int{"which these rows had read": 6, "which these rows go on to": 4} {
		// NOBODY IS ASKED OF A LOG THAT THESE ROWS READ ALL OF, though the reanchor of an abandoned generation is repeated.
		t.Run("a reanchor that asked nothing is repeated, over a record "+name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			for z := range 3 {
				a.opensRoom(z)
			}
			b.sync()
			c.sync()
			_, _ = a.gates("b", false, w.op()) // at 4
			c.sync()
			b.writesUnread(5) // at 5, not having read that
			a.sync()
			a.opensRoom(6) // at 6
			a.sync()
			if stands == 6 {
				c.sync()
			}
			a.opensRoom(7) // at 7
			a.sync()
			w.nodes = []*fleetNode{a}
			w.restored(6)
			a.build()
			a.sync()
			a.goesOn(false) // its record is at 7
			w.trimmedTo(5)
			w.nodes = []*fleetNode{c}
			_, _ = c.gates("a", false, w.op())
			whole := w.logCopy()
			c.goesOnFrom(stands, statelog.ReanchorAbandoned)
			w.nodes = nil // c stopped before it read on
			w.comesBack(whole, len(whole.recs), 5)
			w.nodes = []*fleetNode{c}
			c.build()
			c.goesOnFrom(stands, statelog.ReanchorRepeated)
			c.sync()
			if !c.up() || slices.Contains(c.rooms(), "room-5") {
				w.fails("c goes on: %v, holding %v, want it to without the room that b opened once it was evicted", c.up(), c.rooms())
			}
		})
	}
	t.Run("it was taken back while these rows were away", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b", "c")
		a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
		a.opensRoom(0)
		b.sync()
		c.sync()
		a.gone(b, false) // at 2, the last that a reads
		c.gone(b, true)
		b.sync()
		b.opensRoom(1) // at 4
		c.sync()
		w.trimmedTo(4)
		w.nodes = w.nodes[:1]
		delete(w.register, "b")
		delete(w.register, "c")
		a.goesOnWithoutTheEvicted("at sequence 4,")
	})
}

// NO ROOM GOES WITHOUT AN ANSWER HAVING NAMED ITS RECORD, whichever history took b's eviction, its readmission or the order of
// the two from a's rows: somebody was told that b's room is applied, so a holds it or is asked about it.
//
// Mutations: go by the eviction that these rows hold; by the instants, which two brokers' clocks don't order; by a gate that a
// reanchor went past; ask no more where the reanchor is repeated.
func TestNoRoomOfAnEvictedNodeGoesUnnamed(t *testing.T) {
	t.Parallel()
	const room = "room-5" // b's
	type world struct {
		*fleetWorld
		a, b, c *fleetNode
	}
	leaves := func(w world, left ...*fleetNode) {
		for _, n := range w.nodes {
			if !slices.Contains(left, n) {
				delete(w.register, n.id)
			}
		}
		w.nodes = left
	}
	// alone is a on the log that lost all but its first record, once with its rows and once without any.
	alone := func(w world, evicts bool) {
		whole := w.logCopy()
		leaves(w, w.a)
		w.log.last = time.Time{}
		w.again(1)
		w.a.goesOn(false)
		if evicts {
			w.a.gone(w.b, false)
			w.comesBack(whole, len(whole.recs), 1)
			w.a.goesOnUnasked()
			whole = w.logCopy()
			w.again(1)
			w.a.goesOn(false)
		}
		w.a.replaced(nil)
		w.a.goesOn(true)
		w.comesBack(whole, 6, 5)
	}
	clock := func(ahead time.Duration) func(world) {
		return func(w world) {
			w.log.skew = ahead
			w.b.opensRoom(5) // at 6
			w.log.skew = 0
			w.a.sync()
			alone(w, true)
		}
	}
	away := func(first int) func(world) {
		return func(w world) {
			w.a.gone(w.b, false) // at 6, the last that a reads
			w.c.sync()
			w.c.gone(w.b, true)
			w.b.sync()
			w.b.opensRoom(5) // at 8
			w.c.sync()
			whole := w.logCopy()
			leaves(w, w.a)
			w.again(5)
			w.a.goesOn(false)
			w.comesBack(whole, 8, uint64(first))
		}
	}
	for name, tc := range map[string]struct {
		lives func(w world)
		at    int
	}{
		"both brokers' clocks agree":              {clock(0), 6},
		"the first one's was ahead":               {clock(5 * time.Second), 6},
		"it was minutes ahead":                    {clock(3 * time.Minute), 6},
		"taken back while a was away":             {away(8), 8},
		"and the log still shows the readmission": {away(6), 8},
		"b wrote on the longer log once it is back": {func(w world) {
			whole := w.logCopy()
			leaves(w, w.a)
			w.again(1)
			w.a.goesOn(false)
			w.a.gone(w.b, false)
			leaves(w, w.b, w.c)
			w.comesBack(whole, 5, 1)
			w.b.build()
			w.b.sync()
			w.b.opensRoom(5) // at 6
			w.b.sync()
			w.trimmedTo(6)
			leaves(w, w.a)
			w.a.build()
			w.a.sync()
		}, 6},
		"a longer copy brought it back once a had been asked": {func(w world) { w.a.asksOnceMore(w.b, 7, 6, 6) }, 9},
		"evicted in a generation that a went past": {func(w world) {
			w.c.opensRoom(9) // at 6, which nobody else reads
			w.c.sync()
			w.restored(5)
			w.c.sync()
			w.c.goesOn(false)
			w.c.gone(w.b, false) // at 7, in c's generation
			w.b.writesUnread(5)  // at 8
			w.b.sync()
			_, _ = w.a.gates("c", false, w.op())
			w.a.sync()
			leaves(w, w.a, w.b)
			_, _ = w.a.reanchorsAs(false, false, false) // past c, so b's room counts
			w.a.sync()
			w.b.beat(true, map[string]bool{"a": true})
			whole := w.logCopy()
			leaves(w, w.a)
			w.again(1)
			w.a.goesOn(false)
			w.a.replaced(nil)
			w.a.goesOn(true)
			w.comesBack(whole, 8, 7)
		}, 8},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := newFleetWorld(t, "a", "b", "c")
			w := world{fleet, fleet.nodes[0], fleet.nodes[1], fleet.nodes[2]}
			for z := range 5 {
				w.a.opensRoom(z)
			}
			w.b.sync()
			w.c.sync()
			tc.lives(w)
			at := fmt.Sprintf("at sequence %d,", tc.at)
			named := false
			for _, flags := range [][2]bool{{false, false}, {true, false}, {true, true}} {
				_, err := w.a.reanchorsAs(flags[0], false, flags[1])
				if err != nil {
					named = named || strings.Contains(err.Error(), at)
					continue
				}
				w.a.sync()
				if held := slices.Contains(w.a.rooms(), room); !held && !named {
					w.fails("a went on without %s, and no answer named the record %s", room, at)
				}
				return
			}
			w.fails("a can't go on with both flags")
		})
	}
}

// goesOnWithoutTheEvicted is n's re-anchor with the force flag, which has to name one record of b's, whom its rows hold
// evicted, as one that may have been accepted, and then with both flags.
func (n *fleetNode) goesOnWithoutTheEvicted(at string) {
	w := n.w
	w.t.Helper()
	_, err := n.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("%s goes on by the force flag alone, without b's room: it holds %v", n.id, n.rooms())
	}
	n.says(err.Error(), `holds 1 record that this node's rows lack, by "b" (evicted at `, "may have been accepted", at, "discard flag")
	if plan, err := n.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil {
		w.fails("with both flags %s's answer is %+v (%v), want the record given up", n.id, plan, err)
	}
	n.sync()
}

// WHAT A NODE WROTE THAT WAS EVICTED BY ONE THAT WAS OUT ITSELF IS ASKED ABOUT: every node ignored that eviction, and
// accepted the record. The trims leave the log with both evictions, or with the one that did nothing alone.
//
// Mutation: go by the eviction next below the record, whatever became of it.
func TestWhatOneWroteThatNobodyInForceEvictedIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]uint64{"the log shows that": 6, "it doesn't any more": 7} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			for z := range 5 {
				a.opensRoom(z)
			}
			b.sync()
			c.sync()
			w.log.before = func() { _, _ = a.gates("c", false, w.op()) } // at 6, and c hasn't read it
			_, _ = c.gates("b", false, w.op())
			w.log.before = nil
			b.sync()
			b.opensRoom(5) // at 8
			a.sync()
			a.hasRooms("room-0", "room-1", "room-2", "room-3", "room-4", "room-5")
			whole := w.logCopy()
			w.nodes = w.nodes[:1]
			delete(w.register, "b")
			delete(w.register, "c")
			w.again(1)
			a.goesOn(false)
			a.replaced(nil)
			a.goesOn(true)
			w.comesBack(whole, 8, first)
			_, err := a.reanchorsAs(true, false, false)
			if err == nil {
				w.fails("a goes on by the force flag alone, without b's room: it holds %v", a.rooms())
			}
			a.says(err.Error(), `1 record by "b"`, "at sequence 8,", "discard flag")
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
	if strings.Contains(err.Error(), "may have been accepted") {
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
	if strings.Contains(err.Error(), "may have been accepted") {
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
