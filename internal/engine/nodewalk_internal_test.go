package engine

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// walks is how many a run takes, each its own by its number alone. Where nobody asks whether another's copy lacks what this
// one's holds, 16 of them go wrong, and 122 of the first 400. Where nobody waits for one that came back from a crash, 1 does,
// and 4 of the first 400; where any stop in order ends that crash, 3 and 26, and where one does that comes half a minute after
// its start, 3 and 15. Where a copy counts as whole on after a start that a short leader may have cut it down with, 1 does.
//
// EVERY FOURTH IS TAKEN TWICE, with a node whose copies can be compared now and then, and one whose copies
// never can. Of those hundred of the first 400, 34 wait for good until a person forces a node, which is offered
// each time ([trio.forces]).
//
// TWO THINGS THEY DON'T GUARD, since none goes wrong without them, and each has tests of its own: how a turn is claimed
// (TestAClaimedTurnIsNotOneThatWaits), and that of two that only wait neither holds the other (TestTwoThatWaitedForWhatIsOverGoOneAfterTheOther).
const walks = 60

// NO ORDER THAT NOBODY FORCES TAKES THE LAST OF ANYTHING, whatever befalls three nodes and whatever they are
// told, in whatever order ([trio.mayGo]); and once it is over, orders that nobody forces have everything
// mended, where every copy can be compared at times. TestNoTwoNodesWaitForEachOtherForGood has every pair of
// states, and this what comes of one after the other.
//
// Mutation: ask no more whether another's copy lacks what this one's holds, or whether it stays whole after a crash; have a
// stop in order end that crash, at once or half a minute after the start; have the others go on taking a copy for whole after
// its node's start; hold one whose copy only its own start fills for what a third holds whole; or hold one that waits for
// another that only waits.
func TestNoWalkTakesTheLastOfAnything(t *testing.T) {
	t.Parallel()
	for walk := range walks {
		for _, compared := range []string{"", "/never compared"}[:1+walk%4/3] {
			t.Run(strconv.Itoa(walk)+compared, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					w := &trioWalk{trio: newTrio(t), draws: rand.New(rand.NewPCG(uint64(walk), 7))} //nolint:gosec // drawn alike each time
					w.stepsAside = walk%2 == 1
					one := w.nodes[trioIDs[walk%3]]
					one.untold, one.wavers = compared != "", compared == "" && walk%4 == 3
					switch {
					case walk%3 == 2:
						w.beginsWithOneThatWaits()
					case walk%5 == 0:
						w.beginsWithACrash()
					case walk%5 == 1:
						w.beginsWithAStopAfterACrash()
					}
					for range 6 + w.draws.IntN(18) {
						w.befalls()
						w.runsFor([]time.Duration{time.Second, trioStep, time.Minute, 6 * time.Minute, 15 * time.Minute}[w.draws.IntN(5)])
					}
					for _, id := range trioIDs { // What a machine or its network does by itself, in the end.
						n := w.nodes[id]
						w.is(func() { n.unheard, n.works = false, 0 })
						if n.crashed() {
							w.runs(id)
						}
					}
					asked := slices.Clone(trioIDs)
					w.draws.Shuffle(len(asked), func(i, j int) { asked[i], asked[j] = asked[j], asked[i] })
					w.isSeenTo(asked)
					if t.Failed() {
						t.Logf("what happened in walk %d:\n%s", walk, strings.Join(w.happened, "\n"))
					}
				})
			})
		}
	}
}

// trioWalk is one of them: a trio that things happen to as they are drawn.
type trioWalk struct {
	*trio
	draws    *rand.Rand
	happened []string
}

// crashed is whether the node went without a word, and nothing stands in for it.
func (n *trioNode) crashed() bool { return n.engine == nil && n.stands == nil && !n.left }

// beginsWithOneThatWaits has one node wait for another's stopped list and for the third one's short copy.
//
//fixedwait:bubble
func (w *trioWalk) beginsWithOneThatWaits() {
	drawn := w.draws.Perm(len(trioIDs))
	waits, stops, short := w.nodes[trioIDs[drawn[0]]], w.nodes[trioIDs[drawn[1]]], w.nodes[trioIDs[drawn[2]]]
	w.tells(waits, []NodeOrder{restart, stop}[w.draws.IntN(2)])
	w.is(func() { stops.list, short.short["S"] = true, true })
	w.notes(stops, "its list stops, and "+short.id+"'s copy of S loses messages")
	w.runsFor(time.Minute)
}

// beginsWithACrash has one node come back from a crash that cost it messages, and another told to go a moment later.
//
//fixedwait:bubble
func (w *trioWalk) beginsWithACrash() {
	drawn := w.draws.Perm(len(trioIDs))
	n := w.nodes[trioIDs[drawn[0]]]
	w.ends(n.id, false)
	w.notes(n, "crashes")
	w.runsFor(trioStep)
	w.isStartedByItsMachine(n, trioStreams[w.draws.IntN(len(trioStreams))])
	w.runsFor(time.Second)
	w.tells(w.nodes[trioIDs[drawn[1]]], []NodeOrder{restart, stop}[w.draws.IntN(2)])
}

// beginsWithAStopAfterACrash has one node come back from a crash that cost a mailbox's copy a few letters, stop in
// order before anything has filled that, and start again; and another told to go a moment later, which started
// meanwhile, so that it knows nothing of that copy, and which sees the loss at some looks only.
//
//fixedwait:bubble
func (w *trioWalk) beginsWithAStopAfterACrash() {
	drawn := w.draws.Perm(len(trioIDs))
	n, other := w.nodes[trioIDs[drawn[0]]], w.nodes[trioIDs[drawn[1]]]
	w.ends(n.id, false)
	w.runsFor(trioStep)
	w.runs(n.id)
	w.is(func() { n.cuts["S"] = true })
	up := time.Duration(1+w.draws.IntN(3)) * trioStep
	w.runsFor(up)
	for _, id := range []string{other.id, n.id} {
		w.ends(id, true)
		w.runs(id)
	}
	w.notes(n, fmt.Sprintf("crashes, comes back with a copy of S that lost letters, and is stopped %v later and started, as is %s", up, other.id))
	w.runsFor(time.Second)
	w.tells(other, []NodeOrder{restart, stop}[w.draws.IntN(2)])
}

// crashesAndStarts has a node that writes something no more crash, and its machine start it.
//
//fixedwait:bubble
func (w *trioWalk) crashesAndStarts() {
	for _, id := range trioIDs {
		if n := w.nodes[id]; (n.list || n.aside || len(n.copies) > 0) && n.engine != nil && n.goes == nil {
			w.ends(id, false)
			w.notes(n, "crashes")
			w.runsFor(trioStep)
			w.isStartedByItsMachine(n, trioStreams[n.boots/2%2])
			return
		}
	}
}

// isStartedByItsMachine has n started after a crash, which every other time has cost its copy of stream
// messages. That shows some seconds later. Half the time it stops in order, at once or up to a minute later, and is
// started again.
//
//fixedwait:bubble
func (w *trioWalk) isStartedByItsMachine(n *trioNode, stream string) {
	w.runs(n.id)
	w.notes(n, "is started by its machine")
	w.is(func() {
		if n.boots%2 == 0 && w.wholeBeside(n, stream) {
			n.cuts[stream] = true
			w.notes(n, "its copy of "+stream+" lost messages by that")
		}
	})
	if stops := w.draws.IntN(8); stops < 4 {
		if after := time.Duration(stops) * trioStep; after > 0 {
			w.runsFor(after)
		}
		if n.engine == nil || n.stands != nil {
			return // It went by an order meanwhile.
		}
		w.ends(n.id, true)
		w.runs(n.id)
		w.notes(n, fmt.Sprintf("stops %v later, and is started again", time.Duration(stops)*trioStep))
	}
}

// befalls has one thing happen, or none where what is drawn can't: at most one broker crashes, and two stop
// writing something. No copy is made short that is the last whole one.
//
//fixedwait:bubble
func (w *trioWalk) befalls() {
	for !w.nobodyAsks() {
		time.Sleep(time.Second)
	}
	n, stream := w.nodes[trioIDs[w.draws.IntN(len(trioIDs))]], trioStreams[w.draws.IntN(len(trioStreams))]
	stopped, down := 0, 0
	for _, o := range w.nodes {
		if o.list || o.aside || len(o.copies) > 0 {
			stopped++
		}
		if o.broker == "" {
			down++
		}
	}
	runs := n.engine != nil && n.begun
	switch p := w.draws.IntN(110); {
	case p < 10 && runs && !n.aside && stopped < 2:
		w.is(func() { n.list = true })
		w.notes(n, "its list stops")
	case p < 17 && runs && !n.aside && stopped < 2:
		w.is(func() { w.stops(n, stream) })
		w.notes(n, "its copy of "+stream+" stops")
	case p < 30 && n.writes(stream):
		w.is(func() {
			if w.wholeBeside(n, stream) {
				n.short[stream] = true
			}
		})
		w.notes(n, "its copy of "+stream+" loses messages")
	case p < 36 && runs && n.goes == nil && down == 0:
		w.ends(n.id, false)
		w.notes(n, "crashes")
	case p < 42 && n.crashed():
		w.isStartedByItsMachine(n, stream)
	case p < 46 && n.broker != "":
		w.is(func() { n.unheard = !n.unheard })
		w.notes(n, fmt.Sprintf("isn't heard: %t", n.unheard))
	case p < 50 && n.stands != nil:
		w.tells(n, start)
	case p < 75 && runs:
		w.tells(n, restart)
	case p < 82 && runs:
		w.tells(n, drain)
	case p < 89 && runs:
		w.tells(n, stop)
	case p < 97: // Two at once.
		var both sync.WaitGroup
		for _, o := range w.beside(n) {
			if o.engine != nil && o.begun {
				both.Go(func() { _ = w.told(o, restart) })
				w.notes(o, "is told to restart as the other is")
			}
		}
		both.Wait()
	case p >= 100 && down == 0:
		w.crashesAndStarts()
	}
}

// tells has a person tell n order, and notes what comes of it. What it runs takes ten minutes yet, or nothing.
func (w *trioWalk) tells(n *trioNode, order NodeOrder) {
	n.works = []time.Duration{0, 0, 10 * time.Minute}[w.draws.IntN(3)]
	w.notes(n, fmt.Sprintf("is told to %s: %v", order.Op, w.told(n, order)))
}

// notes keeps what happened to n, for a walk that fails.
func (w *trioWalk) notes(n *trioNode, what string) {
	w.happened = append(w.happened, fmt.Sprintf("%s %s: %s", time.Now().Format(time.TimeOnly), n.id, what))
}
