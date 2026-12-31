package chatlet_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
)

// voidSaid is how the verb says what a generation that goes void was opened over.
const voidSaid = "were opened over more than the log and this node's rows hold: "

// WHAT A GENERATION WAS OPENED OVER GOES WITH IT, and only the rows of whoever took it still have it once the log lost it. So who goes
// past that generation is asked about it by record where a node that isn't evicted may still hold it, stopped or with a row that can't
// be read, also where that is all it's asked about. NOT ABOUT WHAT ISN'T LOST, a record that its own rows hold, nor about what nodes
// alone have that were evicted since: the answer lists that. No node that goes past it was evicted itself.
//
// Mutations: name nothing; name what its rows hold; name it and go on without the discard flag; ask about what evicted ones alone
// hold; leave it out of the answer.
func TestWhatAGenerationThatGoesVoidWasOpenedOverIsNamed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		own    bool     // the log lost a record that the node itself holds, so it goes past nodes that count
		writes bool     // somebody wrote in that generation too
		holds  bool     // the node that goes past it had read the lost record
		out    []string // whom it evicts, after the loss
		before bool     // b was evicted while the log still had the record, and d opened the generation
		unread bool     // d's row can't be read
		asked  bool
	}{
		"nobody is evicted":                      {own: true, asked: true},
		"and somebody wrote in it":               {own: true, writes: true, asked: true},
		"who opened it is, the other can't say":  {out: []string{"b"}, unread: true, asked: true},
		"everybody who may hold it is":           {out: []string{"b", "d"}},
		"everybody is, and somebody wrote in it": {writes: true, out: []string{"b", "d"}},
		"one was before too, and is once more":   {out: []string{"b", "d"}, before: true},
		"its own rows hold it":                   {writes: true, holds: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			if tc.own {
				a.opensRoom(5)
				a.sync()
				w.restored(keep)
				b.build()
				d.build()
			}
			b.opensRoom(2)
			b.sync()
			if tc.holds {
				a.sync()
			}
			opens := b
			if tc.before {
				opens = d
				d.sync()
				d.takes("b", false)
				d.sync()
			}
			cp, _ := opens.checkpoint(t.Context()) // it opens the generation over what it had read up to here
			lost := statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			w.restored(keep)
			w.onlyRuns("b", "d")
			if said, _, done := opens.goesOnAnyhow(); !done {
				w.fails("%s doesn't open generation 1: %s", opens.id, said)
			}
			if !tc.before {
				d.adoptsFrom("b")
			}
			if tc.writes {
				d.opensRoom(3)
				d.sync()
			}
			w.onlyRuns("a")
			a.build()
			for _, node := range tc.out {
				a.takes(node, false)
			}
			if tc.unread {
				w.damaged = []string{"d"}
			}
			var plan statelog.ReanchorPlan
			if len(tc.out) > 0 && !tc.unread {
				plan = a.goesOnUnasked()
			} else {
				if tc.asked {
					if _, err := a.reanchorsAs(true, false, false); !errors.Is(err, statelog.ErrReanchorRefused) {
						w.fails("a goes past generation 1 without the discard flag: %v", err)
					}
				}
				said, went, done := a.goesOnAnyhow()
				if plan = went; !done || strings.Contains(said, voidSaid) != tc.asked ||
					tc.asked && !strings.Contains(said, lost.String()+`, which "b" and "d" may still hold`) {
					w.fails("a goes on %v, want it asked %v about %s by name: %s", done, tc.asked, lost, said)
				}
			}
			if holdsRecord(plan.Lost, lost) == tc.holds || tc.holds && len(plan.Lost) > 0 {
				w.fails("a goes on without %s, want %s among it unless it holds that: %v", plan.Lost, lost, tc.holds)
			}
		})
	}
}

// AN EVICTION GAVE UP WHAT THAT NODE ALONE HAD, NOT WHAT THE LOG STILL HELD THEN. So b, evicted before the log lost room-2, makes the
// next reanchor ask about it, whether the log kept that eviction or the generation record brought it along, and is named with its
// ways: evicted once more it asks nobody, and readmitted it goes on with the room. One evicted after the loss, though before the
// generation was opened, asks nobody at once.
//
// Mutations: take every eviction for a consent; go by the generation record, not by the first record its rows lacked; count one that
// the log lost.
func TestAnEvictionOlderThanTheLossIsNoConsent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		when string // b is evicted before room-2 is written, once it was, or once the log lost it
		asks bool
	}{
		"before it was written": {when: "before", asks: true},
		"while the log held it": {when: "while", asks: true},
		"after the log lost it": {when: "after"},
	} {
		history := func(t *testing.T) (w *fleetWorld, a, b *fleetNode, lost statelog.HeldRecord) {
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			w.goesAway(c)
			a.opensRoom(1)
			out := func(when string) {
				if tc.when == when {
					d.takes("b", false)
					d.sync()
				}
			}
			out("before")
			for _, n := range w.nodes {
				n.sync()
			}
			keep := len(w.log.recs)
			d.opensRoom(2)
			d.sync()
			b.sync()
			cp, _ := b.checkpoint(t.Context())
			lost = statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
			out("while")
			w.restored(keep)
			w.onlyRuns("d")
			d.build()
			out("after")
			if said, _, done := d.goesOnAnyhow(); !done {
				w.fails("d doesn't open generation 1: %s", said)
			}
			w.onlyRuns("a")
			a.build()
			a.takes("d", false)
			a.sync()
			return w, a, b, lost
		}
		if !tc.asks {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w, a, _, lost := history(t)
				if plan := a.goesOnUnasked(); !holdsRecord(plan.Lost, lost) {
					w.fails("a goes on without %s, want %s among it", plan.Lost, lost)
				}
			})
			continue
		}
		asked := func(a *fleetNode, lost statelog.HeldRecord) {
			a.says(a.asksUnflagged(), voidSaid, lost.String(), `"b" is evicted, but that eviction doesn't cover all it has read`,
				"retention readmit b -confirm b", "stop it and evict it again")
		}
		t.Run(name+", and is given up", func(t *testing.T) {
			t.Parallel()
			w, a, _, lost := history(t)
			asked(a, lost)
			a.takes("b", false)
			a.sync()
			if plan := a.goesOnUnasked(); !holdsRecord(plan.Lost, lost) {
				w.fails("b is evicted once more, and a goes on without %s, want %s among it", plan.Lost, lost)
			}
		})
		t.Run(name+", and is readmitted", func(t *testing.T) {
			t.Parallel()
			w, a, b, lost := history(t)
			asked(a, lost)
			w.onlyRuns("a", "b")
			if res, err := a.gatesForced("b", true, true, w.op()); err != nil || res.Outcome != statelog.OutcomeApplied && res.Outcome != statelog.OutcomePending {
				w.fails("b isn't readmitted (%+v): %v", res, err)
			}
			b.build()
			if said, _, done := b.goesOnAnyhow(); !done || !slices.Contains(b.rooms(), "room-2") {
				w.fails("b goes on %v with %v, where a sent the operator: %s", done, b.rooms(), said)
			}
		})
	}
}

// NOTHING IS LOST TWICE, NOR WHAT THE LOG STILL HAS. d goes past three generations: b opened the first over room-2, which the log lost,
// and the second over room-4, which it lost too. a left the second one and was told of that then, and opened the third over room-3,
// which the log still has. So room-2 alone is named to d.
//
// Mutations: name what the log has; go by the generation that was left.
func TestWhatTheLogHasOrWasGivenUpBeforeIsNotLostWithAGeneration(t *testing.T) {
	t.Parallel()
	w, a, b, c := fleetOf(t, "d")
	d := w.nodes[3]
	w.goesAway(c)
	a.opensRoom(1)
	for _, n := range w.nodes {
		n.sync()
	}
	opens := func(room int) (over statelog.HeldRecord) {
		keep := len(w.log.recs)
		b.opensRoom(room)
		b.sync()
		cp, _ := b.checkpoint(t.Context())
		w.restored(keep)
		b.goesOn(false)
		return statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
	}
	first := opens(2)
	a.adoptsFrom("b")
	b.opensRoom(3)
	b.sync()
	a.sync()
	second := opens(4)
	w.onlyRuns("a")
	a.takes("b", false)
	if plan := a.goesOnUnasked(); a.stands().gen != 3 || len(plan.Lost) != 1 || !holdsRecord(plan.Lost, second) {
		w.fails("a stands at %+v and goes on without %s, want generation 3 and %s", a.stands(), plan.Lost, second)
	}
	w.onlyRuns("d")
	d.takes("a", false)
	d.takes("b", false)
	if plan := d.goesOnUnasked(); len(plan.Lost) != 1 || !holdsRecord(plan.Lost, first) {
		w.fails("d goes on without %s, want %s alone", plan.Lost, first)
	}
}

// TWO NODES TAKEN BACK BY THE FLAG, ONE AFTER THE OTHER: the first is asked about what the log's generation was opened over, and the
// second about what the first one's rows were kept for. NOT ABOUT WHAT THE FIRST ONE GAVE UP: its generation left that one, so
// nobody's rows go on with it, whatever this node does.
//
// Mutation: ask about what a generation that was left already was opened over.
func TestTheSecondNodeTakenBackIsAskedAboutWhatTheFirstOneKept(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]bool{"evicted before the reanchor": true, "evicted after it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a, b, c := fleetOf(t, "d")
			d := w.nodes[3]
			a.opensRoom(1)
			for _, n := range w.nodes {
				n.sync()
			}
			keep, held := len(w.log.recs), map[*fleetNode]statelog.HeldRecord{}
			for i, n := range []*fleetNode{a, c, b} {
				n.build()
				n.opensRoom([]int{2, 6, 7}[i])
				n.sync()
				cp, _ := n.checkpoint(t.Context())
				held[n] = statelog.HeldRecord{Generation: cp.At.Generation, Seq: cp.At.Seq, StoredAt: cp.StoredAt, StreamCreatedAt: cp.KeyedTo}
				w.restored(keep)
			}
			for _, n := range w.nodes {
				n.build()
				n.sync()
			}
			evict := func(by *fleetNode) {
				by.takes("a", false)
				by.takes("c", false)
			}
			if before {
				w.onlyRuns("d")
				evict(d)
			}
			w.onlyRuns("b", "d")
			if said, _, done := b.goesOnAnyhow(); !done {
				w.fails("b doesn't go on: %s", said)
			}
			b.opensRoom(4)
			b.sync()
			if !before {
				evict(b)
			}
			d.adoptsFrom("b")
			b.takesAnyhow("a")
			w.onlyRuns("a")
			a.sync()
			said, plan, done := a.goesOnAnyhow()
			if !done || !strings.Contains(said, held[b].String()) || !holdsRecord(plan.Lost, held[b]) || holdsRecord(plan.Lost, held[a]) {
				w.fails("a goes on %v without %s, want %s among it and not %s: %s", done, plan.Lost, held[b], held[a], said)
			}
			w.onlyRuns("a", "b")
			b.adoptsFrom("a")
			w.holdsRooms(b, 1, 2)
			a.takesAnyhow("c")
			w.onlyRuns("c")
			c.sync()
			said, plan, done = c.goesOnAnyhow()
			if !done || !strings.Contains(said, held[a].String()) || !holdsRecord(plan.Lost, held[a]) {
				w.fails("c goes on %v without %s, want %s of a among it: %s", done, plan.Lost, held[a], said)
			}
			for n, was := range map[*fleetNode]string{b: "a gave it up before", c: "c holds it"} {
				if holdsRecord(plan.Lost, held[n]) {
					w.fails("c is said to go on without %s, and %s", held[n], was)
				}
			}
		})
	}
}

func holdsRecord(lost statelog.HeldRecords, r statelog.HeldRecord) bool {
	return slices.ContainsFunc(lost, func(of statelog.HeldRecord) bool {
		return of.Seq == r.Seq && statelog.SameRecord(of.StoredAt, r.StoredAt)
	})
}
