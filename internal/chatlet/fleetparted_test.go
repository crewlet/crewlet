package chatlet_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// partedBelowATrim is b away while the log came back from its copy at 1 and a wrote on: b's rows
// end at 4, and a trim left the log from 5 on. With restored false nobody restored it.
func partedBelowATrim(t *testing.T, restored bool) (w *fleetWorld, a, b *fleetNode) {
	w = newFleetWorld(t, "a", "b")
	a, b = w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.sync()
	older := a.copied()
	for z := range 3 {
		a.opensRoom(2 + z)
	}
	a.sync()
	b.sync()
	if restored {
		w.again(1)
		a.replaced(older)
	}
	for z := range 6 {
		a.opensRoom(10 + z)
	}
	a.sync()
	return w, a, b
}

// A NODE THAT COMES BACK RIGHT BELOW WHAT A TRIM TOOK STOPS where the record it ends at was another
// one: the log holds nothing any more to compare it with, and a node that read on would lack what
// was written there, under numbers it counts as read. It stops on the row's word, whether a peer
// runs or not, and the verb names what these rows may lack before it gives anything up. A peer's
// rows bring it back.
//
// Mutations: ask the trim nothing, at the start or for the reanchor; compare by the newest record.
func TestANodeRightBelowATrimStopsOnAnotherRecord(t *testing.T) {
	t.Parallel()
	for name, alone := range map[string]bool{"beside the one that wrote on": false, "alone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b := partedBelowATrim(t, true)
			w.trimmedTo(5)
			if alone {
				w.nodes = []*fleetNode{b}
				delete(w.register, "a")
			}
			b.build()
			b.sync()
			if err := b.runner.Stopped(); !errors.Is(err, statelog.ErrLogDiverged) || b.stands().seq != 4 {
				w.fails("b reads on to %d (%v), want it stopped at 4", b.stands().seq, err)
			}
			b.staysOutUnasked("written by a as operation", "Its records from 1 to 4 are gone from it already",
				"may lack those too", "re-run with the discard flag")
			if alone {
				if _, err := b.reanchorsAs(false, false, true); err != nil {
					w.fails("told to discard them, b can't go on: %v", err)
				}
				b.sync()
				b.hasRooms("room-1", "room-2", "room-3", "room-4")
				return
			}
			b.adopts(a)
			b.sync()
			if !b.up() || !slices.Equal(b.rooms(), a.rooms()) {
				w.fails("with a's rows b is up %v and holds %v, want %v", b.up(), b.rooms(), a.rooms())
			}
			w.agrees()
		})
	}
}

// ONE WHOSE OWN RECORD THE TRIM TOOK READS ON, and so does one where the row says nothing of it:
// what nobody can tell isn't "another". While the row can't be read it neither reads on nor stops,
// and a node that ends anywhere else doesn't ask for it.
//
// Mutations: stop on a row that says nothing; go on past a row that can't be read; read it wherever
// the rows end.
func TestANodeRightBelowATrimReadsOnFromItsOwnRecord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restored, silent, down bool
		first                  uint64
	}{
		"its own record":                        {first: 5},
		"its own, once the row can be read":     {first: 5, down: true},
		"a row that says nothing":               {first: 5, silent: true, restored: true},
		"the log holds its record, row unread":  {first: 4, down: true},
		"the log was never trimmed, row unread": {first: 1, down: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b := partedBelowATrim(t, tc.restored)
			w.floorSilent = tc.silent
			if tc.first > 1 {
				w.trimmedTo(tc.first)
			}
			w.floorDown = tc.down
			b.build()
			if tc.first == 5 && !tc.down {
				b.staysOutUnasked("starts at 5, right above it, so it no longer shows whether the two agree up to there")
			}
			if tc.first == 5 && tc.down {
				ctx, cancel := context.WithCancel(t.Context())
				asked := 0
				w.floorAsked = func() {
					if asked++; asked > 2 { // it has gone round, and asks again
						cancel()
					}
				}
				b.follow(ctx)
				cancel()
				if at := b.stands(); at.seq != 4 || at.stopped || asked <= 2 {
					w.fails("with the row unread b stands at %+v and asked %d times, want it at 4 and asking again", at, asked)
				}
				w.floorDown = false
			}
			b.sync()
			if at, end := b.stands(), uint64(len(w.log.recs)); at.seq != end || at.stopped {
				w.fails("b stands at %+v (%v), want it at the end, %d", at, b.runner.Stopped(), end)
			}
			if !tc.restored && !slices.Equal(b.rooms(), a.rooms()) {
				w.fails("b holds %v, want %v", b.rooms(), a.rooms())
			}
		})
	}
}

// ONE THAT ENDS FURTHER DOWN CAN'T BE COMPARED, since the trim names one record: it is told which records are gone, and
// that nothing shows any more whether its own were the log's.
//
// Mutation: name only the records between its rows and the log.
func TestANodeFurtherBelowATrimIsToldWhatNobodyCanTell(t *testing.T) {
	t.Parallel()
	w, _, b := partedBelowATrim(t, true)
	w.trimmedTo(6)
	w.nodes = []*fleetNode{b}
	delete(w.register, "a")
	b.build()
	b.staysOutUnasked("records 5 to 5 are gone", "Nothing shows any more whether the log and these rows still agreed up to 4",
		"these rows lack records from there too")
	b.goesOn(true)
	b.hasRooms("room-1", "room-2", "room-3", "room-4", "room-14", "room-15")
}
