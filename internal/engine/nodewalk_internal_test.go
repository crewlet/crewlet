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

// walks is how many a run takes, each its own by its number alone. Where nobody asks whether another's
// copy lacks what this one's holds, nine of them go wrong, and 38 of the first 400, which take a minute.
const walks = 60

// NO ORDER THAT NOBODY FORCES TAKES THE LAST OF ANYTHING, whatever befalls three nodes and whatever they are
// told, in whatever order ([trio.mayGo]); and once it is over, orders that nobody forces have everything
// mended. TestNoTwoNodesWaitForEachOtherForGood has every pair of states, and this what comes of one after
// the other.
//
// Mutation: ask no more whether another's copy lacks what this one's holds; or hold one whose copy only its
// own start fills for what a third holds whole.
func TestNoWalkTakesTheLastOfAnything(t *testing.T) {
	t.Parallel()
	for walk := range walks {
		t.Run(strconv.Itoa(walk), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &trioWalk{trio: newTrio(t), draws: rand.New(rand.NewPCG(uint64(walk), 7))} //nolint:gosec // drawn alike each time
				w.stepsAside = walk%2 == 1
				for range 6 + w.draws.IntN(18) {
					w.befalls()
					w.runsFor([]time.Duration{time.Second, trioStep, time.Minute, 6 * time.Minute, 15 * time.Minute}[w.draws.IntN(5)])
				}
				for _, id := range trioIDs { // What a machine or its network does by itself, in the end.
					n := w.nodes[id]
					w.is(func() { n.unheard = false })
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

// trioWalk is one of them: a trio that things happen to as they are drawn.
type trioWalk struct {
	*trio
	draws    *rand.Rand
	happened []string
}

// crashed is whether the node went without a word, and nothing stands in for it.
func (n *trioNode) crashed() bool { return n.engine == nil && n.stands == nil && !n.left }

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
	switch p := w.draws.IntN(100); {
	case p < 10 && runs && !n.aside && stopped < 2:
		w.is(func() { n.list = true })
		w.notes(n, "its list stops")
	case p < 17 && runs && !n.aside && stopped < 2:
		w.is(func() { n.copies[stream] = true })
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
		w.runs(n.id)
		w.notes(n, "is started by its machine")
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
	}
}

// tells has a person tell n order, and notes what comes of it.
func (w *trioWalk) tells(n *trioNode, order NodeOrder) {
	w.notes(n, fmt.Sprintf("is told to %s: %v", order.Op, w.told(n, order)))
}

// notes keeps what happened to n, for a walk that fails.
func (w *trioWalk) notes(n *trioNode, what string) {
	w.happened = append(w.happened, fmt.Sprintf("%s %s: %s", time.Now().Format(time.TimeOnly), n.id, what))
}
