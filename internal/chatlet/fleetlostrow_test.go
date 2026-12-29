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
func (n *fleetNode) writes(rec chatlet.MutationRecord) {
	w := n.w
	rec.OpID, rec.Gen, rec.Writer = w.op(), n.stands().gen, n.id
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

// leftOut is n saying that it left out this many records for its newest reanchor, and the newest of them.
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
