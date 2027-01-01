package chatlet_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// again is the log brought back from its copy at seq under every node, which reads on.
func (w *fleetWorld) again(seq int) {
	w.restored(seq)
	for _, m := range w.nodes {
		m.build()
		m.sync()
	}
}

// NOTHING IS CALLED LOST THAT A PEER WHICH COUNTS HOLDS. b stands at the very record a's generation was
// opened over, and a's database is replaced by an older copy. So a is told of b and of the way that
// loses nothing, which is to evict itself, and b then goes on with everything.
//
// Mutations: ask for the force flag without weighing the peers; weigh only those at these rows' own
// generation; leave out how b goes on.
func TestAPeerThatHoldsWhatIsMissingIsNamed(t *testing.T) {
	t.Parallel()
	for name, empty := range map[string]bool{"an older copy": false, "an empty database": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			b.sync()
			kept := a.copied()
			if empty {
				kept = nil
			}
			a.opensRoom(2)
			a.opensRoom(3)
			a.sync()
			b.sync()
			w.again(1)
			a.goesOn(false)
			a.opensRoom(4)
			a.sync()
			b.sync()
			a.replaced(kept)
			_, err := a.reanchorsAs(false, false, false)
			if err == nil {
				w.fails("a goes on without what b holds, unasked")
			}
			a.says(err.Error(), "b reached 3 in generation 0", "TO LOSE NOTHING, evict this node (`crewlet retention evict a -confirm a`)",
				"re-anchor on b", "force flag")
			if strings.Contains(err.Error(), "none is known to hold it") {
				w.fails("a is told that nobody holds it: %v", err)
			}
			a.takes("a", false)
			if plan := b.goesOnUnasked(); plan.Generation != 1 {
				w.fails("b goes on in generation %d, want 1", plan.Generation)
			}
			a.beat(true, map[string]bool{"a": true, "b": true})
			for _, n := range w.nodes {
				if got := n.rooms(); !slices.Equal(got, []string{"room-1", "room-2", "room-3", "room-4"}) {
					w.fails("%s holds %v, want all four rooms", n.id, got)
				}
			}
			w.agrees()
		})
	}
}

// THE LAST NODE ALWAYS HAS A WAY ON THAT ITS REFUSALS NAME: the peer is gone for good and evicted, a trim
// took the start of the log, as far as the records that say who re-anchored and who is evicted, and then
// a's database is lost or an older copy is put in. From there it can evict nobody.
//
// Mutations: let the force flag past a peer only where the log was built again or ends too early; send
// rows below the log's first record to a peer's snapshot and nowhere else.
func TestTheLastNodeOnATrimmedLogIsToldAWayOn(t *testing.T) {
	t.Parallel()
	for _, peers := range []bool{true, false} {
		for _, first := range []uint64{1, 2, 3, 4} {
			for _, empty := range []bool{true, false} {
				t.Run(fmt.Sprintf("the peer opened it %v, from %d, empty %v", peers, first, empty), func(t *testing.T) {
					t.Parallel()
					w := newFleetWorld(t, "a", "b")
					a, b := w.nodes[0], w.nodes[1]
					a.opensRoom(1)
					a.sync()
					b.sync()
					kept := a.copied()
					a.opensRoom(2)
					a.sync()
					b.sync()
					w.again(1)
					opens, adopts := a, b
					if peers {
						opens, adopts = b, a
					}
					opens.goesOn(false)
					adopts.adoptsFrom(opens.id)
					a.leftAlone("b", a)
					a.opensRoom(10)
					a.opensRoom(11)
					a.sync()
					w.trimmedTo(first)
					if empty {
						kept = nil
					}
					a.replaced(kept)
					a.goesOnByWord("room-10", "room-11")
				})
			}
		}
	}
}

// goesOnByWord is n's operator, who does what the refusals name: n then runs and writes. It holds
// these rooms, which the log holds, or its operator was told of the newest it doesn't before giving a flag.
func (n *fleetNode) goesOnByWord(rooms ...string) {
	w := n.w
	w.t.Helper()
	told, err := n.goesByWord()
	if err != nil || !n.up() {
		w.fails("%s is told no way on: %v", n.id, err)
	}
	newest := 0
	for _, room := range w.rooms {
		if slices.Contains(rooms, room.name) && !slices.Contains(n.rooms(), room.name) {
			newest = max(newest, 1+slices.IndexFunc(w.log.recs, func(rec fleetRecord) bool { return rec.id == room.op }))
		}
	}
	named := fmt.Sprintf("at sequence %d,", newest)
	if newest > 0 && !slices.ContainsFunc(told, func(text string) bool { return strings.Contains(text, named) }) {
		w.fails("%s holds %v, and its operator wasn't told of record %d, which the log holds", n.id, n.rooms(), newest)
	}
	if op := n.opensRoom(99); op == "" {
		w.fails("%s can't write", n.id)
	}
	if n.sync(); !slices.Contains(n.rooms(), "room-99") {
		w.fails("%s's write isn't applied", n.id)
	}
	n.runs()
}

// THE SAME WHERE A RESTORE AND A TRIM TOOK THE EVICTION ITSELF, and the peer's row in the register is all
// that is left of it.
//
// Mutation: as above.
func TestTheLastNodeWhoseEvictionATrimTookIsToldAWayOn(t *testing.T) {
	t.Parallel()
	for _, first := range []uint64{4, 5} {
		for _, empty := range []bool{true, false} {
			t.Run(fmt.Sprintf("from %d, empty %v", first, empty), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, b := w.nodes[0], w.nodes[1]
				for z := range 4 {
					a.opensRoom(z)
				}
				a.sync()
				b.sync()
				kept := a.copied()
				w.again(3)
				a.goesOn(false)
				b.adoptsFrom("a")
				a.leftAlone("b", a)
				a.opensRoom(10)
				a.sync()
				w.again(3)
				a.goesOn(false)
				a.opensRoom(11)
				a.opensRoom(12)
				a.sync()
				w.trimmedTo(first)
				if empty {
					kept = nil
				}
				a.replaced(kept)
				a.goesOnByWord("room-11", "room-12")
			})
		}
	}
}

// A COPY FROM A TAIL A RESTORE TOOK IS OFF THE LOG ALTHOUGH A TRIM LEFT NOTHING TO COMPARE. It stands at 5
// of the lost tail, the log was re-anchored at 2 and at 6 since, and begins right after 5 or one beside
// it. Taken for the log's own it would stand under the second generation beside the database it had
// before, with other rows.
//
// Mutation: take rows below the log's first record for its own.
func TestACopyThatATrimLeftBesideTheLogIsOffIt(t *testing.T) {
	t.Parallel()
	for _, first := range []uint64{5, 6, 7} {
		t.Run(fmt.Sprintf("from %d", first), func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			var kept *fleetNode
			for z := range 6 {
				a.opensRoom(z)
				if a.sync(); z == 4 {
					kept = a.copied()
				}
			}
			w.again(1)
			a.goesOn(false)
			for z := range 3 {
				a.opensRoom(10 + z)
			}
			a.sync()
			a.replaced(nil)
			a.goesOn(true)
			a.opensRoom(20)
			a.opensRoom(21)
			a.sync()
			w.trimmedTo(first)
			a.replaced(kept)
			if plan, err := a.reanchorsAs(false, false, false); err == nil {
				w.fails("a goes on in generation %d with a lost tail's rows, and nobody was asked", plan.Generation)
			}
			a.goesOnByWord("room-21")
		})
	}
}

// NOR ARE THE VERY ROWS THE GENERATION WAS OPENED OVER ON IT, where the log begins right after them by
// number: they lack all that was written there since the restore, and nothing would say so. Least of all where
// the log was re-anchored once more since, and that record is still there.
//
// Mutation: as above.
func TestTheRowsAGenerationWasOpenedOverAreOffALogTrimmedPastItsRecord(t *testing.T) {
	t.Parallel()
	for name, twice := range map[string]bool{"re-anchored once": false, "and again after what the trim took": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 6 {
				a.opensRoom(z)
			}
			a.sync()
			kept := a.copied()
			w.again(1)
			a.goesOn(false)
			for z := range 6 {
				a.opensRoom(10 + z)
			}
			a.sync()
			last := "room-15"
			if twice {
				a.opensRoom(16)
				a.sync()
				w.again(8)
				a.goesOn(false)
				a.opensRoom(17)
				a.sync()
				last = "room-17"
			}
			w.trimmedTo(7)
			a.replaced(kept)
			if plan, err := a.reanchorsAs(false, false, false); err == nil {
				w.fails("a goes on in generation %d without the rooms the trim took, and nobody was asked", plan.Generation)
			}
			if twice {
				// It goes on from the log's first record, and keeps the rooms below the record that is there.
				plan, err := a.reanchorsAs(true, false, false)
				if err != nil || plan.Discarded != nil {
					w.fails("a goes on without %v (%v), which the log holds", plan.Discarded, err)
				}
				a.sync()
				a.hasRooms("room-14", "room-15", last)
				return
			}
			a.goesOnByWord(last)
		})
	}
}

// A BETTER COPY THAT IS FOUND AGAIN GOES ON UNASKED, and nobody is told to put the worse one back. The
// operator went on from an older copy with the force flag; the first database holds the record which that
// one ended at, and more.
//
// Mutation: call a record lost without asking these rows for it.
func TestABetterCopyFoundAgainGoesOnUnasked(t *testing.T) {
	t.Parallel()
	for name, writes := range map[string]bool{"at once": false, "after a write": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			var older *fleetNode
			want := []string{"room-0", "room-1", "room-10", "room-2", "room-3", "room-4"}
			for z := range 5 {
				a.opensRoom(z)
				if a.sync(); z == 2 {
					older = a.copied()
				}
			}
			w.again(1)
			a.goesOn(false)
			a.opensRoom(10)
			a.sync()
			first := a.copied()
			a.replaced(older)
			a.staysOutUnasked("force flag")
			a.goesOn(true)
			if writes {
				a.opensRoom(20)
				a.sync()
				want = slices.Insert(want, 4, "room-20")
			}
			a.replaced(first)
			if plan := a.goesOnUnasked(); plan.Generation != 3 || !plan.HoldsMore {
				w.fails("the better copy goes on in generation %d (holds more: %v), want 3, with more", plan.Generation, plan.HoldsMore)
			}
			if got := a.rooms(); !slices.Equal(got, want) {
				w.fails("a holds %v, want %v", got, want)
			}
			w.agrees()
		})
	}
}

// THE ROWS A GENERATION WAS OPENED OVER ARE THE BETTER COPY once a later one was opened over an older copy.
// They open the next: gone on in under the later one's number, they would hold what no other node there has.
//
// Mutation: say that rows hold no more once a reanchor's own had read the same record, whatever came after.
func TestTheRowsOfAnEarlierGenerationOpenTheNext(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	a.opensRoom(2)
	a.sync()
	first := a.copied()
	w.deleted()
	a.goesOn(false)
	a.replaced(older)
	a.staysOutUnasked("force flag")
	a.goesOn(true)
	b.adoptsFrom("a")
	w.agrees()
	a.replaced(first)
	w.nodes = []*fleetNode{a}
	if _, err := a.gates("b", false, w.op()); err != nil {
		t.Fatal(err)
	}
	if plan := a.goesOnUnasked(); plan.Generation != 3 || !plan.HoldsMore {
		w.fails("the rows generation 1 was opened over go on in generation %d (hold more: %v), want 3, with more",
			plan.Generation, plan.HoldsMore)
	}
	a.hasRooms("room-1", "room-2")
}

// SO DO THEY OVER ONE THAT A NODE HOLDING NOTHING OPENED, on that log or on one built again since, and over one
// whose reanchor stopped after its record: nothing is lost by any of them, so nothing is asked.
//
// Mutation: say that rows hold no more once a reanchor's own had read the same record, whatever came after.
func TestTheBetterRowsOpenTheNextOverEveryWorseGeneration(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]struct{ empty, twice, stopped bool }{
		"an empty database":                           {empty: true},
		"an empty database on a log built twice":      {empty: true, twice: true},
		"an older copy, stopped after its record":     {stopped: true},
		"an empty database, stopped after its record": {empty: true, stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.sync()
			older := a.copied()
			a.opensRoom(2)
			a.sync()
			first := a.copied()
			if over.empty {
				older = nil
			}
			w.deleted()
			a.goesOn(false)
			if over.twice {
				a.opensRoom(3)
				a.sync()
				w.deleted()
			}
			if a.replaced(older); over.stopped {
				if _, err := a.reanchorsAs(true, true, false); err == nil {
					w.fails("a's reanchor was to stop after its record")
				}
			} else if a.sync(); !a.up() {
				a.goesOn(true)
			}
			opened := a.stands().gen
			for _, rec := range w.log.recs {
				if gen, opens := strings.CutPrefix(rec.subject, openerSubject); opens {
					number, _ := strconv.ParseUint(gen, 10, 32)
					opened = max(opened, uint32(number))
				}
			}
			a.replaced(first)
			if over.twice {
				a.staysOutUnasked("the log that this one was built in place of up to record 2 of generation 1") // room-3 was on that log alone
				a.goesOnAsTold()
			} else if a.sync(); !a.up() {
				if plan := a.goesOnUnasked(); plan.Generation <= opened {
					w.fails("the better rows go on in generation %d (hold more: %v), want one past %d", plan.Generation,
						plan.HoldsMore, opened)
				}
			}
			a.hasRooms("room-1", "room-2")
			w.agrees()
		})
	}
}

// WHAT A BACKUP BROUGHT BACK IS ASKED ABOUT AGAIN: b gave up what a's rows had held, a copy of its own had it
// after all, and the next generation was opened over that. Losing it once more is a loss nobody accepted, however
// often it comes back. Once it was accepted, and b wrote on, nothing asks again until such a copy brings it back.
//
// Mutations: stop at the reanchor that was opened over the very rows this node has, whatever a later one held;
// never stop there; go past it for a copy from after the loss too.
func TestWhatABackupBroughtBackIsAskedAboutAgain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	w.deleted()
	a.goesOn(false)
	b.adoptsFrom("a")
	b.opensRoom(2)
	b.sync()
	b.leftAlone("a", b)
	b.sync()
	kept := b.copied()
	left := []string{"room-2"} // what the log holds
	accepts := func() {
		b.replaced(nil)
		b.staysOutUnasked("force flag", "up to record 1 of generation 0")
		b.goesOn(true)
		b.hasRooms(left...)
	}
	for z := 3; z < 6; z++ {
		accepts()
		b.opensRoom(z)
		b.sync()
		left = append(left, fmt.Sprintf("room-%d", z))
		b.replaced(nil)
		b.goesOnUnasked()
		b.hasRooms(left...)
		without := b.copied()
		b.replaced(kept)
		b.goesOnUnasked()
		b.hasRooms(append([]string{"room-1"}, left...)...)
		accepts()
		b.replaced(without)
		b.goesOnUnasked()
		b.replaced(nil)
		b.goesOnUnasked()
		b.hasRooms(left...)
		b.replaced(kept)
		b.goesOnUnasked()
	}
}

// THE SAME WHICHEVER ROWS COME NEXT. Generation 1's rows alone hold room-5, 2 was opened without it, and 3 over a backup
// of 1. So 3 went through 1 and not through 2, and rows of 2 never went through 1, though their number is the higher.
//
// Mutations: take a reanchor with a lower number for one that these rows went through; take one that a generation
// passed over for one that its rows went through; ask only as far back as the generation it was opened over.
func TestWhatABackupBroughtBackIsAskedAboutOverAnyRows(t *testing.T) {
	t.Parallel()
	for _, writes := range []bool{false, true} {
		for _, next := range []string{"an empty database", "an older copy", "a deleted log's copy", "the copy without it"} {
			t.Run(fmt.Sprintf("%s, written in since %v", next, writes), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a")
				a, copies := w.nodes[0], map[string]*fleetNode{}
				a.opensRoom(1)
				a.sync()
				copies["a deleted log's copy"] = a.copied()
				w.deleted()
				a.replaced(nil)
				a.opensRoom(4)
				a.sync()
				copies["an older copy"] = a.copied()
				a.opensRoom(5)
				a.sync()
				w.again(1)
				a.goesOn(false)
				with := a.copied()
				a.replaced(nil)
				a.goesOn(true)
				copies["the copy without it"] = a.copied()
				a.replaced(with)
				a.goesOnUnasked()
				a.hasRooms("room-4", "room-5")
				if writes {
					a.opensRoom(6)
					a.sync()
				}
				a.replaced(copies[next])
				a.staysOutUnasked("force flag", "up to record 2 of generation 0")
				a.goesOn(true)
				a.opensRoom(7)
				a.sync()
				a.replaced(copies[next])
				a.goesOnUnasked() // it was given up, and a wrote on
				a.hasRooms("room-4", "room-7")
			})
		}
	}
}

// THE SAME WHERE A PEER OPENED BOTH: b adopted a's rows in generation 1, with room-5. Both lost their databases, b
// adopted a's in 2, without it, and is alone since. Its copy of 1 brings the room back, and over its copy of 2 it is
// asked about.
//
// Mutation: as above.
func TestWhatAPeersBackupBroughtBackIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(4)
	a.sync()
	a.opensRoom(5)
	a.sync()
	w.again(1)
	a.goesOn(false)
	b.adoptsFrom("a")
	with := b.copied()
	a.replaced(nil)
	b.replaced(nil)
	b.publish()
	a.goesOn(true)
	b.adoptsFrom("a")
	without := b.copied()
	b.leftAlone("a", b)
	b.sync()
	b.replaced(with)
	b.goesOnUnasked()
	b.hasRooms("room-4", "room-5")
	b.opensRoom(6)
	b.sync()
	b.replaced(without)
	b.staysOutUnasked("force flag", "up to record 2 of generation 0")
	b.goesOn(true)
	b.hasRooms("room-4", "room-6")
}

// WHAT BOTH SIDES NEVER READ IS NOT CALLED MISSED. A restore took records 6 to 10, a copy that had read them went on in
// generation 1 without what landed there since, and another such copy opened 2. Once a trim took all of that, the
// first one is told nothing of it.
//
// Mutation: go by the numbers alone.
func TestWhatTwoCopiesOfALostTailNeverReadIsNotNamed(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	writes := func(from, to int) *fleetNode {
		for z := from; z <= to; z++ {
			a.opensRoom(z)
		}
		a.sync()
		return a.copied()
	}
	older, tail := writes(1, 4), writes(5, 9)
	longer := writes(10, 10)
	w.again(5)
	a.replaced(older)
	writes(11, 13) // records 6 to 8
	a.replaced(longer)
	if _, err := a.reanchorsAs(false, false, true); err != nil {
		w.fails("a can't give up what landed since: %v", err)
	}
	a.sync()
	first := writes(14, 14)
	a.replaced(tail)
	a.goesOnAsTold()
	writes(15, 15)
	w.trimmedTo(9)
	a.replaced(first)
	if _, err := a.reanchorsAs(false, false, false); err != nil && strings.Contains(err.Error(), "records 6 to 8") {
		w.fails("a is told of records 6 to 8, which neither copy ever read: %v", err)
	}
	a.goesOnAsTold()
	a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5", "room-6", "room-7", "room-8", "room-9", "room-10",
		"room-14", "room-15")
}

// WHAT A BACKUP BROUGHT BACK IS NAMED THOUGH THE TRIM TOOK IT, and though these rows stand past that: they began on a
// log that had lost its first records, an older backup which held those was gone on with since, and nothing else
// says that they lack them. The answer names them. ROWS THAT LACK THE SAME are told nothing of it.
//
// Mutations: leave it to what a trim took past these rows; take rows that read the same record for ones that hold all
// before it; ask it of rows that went through the same reanchor.
func TestWhatATrimTookFromABackupIsNamed(t *testing.T) {
	t.Parallel()
	for name, onIt := range map[string]bool{"the backup's own record is gone": false, "it is on the log": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			for z := range 3 {
				a.opensRoom(z)
			}
			first := uint64(4)
			if onIt {
				first = 3
			}
			a.sync()
			held := a.copied() // rooms 0 to 2, at 1 to 3
			a.opensRoom(10)
			a.sync()
			w.trimmedTo(first)
			a.replaced(nil)
			a.goesOn(true)
			a.opensRoom(11)
			a.sync()
			lacks := a.copied()
			a.replaced(held)
			a.goesOn(true)
			a.hasRooms("room-0", "room-1", "room-2", "room-10", "room-11")
			a.opensRoom(12)
			a.sync()
			a.replaced(lacks)
			a.staysOutUnasked(fmt.Sprintf("removed records 1 to %d", first-1), "went on without them", "force flag")
			plan, err := a.reanchorsAs(true, false, false)
			if a.sync(); err != nil || !a.up() || plan.HoldsMore || plan.Gone == nil || plan.Gone.From != 1 || plan.Gone.To < 2 {
				w.fails("with the force flag a goes on: %v (%v), with %+v, want records 1 and 2 named", a.up(), err, plan)
			}
			a.hasRooms("room-10", "room-11", "room-12")
			w.agrees()
		})
	}
}

// EVERY REANCHOR THESE ROWS DON'T KNOW COUNTS, not the newest alone: the better backup was gone on with, and then a
// restore parted the generation after it from both. What that backup held is still named.
//
// Mutation: ask the newest of them only.
func TestWhatABackupHeldIsNamedPastALaterReanchor(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a, lacks, held := beganPastATrim(w)
	a.replaced(held)
	a.goesOn(true)
	a.opensRoom(14)
	a.sync()
	w.again(len(w.log.recs) - 1)
	a.goesOnAsTold()
	a.opensRoom(15)
	a.sync()
	a.replaced(lacks)
	a.staysOutUnasked("removed records 1 to 2", "went on without them", "force flag")
	plan, err := a.reanchorsAs(true, false, false)
	if a.sync(); err != nil || !a.up() || plan.HoldsMore || plan.Gone == nil || plan.Gone.From != 1 || plan.Gone.To < 2 {
		w.fails("with the force flag a goes on: %v (%v), with %+v, want records 1 and 2 named", a.up(), err, plan)
	}
	w.agrees()
}

// WHAT A RESTORED LOG'S REANCHOR GAVE UP IS NAMED TOO, once a trim took it: its record says which. a gave up what was written
// after a restore, and a trim took the record that says so. a went on from a backup that held those rooms, and is put
// back to the rows that don't.
//
// Mutation: say nothing of it.
func TestWhatARestoredLogsRowsGaveUpIsNamedForCertain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 3 {
		a.opensRoom(z)
	}
	a.sync()
	fewer := a.copied()
	a.opensRoom(3)
	a.opensRoom(4)
	a.sync()
	ahead := a.copied()
	w.restored(3)
	a.replaced(fewer)
	a.opensRoom(10)
	a.opensRoom(11) // at 4 and 5
	a.sync()
	better := a.copied()
	a.replaced(ahead)
	if _, err := a.reanchorsAs(false, false, true); err != nil {
		w.fails("a can't give up what was written since the restore: %v", err)
	}
	a.sync()
	a.opensRoom(12)
	a.sync()
	lacks := a.copied()
	w.trimmedTo(7)
	a.replaced(better)
	a.goesOn(true)
	a.hasRooms("room-0", "room-10", "room-11", "room-12")
	a.opensRoom(13)
	a.sync()
	a.replaced(lacks)
	a.staysOutUnasked("removed records 4 to 5", "went on without them", "force flag")
	a.goesOnAsTold()
	w.agrees()
}

// beganPastATrim is a, whose database was lost once a trim had taken the rooms 0 and 1, with a copy of the empty one it
// went on from in generation 1, and a copy from before, which held those two.
func beganPastATrim(w *fleetWorld) (a, lacks, held *fleetNode) {
	a = w.nodes[0]
	for z := range 3 {
		a.opensRoom(z)
	}
	a.sync()
	held = a.copied()
	a.opensRoom(10)
	a.sync()
	w.trimmedTo(3)
	a.replaced(nil)
	a.goesOn(true)
	a.opensRoom(11)
	a.opensRoom(12)
	a.sync()
	lacks = a.copied()
	a.opensRoom(13)
	a.sync()
	return a, lacks, held
}

// WHAT BOTH SIDES LACKED IS NOBODY'S LOSS: a copy from after an empty start is told nothing of the records before it,
// where the open generation's rows lacked them too.
//
// Mutation: name what these rows lack, whatever the others had read.
func TestWhatBothSidesLackedIsNotAsLost(t *testing.T) {
	t.Parallel()
	for name, opens := range map[string]func(w *fleetWorld, a, lacks, held *fleetNode) *fleetNode{
		"re-anchored after a restore": func(w *fleetWorld, a, lacks, _ *fleetNode) *fleetNode {
			w.again(len(w.log.recs) - 1)
			a.goesOnAsTold()
			return lacks
		},
		"began empty again": func(_ *fleetWorld, a, lacks, _ *fleetNode) *fleetNode {
			a.replaced(nil)
			a.goesOn(true)
			return lacks
		},
		"given up in between": func(_ *fleetWorld, a, lacks, held *fleetNode) *fleetNode {
			a.replaced(held)
			a.goesOn(true)
			a.opensRoom(14)
			a.sync()
			a.replaced(lacks)
			a.goesOn(true)
			return lacks
		},
		"a copy of the open generation": func(w *fleetWorld, a, _, _ *fleetNode) *fleetNode {
			w.again(len(w.log.recs) - 1)
			a.goesOnAsTold()
			a.opensRoom(14)
			a.sync()
			return a.copied()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a, lacks, held := beganPastATrim(w)
			older := opens(w, a, lacks, held)
			a.opensRoom(20)
			a.sync()
			a.replaced(older)
			for _, flags := range [][2]bool{{false, false}, {true, false}, {true, true}} {
				if a.sync(); a.up() {
					break
				}
				plan, err := a.reanchorsAs(flags[0], false, flags[1])
				if err == nil && plan.Gone != nil || err != nil && strings.Contains(err.Error(), "went on without") {
					w.fails("a is told of records %v that nobody gave up here: %v", plan.Gone, err)
				}
			}
			if a.sync(); !a.up() {
				w.fails("a is still out")
			}
			w.agrees()
		})
	}
}

// WHERE BOTH LACK THE SAME nothing is lost, each in a generation of its own too: every generation record says what its
// rows went on without. A reanchor that opens a generation over a log without its beginning takes the force flag even
// so, and says nothing of those records.
//
// Mutation: name what these rows went on without, though the others had never read it either.
func TestTwoDatabasesThatBeganAlikeAreAskedNothingMore(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 4 {
		a.opensRoom(z)
	}
	a.sync()
	w.trimmedTo(3)
	var began []*fleetNode
	for z := range 2 { // each its own generation
		a.replaced(nil)
		a.goesOn(true)
		a.opensRoom(10 + z)
		a.sync()
		began = append(began, a.copied())
	}
	a.replaced(began[0])
	a.goesOnAsTold()
	a.replaced(began[1])
	a.staysOutUnasked("force flag")
	if _, err := a.reanchorsAs(false, false, false); strings.Contains(err.Error(), "went on without") {
		w.fails("a is told of records that neither had: %v", err)
	}
	plan, err := a.reanchorsAs(true, false, false)
	if a.sync(); err != nil || !a.up() || plan.Gone != nil || plan.Discarded != nil {
		w.fails("with the force flag a goes on: %v (%v), with %+v", a.up(), err, plan)
	}
	a.hasRooms("room-2", "room-3", "room-10", "room-11")
	w.agrees()
}

// BUT NOT WHERE THE LATER ONE WENT ON FROM FEWER ROWS: what a's rows had held was given up over the older copy, and
// an even older one had none of it either.
//
// Mutation: go past the reanchor that was opened over the very rows this node has wherever a later one was opened
// over others.
func TestALossAcceptedOnceIsNotAskedAboutAfterFewerRows(t *testing.T) {
	t.Parallel()
	for name, older := range map[string]bool{"its row says where it stood": false, "an older build's row": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			w.older = older
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			b.sync()
			fewer := b.copied()
			a.opensRoom(2)
			b.sync()
			first := b.copied()
			a.opensRoom(3)
			a.sync()
			w.restored(2)
			a.goesOn(false)
			b.adoptsFrom("a")
			b.opensRoom(4)
			b.sync()
			b.leftAlone("a", b)
			b.sync()
			b.replaced(first)
			b.staysOutUnasked("force flag", "up to record 3 of generation 0")
			b.goesOn(true)
			b.replaced(fewer)
			if older { // nothing says that b's own reanchor over the first copy was finished
				b.staysOutUnasked("force flag", "up to record 3 of generation 0")
				b.goesOn(true)
			} else {
				b.goesOnUnasked()
				b.hasRooms("room-1", "room-2", "room-4")
			}
			b.replaced(first)
			b.goesOnUnasked()
			b.hasRooms("room-1", "room-2", "room-4")
		})
	}
}

// ROWS THAT BEGAN PAST A TRIM ARE ASKED ABOUT WHAT IT HAD TAKEN once a restore brought that back: the log holds
// it, and going on with these rows makes it void for every node. Two records are missing, and two are named, not
// what lies past them. Then no database under that number holds them, whichever way it came there. Or the
// database is started empty and has them.
//
// Mutations: look for what rows lack from the log's end alone; leave the ranges out of the generation record; ask
// again though a record that says so stands on the log; say of a log a trim shortened that it is read from its beginning.
func TestWhatATrimHadTakenIsAskedAboutOnceARestoreBroughtItBack(t *testing.T) {
	t.Parallel()
	story := func(t *testing.T) (a *fleetNode, past *fleetNode) {
		w := newFleetWorld(t, "a")
		a = w.nodes[0]
		for z := 1; z < 6; z++ {
			a.opensRoom(z)
			a.sync()
		}
		w.trimmedTo(3)
		a.replaced(nil)
		a.staysOutUnasked("force flag")
		a.goesOn(true)
		a.opensRoom(6)
		a.sync()
		past = a.copied()
		w.log.first = 1
		w.restored(5)
		a.build()
		a.sync()
		a.staysOutUnasked(`holds 2 records by "a" again`, "The newest is", "at sequence 2,", "discard flag")
		return a, past
	}
	t.Run("given up", func(t *testing.T) {
		t.Parallel()
		a, past := story(t)
		plan, err := a.reanchorsAs(false, false, true)
		if err != nil {
			a.w.fails("a can't re-anchor with the discard flag: %v", err)
		}
		a.sync()
		if plan.Discarded == nil || plan.Discarded.Seq != 2 {
			a.w.fails("the answer names %v as given up, want the record at 2", plan.Discarded)
		}
		a.hasRooms("room-3", "room-4", "room-5", "room-6")
		a.replaced(nil)
		a.goesOn(true)
		if held := a.rooms(); slices.Contains(held, "room-1") || slices.Contains(held, "room-2") {
			a.w.fails("an empty database holds %v, want what every node under that number holds", held)
		}
		a.replaced(past)
		a.goesOnUnasked()
		a.hasRooms("room-3", "room-4", "room-5", "room-6")
		if held := a.rooms(); slices.Contains(held, "room-1") || slices.Contains(held, "room-2") {
			a.w.fails("a holds %v, want neither room that was given up", held)
		}
	})
	t.Run("given up, and restored again since", func(t *testing.T) {
		t.Parallel()
		a, _ := story(t)
		if _, err := a.reanchorsAs(false, false, true); err != nil {
			a.w.fails("a can't re-anchor with the discard flag: %v", err)
		}
		a.opensRoom(7)
		a.sync()
		a.w.again(len(a.w.log.recs) - 1)
		a.goesOnUnasked()
		a.hasRooms("room-3", "room-4", "room-5", "room-6", "room-7")
	})
	t.Run("started empty", func(t *testing.T) {
		t.Parallel()
		a, _ := story(t)
		a.replaced(nil)
		a.sync()
		a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5")
	})
	t.Run("started empty, and the log begins later by now", func(t *testing.T) {
		t.Parallel()
		a, _ := story(t)
		a.w.trimmedTo(2)
		a.staysOutUnasked(`holds 1 record by "a" again`, "with the flags it names then, it goes on from the log's first record, 2.")
		a.replaced(nil)
		a.sync()
		if _, err := a.reanchorsAs(true, false, true); err != nil {
			a.w.fails("a can't go on from the log's first record: %v", err)
		}
		a.sync()
		a.hasRooms("room-2", "room-3", "room-4", "room-5")
	})
}

// AN OLDER COPY THAT A TRIM PASSED IS TOLD ITS WAY ON where nobody ever re-anchored the log: the replaced database, or
// these rows with the force flag, and an operator who does as they are told keeps what those and the log hold.
//
// Mutation: answer that there is nothing to re-anchor, and name nothing to do.
func TestAnOlderCopyThatATrimPassedIsToldItsWayOn(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	for z := range 5 {
		a.opensRoom(2 + z)
	}
	a.sync()
	w.trimmedTo(4)
	a.replaced(older)
	a.staysOutUnasked("put that one back", "records 2 to 3 are gone", "force flag")
	a.goesOnAsTold()
	a.hasRooms("room-1", "room-4", "room-5", "room-6")
}

// A COPY FROM BEFORE TWO REANCHORS GOES ON FROM THE LOG'S FIRST RECORD where a trim took the older one's record and not
// the newer one's: what the log holds between them is history of the generation that is open, and no flag gives it up.
//
// Mutation: go on from the newer one's record.
func TestACopyFromBeforeTwoReanchorsKeepsWhatLiesBetweenThem(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 4 {
		a.opensRoom(z)
	}
	a.sync()
	before := a.copied()
	w.again(3)
	a.goesOn(false) // at 4
	for z := range 4 {
		a.opensRoom(10 + z)
	}
	a.sync()
	w.again(7)
	a.goesOn(false) // at 8
	a.opensRoom(20)
	a.sync()
	w.trimmedTo(6)
	a.replaced(before)
	a.staysOutUnasked("The log begins at 6 now", "force flag")
	plan, err := a.reanchorsAs(true, false, false)
	if err != nil || plan.Discarded != nil || plan.Gone == nil || *plan.Gone != (statelog.GoneRecords{From: 4, To: 5}) {
		w.fails("a with the force flag goes on without %v and %v (%v), want what the log holds kept", plan.Discarded, plan.Gone, err)
	}
	a.sync()
	a.hasRooms("room-0", "room-1", "room-11", "room-12", "room-2", "room-20", "room-3")
	w.agrees()
}

// A COPY THAT A TRIM PASSED GOES ON where nobody has more, over its own rows and what the log holds: in the log's first
// generation, and in one that stands open. It says which records it never had and takes the force flag. While a node
// that has them runs, no flag does it: this one takes that one's rows.
//
// Mutations: refuse it with every flag; go on unasked; go on beside the node that has them; leave out what lay between.
func TestACopyThatATrimPassedGoesOnWithoutWhatLayBetween(t *testing.T) {
	t.Parallel()
	for _, reanchored := range []bool{false, true} {
		for _, peer := range []string{"none", "gone", "up"} {
			t.Run(fmt.Sprintf("an open generation %v, a peer %s", reanchored, peer), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, b := w.nodes[0], w.nodes[1]
				if peer == "none" {
					w.nodes = w.nodes[:1]
				}
				for z := range 4 {
					a.opensRoom(z)
				}
				a.sync()
				if reanchored {
					w.again(3)
					a.goesOn(false)
				}
				a.opensRoom(10)
				a.sync()
				kept := a.copied()
				at := a.stands().seq
				for z := range 4 {
					a.opensRoom(20 + z)
				}
				a.sync()
				if peer != "none" {
					b.adoptsFrom("a")
				}
				w.trimmedTo(at + 3)
				a.replaced(kept)
				lost := fmt.Sprintf("records %d to %d are gone", at+1, at+2)
				if peer == "up" {
					a.staysOutUnasked(lost, `The rows of "b" hold more`)
					if _, err := a.reanchorsAs(true, true, true); err == nil {
						w.fails("a goes on beside b, which runs and holds what a lacks")
					}
					return
				}
				w.nodes = []*fleetNode{a}
				a.staysOutUnasked(lost, "put that one back", "force flag")
				plan, err := a.reanchorsAs(true, false, false)
				if err != nil || plan.Gone == nil || plan.Gone.From != at+1 || plan.Gone.To != at+2 {
					w.fails("a with the force flag goes on without %v (%v), want %d to %d", plan.Gone, err, at+1, at+2)
				}
				a.sync()
				a.hasRooms("room-0", "room-1", "room-10", "room-2", "room-22", "room-23", "room-3")
				a.opensRoom(30)
				w.agrees()
			})
		}
	}
}

// WHAT AN EVICTED PEER WROTE IS GIVEN UP WITH IT, and the answer counts it, though the reanchor's own record
// makes that eviction void: the operator decided while it stood. e starts with an empty database once both
// others are gone.
//
// Mutation: leave an evicted node's records out of the count.
func TestTheAnswerCountsWhatAnEvictedPeerWrote(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "b", "c")
	b, c := w.nodes[0], w.nodes[1]
	b.opensRoom(1)
	b.sync()
	c.sync()
	kept := c.copied()
	w.deleted()
	c.goesOn(false)
	b.adoptsFrom("c")
	c.opensRoom(6)
	c.sync()
	b.sync()
	b.takes("c", false)
	b.sync()
	w.restored(2)
	b.build()
	b.goesOn(false)
	b.reads("c")
	c.replaced(kept)
	c.sync()
	e := w.join("e")
	w.nodes = []*fleetNode{e}
	for _, node := range []string{"b", "c"} { // c's eviction is older than the loss of what it wrote, so it gave up none of that
		if _, err := e.gates(node, false, w.op()); err != nil {
			t.Fatal(err)
		}
	}
	if plan := e.goesOnUnasked(); plan.VoidOfEvicted == 0 {
		w.fails("e goes on in generation %d and counts nothing of c's as void", plan.Generation)
	}
	w.agrees()
}

// THE LAST NODE BESIDE A PEER THAT STANDS FURTHER ON A DELETED LOG is told a way on where the new one lost
// its first records, so that it takes no eviction from this node: b's rows are of the deleted log or empty.
//
// Mutation: name the eviction alone.
func TestTheLastNodeBesideAPeerFurtherOnADeletedLogIsToldAWayOn(t *testing.T) {
	t.Parallel()
	for _, trimmed := range []bool{true, false} {
		for _, empty := range []bool{true, false} {
			t.Run(fmt.Sprintf("trimmed %v, empty %v", trimmed, empty), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, b := w.nodes[0], w.nodes[1]
				a.opensRoom(1)
				a.sync()
				b.sync()
				w.deleted()
				a.goesOn(false)
				a.opensRoom(2)
				a.sync()
				w.deleted()
				b.takes("z-one", false)
				b.takes("z-two", false)
				w.nodes = []*fleetNode{b}
				if trimmed {
					w.trimmedTo(2)
				}
				if empty {
					b.replaced(nil)
				}
				b.goesOnByWord()
			})
		}
	}
}

// goesOnAsTold is n's operator doing what the refusals name, until n goes on.
func (n *fleetNode) goesOnAsTold() {
	n.w.t.Helper()
	if _, err := n.goesByWord(); err != nil || !n.up() {
		n.w.fails("%s is told no way on: %v", n.id, err)
	}
	n.sync()
}

// opensAgain is whether n, which stands in its generation, opens another when its operator runs the same
// command once more, with every flag.
func (n *fleetNode) opensAgain() bool {
	n.w.t.Helper()
	at, landed := n.stands(), len(n.w.log.recs)
	_, err := n.reanchorsAs(true, false, true)
	return err == nil || len(n.w.log.recs) != landed || n.stands() != at
}

// A COMMAND REPEATED OPENS NOTHING, also over a trimmed log, where what opened the generation b stands in
// could be of another database: these rows stand in it, so it is their own.
//
// Mutation: weigh the generation these rows stand in like one they have yet to go past.
func TestARepeatedReanchorOverATrimmedLogOpensNothing(t *testing.T) {
	t.Parallel()
	for name, goes := range map[string]func(b *fleetNode, w *fleetWorld){
		"a log built again": func(b *fleetNode, w *fleetWorld) { b.goesOnAsTold() },
		"over an open generation": func(b *fleetNode, w *fleetWorld) {
			b.goesOnAsTold()
			b.replaced(nil)
			b.goesOnAsTold()
		},
		"trimmed again since": func(b *fleetNode, w *fleetWorld) {
			b.goesOnAsTold()
			b.opensRoom(4)
			b.sync()
			w.trimmedTo(b.stands().seq)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "b")
			b := w.nodes[0]
			for z := range 3 {
				b.opensRoom(z + 1)
			}
			b.sync()
			w.trimmedTo(3)
			b.replaced(nil)
			goes(b, w)
			for range 2 {
				if b.opensAgain() {
					w.fails("b stands at %+v after the same command again, want nothing opened", b.stands())
				}
			}
			if b.sync(); !b.up() {
				w.fails("b is off the log after it")
			}
		})
	}
}

// WHAT LANDS AFTER A SECOND RESTORE IS NEW: b went on after a restored log without a's rooms on it, and then
// that log was restored again from further down. The numbers of a's rooms are given out again, to b's own.
//
// Mutations: let what a reanchor went on without outlast the next restore; end it at the nearest restore
// after it, where a later one cut the log further down.
func TestWhatLandsAfterASecondRestoreIsApplied(t *testing.T) {
	t.Parallel()
	for name, cuts := range map[string][]int{"once": {1}, "twice, the second further down": {4, 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			b.sync()
			a.opensRoom(9)
			a.sync()
			w.again(1)
			a.goesOn(false)
			a.opensRoom(2)
			a.opensRoom(3)
			w.nodes = []*fleetNode{b}
			b.takes("a", false)
			b.goesOnAsTold()
			b.opensRoom(4)
			b.sync()
			for _, cut := range append([]int{4}, cuts...) {
				w.restored(cut)
				b.build()
				b.goesOnAsTold()
			}
			for z := 5; z < 8; z++ {
				b.opensRoom(z)
			}
			b.sync()
			if got := b.rooms(); !slices.Equal(got, []string{"room-1", "room-4", "room-5", "room-6", "room-7"}) {
				w.fails("b holds %v, want its own rooms 4 to 7 beside room-1", got)
			}
		})
	}
}

// A NUMBER WHOSE RECORD THE TRIM REMOVED ISN'T OPENED AGAIN. a opened generation 1 and b took its rows, the trim
// removed that record, and what is left was written before anybody read it. a is gone, its row in the register
// too, and b's database is replaced: the trim's floor alone says that the number is used, whoever published it.
//
// Mutation: count the floor's generation only where its publisher is evicted.
func TestANumberWhoseRecordWasTrimmedIsntOpenedAgain(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]int{"a published the floor": 0, "b did itself": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			w.deleted()
			a.goesOn(false)
			_, _ = c.gates("z1", false, w.op())
			a.sync()
			b.adopts(a)
			b.sync()
			w.trimmedTo(2)
			if len(w.log.recs) < 2 || w.floor.gen != 1 {
				w.fails("the log holds %d records and its floor is %+v: the premise fails", len(w.log.recs), w.floor)
			}
			w.floorBy = w.nodes[by].id
			delete(w.register, "a")
			delete(w.register, "c")
			b.replaced(nil)
			b.goesOnAsTold()
			if at := b.stands(); at.gen != 2 {
				w.fails("b opens generation %d, want 2: a's rows stand in 1", at.gen)
			}
			a.build()
			a.sync()
			a.adoptsFrom("b")
			w.agrees()
		})
	}
}

// THE SAME COMMAND OPENS NOTHING ONCE A TRIM PUBLISHED ITS FLOOR at the generation that it opened.
func TestAFloorOfItsOwnGenerationOpensNoOther(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	w.deleted()
	a.goesOn(false)
	a.opensRoom(2)
	a.opensRoom(3)
	a.sync()
	w.trimmedTo(3)
	if at := a.stands(); w.floor.gen != 1 || at.gen != 1 {
		w.fails("a stands at %+v and the floor is %+v: the premise fails", at, w.floor)
	}
	if a.opensAgain() {
		w.fails("the same command opens another generation: a stands at %+v", a.stands())
	}
}

// A DELETED LOG'S FLOOR NUMBERS NOTHING ON THE ONE BUILT SINCE, which starts at 1 again.
//
// Mutation: count a floor whatever log it is of.
func TestADeletedLogsFloorTakesNoNumber(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	for range 2 {
		w.deleted()
		a.goesOn(false)
	}
	a.opensRoom(2)
	a.opensRoom(3)
	a.sync()
	w.trimmedTo(2)
	if w.floor.gen != 2 {
		w.fails("the floor is %+v, want generation 2: the premise fails", w.floor)
	}
	w.deleted()
	a.replaced(kept)
	a.goesOnAsTold()
	if at := a.stands(); at.gen != 1 {
		w.fails("a opens generation %d of the log built since, want 1", at.gen)
	}
}

// NO NUMBER IS OPENED WHILE THE TRIM'S FLOOR CAN'T BE READ, also over an open generation, unless the operator
// forces it.
//
// Mutation: ask of a generation opened over none alone.
func TestAnUnreadFloorOpensNoNumber(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "b")
	b := w.nodes[0]
	b.opensRoom(1)
	b.opensRoom(2)
	b.sync()
	kept := b.copied()
	b.opensRoom(3)
	b.sync()
	w.trimmedTo(2)
	b.replaced(nil)
	b.goesOnAsTold()
	b.replaced(kept)
	w.floorUnread = coord.ErrUnavailable
	b.staysOutUnasked("the floor that", "a second time, over other rows", "force flag")
	b.goesOnAsTold()
}

// A REANCHOR THAT MAY HAVE BEEN FINISHED ISN'T DONE AGAIN UNDER ITS NUMBER where a trim took what its rows
// read next: b's older database, put back, would stand beside this one under the same number with rows that
// these can't have.
//
// Mutation: do it again wherever its record says the very rows that these are.
func TestAReanchorIsntDoneAgainOverATrim(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	b.sync()
	w.again(1)
	a.goesOn(false)
	b.replaced(nil)
	w.nodes = []*fleetNode{b}
	b.takes("a", false)
	b.goesOnAsTold()
	at := b.stands()
	kept := b.copied()
	w.trimmedTo(at.seq)
	b.replaced(nil)
	b.staysOutUnasked()
	b.goesOnByWord()
	if now := b.stands(); now.gen <= at.gen {
		w.fails("b goes on in generation %d with %v, want one past %d, in which it had %v", now.gen, b.rooms(), at.gen,
			kept.rooms())
	}
}

// ROWS THAT HOLD A BEGINNING THAT WAS TRIMMED OFF ARE OTHERS THAN AN EMPTY DATABASE'S: b opened a generation
// without any rows, from where the log began by then, and an older copy of its database, with the first room, is
// put back. It opens the next one, unasked, since it loses nothing.
//
// Mutation: take a generation that was opened over nothing for one that any rows go on in.
func TestACopyWithATrimmedBeginningOpensItsOwnGeneration(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]uint64{"the log as it stood": 2, "trimmed again since": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "b")
			b := w.nodes[0]
			b.opensRoom(1)
			b.opensRoom(2)
			b.sync()
			kept := b.copied()
			b.opensRoom(3)
			b.sync()
			w.trimmedTo(2)
			b.replaced(nil)
			b.goesOnAsTold()
			at, without := b.stands(), b.rooms()
			if slices.Contains(without, "room-1") || !slices.Contains(without, "room-3") {
				w.fails("b holds %v, want what the trimmed log still has and no more", without)
			}
			w.trimmedTo(first)
			b.replaced(kept)
			b.staysOutUnasked("lost its first records, and an eviction of this node can be among them", "force flag")
			b.goesOnAsTold()
			if now := b.stands(); now.gen <= at.gen || !slices.Contains(b.rooms(), "room-1") || !slices.Contains(b.rooms(), "room-3") {
				w.fails("b goes on in generation %d with %v, want one past %d, in which it had %v", now.gen,
					b.rooms(), at.gen, without)
			}
		})
	}
}

// AND THE OTHER WAY ROUND: the generation was opened over rows that hold a beginning trimmed off since, and an
// empty database comes after. It is asked about that beginning, and opens the next one.
//
// Mutation: let an empty database go on in a generation whose rows had read what the log no longer has.
func TestAnEmptyDatabaseAfterATrimmedBeginningOpensItsOwnGeneration(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "b")
	b := w.nodes[0]
	b.opensRoom(1)
	b.opensRoom(2)
	b.opensRoom(3)
	b.sync()
	w.again(2)
	b.goesOn(false)
	at, with := b.stands(), b.rooms()
	w.trimmedTo(2)
	b.replaced(nil)
	b.staysOutUnasked("force flag")
	b.goesOnAsTold()
	if now := b.stands(); now.gen <= at.gen || slices.Contains(b.rooms(), "room-1") {
		w.fails("b goes on in generation %d with %v, want one past %d, in which it had %v", now.gen, b.rooms(), at.gen, with)
	}
}

// A NODE LEFT ALONE THAT A PEER EVICTED WHILE EVICTED ITSELF can evict nobody: going past the nodes
// further on makes void what evicted that peer. ITS REANCHOR SAYS SO AT ONCE, with who evicted it, the
// way on over a node started empty and what that gives up; an eviction it makes all the same sends it there.
func TestANodeLeftAloneThatAnEvictedPeerEvictedIsToldAWayOn(t *testing.T) {
	t.Parallel()
	for name, holds := range map[string]bool{"an empty database": false, "its own rows": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			saved := len(w.log.recs)
			b.opensRoom(1)
			b.sync()
			if holds {
				a.sync()
			}
			w.restored(saved)
			b.goesOn(false)
			b.takes("c", false)
			at := len(w.log.recs) + 1
			_, _ = c.gates("a", false, w.op())
			c.adopts(b)
			c.sync()
			w.say("  b and c are gone for good")
			if !holds {
				a.replaced(nil)
			}
			a.sync()
			evicted := fmt.Sprintf("c evicted this node from %s at sequence %d", chatlet.Domain{}.Stream().Name, at)
			if !holds {
				err := a.reanchors(false)
				if err == nil {
					w.fails("a goes past b and c, want it refused")
				}
				a.says(err.Error(), evicted, "`crewlet retention readmit a -confirm a`", "gives up what only this node's rows hold")
				if strings.Contains(err.Error(), "doesn't let this node past") || strings.Contains(err.Error(), "retention evict") {
					w.fails("a is told %q, want no word of an eviction it can't make", err)
				}
				a.refusedGate("c", statelog.ReasonEvicted, evicted, "counts only among the nodes further on", "Re-run the reanchor here")
			}
			if found := a.alone(); len(found) > 0 || !a.up() {
				w.fails("a, left alone, finds %v and stands at %+v, want a way on", found, a.stands())
			}
			if (w.outs > 0) == holds {
				w.fails("a started another node %d times, want that only where no flag stands in for it", w.outs)
			}
		})
	}
}

// A NODE LEFT BEHIND BY A LOG BUILT AGAIN IS TOLD AT ONCE that it can evict nobody there, and what lets it go
// on. With an empty database it reads no generation record, so the eviction by a peer that was evicted itself
// counts. Rows of the deleted log are judged by all that counts on this one.
//
// Mutation: say it of rows that hold a checkpoint alone.
func TestANodeLeftOnADeletedLogThatAnEvictedPeerEvictedIsToldAWayOn(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]string{"an empty database, by an evicted peer": "c", "its rows of the deleted one": "b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			w.deleted()
			b.goesOn(false)
			var at int
			if by == "b" {
				b.takes("a", false)
				at = len(w.log.recs)
			} else {
				w.log.before = func() { b.takes("c", false) }
				at = len(w.log.recs) + 2
				_, _ = c.gates("a", false, w.op())
				a.replaced(nil)
			}
			c.adopts(b)
			c.sync()
			w.say("  b and c are gone for good")
			a.sync()
			err := a.reanchors(false)
			if err == nil {
				w.fails("a goes past b and c, want it refused")
			}
			a.says(err.Error(), fmt.Sprintf("%s evicted this node from %s at sequence %d", by, chatlet.Domain{}.Stream().Name, at),
				"under another id with an empty database", "gives up what only their rows hold")
			if found := a.alone(); len(found) > 0 || !a.up() || (w.outs == 1) != (by == "c") {
				w.fails("a, left alone, finds %v and stands at %+v, told %d times to be readmitted from behind, want a way on",
					found, a.stands(), w.outs)
			}
		})
	}
}

// AN EVICTED PEER'S EVICTION KEEPS NO ROWS OF THE DELETED LOG OUT of the one built since: it applies nowhere
// there, so this node evicts whoever is gone and goes on, and no other node is needed.
//
// Mutation: judge it by what counts among the nodes left behind.
func TestAnEvictedPeersEvictionKeepsNobodyOutOfALogBuiltAgain(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t)
	w.deleted()
	b.goesOn(false)
	w.log.before = func() { b.takes("c", false) }
	_, _ = c.gates("a", false, w.op())
	c.adopts(b)
	c.sync()
	w.say("  b and c are gone for good")
	a.sync()
	if found := a.alone(); len(found) > 0 || !a.up() || w.outs != 0 {
		w.fails("a, left alone, finds %v and stands at %+v after %d nodes started, want it to go on itself", found, a.stands(), w.outs)
	}
}

// THE GENERATED HISTORIES REACH SUCH A NODE, on a log built again and on a restored one.
func TestTheHistoriesReachANodeEvictedByAnEvictedPeer(t *testing.T) {
	t.Parallel()
	for _, seed := range []int64{6000007, 6000303} {
		if w := fleetLives(t, seed); w.outs == 0 {
			t.Errorf("seed %d reaches no node left alone that an evicted peer evicted: name another that does", seed)
		}
	}
}
