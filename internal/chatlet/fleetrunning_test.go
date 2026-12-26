package chatlet_test

import (
	"slices"
	"strings"
	"testing"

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
					!strings.Contains(err.Error(), "takes its snapshot by itself") {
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
		!strings.Contains(err.Error(), "that a is stopped") {
		w.fails("b asks while nobody can tell whether a runs: %v, want that said", err)
	}
	if _, err := b.reanchorsAs(true, false, true); err != nil {
		w.fails("the force flag decides it, got %v", err)
	}
}
