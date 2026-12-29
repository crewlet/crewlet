package chatlet_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
)

func roomID(z int) string { return fmt.Sprintf("00000000-0000-7000-8000-%012d", z) }

// writes lands rec as n's, written in the generation n stands in.
func (n *fleetNode) writes(rec chatlet.MutationRecord) { n.writesIn(n.stands().gen, rec) }

// writesIn lands rec as n's, written in generation gen.
func (n *fleetNode) writesIn(gen uint32, rec chatlet.MutationRecord) {
	w := n.w
	rec.OpID, rec.Gen, rec.Writer = w.op(), gen, n.id
	body, err := chatlet.Encode(rec)
	w.must(err)
	env, err := chatlet.Domain{}.Envelope(body)
	w.must(err)
	subject := chatlet.Domain{}.Stream().SubjectPrefix + "." + env.Subject.Kind + "." + env.Subject.ID
	seq, _, err := w.log.Append(w.t.Context(), subject, rec.OpID, nil, w.signer.Seal(body))
	w.must(err)
	w.say("  %s's %s on %s at %d", n.id, rec.Op, env.Subject, seq)
}

// aboutRoom is a later record that builds on room z.
var aboutRoom = map[string]func(z int) chatlet.MutationRecord{
	"a post": func(z int) chatlet.MutationRecord {
		return applyPostRecord(roomID(z), "00000000-0000-7000-8000-000000000900", "words", "")
	},
	"a topic": func(z int) chatlet.MutationRecord {
		return applyRecord(chatlet.ChannelSubject(roomID(z)), chatlet.OpPatch, "x",
			chatlet.ChannelPatch{V: chatlet.DocumentVersion, Topic: new("other")}, chatlet.ScopeSet{Subject: true})
	},
}

// lostRoom is each way to rows that went on without room 3, over a log that still holds a record about it.
// Every node of the world but a has read all of it by then, and is evicted: while one counts, nothing is lost.
var lostRoom = map[string]func(w *fleetWorld, later chatlet.MutationRecord) (kept []string){
	"a restored log lost it": func(w *fleetWorld, later chatlet.MutationRecord) []string {
		a := w.nodes[0]
		one := a.copied()
		a.lostTo(3, w.nodes[1:]...)
		a.writes(later)
		a.opensRoom(4)
		w.syncs()
		a.replaced(one)
		w.goneForGood()
		a.goesOn(true)
		return []string{"room-1", "room-4"}
	},
	"a trim took it": func(w *fleetWorld, later chatlet.MutationRecord) []string {
		a := w.nodes[0]
		one := a.copied()
		a.opensRoom(3)
		a.opensRoom(4)
		a.writes(later)
		a.opensRoom(5)
		w.syncs()
		w.goneForGood() // while a's rows can still say so
		w.trimmedTo(4)
		a.replaced(one)
		a.goesOn(true)
		return []string{"room-1", "room-5"}
	},
}

// hasOnly is n holding these rooms and no other.
func (n *fleetNode) hasOnly(want ...string) {
	n.w.t.Helper()
	if have := n.rooms(); !slices.Equal(have, want) {
		n.w.fails("%s holds %q, want %q", n.id, have, want)
	}
}

// leftOut is n saying that it left out this many records of before its newest generation, and the newest of them.
func (n *fleetNode) leftOut(count uint64) {
	n.w.t.Helper()
	have := n.runner.LeftOut()
	if len(have) != 1 || have[0].Count != count || have[0].Generation != n.stands().gen || have[0].Newest.Seq == 0 ||
		!strings.Contains(have[0].Newest.Subject, roomID(3)) {
		n.w.fails("%s says that it left out %+v, want %d in generation %d, about room 3", n.id, have, count, n.stands().gen)
	}
}

// goneForGood is every node but the first evicted by it, which no re-anchor of the first goes past before.
func (w *fleetWorld) goneForGood() {
	for _, n := range w.nodes[1:] {
		w.nodes[0].takes(n.id, false)
	}
}

// syncs is every node reading what the log holds.
func (w *fleetWorld) syncs() {
	for _, n := range w.nodes {
		n.sync()
	}
}

// WHAT BUILDS ON A ROW THAT WENT WITH A DECIDED LOSS IS LEFT OUT, and the log goes on behind it. An
// applier that takes the missing row for its own mistake tries that record again for ever.
//
// Mutations: ask nothing; ask only where a restored log lacked records, or only where a trim took them; count
// it in the rows alone, or in the process alone.
func TestWhatBuildsOnALostRoomIsLeftOut(t *testing.T) {
	t.Parallel()
	for way, loses := range lostRoom {
		for what, later := range aboutRoom {
			t.Run(way+", "+what, func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a")
				a := w.nodes[0]
				a.opensRoom(1)
				a.sync()
				kept := loses(w, later(3))
				a.hasOnly(kept...)
				a.leftOut(1) // by the very run that left it out: the next one reads the rows
				a.opensRoom(6)
				a.sync()
				a.hasOnly(append(kept, "room-6")...)
				a.leftOut(1)
				a.build() // it starts again, and reads its rows once it runs
				a.sync()
				a.leftOut(1)
			})
		}
	}
}

// NOBODY STANDS IN THE NEW GENERATION WITH THE LOST ROW: a node that applied the later record while it
// still had the room was evicted before the loss was decided, and counts again only with the rows of the one
// that went on. Two nodes that read the same records of the same generation and hold other rows would never
// be told apart again.
//
// Mutations: let a node stand in a generation that was opened over rows with less than its own.
func TestANodeThatHoldsTheLostRoomDoesNotStandBesideTheOthers(t *testing.T) {
	t.Parallel()
	for way, loses := range lostRoom {
		for what, later := range aboutRoom {
			t.Run(way+", "+what, func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				a, b := w.nodes[0], w.nodes[1]
				a.opensRoom(1)
				w.syncs()
				kept := loses(w, later(3))
				a.hasOnly(kept...)
				b.sync()
				t.Logf("b, back again: %+v with %q", b.stands(), b.rooms())
				if found := w.alike(); len(found) > 0 {
					t.Fatalf("before b takes any rows: %v", found)
				}
				a.takes("b", true)
				b.sync()
				t.Logf("b, readmitted: %+v with %q", b.stands(), b.rooms())
				if at := b.stands(); !at.stopped && at.gen == a.stands().gen {
					t.Fatalf("b counts again beside a with rows of its own: %+v holding %q, and a %q", at, b.rooms(), a.rooms())
				}
				b.beat(true, map[string]bool{"a": true, "b": true})
				t.Logf("b, after a beat: %+v with %q", b.stands(), b.rooms())
				a.opensRoom(6)
				w.syncs()
				for _, n := range w.nodes {
					n.hasOnly(append(kept, "room-6")...)
				}
			})
		}
	}
}

// ROWS THAT READ THE LOG AGAIN LEAVE OUT THE SAME RECORD, though they reach it below the record that says
// what was lost.
//
// Mutations: leave the reanchors that a generation record says out of the question.
func TestADatabaseThatReadsAgainLeavesOutTheSameRecord(t *testing.T) {
	t.Parallel()
	for what, later := range aboutRoom {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(1)
			a.sync()
			kept := lostRoom["a restored log lost it"](w, later(3))
			a.replaced(nil)
			t.Logf("a, empty: %+v", a.stands())
			if !a.up() {
				a.goesOn(false)
			}
			a.hasOnly(kept...)
		})
	}
}

// leftOuts is what n says that it left out: how many, and the newest, by the generation that was opened next.
func (n *fleetNode) leftOuts() (says []string) {
	for _, l := range n.runner.LeftOut() {
		says = append(says, fmt.Sprintf("%d before generation %d, the last at %d", l.Count, l.Generation, l.Newest.Seq))
	}
	return says
}

// leavesOut is n saying what it left out, as want has it, now and once it has started again.
func (n *fleetNode) leavesOut(when string, want []string) {
	n.w.t.Helper()
	for _, now := range []string{when, when + ", started again"} {
		if have := n.leftOuts(); !slices.Equal(have, want) {
			n.w.fails("%s says that it left out %q %s, want %q", n.id, have, now, want)
		}
		n.build()
		n.sync()
	}
}

// goesOnAnyway is n's rows brought on, by the first of the ways that takes the least.
func (n *fleetNode) goesOnAnyway() {
	n.w.t.Helper()
	var err error
	for _, flags := range []struct{ force, discard bool }{{}, {force: true}, {force: true, discard: true}} {
		if n.up() {
			return
		}
		_, err = n.reanchorsAs(flags.force, false, flags.discard)
		n.sync()
	}
	if !n.up() {
		n.w.fails("%s can't go on: %v", n.id, err)
	}
}

// afterALoss is what comes after a decided loss into generation gen, and what more a's rows leave out by it: the one
// that the loss left out is at seq. It answers with every line of theirs.
var afterALoss = map[string]func(a *fleetNode, gen uint32, seq uint64) []string{
	"nothing more": func(_ *fleetNode, gen uint32, seq uint64) []string { return leftOutLines(gen, seq) },
	"a reanchor that gives nothing up": func(a *fleetNode, gen uint32, seq uint64) []string {
		a.lostTo(7)
		return leftOutLines(gen, seq)
	},
	"another loss": func(a *fleetNode, gen uint32, seq uint64) []string {
		two := a.copied()
		a.lostTo(8)
		a.writes(aboutRoom["a post"](8))
		last := uint64(len(a.w.log.recs))
		a.opensRoom(9)
		a.sync()
		a.replaced(two)
		a.goesOn(true)
		return append(leftOutLines(a.stands().gen, last), leftOutLines(gen, seq)...)
	},
	"a restore that takes a later one": func(a *fleetNode, gen uint32, seq uint64) []string {
		a.leavesOutALateOne(gen)
		a.w.restored(len(a.w.log.recs) - 1)
		a.goesOnAnyway()
		return leftOutLines(gen, seq)
	},
	"a restore, and another record where a later one was": func(a *fleetNode, gen uint32, seq uint64) []string {
		a.leavesOutALateOne(gen)
		a.w.restored(len(a.w.log.recs) - 1)
		a.writesIn(gen, applyRecord(chatlet.ChannelSubject(roomID(1)), chatlet.OpPatch, "x",
			chatlet.ChannelPatch{V: chatlet.DocumentVersion, Topic: new("other")}, chatlet.ScopeSet{Subject: true}))
		a.build()
		a.sync()
		a.goesOnAnyway()
		return leftOutLines(gen, seq)
	},
	"a restore that takes the reanchor itself": func(a *fleetNode, gen uint32, seq uint64) []string {
		at := len(a.w.log.recs)
		for !strings.HasPrefix(a.w.log.recs[at-1].subject, openerSubject) {
			at--
		}
		a.w.restored(at - 1)
		a.build()
		a.sync()
		a.goesOnAnyway()
		return leftOutLines(gen, seq) // the next one's record says that this one was
	},
}

func leftOutLines(gen uint32, seq uint64) []string {
	return []string{fmt.Sprintf("1 before generation %d, the last at %d", gen, seq)}
}

// leavesOutALateOne is n reading a post to room 3 that somebody wrote who hadn't read of generation gen yet.
func (n *fleetNode) leavesOutALateOne(gen uint32) {
	n.w.t.Helper()
	n.writesIn(gen-1, aboutRoom["a post"](3))
	n.sync()
	if have := n.leftOuts(); len(have) != 1 || !strings.HasPrefix(have[0], "2 before") {
		n.w.fails("%s says that it left out %q, want the late one counted too", n.id, have)
	}
}

// A GENERATION'S NUMBER SAYS NOTHING OF ANOTHER LOG: rows put back from a log that was deleted since have read nothing of
// this one, however high the generation was that they stood in there.
//
// Mutation: go by the number alone.
func TestABackupOfAnEarlierLogGoesOnPastWhatBuildsOnALoss(t *testing.T) {
	t.Parallel()
	for _, earlier := range []uint32{0, 1, 2} {
		t.Run(fmt.Sprintf("from its generation %d", earlier), func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			a.opensRoom(90)
			a.sync()
			for i := range int(earlier) {
				a.lostTo(80 + i)
			}
			if at := a.stands(); at.gen != earlier {
				w.fails("a stands at %+v, want generation %d", at, earlier)
			}
			backup := a.copied()
			w.deleted()
			a.replaced(nil)
			a.sync()
			a.opensRoom(1)
			a.lostTo(3) // into 1, by its rows alone
			a.writes(aboutRoom["a post"](3))
			a.opensRoom(4)
			a.sync()
			a.replaced(backup)
			a.goesOn(true)
			a.leftOut(1)
			if rooms := a.rooms(); !slices.Contains(rooms, "room-1") || !slices.Contains(rooms, "room-4") || slices.Contains(rooms, "room-3") {
				w.fails("a holds %q, want rooms 1 and 4, and 3 gone", rooms)
			}
		})
	}
}

// ROWS SAY THE SAME OF WHAT WAS LEFT OUT WHEREVER THEY COME FROM: whether they ran through, were put back from a
// backup of before the loss or of after it, or were taken from a peer. A node that counted for itself would lose
// its count with its database, count what it reads again twice, or go on naming what a restore has since taken.
//
// Mutations: keep a count beside the reanchor; count under the newest reanchor; leave what a restore took; drop only
// what lies past the log's end; drop everything as a checkpoint is placed.
func TestWhatWasLeftOutIsSaidAlikeWhereverTheRowsComeFrom(t *testing.T) {
	t.Parallel()
	for way, loses := range lostRoom {
		for then, goes := range afterALoss {
			for _, from := range []string{"a backup of before the loss", "a backup of after the loss", "nothing", "a peer"} {
				t.Run(way+", "+then+", rows from "+from, func(t *testing.T) {
					t.Parallel()
					w := newFleetWorld(t, "a", "b")
					a, b := w.nodes[0], w.nodes[1]
					a.opensRoom(1)
					w.syncs()
					before := a.copied()
					loses(w, aboutRoom["a post"](3))
					left := a.runner.LeftOut()
					if len(left) != 1 || left[0].Count != 1 {
						w.fails("a says that it left out %+v by the loss, want one", left)
					}
					after := a.copied()
					want := goes(a, left[0].Generation, left[0].Newest.Seq)
					a.leavesOut("having run through", want)
					switch from {
					case "a backup of before the loss":
						a.replaced(before)
					case "a backup of after the loss":
						a.replaced(after)
					case "nothing":
						a.replaced(nil)
					case "a peer":
						a.takes("b", true)
						a.sync()
						b.beat(true, map[string]bool{"a": true, "b": true})
						b.sync()
						if b.stands() != a.stands() {
							w.fails("b stands at %+v, a at %+v", b.stands(), a.stands())
						}
						b.leavesOut("on a's rows", want)
						return
					}
					a.goesOnAnyway()
					a.leavesOut("with rows from "+from, want)
				})
			}
		}
	}
}
