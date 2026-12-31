package chatlet_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// failsWithARoomBelow is n's re-anchor that is asked about a room of by's, told that it may go, and then puts its
// record on the log and is stopped. silent is whether the broker answers nothing after the record, instead of
// n's process ending there.
func (n *fleetNode) failsWithARoomBelow(by *fleetNode, force, silent bool) (room string) {
	w := n.w
	w.t.Helper()
	room = by.opensRoom(9)
	by.sync()
	n.staysOutUnasked("written by "+by.id, "discard flag")
	opened := len(w.opened)
	if silent {
		w.log.after = func() { w.log.answers = 1 }
	}
	_, err := n.reanchorsAs(force, !silent, true)
	if w.log.after = nil; err == nil || len(w.opened) != opened+1 || !by.holdsOp(room) {
		w.fails("%s re-anchors (%v) into %d generations, and %s holds its room: %v; want it stopped after its record", n.id,
			err, len(w.opened), by.id, by.holdsOp(room))
	}
	return room
}

// WHAT A REANCHOR DROPS IS ACCEPTED ONLY ONCE IT IS DONE: a's was stopped after its record, which c's room
// lies below. b's rows are the very ones a opened the generation over, but nobody
// was seen in it, so b is asked about the room.
//
// Mutation: take an evicted peer's generation for one that somebody stood in.
func TestAReanchorThatWasStoppedDropsNothingForAPeer(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]bool{"its process ends": false, "the broker goes silent": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.opensRoom(1)
			for _, m := range w.nodes {
				m.sync()
			}
			read := len(w.log.recs)
			a.opensRoom(2)
			a.sync()
			b.sync()
			w.restored(read)
			for _, m := range w.nodes {
				m.sync()
			}
			room := a.failsWithARoomBelow(c, false, silent)
			w.say("  a IS GONE FOR GOOD")
			w.nodes = []*fleetNode{b, c}
			c.sync()
			c.takes("a", false)
			b.sync()
			b.staysOutUnasked("written by c", "discard flag")
			plan, err := b.reanchorsAs(false, false, true)
			if err != nil || plan.Discarded == nil || plan.Discarded.OpID != room {
				w.fails("on the word b gives up %v (%v), want c's room", plan.Discarded, err)
			}
			b.sync()
			c.adoptsFrom("b")
			b.runs()
			w.agrees()
		})
	}
}

// THE SAME WHERE THE NODE'S OWN DATABASE IS REPLACED AFTERWARDS: it is asked about the rows that are
// lost, and then about the room, which the first answer says nothing of.
//
// Mutations: count only what landed after the record; count nothing where nobody was seen in the
// generation; leave out what the walk counted there once the next generation is opened.
func TestAReplacedNodeIsAskedWhatItsStoppedReanchorDrops(t *testing.T) {
	t.Parallel()
	for name, silent := range map[string]bool{"its process ends": false, "the broker goes silent": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "c")
			a, c := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			c.sync()
			kept := a.copied()
			a.opensRoom(2)
			a.sync()
			w.restored(1)
			a.sync()
			c.sync()
			room := a.failsWithARoomBelow(c, false, silent)
			a.replaced(kept)
			a.staysOutUnasked("record 2 of generation 0", "force flag")
			if _, err := a.reanchorsAs(true, false, false); err == nil {
				w.fails("a gives up its lost rows, and c's room with nobody asked about that")
			} else {
				a.says(err.Error(), `1 record by "c"`, "no node was ever seen in it", "re-anchor the log on a node whose rows hold them instead",
					"discard flag")
				w.choiceLeadsOn(a, err)
			}
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil || !plan.Opens || plan.Discarded == nil || plan.Discarded.OpID != room || len(plan.Lost) != 1 {
				w.fails("on both words a gives up %v and %v (%v), want c's room and its own", plan.Discarded, plan.Lost, err)
			}
			a.sync()
			c.adoptsFrom("a")
			a.runs()
			w.agrees()
		})
	}
}

// AND ABOUT A ROOM THAT LANDS WHILE IT GOES PAST THAT ONE: c counts, and writes on until it reads a record
// that opened a generation. The count before said nothing of it.
//
// Mutation: count nothing that landed since, where nobody was seen in the generation it goes past.
func TestARoomThatLandsWhileANodeGoesPastItsStoppedReanchorIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "c")
	w.older = true // its row would ask about the replaced database first
	a, c := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	c.sync()
	kept := a.copied()
	a.opensRoom(2)
	a.sync()
	w.restored(1)
	a.sync()
	c.sync()
	if err := a.reanchorsUntil(false, true); err == nil {
		w.fails("a's reanchor went on, want it stopped after its record")
	}
	a.replaced(kept)
	var late string
	w.log.before = func() { late = c.writesUnread(10) }
	_, err := a.reanchorsAs(true, false, false)
	if w.log.before = nil; !errors.Is(err, statelog.ErrReanchorRefused) {
		w.fails("a goes on (%v), and c's room %s is dropped with nobody asked", err, late)
	}
	a.says(err.Error(), "c wrote to", "nothing was committed", "discard flag")
	if plan, err := a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil || plan.Discarded.OpID != late {
		w.fails("on the word a gives up %v (%v), want c's room", plan.Discarded, err)
	}
	a.sync()
	a.runs()
}

// WHAT A REANCHOR BEFORE THE STOPPED ONE GAVE UP IS NOT ASKED ABOUT AGAIN: its operator accepted that when it
// was done, and the stopped one only lacks it too.
//
// Mutation: count all that the stopped one lacks.
func TestWhatWasGivenUpBeforeAStoppedReanchorIsNotAskedAboutAgain(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "c")
	w.older = true // its row would ask about the replaced database first
	a, c := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	c.sync()
	kept := a.copied()
	a.opensRoom(2)
	a.sync()
	w.restored(1)
	c.build()
	c.sync()
	c.opensRoom(3)
	c.sync()
	w.say("  c IS GONE FOR GOOD")
	w.nodes = []*fleetNode{a}
	a.build()
	a.sync()
	if plan, err := a.reanchorsAs(true, false, true); err != nil || plan.Discarded == nil {
		w.fails("a gives up %v (%v), want c's room", plan.Discarded, err)
	}
	a.sync()
	read := len(w.log.recs)
	a.opensRoom(4)
	a.sync()
	w.restored(read)
	a.build()
	a.sync()
	if err := a.reanchorsUntil(false, true); err == nil {
		w.fails("a's second reanchor went on, want it stopped after its record")
	}
	a.replaced(kept)
	if plan, err := a.reanchorsAs(true, false, false); err != nil {
		w.fails("a goes on into %d: %v, want it asked for its lost rows alone", plan.Generation, err)
	}
	a.sync()
	a.runs()
}

// A FORCED REANCHOR THAT WAS STOPPED GAVE NOTHING UP EITHER: the rows the first generation was opened
// over are asked about again, by whichever copy the node has by then.
//
// Mutation: skip what an unfinished reanchor was opened without.
func TestAStoppedForcedReanchorGaveNothingUp(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	a.lostTo(2)
	a.opensRoom(3)
	a.sync()
	newer := a.copied()
	a.replaced(nil)
	if err := a.reanchorsUntil(true, true); err == nil {
		w.fails("the forced reanchor went on, want it stopped after its record")
	}
	a.replaced(older)
	a.staysOutUnasked("record 2 of generation 0", "force flag")
	a.replaced(newer)
	if plan := a.goesOnUnasked(); !slices.Contains(a.rooms(), "room-2") {
		w.fails("a goes on in generation %d with %q, want the room that only its rows held", plan.Generation, a.rooms())
	}
	a.runs()
}

// A PEER THAT A STOPPED REANCHOR WAS TO GO PAST STILL COUNTS: x stands in the generation before, with
// all that was written there, so a takes its rows and opens nothing.
//
// Mutation: ask only about who stands as far as the generation that nobody was seen in.
func TestAPeerThatAStoppedReanchorWentPastStillCounts(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "x")
	a, x := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	x.sync()
	kept := a.copied()
	a.opensRoom(2)
	a.sync()
	x.sync()
	w.restored(1)
	a.sync()
	x.sync()
	x.reanchorsPast(t)
	x.opensRoom(4)
	x.sync()
	a.sync()
	if err := a.reanchorsUntil(true, true); err == nil {
		w.fails("a's forced reanchor went on, want it stopped after its record")
	}
	a.replaced(kept)
	for _, force := range []bool{false, true} {
		if _, err := a.reanchorsAs(force, false, true); err == nil {
			w.fails("a re-anchors past x, which counts and holds more (forced: %v)", force)
		} else {
			a.says(err.Error(), "x", "snapshot")
		}
	}
	w.say("  want a to take x's rows")
}

// reanchorsPast is n's re-anchor over the word of its operator for whatever it asks.
func (n *fleetNode) reanchorsPast(t *testing.T) {
	t.Helper()
	if _, err := n.reanchorsAs(true, false, true); err != nil {
		n.w.fails("%s can't re-anchor on every word: %v", n.id, err)
	}
	n.sync()
}

// WHAT A TRIM TOOK OF WHAT A STOPPED REANCHOR DROPS IS ASKED ABOUT AS WELL: nobody can say any more what
// it was.
//
// Mutation: leave out what the log lost below the record.
func TestATrimBelowAStoppedReanchorIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "c")
	a, c := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	c.sync()
	a.opensRoom(2)
	a.opensRoom(3)
	a.sync()
	kept := a.copied()
	a.opensRoom(4)
	a.sync()
	w.restored(1)
	a.sync()
	c.sync()
	a.failsWithARoomBelow(c, false, false)
	w.trimmedTo(3) // the room was at 2
	a.replaced(kept)
	plan, err := a.reanchorsAs(false, false, true)
	if err == nil {
		w.fails("a goes on into %d, and nobody was asked about what the trim took", plan.Generation)
	}
	a.says(err.Error(), "\"c\" stands on record 2", "force flag") // the one that wrote it
	w.runs = map[string]bool{"a": true}
	delete(w.register, "c")
	if _, err = a.reanchorsAs(false, false, true); err == nil {
		w.fails("with c's row gone a goes on, and nobody was asked about what the trim took")
	}
	a.says(err.Error(), "begins at 3 now", "force flag")
	if plan, err = a.reanchorsAs(true, false, true); err != nil || plan.Gone == nil || plan.Gone.From != 2 || plan.Gone.To != 2 {
		w.fails("on the word a gives up %v (%v), want record 2", plan.Gone, err)
	}
	a.sync()
	a.runs()
}

// A GENERATION OF THE LIVE LOG IS WEIGHED WHATEVER NUMBER THE ROWS CARRY: theirs is of a log that was
// deleted. What the rows the live one was opened over had read is asked about, and the next number is
// past both, since these rows count from their own.
//
// Mutation: skip every generation that is no later than the rows'.
func TestRowsOfADeletedLogAreAskedWhateverTheirNumber(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ before, writes int }{
		"level with it": {1, 0}, "level, and written to": {1, 1}, "past it": {3, 1}, "below it": {0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.sync()
			for i := range tc.before {
				a.lostTo(10 + i)
			}
			kept := a.copied()
			w.deleted()
			a.replaced(nil)
			a.opensRoom(3)
			a.lostTo(4)
			for i := range tc.writes {
				a.opensRoom(20 + i)
			}
			a.sync()
			a.replaced(kept)
			a.staysOutUnasked("record 2 of generation 0", "force flag")
			plan, err := a.reanchorsAs(true, false, false)
			if want := uint32(max(tc.before, 1) + 1); err != nil || plan.Case != statelog.ReanchorReplaced || !plan.Opens ||
				plan.Generation != want {
				w.fails("on the word a goes on (%v) into generation %d by the case %s, want %d", err, plan.Generation, plan.Case, want)
			}
			a.sync()
			if !slices.Contains(a.rooms(), "room-1") || !slices.Contains(a.rooms(), "room-3") {
				w.fails("a holds %q, want its own rooms and the live log's", a.rooms())
			}
			a.runs()
			w.agrees()
		})
	}
}

// ROWS PAST A RESTORED LOG NEED NOT HAVE READ WHAT IT HOLDS: a started over from the log, whose record
// at 2 is another than the one its replaced rows hold, and re-anchored it later. Going on with those rows
// leaves room-3 behind, which is on the log, was told as applied and is in the open generation.
//
// Mutations: ask nothing below where the rows go on; take an evicted writer's word for it, though every
// node had applied the record.
func TestRowsPastARestoredLogAreAskedWhatTheyNeverRead(t *testing.T) {
	t.Parallel()
	for name, writer := range map[string]string{"by a node that counts": "a", "by one that was evicted since": "c"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "c")
			a, c := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.sync()
			c.sync()
			a.opensRoom(2)
			a.sync()
			kept := a.copied()
			w.restored(1)
			a.replaced(nil)
			a.sync()
			by := map[string]*fleetNode{"a": a, "c": c}[writer]
			room := by.opensRoom(3)
			a.sync()
			c.sync()
			a.takes("c", false)
			w.nodes = []*fleetNode{a}
			a.lostTo(4)
			a.opensRoom(5)
			a.sync()
			a.replaced(kept)
			a.staysOutUnasked("record 4 of generation 0", "force flag")
			if _, err := a.reanchorsAs(true, false, false); err == nil {
				w.fails("a goes on without room-3, which the log holds, with nobody asked")
			} else {
				a.says(err.Error(), "had read and this node's don't", fmt.Sprintf("by %q", writer), "discard flag")
			}
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil || !plan.Opens || plan.Discarded == nil || plan.Discarded.OpID != room {
				w.fails("on both words a gives up %v (%v), want room-3", plan.Discarded, err)
			}
			a.sync()
			a.runs()
			w.agrees()
		})
	}
}

// A GENERATION OPENED FROM OTHER ROWS OVER ONE OF THESE isn't these rows' own: the one below it was
// opened over the very rows a has, and the open one from an empty database. So a opens the next, and no
// node that goes on in the open one ends up beside it with other rows.
//
// Mutation: take the rows for the open generation's own once any below it was opened over them.
func TestAGenerationOpenedFromOtherRowsIsNotTheirs(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	kept := a.copied()
	w.deleted()
	a.sync()
	a.goesOn(false)
	a.replaced(nil)
	if err := a.reanchorsUntil(true, true); err == nil {
		w.fails("a's forced reanchor went on, want it stopped after its record")
	}
	a.replaced(kept)
	if plan := a.goesOnUnasked(); !plan.Opens || plan.Generation != 3 {
		w.fails("a goes on in generation %d (opened: %v), want 3 opened", plan.Generation, plan.Opens)
	}
	a.runs()
	w.agrees()
}

// A GENERATION THIS NODE OPENED OVER OTHER ROWS IS NOT ITS TO OPEN AGAIN. a took c's rows and opened
// the second with those, which b stands in, and then got back a database that holds the room which c
// went on without. Under that number it would stand beside b with other rows, and nobody would know.
//
// Mutation: finish an own generation whatever rows it was opened over.
func TestAnOwnGenerationIsNotOpenedAgainOverOtherRows(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b", "c")
	a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
	all := func() {
		for _, n := range w.nodes {
			n.sync()
		}
	}
	a.opensRoom(1)
	all()
	c.opensRoom(2)
	c.sync()
	w.restored(1)
	a.opensRoom(3)
	a.sync()
	kept := a.copied()
	c.goesOn(false)
	a.adopts(c)
	b.adopts(c)
	c.opensRoom(4)
	all()
	w.restored(3)
	a.goesOn(false)
	b.adopts(a)
	all()
	a.replaced(kept)
	for _, gone := range []string{"b", "c"} {
		_, _ = a.gates(gone, false, w.op())
	}
	plan, err := a.reanchorsAs(false, false, true)
	if err != nil || plan.Generation != 3 {
		w.fails("a opens generation %d (%v), want 3, past the one b stands in", plan.Generation, err)
	}
	all()
	if !slices.Contains(a.rooms(), "room-3") {
		w.fails("a holds %v, want room-3 still in it", a.rooms())
	}
	w.agrees()
}

// refusesTx is rows that take no transaction.
type refusesTx struct{ statelog.Estate }

func (refusesTx) Tx(context.Context, func(*sql.Tx) error) error { return errDied }

// AN ANSWER ABOUT LOST RECORDS THAT STOPPED HALFWAY IS FINISHED BY THE SAME ANSWER, under the number its record has. Its
// rows are the very ones that the record names and the log goes on from them, so nothing about them says that a database
// was replaced. ONE THAT WENT ON IN AN OPEN GENERATION and opened the next over it is finished the same way. What the loss
// needs is done each time, since nobody knows here whether it still stands.
//
// Mutations: finish it and leave out what the loss needs; refuse rows below this node's own record before asking what they had read; finish it over any rows; finish it
// with no flag.
func TestAnAnswerThatStoppedHalfwayIsFinished(t *testing.T) {
	t.Parallel()
	faults := map[string]func(*statelog.ReanchorDeps){
		"its consumer isn't moved":     func(d *statelog.ReanchorDeps) { d.Consumer = fleetReset{dies: true} },
		"its transaction doesn't land": func(d *statelog.ReanchorDeps) { d.DB = refusesTx{d.DB} },
	}
	for fault, faulty := range faults {
		for name, open := range map[string]bool{"on a log nobody re-anchored": false, "in an open generation": true} {
			t.Run(name+", "+fault, func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a")
				a := w.nodes[0]
				a.opensRoom(1)
				a.sync()
				want, gen := statelog.ReanchorLost, uint32(1)
				if open {
					a.opensRoom(2)
					a.sync()
				}
				kept := a.copied()
				if ends := len(w.log.recs); open {
					w.again(1)
					a.goesOn(false)
					want, gen, ends = statelog.ReanchorReplaced, 2, len(w.log.recs)
					a.opensRoom(3)
					a.sync()
					w.again(ends)
				} else {
					a.opensRoom(2)
					a.sync()
					w.again(ends)
				}
				a.replaced(kept)
				a.staysOutUnasked("discard flag")

				losses := 0
				needs := func(d *statelog.ReanchorDeps) {
					d.BeforeLoss = func(context.Context) error { losses++; return nil }
				}
				a.faulty = func(d *statelog.ReanchorDeps) { needs(d); faulty(d) }
				if _, err := a.reanchorsAs(false, false, true); !errors.Is(err, errDied) {
					w.fails("a's answer ends in %v, want it stopped after its record", err)
				}
				a.faulty = needs
				opened := len(w.opened)
				a.build()
				a.sync()
				a.staysOutUnasked("discard flag")
				plan, err := a.reanchorsAs(false, false, true)
				if err != nil || plan.Case != want || plan.Generation != gen || len(w.opened) != opened || plan.ReadBefore == nil {
					w.fails("given again it is %+v (%v) and opens %d generations more, want case %s in %d", plan, err,
						len(w.opened)-opened, want, gen)
				}
				if losses != 2 {
					w.fails("what the loss needs was done %d times, want it at each of the two", losses)
				}
				if a.sync(); !a.up() || a.stands().gen != gen || a.opensAgain() {
					w.fails("a is up %v at %+v, want it in generation %d for good", a.up(), a.stands(), gen)
				}
			})
		}
	}
}

// OTHER ROWS THAN THE RECORD NAMES are another database's: where an older copy came in between, they go on into the generation
// the record opened, as those of any replaced database do, and nothing is finished as the answer it was.
func TestAnOlderCopyGoesOnIntoWhatTheAnswerOpened(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	a.opensRoom(2)
	a.sync()
	kept, ends := a.copied(), len(w.log.recs)
	a.opensRoom(3)
	a.sync()
	w.again(ends)
	a.replaced(kept)
	if _, err := a.reanchorsAs(false, true, true); !errors.Is(err, errDied) {
		w.fails("a's answer ends in %v, want it stopped after its record", err)
	}
	a.replaced(older)
	if plan, err := a.reanchorsAs(false, false, true); err != nil || plan.Case != statelog.ReanchorReplaced || plan.Generation != 1 || plan.Opens {
		w.fails("over older rows a goes on as %+v (%v), want case %s in generation 1", plan, err, statelog.ReanchorReplaced)
	}
}
