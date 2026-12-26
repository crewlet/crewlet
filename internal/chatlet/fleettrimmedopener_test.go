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
			a.staysOutUnasked("put that one back", "newest backup", "with them the one that opened", "force flag")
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
	a.staysOutUnasked("up to a record nobody kept the name of", "force flag")
	plan, err := a.reanchorsAs(true, false, false)
	if a.sync(); err != nil || !a.up() || plan.Generation != gen+2 || len(plan.Lost) != 1 {
		w.fails("a goes on with its backup: %v (%v), in generation %d, want %d, and says %v is lost, want one", a.up(),
			err, plan.Generation, gen+2, plan.Lost)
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
	t.Run("this node only read there", func(t *testing.T) {
		t.Parallel()
		w := newFleetWorld(t, "a", "b", "c")
		a, b := w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.opensRoom(2)
		a.sync()
		w.again(1)
		a.goesOn(false)
		c := w.nodes[2]
		b.adoptsFrom("a")
		c.adoptsFrom("a")
		a.opensRoom(4)
		a.sync()
		c.sync()
		w.trimmedTo(3)
		w.floorBy = "a"
		if _, err := c.gates("a", false, w.op()); err != nil {
			t.Fatal(err)
		}
		b.sync()
		w.say("  a AND c ARE GONE FOR GOOD")
		w.nodes = []*fleetNode{b}
		b.replaced(nil)
		_, err := b.reanchorsAs(true, false, false)
		if err == nil {
			w.fails("b goes on without a's room, which it had read, and isn't asked")
		}
		b.says(err.Error(), `holds 2 records by "a" and "c"`, "No record of this node stands in generation 1", "newest backup",
			"discard flag")
	})
}

// A PEER RETIRED LONG AGO KEEPS NOTHING FROM THE LAST NODE: a trim took its eviction with the record that opened
// the generation both stood in, so the log says no more that it is gone. The force flag goes past it, over that
// generation, and the answer names it. What a wrote there itself is no question of the discard flag's.
//
// Mutation: give the generation up where the log doesn't say that each node seen in it is gone.
func TestAPeerRetiredBeforeTheTrimCostsNothing(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	b.sync()
	w.again(1)
	a.goesOn(false)
	b.adoptsFrom("a")
	a.opensRoom(4)
	a.sync()
	b.sync()
	w.nodes = []*fleetNode{a}
	if _, err := a.gates("b", false, w.op()); err != nil {
		t.Fatal(err)
	}
	for z := range 3 {
		a.opensRoom(10 + z)
	}
	a.sync()
	w.trimmedTo(uint64(len(w.log.recs)) - 2)
	a.replaced(nil)
	a.staysOutUnasked("b", "force flag")
	plan, err := a.reanchorsAs(true, false, false)
	if a.sync(); err != nil || !a.up() || plan.OpenerGone != 1 ||
		!slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "b" }) {
		w.fails("with the force flag a goes on: %v (%v), %+v, want generation 1 kept and b named", a.up(), err, plan)
	}
	a.hasRooms("room-10", "room-11", "room-12")
}

// A GENERATION OF WHICH THE LOG HOLDS NO RECORD GIVES NOTHING TO KEEP, so it isn't gone on over, whatever the
// trim's floor says: a restore took it, and the floor is of before that. What the log holds is of the one
// below, and is kept.
//
// Mutation: go on over the generation this node published the floor in.
func TestAFloorOfAGenerationARestoreTookIsNoGeneration(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 6 {
		a.opensRoom(z)
	}
	a.sync()
	w.trimmedTo(3)
	w.again(5)
	a.goesOn(false)
	a.opensRoom(10)
	a.opensRoom(11)
	a.sync()
	w.trimmedTo(7)
	w.log.first, w.floorStays = 3, true
	w.restored(5)
	a.replaced(nil)
	if _, err := a.reanchorsAs(true, false, false); err != nil {
		w.fails("with the force flag a is refused: %v", err)
	}
	a.sync()
	a.hasRooms("room-2", "room-3", "room-4")
}

// A RECORD OF AN OLDER GENERATION THAT LANDED AFTER THE OPENER counts for nobody, and once a trim took that
// opener nothing says so. It is asked about by name and left out, and what counted is kept.
//
// Mutation: go on in the older generation, which brings that record back and drops the ones that counted.
func TestARecordFromBeforeATrimmedOpenerIsAskedAbout(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	b.opensRoom(2)
	b.sync()
	a.sync()
	w.again(1)
	b.writesUnread(3)
	a.goesOn(true)
	opened := uint64(len(w.log.recs))
	late := b.writesUnread(7)
	a.opensRoom(4)
	a.opensRoom(5)
	a.sync()
	w.nodes = []*fleetNode{a}
	w.trimmedTo(opened + 1)
	a.replaced(nil)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("a goes on with the force flag alone, and nobody was asked about b's record")
	}
	a.says(err.Error(), "b", "in other generations than 1", "discard flag")
	if _, err = a.reanchorsAs(true, false, true); err != nil {
		w.fails("with both flags a is refused: %v", err)
	}
	a.sync()
	if a.hasRooms("room-4", "room-5"); a.holdsOp(late) {
		w.fails("a holds b's record, which counted for nobody")
	}
}

// A PEER THAT DIED BEFORE ANYBODY EVICTED IT COSTS NOTHING THE LOG HOLDS EITHER, whether a trim left the record
// with which it opened the generation both stood in or took it. b can't evict it, since the log begins past b's
// rows, so the force flag goes past it: the question says so, the answer names it, and b's room is kept.
//
// Mutation: go on only over what an evicted node opened, or this one.
func TestAPeerThatDiedUnevictedCostsNothingTheLogHolds(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]uint64{"the opener is on the log": 2, "it's the log's first": 3, "a trim took it": 4} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for z := range 3 {
				a.opensRoom(1 + z)
			}
			a.sync()
			b.sync()
			w.again(2)
			a.goesOn(false)
			b.adoptsFrom("a")
			a.opensRoom(4)
			a.opensRoom(5)
			b.sync()
			b.opensRoom(6)
			a.sync()
			b.sync()
			w.trimmedTo(first)
			w.say("  a IS GONE FOR GOOD, and nobody evicted it")
			w.nodes = []*fleetNode{b}
			b.replaced(nil)
			b.staysOutUnasked(`"a"`, `stop "a"`, "force flag", `only the rows of "a" hold may be lost with them`)
			plan, err := b.reanchorsAs(true, false, false)
			if b.sync(); err != nil || !b.up() || plan.Discarded != nil ||
				!slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "a" }) {
				w.fails("with the force flag b goes on: %v (%v), %+v, want nothing on the log dropped and a named", b.up(), err, plan)
			}
			for _, room := range []string{"room-4", "room-5", "room-6"} {
				if !slices.Contains(b.rooms(), room) {
					w.fails("b holds %q, want %s, which the log holds", b.rooms(), room)
				}
			}
		})
	}
}

// A BACKUP THAT WENT ANOTHER WAY BELOW A TRIM holds none of what the log has left, so where the two parted lies
// among the records the trim took. The question names all of those, not only the ones past the backup's end, of
// which there are none here. So does the answer.
//
// Mutation: name only what was removed past the rows' own position.
func TestABackupThatPartedBelowATrimIsToldWhatItLacks(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := range 4 {
		a.opensRoom(1 + z)
	}
	a.sync()
	kept := a.copied()
	w.again(1)
	a.goesOn(false)
	for z := range 3 {
		a.opensRoom(10 + z)
	}
	a.sync()
	w.trimmedTo(4)
	a.replaced(kept)
	_, err := a.reanchorsAs(true, false, false)
	if err == nil {
		w.fails("a goes on with the force flag alone, over rows the log went another way than")
	}
	a.says(err.Error(), "from 1 to 3 are gone", "went another way somewhere below 4", "newest backup", "discard flag")
	plan, err := a.reanchorsAs(true, false, true)
	if a.sync(); err != nil || !a.up() || plan.Gone == nil || plan.Gone.From != 1 || plan.Gone.To != 3 {
		w.fails("with both flags a goes on: %v (%v), %+v, want 1 to 3 named as gone", a.up(), err, plan)
	}
}
