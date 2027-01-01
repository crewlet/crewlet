package chatlet_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// evictedPeersGeneration is b alone with a database put back, or an empty one, beside the generation a opened
// and wrote rooms 4 and 5 in, on a broker whose clock is off by skew since. b stood there or was only behind it,
// and has evicted a.
func evictedPeersGeneration(t *testing.T, restored, wrote, stood, older bool, skew time.Duration) *fleetNode {
	w := newFleetWorld(t, "a", "b")
	w.older = older
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	b.sync()
	kept := b.copied()
	a.opensRoom(2)
	a.sync()
	if restored {
		w.again(1)
	} else {
		w.deleted()
		if stood {
			kept = nil
		}
	}
	a.goesOn(false)
	w.log.skew = skew
	if stood {
		b.adoptsFrom("a")
	}
	a.opensRoom(4)
	a.opensRoom(5)
	if wrote {
		b.opensRoom(6)
	}
	a.sync()
	w.nodes = []*fleetNode{b}
	if stood {
		b.sync()
		b.replaced(kept)
	}
	b.takes("a", false)
	return b
}

// EVICTING A PEER GIVES UP WHAT ONLY THAT PEER HAD, never what this node had read there and the log still
// holds: b read a's rooms and then lost its database. It opens the next generation over a's.
//
// Mutations: go past the peer's generation where these rows end up otherwise; go by when a record was stored,
// which another broker's clock can put before the one that opened the generation.
func TestAnEvictedPeersGenerationIsKeptWhereTheNodeStoodThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restored bool
		skew     time.Duration
	}{"a deleted log": {}, "a restored one": {restored: true}, "a clock behind": {restored: true, skew: -3 * time.Minute}} {
		for _, wrote := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, b wrote there %v", name, wrote), func(t *testing.T) {
				t.Parallel()
				b := evictedPeersGeneration(t, tc.restored, wrote, true, false, tc.skew)
				w := b.w
				b.staysOutUnasked("this node's database was replaced", "force flag")
				plan, err := b.reanchorsAs(true, false, false)
				if err != nil || !plan.Opens || plan.From != 1 {
					w.fails("b opens generation %d from %d (%v), want the next over a's", plan.Generation, plan.From, err)
				}
				b.sync()
				for _, room := range []string{"room-4", "room-5"} {
					if !slices.Contains(b.rooms(), room) {
						w.fails("b holds %v, want %s of a's generation, which the log holds", b.rooms(), room)
					}
				}
				if b.sync(); w.register["b"].stood.Generation != plan.Generation {
					w.fails("b's row says it stood in %d, want the %d it opened, or it is asked again",
						w.register["b"].stood.Generation, plan.Generation)
				}
			})
		}
	}
}

// A NODE THAT WAS ONLY BEHIND goes past an evicted peer's generation with no flag, and nothing says that its
// database was replaced. So does one whose row an older build wrote, which can't say where it stood. Either
// is told the newest record that this drops.
//
// Mutations: say a node stood where it was passed by; leave the newest dropped record out of the plan.
func TestAnEvictedPeersGenerationIsPassedUnaskedWhereNothingSaysTheNodeStoodThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ restored, stood, older bool }{
		"behind a restored log's":               {restored: true},
		"behind a deleted log's":                {},
		"an older build's row, a restored log":  {restored: true, stood: true, older: true},
		"an older build's row, a deleted log's": {stood: true, older: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := evictedPeersGeneration(t, tc.restored, false, tc.stood, tc.older, 0)
			plan := b.goesOnUnasked()
			if plan.From == 1 || plan.NewestVoid == nil || plan.NewestVoid.Writer != "a" {
				b.w.fails("b goes on from %d and is told %v, want it past a's generation, told of a's newest record",
					plan.From, plan.NewestVoid)
			}
		})
	}
}

// A REGISTER THAT CAN'T BE READ is not one that says b never stood there: nothing is dropped, and nothing
// claims that the database was replaced. A node that did stand there knows it by itself, and says so.
//
// Mutations: take an unread row for one that says nothing; forget with the register what the node knows itself.
func TestAnEvictedPeersGenerationIsNotPassedOnAnUnreadRegister(t *testing.T) {
	t.Parallel()
	for _, stood := range []bool{true, false} {
		t.Run(fmt.Sprintf("b stood there %v", stood), func(t *testing.T) {
			t.Parallel()
			b := evictedPeersGeneration(t, true, false, stood, false, 0)
			w := b.w
			w.unread = true
			_, err := b.reanchorsAs(false, false, false)
			replaced := err != nil && strings.Contains(err.Error(), "this node's database was replaced since")
			if err == nil || replaced != stood || !stood && !strings.Contains(err.Error(), "couldn't be read") {
				w.fails("b is told %v, want its database replaced %v, or else that the register couldn't be read", err, stood)
			}
			if _, err = b.reanchorsAs(true, false, false); err != nil {
				w.fails("b with the force flag: %v", err)
			}
			b.sync()
			if !slices.Contains(b.rooms(), "room-5") {
				w.fails("b holds %v, want room-5, which the log holds", b.rooms())
			}
		})
	}
}

// A NODE THAT STOOD IN ITS OWN GENERATION AND WROTE NOTHING THERE has done that reanchor, by its row alone.
// So with the database from just before it, it is not asked again what its operator gave up then. Its row
// names the generation only once its rows read the record that opened it.
//
// Mutations: take it for a reanchor that died; ask about what that one dropped; say it stood where its rows
// haven't read the record yet.
func TestANodeThatWroteNothingInItsGenerationStoodThere(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	w.restored(1)
	b.build()
	b.sync()
	b.opensRoom(3)
	b.sync()
	w.nodes = []*fleetNode{a}
	a.build()
	a.sync()
	kept := a.copied()
	a.staysOutUnasked("discard flag")
	stood := func(gen uint32) {
		t.Helper()
		if at, err := statelog.StoodIn(t.Context(), a.estate, chatlet.Domain{}); err != nil || at.Generation != gen {
			w.fails("a's rows say that it stood in %d (%v), want %d", at.Generation, err, gen)
		}
	}
	if _, err := a.reanchorsAs(true, false, true); err != nil {
		w.fails("a can't re-anchor with every flag: %v", err)
	}
	a.sync()
	stood(1)
	a.replaced(kept)
	stood(0)
	plan, err := a.reanchorsAs(false, false, false)
	if err != nil || plan.Case != statelog.ReanchorReplaced || plan.Generation != 1 || plan.Opens {
		w.fails("a goes on as %s in %d (%v), want into the first generation as it stands, asked nothing", plan.Case, plan.Generation, err)
	}
	stood(0)
	a.sync()
	stood(1)
	a.runs()
}

// WHAT A NODE HAD READ WITH A DATABASE THAT WAS REPLACED IS A LOSS OF ITS OWN: b evicted a while it held the
// same rows, so that gave nothing up, and lost its database only then. It is told what it had read, that a's rows
// may hold the same, and which flag gives it up. An older build's row says nothing of it, and nothing is asked.
//
// Mutations: ask only about a generation of this log; ask before no flag, or name none; leave what is given up
// out of the plan.
func TestWhatAReplacedDatabaseHadReadIsAskedAbout(t *testing.T) {
	t.Parallel()
	for name, restored := range map[string]bool{"a deleted log": false, "a restored one": true} {
		for _, empty := range []bool{true, false} {
			for _, older := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, empty %v, an older build %v", name, empty, older), func(t *testing.T) {
					t.Parallel()
					w := newFleetWorld(t, "a", "b")
					w.older = older
					a, b := w.nodes[0], w.nodes[1]
					a.opensRoom(1)
					a.sync()
					b.sync()
					kept := b.copied()
					if empty {
						kept = nil
					}
					a.opensRoom(2)
					a.sync()
					b.sync()
					if restored {
						w.again(1)
					} else {
						w.deleted()
						b.sync()
					}
					a.goesOn(false)
					a.opensRoom(4)
					w.nodes = []*fleetNode{b}
					if restored {
						b.replaced(kept) // or its rows are off the log, and it can evict nobody
					}
					b.takes("a", false)
					b.sync()
					if !restored {
						b.replaced(kept)
					}
					if older {
						b.goesOnUnasked()
						return
					}
					b.staysOutUnasked("this node's database was replaced", "up to record 2 of generation 0", `The rows of "a", evicted since`,
						"discard flag")
					if _, err := b.reanchorsAs(true, false, false); err == nil {
						w.fails("b goes on with the force flag alone, which nothing named")
					}
					plan, err := b.reanchorsAs(false, false, true)
					if err != nil || plan.ReadBefore == nil || plan.ReadBefore.Seq != 2 {
						w.fails("b with the discard flag goes on without %v (%v), want record 2 named", plan.ReadBefore, err)
					}
					if b.sync(); !b.up() || w.register["b"].stood.Generation != plan.Generation {
						w.fails("b is up %v and its row names generation %d, want the %d it opened, or it is asked again", b.up(),
							w.register["b"].stood.Generation, plan.Generation)
					}
				})
			}
		}
	}
}

// WHAT IS GIVEN UP IS ASKED ABOUT ONCE, also where the generation in which it was read stands open: a goes on in a new
// one over that, with what the log still holds of it. Gone on in as it stands, it would give a's next records numbers
// that it had read others at, and what a had read there would stand past its rows, so the same question came again.
//
// Mutation: go on in the open generation without what was given up.
func TestWhatWasReadInAnOpenGenerationIsGivenUpOnce(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	kept := a.copied() // the very rows that generation 1 is opened over, so nothing else is lost
	w.again(1)
	a.goesOn(false)
	for z := 3; z <= 5; z++ {
		a.opensRoom(z)
	}
	a.sync()
	w.again(3) // which holds the record that opened generation 1, and room-3
	a.replaced(kept)
	a.staysOutUnasked("this node's database was replaced", "up to record 5 of generation 1", "discard flag")
	plan, err := a.reanchorsAs(true, false, true)
	if err != nil || plan.ReadBefore == nil || plan.ReadBefore.Seq != 5 || !plan.Opens || plan.HoldsMore || plan.From != 1 || plan.Generation != 2 {
		w.fails("a goes on with %+v (%v), want generation 2 opened over 1, and record 5 of that named as given up", plan, err)
	}
	a.sync()
	a.hasRooms("room-1", "room-2", "room-3")
	if stood := w.register["a"].stood; !a.up() || stood.Generation != 2 {
		w.fails("a is up %v and its row says that it stood in %d, want 2, or it asks again", a.up(), stood.Generation)
	}
	if a.opensAgain() {
		w.fails("the same command opens another generation")
	}
}

// ONE ANSWER ENDS IT FOR THE FLEET, however many of its nodes lost their databases. The others come into the generation it
// opens by themselves, keep every room they held and are asked nothing. Where one stands in the open generation, nobody
// opens another past it: this node takes its rows first, and then says what only it had read. As long as that one's row
// doesn't say whether it asks something itself, it may serve the log, so only the force flag goes past it.
//
// Mutations: go on in the open generation without what was given up; ask again of a node that took the answered rows;
// ask apart about a peer that had read the same.
func TestOneAnswerEndsWhatReplacedDatabasesHadRead(t *testing.T) {
	t.Parallel()
	for lost := 2; lost <= 3; lost++ {
		t.Run(fmt.Sprintf("%d of 3 lost theirs", lost), func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, up := w.nodes[0], map[string]bool{"a": true, "b": true, "c": true}
			w.runs = up
			beats := func() {
				for range 2 {
					for _, m := range w.nodes {
						m.beat(true, up)
					}
				}
			}
			a.opensRoom(1)
			beats()
			a.opensRoom(2)
			a.sync()
			kept := a.copied()
			w.again(1)
			a.goesOn(false) // which opens generation 1, and keeps room-2
			a.opensRoom(3)
			beats()
			a.opensRoom(4)
			a.opensRoom(5)
			for _, m := range w.nodes[:lost] {
				m.sync()
			}
			w.restored(3)
			for i, m := range w.nodes {
				if m.build(); i < lost {
					m.replaced(kept)
				}
				m.sync()
			}
			held := map[string][]string{}
			if lost < 3 {
				if _, err := a.reanchorsAs(false, false, true); !errors.Is(err, statelog.ErrReanchorRefused) {
					w.fails("a goes past nodes that stand in the open generation (%v), want its rows taken from them", err)
				}
				beats()
			}
			for _, m := range w.nodes {
				if held[m.id] = m.rooms(); lost < 3 && (!m.up() || m.stands().gen != 1 || len(held[m.id]) != 3) {
					w.fails("%s is up %v at %+v with %v, want it in generation 1 with rooms 1 to 3", m.id, m.up(), m.stands(), held[m.id])
				}
			}
			unsaid := lost < 3
			if unsaid {
				_, err := a.reanchorsAs(false, false, true)
				if !errors.Is(err, statelog.ErrReanchorRefused) {
					w.fails("a goes past c, which may serve the log (%v), want it refused", err)
				}
				a.says(err.Error(), `"c" runs, and its row doesn't say whether it asks`, "(upgrade it)", "force flag")
			}
			_, err := a.reanchorsAs(unsaid, false, false)
			if !errors.Is(err, statelog.ErrReanchorRefused) {
				w.fails("a goes on unasked (%v), want it refused", err)
			}
			a.says(err.Error(), "this node's database was replaced", "up to record 5 of generation 1", "discard flag")
			plan, err := a.reanchorsAs(unsaid, false, true)
			if err != nil || plan.Generation != 2 || plan.ReadBefore == nil || plan.ReadBefore.Seq != 5 {
				w.fails("a goes on with %+v (%v), want generation 2 opened without record 5", plan, err)
			}
			beats()
			for _, m := range w.nodes {
				if !m.up() || m.stands().gen != 2 || w.register[m.id].stood.Generation != 2 {
					w.fails("%s is up %v at %+v, want it in generation 2 by itself", m.id, m.up(), m.stands())
				}
				m.hasRooms(held[m.id]...)
				m.staysOutUnasked("nothing to re-anchor")
				if m.opensAgain() {
					w.fails("%s is asked again, and opens another generation", m.id)
				}
			}
		})
	}
}

// AN EVICTED PEER'S ROWS COME BACK AS THE ANSWER SAYS: started, seen, and only then readmitted, from here. Where a
// restore left the log behind these rows, that write is refused until a heartbeat has seen the peer, so without the
// wait an operator would be left with the discard flag.
//
// Mutations: name no wait; refuse the readmission from rows off the log once the peer was seen.
func TestAnEvictedPeersRowsComeBackAsTheAnswerSays(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]bool{"on the log": false, "off the log": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b", "c")
			a, b, c := w.nodes[0], w.nodes[1], w.nodes[2]
			var kept []*fleetNode
			for z := range 3 {
				a.opensRoom(z)
				a.sync()
				b.sync()
				kept = append(kept, b.copied())
			}
			w.again(1)
			a.goesOn(false)
			a.opensRoom(4)
			a.sync()
			c.replaced(kept[0])
			c.takes("a", false)
			w.nodes = []*fleetNode{b}
			delete(w.register, "c")
			if b.replaced(kept[0]); off {
				b.replaced(kept[1])
			}
			b.sync()
			b.staysOutUnasked(`The rows of "a", evicted since, may hold the same: start it`, "FIRST, wait a minute",
				"readmit it (`crewlet retention readmit")
			w.nodes = []*fleetNode{b, a}
			a.sync()
			if _, err := b.gates("a", true, w.op()); (err != nil) != off {
				w.fails("before b has seen a its readmission of a answers %v, want it refused %v", err, off)
			}
			b.sync()
			b.takes("a", true)
			a.sync()
			b.adopts(a)
			if b.sync(); !a.up() || !b.up() || !slices.Equal(a.rooms(), b.rooms()) {
				w.fails("a is up %v with %v and b %v with %v, want both up on a's rows", a.up(), a.rooms(), b.up(), b.rooms())
			}
		})
	}
}

// WHAT THIS NODE READ IN A PEER'S GENERATION IS KEPT WHERE A TRIM TOOK THE RECORD THAT OPENED IT: this node stood
// there, by its row in the register, so it goes on over that generation with what the log still holds of it, though
// it wrote nothing there and the peer is evicted. One that never stood there is asked to give those records up.
//
// Mutations: ask for the discard flag though it stood there; go on over it for one that was only behind.
func TestWhatANodeReadInAGenerationWithoutItsOpenerIsKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ own, passedBy, older, silent bool }{
		"what the peer had kept":                  {},
		"what the node wrote itself":              {own: true},
		"a node that never stood there":           {passedBy: true, silent: true},
		"one whose rows the trim put off the log": {passedBy: true},
		"an older build's row":                    {older: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			w.older = tc.older
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.opensRoom(5)
			a.sync()
			b.sync()
			kept := a.copied()
			writer := b
			if tc.own {
				writer = a
			}
			writer.opensRoom(2)
			writer.sync()
			b.sync()
			w.restored(1)
			b.goesOn(false)
			b.sync()
			if !tc.passedBy {
				a.adoptsFrom("b")
			}
			b.opensRoom(3)
			b.opensRoom(4)
			b.sync()
			if !tc.passedBy {
				a.sync()
			}
			w.floorSilent = tc.silent
			w.trimmedTo(3)
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			a.takes("b", false)
			if tc.passedBy {
				says := `2 records by "b" that this node's rows don't` // the log says that much
				if !tc.silent {
					says = "from 1 to 2 are gone"
				}
				a.staysOutUnasked(says, "discard flag")
				if plan, err := a.reanchorsAs(false, false, true); err != nil || plan.ReadBefore != nil {
					w.fails("a is told that it had read up to %v (%v), which nothing says", plan.ReadBefore, err)
				}
				return
			}
			a.staysOutUnasked("this node's database was replaced", "the one that opened generation 1", "force flag")
			plan, err := a.reanchorsAs(true, false, false)
			if err != nil || plan.ReadBefore != nil || plan.Discarded != nil {
				w.fails("a with the force flag goes on without %v and %v (%v), want what the log holds kept", plan.ReadBefore,
					plan.Discarded, err)
			}
			if a.sync(); !a.up() || !tc.older && w.register["a"].stood.Generation != plan.Generation {
				w.fails("a is up %v and its row names generation %d, want the %d it opened", a.up(),
					w.register["a"].stood.Generation, plan.Generation)
			}
			a.hasRooms("room-1", "room-3", "room-4", "room-5")
		})
	}
}

// A GENERATION'S NUMBER IS GIVEN OUT ONCE, though a restore took the record that opened it and the database put back
// never stood in it: a copy of the rows that did can still come back. Once a trim took what those stood on, nothing
// on the log tells the two apart, and they'd read on under one number with other rooms.
//
// Mutation: count from the log and the rows alone.
func TestAGenerationsNumberIsNotGivenOutTwice(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	a.opensRoom(1)
	a.opensRoom(2)
	a.sync()
	older := a.copied()
	a.opensRoom(3)
	a.sync()
	w.again(2)
	a.goesOn(false)
	first := a.stands().gen
	stood := a.copied()

	w.again(2)
	a.replaced(older)
	a.sync()
	a.opensRoom(4)
	a.sync()
	w.again(2)
	if _, err := a.reanchorsAs(true, false, true); err != nil {
		w.fails("a can't re-anchor with both flags: %v", err)
	}
	a.sync()
	if second := a.stands().gen; second <= first {
		w.fails("a opened generation %d over other rows than those it opened %d over", second, first)
	}
	a.opensRoom(5)
	a.sync()
	a.opensRoom(6)
	a.sync()
	w.trimmedTo(4)
	rows := a.rooms()
	a.replaced(stood)
	a.sync()
	if a.up() && !slices.Equal(a.rooms(), rows) {
		w.fails("a reads on with %v, and its rows held %v under that number", a.rooms(), rows)
	}
}

// A GENERATION THAT NO ROW TOLD OF CAN BE OPENED TWICE, AND NOBODY READS ON FROM ONE IN THE OTHER. a opened generation 1 and stopped
// before its next heartbeat, and the log is restored to before that record. c, which can't know, opens generation 1 as well. a comes
// back: its rows aren't of c's generation, wherever the log ends by then and whatever a trim took. Where a's row told of it, c opens
// the next number.
//
// Mutations: take a node's place for the log's own by its number and generation; count the openers on the log alone; leave out the
// number that an evicted node's row reports.
func TestNobodyReadsOnInAGenerationThatAnotherOpenedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		told  bool // a's row says that it stands in generation 1
		out   bool // b evicts a on the restored log, before c goes on
		wrote int  // how many rooms a opened there
		then  int  // how many c opens in its own
		trim  int  // how far past a's place the log begins then, -1 for no trim
	}{
		"their openers have one place":           {trim: -1},
		"c wrote on from there":                  {then: 3, trim: -1},
		"the log ends below a's rows":            {wrote: 3, then: 1, trim: -1},
		"the log ends at a's place":              {wrote: 2, then: 2, trim: -1},
		"the log goes on past a's rows":          {wrote: 2, then: 5, trim: -1},
		"a trim took the record at a's place":    {wrote: 2, then: 5, trim: 1},
		"a trim took the opener's place":         {then: 3, trim: 1},
		"a trim took more than a's rows":         {wrote: 2, then: 6, trim: 3},
		"a's row told of it":                     {told: true, wrote: 2, then: 5, trim: -1},
		"a's row told of it, and a trim came by": {told: true, wrote: 2, then: 5, trim: 1},
		"a's row told of it, and a is evicted":   {told: true, out: true, wrote: 2, then: 5, trim: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t)
			a.opensRoom(1)
			for _, m := range w.nodes {
				m.sync()
			}
			w.goesAway(b)
			keep := len(w.log.recs)
			a.opensRoom(2)
			c.sync()
			a.sync()
			w.quiet["a"] = !tc.told
			w.restored(keep)
			a.build()
			a.sync()
			a.goesOn(false)
			for z := range tc.wrote {
				a.opensRoom(10 + z)
			}
			a.sync()
			at := a.stands()
			w.goesAway(a)
			w.restored(keep)
			if tc.out {
				b.build()
				b.sync()
				b.takes("a", false)
			}
			w.onlyRuns("c")
			c.build()
			c.sync()
			if _, err := c.goesByWord(); err != nil {
				w.fails("c can't go on: %v", err)
			}
			want := uint32(1)
			if tc.told {
				want = 2
			}
			if its := c.stands(); at.gen != 1 || its.gen != want {
				w.fails("a stands in generation %d and c in %d, want 1 and %d", at.gen, its.gen, want)
			}
			if on, err := c.evictedOn(t.Context(), "a"); err != nil || tc.out && !on["a"] {
				w.fails("c reads a evicted %v (%v): the premise fails", on["a"], err)
			}
			for z := range tc.then {
				c.opensRoom(20 + z)
			}
			c.sync()
			if tc.trim >= 0 {
				w.trimmedTo(at.seq + uint64(tc.trim))
			}
			delete(w.quiet, "a")
			w.nodes = []*fleetNode{a, c}
			w.onlyRuns("a", "c")
			a.build()
			for round := range 3 {
				if a.sync(); a.up() {
					w.fails("a reads on in generation %d from %v, and c's rows of that number hold %v", a.stands().gen, a.rooms(), c.rooms())
				}
				c.opensRoom(30 + round)
			}
			c.sync()
			w.say("a at %+v holds %v and is told %q", a.stands(), a.rooms(), a.asksUnflagged())
			a.beat(true, w.runs)
			w.say("after its join a at %+v (up %v) holds %v, and c %v", a.stands(), a.up(), a.rooms(), c.rooms())
		})
	}
}

// WHAT A SECOND TRIM TOOK AGAIN IS NAMED. a went on over a trim, without its first room. The log is restored to before
// that trim, and an empty database reads the room there. A trim takes it again, and the database that never had it is put
// back: no record on the log says the room was ever there, so the answer says what these rows had gone on without.
//
// Mutations: say nothing of it; take it for records that these rows never came to.
func TestWhatASecondTrimTookAgainIsNamed(t *testing.T) {
	t.Parallel()
	w := newFleetWorld(t, "a")
	a := w.nodes[0]
	for z := 1; z <= 3; z++ {
		a.opensRoom(z)
		a.sync()
	}
	w.trimmedTo(2)
	a.replaced(nil)
	a.goesOn(true)
	a.opensRoom(4)
	a.sync()
	a.hasRooms("room-2", "room-3", "room-4")
	without := a.copied()

	w.log.first = 1 // the copy is from before the trim
	w.restored(3)
	a.replaced(nil)
	a.sync()
	a.opensRoom(5)
	a.sync()
	a.hasRooms("room-1", "room-2", "room-3", "room-5")
	w.trimmedTo(2)
	a.replaced(without)
	a.sync()
	_, err := a.reanchorsAs(false, false, false)
	if said, _ := statelog.Tell(err); !strings.Contains(said, "had gone on without records 1 to 1 of") {
		w.fails("the refusal says %q, want what the trim took again", said)
	}
	plan, err := a.reanchorsAs(false, false, true)
	if err != nil {
		w.fails("a can't go on by the flag it was told: %v", err)
	}
	if plan.Gone == nil || *plan.Gone != (statelog.GoneRecords{From: 1, To: 1}) {
		w.fails("the answer says %v is gone, want 1 to 1", plan.Gone)
	}
	a.sync()
	a.hasRooms("room-2", "room-3", "room-4")
}

// A COPY WHOSE ROOMS EVERYBODY ELSE WENT ON WITHOUT GOES ON from below the log's first record, and keeps what was
// written since: a trim took those rooms off the log, so nothing there says otherwise. What it never read of what the
// trim took is asked about by name, and it isn't where it lacks nothing.
//
// Mutation: take such a copy for one that fits nowhere on the log.
func TestACopyFromBelowATrimKeepsWhatWasWrittenSince(t *testing.T) {
	t.Parallel()
	const begins = "The log begins at 3 now"
	for name, tc := range map[string]struct {
		copied int
		lacks  bool
	}{
		"it reaches the log's first record": {copied: 2},
		"it ends before that":               {copied: 1, lacks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a")
			a := w.nodes[0]
			var older *fleetNode
			for z := 1; z <= 4; z++ {
				a.opensRoom(z)
				if a.sync(); z == tc.copied {
					older = a.copied()
				}
			}
			w.trimmedTo(4)
			a.replaced(nil)
			a.goesOn(true) // without rooms 1 to 3
			w.log.first = 1
			w.again(3)
			a.goesOn(true) // the log holds them again, and its operator gives them up
			a.opensRoom(5)
			a.opensRoom(6)
			a.sync()
			w.trimmedTo(3)
			a.replaced(older)

			_, err := a.reanchorsAs(false, false, false)
			if said, _ := statelog.Tell(err); strings.Contains(said, begins) != tc.lacks {
				w.fails("the refusal says %q, want %q in it: %v", said, begins, tc.lacks)
			}
			a.goesOn(true)
			want := []string{"room-1", "room-2", "room-5", "room-6"}
			if tc.lacks {
				want = slices.Delete(want, 1, 2)
			}
			a.hasRooms(want...)
		})
	}
}
