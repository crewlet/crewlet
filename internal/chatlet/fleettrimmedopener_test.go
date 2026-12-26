package chatlet_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// trimmedOpener is a alone in the generation it opened over a log restored to its second record, or in the
// one after that, with rooms 10 to 12 written since and the record that opened it trimmed. kept is a's
// database from before all of that and backup the one from after room 11.
func trimmedOpener(t *testing.T, twice bool) (w *fleetWorld, a, kept, backup *fleetNode, gen uint32) {
	w = newFleetWorld(t, "a")
	a, gen = w.nodes[0], 1
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	kept = a.copied()
	a.opensRoom(3)
	a.sync()
	w.again(2)
	a.goesOn(false)
	if twice {
		a.opensRoom(4)
		a.opensRoom(5)
		a.sync()
		w.again(len(w.log.recs) - 1)
		a.goesOn(false)
		gen = 2
	}
	opened := uint64(len(w.log.recs))
	a.opensRoom(10)
	a.opensRoom(11)
	a.sync()
	backup = a.copied()
	a.opensRoom(12)
	a.sync()
	w.trimmedTo(opened + 1)
	return w, a, kept, backup, gen
}

func (n *fleetNode) hasRooms(want ...string) {
	n.w.t.Helper()
	have := n.rooms()
	for _, room := range want {
		if !slices.Contains(have, room) {
			n.w.fails("%s holds %v, want %s among them", n.id, have, room)
		}
	}
}

// THE LAST NODE KEEPS WHAT THE LOG STILL HOLDS OF ITS GENERATION, whose opening record a trim took before its
// database was lost: it wrote there itself, so it stood there. The force flag alone brings it on, since no
// record on the log is given up, and the answer names what the trim took.
//
// Mutations: look only for generations whose record is on the log; ask for the discard flag as well; leave the
// generation out of the answer.
func TestALostDatabaseKeepsAGenerationWithoutItsOpener(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ older, twice bool }{
		"an empty database": {},
		"an older copy":     {older: true},
		"an empty database, its second generation": {twice: true},
		"an older copy, its second generation":     {older: true, twice: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, kept, _, gen := trimmedOpener(t, tc.twice)
			gone := statelog.GoneRecords{From: 1, To: w.log.first - 1}
			if !tc.older {
				kept = nil
			} else {
				gone.From = 3
			}
			a.replaced(kept)
			a.staysOutUnasked("put that one back", "newest backup", "gone", "force flag")
			plan, err := a.reanchorsAs(true, false, false)
			if a.sync(); err != nil || !a.up() {
				w.fails("with the force flag a goes on: %v (%v)", a.up(), err)
			}
			a.hasRooms("room-10", "room-11", "room-12")
			if plan.Generation != gen+1 || plan.OpenerGone != gen || plan.Discarded != nil || plan.Gone == nil || *plan.Gone != gone {
				w.fails("the answer is %+v, want generation %d over %d, whose record is gone with %s", plan, gen+1, gen, gone.String())
			}
			if a.opensAgain() {
				w.fails("the same command opens another generation")
			}
		})
	}
}

// A BACKUP OF THAT GENERATION needs no command. Put back after the node went on without it, it goes on too,
// once its operator was asked: it holds what the trim took, and nobody can say that it stood in the very
// generation that was gone on over.
//
// Mutations: take that generation's rows for any other's; go on with them unasked.
func TestABackupOfAGenerationWithoutItsOpenerIsTaken(t *testing.T) {
	t.Parallel()
	w, a, _, backup, gen := trimmedOpener(t, false)
	a.replaced(nil)
	a.replaced(backup)
	if a.sync(); !a.up() {
		w.fails("a doesn't go on with its backup by itself")
	}
	a.hasRooms("room-1", "room-2", "room-10", "room-11", "room-12")
	a.replaced(nil)
	if _, err := a.reanchorsAs(true, false, false); err != nil {
		w.fails("with the force flag a is refused: %v", err)
	}
	a.sync()
	a.replaced(backup)
	a.staysOutUnasked("force flag")
	plan, err := a.reanchorsAs(true, false, false)
	if a.sync(); err != nil || !a.up() || plan.Generation != gen+2 {
		w.fails("a goes on with its backup: %v (%v), in generation %d, want %d", a.up(), err, plan.Generation, gen+2)
	}
	a.hasRooms("room-1", "room-2", "room-10", "room-11", "room-12")
}

// THE DISCARD FLAG IS ASKED FOR WHERE NOTHING SAYS THAT GENERATION COUNTED, and the question says what isn't
// known: the trim's floor doesn't say which one stood, or it says a later one, or no record of this node is in
// it. In the first two what the log holds of it is kept.
//
// Mutations: take an unread floor for one that says nothing came after; go by the floor's writer alone; count
// what the evicted peer wrote as given up with it.
func TestAGenerationNothingSpeaksForIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		floor func(w *fleetWorld)
		says  string
	}{
		"the floor can't be read":       {func(w *fleetWorld) { w.floorUnread = true }, "doesn't say which generation"},
		"the floor is gone":             {func(w *fleetWorld) { w.floorBy = "" }, "doesn't say which generation"},
		"another node stood in a later": {func(w *fleetWorld) { w.floorBy, w.floor.gen = "z", 2 }, "generation 2 stood by then"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, _, _, _ := trimmedOpener(t, false)
			a.replaced(nil)
			tc.floor(w)
			if tc.says != "" && w.floorBy == "z" {
				w.nodes = append(w.nodes, w.join("z"))
				w.nodes = slices.DeleteFunc(w.nodes, func(m *fleetNode) bool { return m.id == "z" })
			}
			_, err := a.reanchorsAs(true, false, false)
			if err == nil {
				w.fails("a goes on with the force flag alone")
			}
			a.says(err.Error(), tc.says, "newest backup", "discard flag")
			if _, err = a.goesByWord(); err != nil || !a.up() {
				w.fails("a goes on as it is told: %v (%v)", a.up(), err)
			}
			a.hasRooms("room-10", "room-11", "room-12")
		})
	}
	t.Run("only an evicted node wrote there", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b")
		a, b := w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.opensRoom(2)
		a.sync()
		w.again(1)
		a.goesOn(false)
		b.adoptsFrom("a")
		a.opensRoom(4)
		a.sync()
		b.sync()
		w.trimmedTo(3)
		w.nodes = []*fleetNode{b}
		if _, err := b.gates("a", false, w.op()); err != nil {
			t.Fatal(err)
		}
		b.replaced(nil)
		_, err := b.reanchorsAs(true, false, false)
		if err == nil {
			w.fails("b goes on without a's room, which it had read, and isn't asked")
		}
		b.says(err.Error(), "No record of this node stands in generation 1", "newest backup", "discard flag")
	})
}
