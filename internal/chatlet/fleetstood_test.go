package chatlet_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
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
// claims that the database was replaced.
//
// Mutation: take an unread row for one that says nothing.
func TestAnEvictedPeersGenerationIsNotPassedOnAnUnreadRegister(t *testing.T) {
	t.Parallel()
	for _, stood := range []bool{true, false} {
		t.Run(fmt.Sprintf("b stood there %v", stood), func(t *testing.T) {
			t.Parallel()
			b := evictedPeersGeneration(t, true, false, stood, false, 0)
			w := b.w
			w.unread = true
			_, err := b.reanchorsAs(false, false, false)
			if err == nil || !strings.Contains(err.Error(), "couldn't be read") ||
				strings.Contains(err.Error(), "this node's database was replaced since") {
				w.fails("b is told %v, want that the register couldn't be read", err)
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
		if at, err := statelog.StoodIn(t.Context(), a.estate, chatlet.Domain{}.Stream().Name); err != nil || at.Generation != gen {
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

func stoodAtHour(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }

// WHERE A NODE STOOD MOVES ONLY FORWARD on one stream, and gives way to a generation of a new one, never to a
// new one that the node only reads.
func TestWhereANodeStoodMovesOnlyForward(t *testing.T) {
	t.Parallel()
	live, gone := stoodAtHour(1), stoodAtHour(2)
	at := func(gen uint32, opened int) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Generation: gen, Seq: 3, StoredAt: stoodAtHour(opened)}
	}
	read := func(seq uint64) coord.StoodIn {
		return coord.StoodIn{StreamCreatedAt: live, Seq: seq, StoredAt: stoodAtHour(int(seq))}
	}
	other := at(9, 9)
	other.StreamCreatedAt = gone
	for name, tc := range map[string]struct{ was, now, want coord.StoodIn }{
		"none yet":                       {},
		"its first":                      {now: at(1, 5), want: at(1, 5)},
		"the next":                       {was: at(1, 5), now: at(2, 6), want: at(2, 6)},
		"an older copy":                  {was: at(2, 6), now: at(1, 5), want: at(2, 6)},
		"an empty database":              {was: at(2, 6), want: at(2, 6)},
		"the same number, opened later":  {was: at(2, 6), now: at(2, 8), want: at(2, 8)},
		"the same number, opened before": {was: at(2, 8), now: at(2, 6), want: at(2, 8)},
		"a new log":                      {was: other, want: other},
		"a new log, no generation open":  {was: other, now: read(7), want: other},
		"a new log's first":              {was: other, now: at(1, 5), want: at(1, 5)},
		"rows still of the deleted log":  {was: at(1, 5), now: other, want: at(1, 5)},
		"its first record":               {now: read(1), want: read(1)},
		"further in generation 0":        {was: read(1), now: read(7), want: read(7)},
		"behind in generation 0":         {was: read(7), now: read(1), want: read(7)},
		"the first after generation 0":   {was: read(7), now: at(1, 5), want: at(1, 5)},
	} {
		if got := statelog.StoodSince(tc.was, tc.now, live); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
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

// WHAT THIS NODE READ IN A PEER'S GENERATION IS KEPT WHERE A TRIM TOOK THE RECORD THAT OPENED IT: this node stood
// there, by its row in the register, so it goes on over that generation with what the log still holds of it, though
// it wrote nothing there and the peer is evicted. One that never stood there is asked to give those records up.
//
// Mutations: ask for the discard flag though it stood there; go on over it for one that was only behind.
func TestWhatANodeReadInAGenerationWithoutItsOpenerIsKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ own, passedBy, older bool }{
		"what the peer had kept":        {},
		"what the node wrote itself":    {own: true},
		"a node that never stood there": {passedBy: true},
		"an older build's row":          {older: true},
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
			w.trimmedTo(3)
			w.nodes = []*fleetNode{a}
			a.replaced(kept)
			a.takes("b", false)
			if tc.passedBy {
				a.staysOutUnasked(`2 records by "b" that this node's rows don't`, "discard flag") // the log says that much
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
