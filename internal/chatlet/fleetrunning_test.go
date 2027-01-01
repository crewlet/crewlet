package chatlet_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
)

// besideAnother is a, which runs and holds rooms 1 to 7, and b, whose database was replaced by an empty one
// once a trim had taken the log's beginning: of a log that was re-anchored once, or of one that never was.
func besideAnother(t *testing.T, reanchored bool) (w *fleetWorld, a, b *fleetNode) {
	w = newFleetWorld(t, "a", "b")
	a, b = w.nodes[0], w.nodes[1]
	both := func(rooms ...int) {
		for _, room := range rooms {
			a.opensRoom(room)
		}
		a.sync()
		b.sync()
	}
	both(1, 2, 3)
	if reanchored {
		w.again(2)
		a.goesOn(false)
		b.beat(true, map[string]bool{"a": true, "b": true})
	}
	both(4, 5, 6, 7)
	w.trimmedTo(4)
	b.replaced(nil)
	w.runs = map[string]bool{"a": true, "b": true}
	return w, a, b
}

// NO FLAG TAKES A NODE PAST ONE THAT RUNS, which holds and serves all that this one lacks: the refusal says who
// runs and that this node takes its snapshot, and nothing lands on the log. Once that one is stopped, the
// force flag goes past it, and the answer says whose rows are given up.
//
// Mutations: ask only about peers that re-anchored; let the force flag, or both, go past one that runs.
func TestNoFlagGoesPastANodeThatRuns(t *testing.T) {
	t.Parallel()
	for name, reanchored := range map[string]bool{"re-anchored once": true, "never re-anchored": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b := besideAnother(t, reanchored)
			held, landed := a.rooms(), len(w.log.recs)
			for _, discard := range []bool{false, true} {
				if _, err := b.reanchorsAs(true, false, discard); err == nil || !strings.Contains(err.Error(), "a is running") ||
					!strings.Contains(err.Error(), `takes a snapshot of "a" by itself`) {
					w.fails("b re-anchors beside a, which runs (discard %v): %v, want refused, saying so", discard, err)
				}
			}
			if a.sync(); len(w.log.recs) != landed || !a.up() || !slices.Equal(a.rooms(), held) {
				w.fails("the refused verbs left %d records and a with %v, want %d and %v", len(w.log.recs), a.rooms(), landed, held)
			}
			if b.beat(true, w.runs); !b.up() || !slices.Equal(b.rooms(), held) {
				w.fails("b holds %v beside a, want its snapshot: %v", b.rooms(), held)
			}

			b.replaced(nil)
			w.runs["a"] = false
			plan, err := b.reanchorsAs(true, false, true)
			if err != nil || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "a" }) {
				w.fails("b goes on once a is stopped: %v, giving up %v, want a's rows named", err, plan.GivenUp)
			}
		})
	}
}

// WHERE NOBODY CAN TELL WHO RUNS, the force flag decides, as it does for an eviction. The question before it
// says so and names whom to stop: a flag accepts what was named.
//
// Mutation: ask for the flag and say nothing of it.
func TestAnUnreadPresenceIsSaidBeforeTheForceFlag(t *testing.T) {
	t.Parallel()
	w, _, b := besideAnother(t, false)
	w.seenUnread = true
	if _, err := b.reanchorsAs(false, false, false); err == nil || !strings.Contains(err.Error(), "WHICH NODES RUN COULDN'T BE READ") ||
		!strings.Contains(err.Error(), `that "a" is stopped`) {
		w.fails("b asks while nobody can tell whether a runs: %v, want that said", err)
	}
	if _, err := b.reanchorsAs(true, false, true); err != nil {
		w.fails("the force flag decides it, got %v", err)
	}
}

// A RUNNING PEER'S RECORDS ARE GIVEN UP ONLY WHERE NO WAY KEEPS BOTH, AND ONLY THOSE THE RUN HAD NAMED. a's rows
// hold what a restore took, and b, whose rows were as old as the copy, wrote on since. The question says that b
// runs and writes on. What b writes in the gap between that and a's record stops a with nothing on the log, so
// b's word still stands. With b stopped a goes on, and b is told of nothing applied from then on.
//
// Mutations: append the record wherever the log ends; leave out that b runs; take what lands meanwhile for
// what the flag accepted.
func TestWhatARunningPeerWritesMeanwhileIsNeverGivenUpUnnamed(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	a.opensRoom(2)
	a.opensRoom(3)
	a.sync()
	w.runs = map[string]bool{"a": true, "b": true}
	w.again(1)
	b.opensRoom(4)
	b.sync()
	b.hasRooms("room-1", "room-4")

	_, err := a.reanchorsAs(false, false, false)
	if err == nil {
		w.fails("a goes on over b's record, and nobody was asked")
	}
	a.says(err.Error(), "b, WHICH WROTE THEM, IS RUNNING AND WRITES ON", "discard flag")

	landed := len(w.log.recs)
	w.log.before = func() { b.opensRoom(5) }
	if _, err = a.reanchorsAs(false, false, true); err == nil {
		w.fails("a goes on over what b wrote meanwhile")
	}
	a.says(err.Error(), "b wrote to", "nothing was committed", "stop it first")
	b.sync()
	if len(w.log.recs) != landed+1 || !b.up() {
		w.fails("the log holds %d records, want b's alone past %d, and b up: %v", len(w.log.recs), landed, b.up())
	}
	b.hasRooms("room-1", "room-4", "room-5")

	w.runs["b"] = false
	if _, err = a.reanchorsAs(false, false, true); err != nil {
		w.fails("a is refused with b stopped: %v", err)
	}
	a.sync()
	a.hasRooms("room-1", "room-2", "room-3")
	b.writesUnread(6)
	b.sync()
	if last := w.rooms[len(w.rooms)-1]; last.name != "room-6" || last.applied {
		w.fails("b was told that %s is applied: %v, after the record that gave its generation up", last.name, last.applied)
	}
}

// THE ROWS OF THE LATER GENERATION GO ON where the log was restored from before its record and the other node's
// database is a backup of before it too: those rows hold what the restore took, and the backup only what the log
// has. Whichever node is asked, it is the same one.
//
// Mutation: weigh the peers of these rows' own generation alone.
func TestTheRowsOfTheLaterGenerationGoOnWhereBothStopped(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"a", "b"} {
		t.Run("asked on "+first, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := range 5 {
				a.opensRoom(room + 1)
			}
			a.sync()
			b.sync()
			older := b.copied()
			a.opensRoom(6)
			a.sync()
			w.again(5)
			a.goesOn(false)
			a.opensRoom(7)
			a.sync()
			held := a.rooms()
			w.again(5)
			b.replaced(older)
			w.runs = map[string]bool{"a": true, "b": true}
			for _, n := range w.nodes {
				n.beat(true, w.runs)
			}
			if _, err := b.reanchorsAs(false, false, false); err == nil || !strings.Contains(err.Error(), `run the verb on "a"`) {
				w.fails("b, whose rows are the older, says %v, want a named", err)
			}
			if err := w.goOnTogether(map[string]*fleetNode{"a": a, "b": b}[first]); err != nil {
				w.fails("no way on is named: %v", err)
			}
			for _, n := range w.nodes {
				for _, room := range held {
					if !slices.Contains(n.rooms(), room) {
						w.fails("%s goes on with %v, without %s of a's %v", n.id, n.rooms(), room, held)
					}
				}
			}
		})
	}
}

// A PEER BEHIND BY ITS NUMBER CAN HOLD WHAT NOBODY ELSE DOES: the log was restored to before its last record,
// this node wrote others in that place and beyond, and a second restore stops this one too. The peer's record
// is named before anything is written, whether it runs or not, and going on with either loses only what the
// answers named.
//
// Mutation: count a peer at a lower sequence for behind, whatever record it stands on.
func TestAPeerBehindOnAnotherLineIsNamed(t *testing.T) {
	t.Parallel()
	parted := func(t *testing.T) (w *fleetWorld, a, b *fleetNode) {
		w = newFleetWorld(t, "a", "b")
		a, b = w.nodes[0], w.nodes[1]
		a.opensRoom(1)
		a.opensRoom(2)
		b.sync()
		a.opensRoom(3)
		a.sync()
		w.again(2)
		b.replaced(nil)
		b.sync()
		b.opensRoom(4)
		b.opensRoom(5)
		b.sync()
		w.again(3)
		w.runs = map[string]bool{"a": true, "b": true}
		for _, n := range w.nodes {
			n.beat(true, w.runs)
		}
		return w, a, b
	}
	const says = "\"a\" stands on record 3"
	t.Run("which runs", func(t *testing.T) {
		t.Parallel()
		w, a, b := parted(t)
		for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
			if _, err := b.reanchorsAs(flags[0], false, flags[1]); err == nil || !strings.Contains(err.Error(), says) {
				w.fails("b re-anchors (force, discard %v) past a, which runs: %v, want its record named", flags, err)
			}
		}
		a.hasRooms("room-1", "room-2", "room-3")
		if err := w.goOnTogether(b); err != nil {
			w.fails("no way on is named: %v", err)
		}
		for _, n := range w.nodes {
			n.hasRooms("room-1", "room-2", "room-4", "room-5")
		}
	})
	t.Run("which is stopped", func(t *testing.T) {
		t.Parallel()
		w, _, b := parted(t)
		w.runs["a"] = false
		if _, err := b.reanchorsAs(false, false, false); err == nil || !strings.Contains(err.Error(), says) ||
			!strings.Contains(err.Error(), "force flag") {
			w.fails("b goes on past a's record with nobody asked: %v", err)
		}
		plan, err := b.reanchorsAs(true, false, false)
		if err != nil || !slices.ContainsFunc(plan.GivenUp, func(g statelog.GivenUp) bool { return g.Node == "a" && g.Seq == 3 }) {
			w.fails("with the force flag b's answer names %+v (%v), want a's record 3", plan.GivenUp, err)
		}
	})
	t.Run("whose rows are kept", func(t *testing.T) {
		t.Parallel()
		w, a, _ := parted(t)
		w.runs["b"] = false
		if _, err := a.goesByWord(); err != nil || !a.up() {
			w.fails("with b stopped a goes on as it is told: %v (%v)", a.up(), err)
		}
		a.hasRooms("room-1", "room-2", "room-3")
	})
}

// A PEER THAT HAS READ NOTHING YET HOLDS NOTHING, so a node goes on past it with nobody asked: it stands at 0 of
// the log that was lost, where no record is.
//
// Mutation: ask whether these rows went through its record.
func TestAPeerThatHasReadNothingIsGonePast(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]func(*fleetWorld){
		"a deleted log": func(w *fleetWorld) { w.deleted() },
		"a restored log": func(w *fleetWorld) {
			w.restored(1)
			w.nodes[0].build()
			w.nodes[0].sync()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.opensRoom(2)
			a.sync()
			b.publish()
			if at := w.register["b"]; at.seq != 0 || !sameLog(at.created, w.log.created) {
				w.fails("b, which has read nothing, stands at %+v, want 0 of the log it is on", at)
			}
			loses(w)
			a.goesOn(false)
			a.hasRooms("room-1", "room-2")
		})
	}
}

// beforeATrim is b, which re-anchored the log once a restore from before a trim took records 6 to 9, back on a copy
// that ends at 5: the log holds what that reads next, and the floor that the trim published lies past it.
func beforeATrim(w *fleetWorld, a, b *fleetNode) {
	older := b.copied()
	for room := range 4 {
		a.opensRoom(room + 6)
	}
	a.sync()
	b.sync()
	w.trimmedTo(9)
	w.floorStays, w.log.first = true, 1 // the register is no part of the log's backup
	w.again(5)
	b.goesOn(false)
	b.replaced(older)
}

// WHERE THE FLOOR CAN'T BE READ nobody is sent to evict a node: that is refused until it can, and the log's first
// record alone says nothing of it. Once it can, the way that is named is taken. A DAMAGED ROW IS NO SUCH FLOOR: an eviction
// goes past it, and the trim may be waiting for that one to write the row anew.
//
// Mutations: go by the log's first record alone; ask for another try where the trim's row is damaged.
func TestNobodyIsSentToEvictWhereTheFloorCantBeRead(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	for room := range 5 {
		a.opensRoom(room + 1)
	}
	a.sync()
	b.sync()
	beforeATrim(w, a, b)
	a.sync()
	w.runs = map[string]bool{"a": true, "b": true}
	for unread, next := range map[error]string{coord.ErrUnavailable: "write an eviction there. Ask again in a minute.",
		coord.ErrFloorUnreadable: "retention evict"} {
		w.floorUnread = unread
		blind := errors.Is(unread, coord.ErrUnavailable)
		for _, force := range []bool{false, true} {
			err := a.reanchors(force)
			if err == nil || !strings.Contains(err.Error(), next) || strings.Contains(err.Error(), "retention evict") == blind ||
				strings.Contains(err.Error(), "nothing says which node can still write an eviction") != blind {
				w.fails("a says %v (force %v), want %q, and that nobody can tell who can evict: %v", err, force, next, blind)
			}
		}
	}
	w.floorUnread = nil
	if err := w.goOnTogether(a); err != nil {
		w.fails("no way on is named: %v", err)
	}
}

// A STOPPED PEER IS PASSED ONLY WHERE NO EVICTION COUNTS from these rows. Where they can write one, the force flag is
// refused as ever. Below the floor that a trim published in their generation they can't, though the log holds the
// next record: so none is named, and a backup that reaches past the log's end goes on, as an empty database does.
//
// Mutations: go by the log's first record alone; take every published floor for one above these rows; count an empty
// database's eviction.
func TestAStoppedPeerIsPassedOnlyWhereNoEvictionCounts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ below, empty bool }{
		"below the trim's floor, with a nearer backup": {below: true},
		"below it, with none":                          {below: true, empty: true},
		"above it":                                     {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := range 5 {
				a.opensRoom(room + 1)
			}
			a.sync()
			b.sync()
			older := a.copied()
			for room := range 4 {
				a.opensRoom(room + 6)
			}
			a.sync()
			b.sync()
			nearer := a.copied()
			if w.trimmedTo(3); tc.below {
				w.trimmedTo(9)
			}
			w.floorStays, w.log.first = true, 1 // the register is no part of the log's backup
			w.again(5)
			b.goesOn(false)
			b.opensRoom(10)
			b.sync()
			a.replaced(older)
			a.sync()
			delete(w.register, "b") // it is gone before it published anything from there
			if !tc.below {
				a.staysOut(true, "retention evict b")
				a.takes("b", false)
				a.goesOn(false)
				return
			}
			a.refusedGate("b", statelog.ReasonBehind)
			err := a.reanchors(true)
			if err == nil || !strings.Contains(err.Error(), "evict nobody") || !strings.Contains(err.Error(), "start it empty") ||
				strings.Contains(err.Error(), "retention evict") {
				w.fails("a says %v, want that it can evict nobody, the ways that go on and no command that doesn't", err)
			}
			if tc.empty {
				a.replaced(nil)
				a.refusedGate("b", statelog.ReasonBehind)
				a.staysOut(false, "This node can evict nobody", "with the force flag", "gives up what only its rows hold")
				a.goesOn(true)
				a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5")
				return
			}
			a.replaced(nearer)
			a.staysOut(false, "force flag")
			a.goesOn(true)
			a.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5", "room-6", "room-7", "room-8", "room-9")
		})
	}
}

// TWO NODES THAT RUN AND BOTH STOPPED ON THE LOG are told one way on, whichever is asked, with a flag or
// without: neither has a snapshot to give, so none is promised. The one that holds more goes on, and nothing
// it holds is lost. So too where no row says any more what its node had read, as out of a register that was lost: then
// b, which opened a generation and has nothing of it, isn't taken to stand there, and where it stays away a goes on alone.
//
// Mutations: promise the snapshot of any peer that re-anchored; go on with the rows that reach less far; name an
// eviction where the log takes none; take the row of a node that runs for one from before the generation it opened.
func TestTwoRunningNodesThatBothStoppedAreToldOneWay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		loses func(w *fleetWorld, a, b *fleetNode)
		says  string // what a, which holds more, answers
	}{
		"a restored log, whose opener lost its database": {says: `evict "b" on "b" itself`,
			loses: func(w *fleetWorld, _, b *fleetNode) {
				w.again(2)
				b.goesOn(false)
				b.replaced(nil)
			}},
		"a log that was deleted, whose opener lost its database": {says: `evict "b" on this node`,
			loses: func(w *fleetWorld, _, b *fleetNode) {
				w.deleted()
				b.goesOn(false)
				b.replaced(nil)
			}},
		"backups of before the reanchor, one below a trim": {says: `evict "b" on this node`,
			loses: func(w *fleetWorld, a, b *fleetNode) {
				older := b.copied()
				a.opensRoom(6)
				a.sync()
				b.sync()
				old := a.copied()
				a.opensRoom(7)
				a.opensRoom(8)
				a.sync()
				b.sync()
				w.trimmedTo(7)
				w.again(7)
				b.goesOn(false)
				a.beat(true, map[string]bool{"a": true, "b": true})
				a.replaced(old)
				b.replaced(older)
			}},
		"a backup of before a trim, whose opener lost its database": {says: `so stop "b", re-run here with the force flag`,
			loses: beforeATrim},
	} {
		for _, first := range []string{"a", "b", "a, and b readmitted at once", "a; silent", "b; silent", "a; silent, and b is away"} {
			first, silent, _ := strings.Cut(first, "; ")
			first, _, hasty := strings.Cut(first, ", ")
			if hasty && !strings.Contains(tc.says, "evict") {
				continue
			}
			t.Run(fmt.Sprintf("%s, asked on %s, readmitted at once %v %s", name, first, hasty, silent), func(t *testing.T) {
				t.Parallel()
				w := newFleetWorld(t, "a", "b")
				w.hasty = hasty
				a, b := w.nodes[0], w.nodes[1]
				for room := range 5 {
					a.opensRoom(room + 1)
				}
				a.sync()
				b.sync()
				tc.loses(w, a, b)
				if silent != "" {
					for id, at := range w.register {
						at.stood = coord.StoodIn{}
						w.register[id] = at
					}
				}
				a.sync()
				held := a.rooms()
				if strings.Contains(silent, "away") {
					w.onlyRuns("a")
					said, _, done := a.goesOnAnyhow()
					if !done && (strings.Contains(said, "`crewlet retention evict b -confirm b`") ||
						strings.Contains(said, "evict it here (`crewlet retention evict <peer> -confirm <peer>`)")) {
						a.takes("b", false)
						said, _, done = a.goesOnAnyhow()
					}
					now := a.rooms() // with what the log adds
					if lost := slices.DeleteFunc(held, func(room string) bool { return slices.Contains(now, room) }); !done || len(lost) > 0 {
						w.fails("a goes on %v with %v, without %v of its own: %s", done, now, lost, said)
					}
					return
				}
				w.runs = map[string]bool{"a": true, "b": true}
				for _, n := range w.nodes {
					for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
						_, err := n.reanchorsAs(flags[0], false, flags[1])
						if err == nil || !strings.Contains(err.Error(), "none has a snapshot to give") {
							w.fails("%s re-anchors beside one that stopped too (force, discard %v): %v, want that said", n.id, flags, err)
						}
						if says := map[string]string{"a": tc.says, "b": `run the verb on "a"`}[n.id]; !strings.Contains(err.Error(), says) {
							w.fails("%s says %v, want %q", n.id, err, says)
						}
					}
				}
				asked := map[string]*fleetNode{"a": a, "b": b}[first]
				if err := w.goOnTogether(asked); err != nil {
					w.fails("no way on is named: %v", err)
				}
				if hasty != (w.tooEarly > 0) {
					w.fails("%d readmissions came too early, with an operator who is hasty: %v", w.tooEarly, hasty)
				}
				for _, n := range w.nodes {
					for _, room := range held {
						if !slices.Contains(n.rooms(), room) {
							w.fails("%s goes on with %v, without %s of a's %v", n.id, n.rooms(), room, held)
						}
					}
				}
			})
		}
	}
}

// WHERE NOTHING TAKES A NODE'S ROWS PAST THE GENERATION A RUNNING PEER OPENED, that peer goes on, whichever of the two is
// asked and whichever holds more: both stand below the trim's floor, so neither can evict the other, and the log holds all
// that the stopped rows lack, so they have nothing to re-anchor.
//
// Mutations: send the operator to the force flag on the stopped one; go on with whoever holds more.
func TestTheOneThatOpenedTheGenerationGoesOnWhereNoEvictionCounts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ empty, askB bool }{
		"both on an older copy":                       {},
		"both on an older copy, its opener asked":     {askB: true},
		"the opener starts empty":                     {empty: true},
		"the opener starts empty, and is asked first": {empty: true, askB: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			for room := range 5 {
				a.opensRoom(room + 1)
			}
			a.sync()
			b.sync()
			older := a.copied()
			beforeATrim(w, a, b)
			if tc.empty {
				b.replaced(nil)
			}
			a.replaced(older)
			w.runs = map[string]bool{"a": true, "b": true}
			asked := a
			if tc.askB {
				asked = b
			}
			if err := w.goOnTogether(asked); err != nil {
				w.fails("no way on is named: %v", err)
			}
			for _, n := range w.nodes {
				n.hasRooms("room-1", "room-2", "room-3", "room-4", "room-5")
			}
		})
	}
}

// AN EVICTION COUNTS BELOW THE TRIM'S FLOOR WHERE THE LOG STILL HOLDS A WORD ON THE PEER: it is weighed against that
// record. So the answer names it, and it keeps what an older copy alone holds, which the force flag would give up. Of a
// peer the log holds no word on the same answer says that it can't be evicted here, and the next how to go past it.
//
// Mutations: say of every peer that none can be evicted; name the eviction of each; let the force flag past both;
// ask for the floor whoever it is about, or of nobody.
func TestAPeerOfWhomTheLogHoldsAWordIsEvictedBelowTheFloor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		empty, another, listed bool
		first                  uint64
	}{
		"an older copy": {first: 1},
		"an older copy, and it published its rows":   {first: 1, listed: true},
		"an empty database":                          {first: 1, empty: true},
		"an older copy, the log begins at that word": {first: 4},
		"beside a peer it holds none on":             {first: 1, empty: true, another: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			all := func() {
				for _, n := range w.nodes {
					n.sync()
				}
			}
			for room := range 3 {
				a.opensRoom(room + 1)
			}
			all()
			for _, back := range []bool{false, true} {
				a.takes("b", back)
				all()
			}
			older := a.copied()
			for room := range 4 {
				a.opensRoom(room + 6)
			}
			all()
			w.trimmedTo(9)
			w.floorStays, w.log.first = true, tc.first // the register is no part of the log's backup
			w.again(5)
			b.goesOn(false)
			if tc.another {
				c.adoptsFrom("b")
			} else {
				delete(w.register, "c")
			}
			b.opensRoom(10)
			b.sync()
			if a.replaced(nil); !tc.empty {
				a.replaced(older)
			}
			if !tc.listed {
				delete(w.register, "b") // it is gone before it published anything from there
			}

			none := `It takes none of "c" from these rows`
			err := a.reanchors(true)
			if err == nil || !strings.Contains(err.Error(), "retention evict b -confirm b") ||
				strings.Contains(err.Error(), none) != tc.another {
				w.fails("a says %v, want the eviction of b, and that c can't be evicted there: %v", err, tc.another)
			}
			w.floorUnread = coord.ErrUnavailable
			again := "Ask again in a minute, before you evict one"
			if err := a.reanchors(true); err == nil || strings.Contains(err.Error(), again) != tc.another {
				w.fails("a says %v with no floor read, want %q only for a peer that asks for one: %v", err, again, tc.another)
			}
			w.floorUnread = nil
			a.takes("b", false)
			if tc.another {
				a.refusedGate("c", statelog.ReasonBehind)
			}
			a.goesOn(tc.another)
			a.hasRooms("room-1", "room-2", "room-3")
		})
	}
}

// AN OLD EVICTION COMES BACK where a restore took the readmission that answered it: rows that read the log from below it
// hold the peer as evicted again, though nobody evicted it for this reanchor. So the answer names it. That is where the
// log begins past these rows and only the force flag goes on: anywhere else that eviction lets them evict the peer first.
//
// Mutation: leave it to the peer, which finds out as it comes back.
func TestAnEvictionThatARestoreBringsBackIsNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends int
		out  []string
	}{
		"its readmission is gone":        {2, []string{"b"}},
		"its readmission is still there": {3, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			for _, readmits := range []bool{false, true} {
				a.sync()
				b.sync()
				a.takes("b", readmits)
			}
			a.opensRoom(2)
			a.sync()
			b.sync()
			w.trimmedTo(2) // so that a, which begins below it, can evict nobody
			w.again(tc.ends)
			b.goesOn(false)
			a.replaced(nil)
			a.sync()
			w.runs = map[string]bool{"a": true, "b": false}
			plan, err := a.reanchorsAs(true, false, true)
			if err != nil {
				w.fails("a can't go on past b: %v", err)
			}
			a.sync()
			if out := a.rows()["b"]; out != (len(tc.out) > 0) {
				w.fails("a holds b as evicted: %v, want %v: the premise fails", out, !out)
			}
			var names []string
			for _, out := range plan.Evicted {
				names = append(names, out.Node)
			}
			if !slices.Equal(names, tc.out) {
				w.fails("the answer names %q as evicted, want %q", names, tc.out)
			}
			// WHAT IT NEEDS THEN is a's snapshot and a readmission, which the answer says of each it names.
			w.runs["b"] = true
			b.adoptsFrom("a")
			if wrote := b.opensRoom(3) != ""; wrote != (len(tc.out) == 0) {
				w.fails("b writes with a's rows: %v, want %v", wrote, !wrote)
			}
			if len(tc.out) > 0 {
				a.takes("b", true)
				b.opensRoom(3)
			}
			a.sync()
			b.sync()
			a.hasRooms("room-3")
			b.hasRooms("room-3")
		})
	}
}

// WHERE THE LOG BEGINS PAST THESE ROWS NO EVICTION IS NAMED, though the log holds an earlier word on the peer: taken or
// not, it lets nobody past. So the answer leaves the flags, and none sends the operator to evict it here.
//
// Mutation: name each eviction that the log holds an earlier word for.
func TestNoEvictionIsNamedFromBelowTheLogsFirstRecord(t *testing.T) {
	t.Parallel()
	for name, holds := range map[string]int{"an empty database": 0, "a copy that ends before it": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			var older *fleetNode
			for room := range 3 {
				a.opensRoom(room + 1)
				a.sync()
				if b.sync(); room+1 == holds {
					older = a.copied()
				}
			}
			for _, readmits := range []bool{false, true} {
				a.takes("b", readmits)
				a.sync()
				b.sync()
			}
			a.opensRoom(6)
			a.sync()
			b.sync()
			w.trimmedTo(6)
			w.floorStays, w.log.first = true, 4 // at b's eviction
			w.again(5)
			b.goesOn(false)
			b.opensRoom(7)
			a.replaced(older)
			a.sync()
			w.runs = map[string]bool{"a": true, "b": false}
			for _, evicted := range []bool{false, true} {
				if evicted {
					_, _ = a.gates("b", false, w.op()) // whether it is taken or refused
				}
				for _, flags := range [][2]bool{{false, false}, {false, true}} {
					_, err := a.reanchorsAs(flags[0], false, flags[1])
					if err == nil {
						w.fails("a goes on with nothing given up (b's eviction tried: %v)", evicted)
					} else if said, _ := statelog.Tell(err); strings.Contains(said, "evict it here") ||
						!strings.Contains(said, "force flag") {
						w.fails("a says %q, want the force flag and no eviction", said)
					}
				}
			}
			a.goesOnAsTold()
		})
	}
}
