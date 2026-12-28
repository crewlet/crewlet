package search

import (
	"cmp"
	"slices"
)

// tally sums what each document scores over a query's terms.
//
// IN GO, not in SQL: the scores exist only here, and pushing them into a
// temporary table to sort them would cost a write transaction per query on a
// single-writer store.
type tally[K comparable] struct {
	// tie orders two documents as good, the one to answer first ahead: a
	// search that answered the same query over the same data in two orders
	// would look broken long before anyone suspected the ranking.
	tie func(a, b K) int

	// keep is the key a document is held under from the first time it is
	// seen, nil for the key as it came.
	keep func(K) K

	at     map[K]int
	scored []tallied[K]

	// top is the most any document has scored.
	top float64

	// settled is a tally that takes in no document it does not hold.
	settled bool
}

// tallied is one document and what it has scored so far.
type tallied[K comparable] struct {
	key   K
	score float64
}

// add adds one term's score to a document's.
func (t *tally[K]) add(key K, score float64) {
	at, held := t.at[key]
	if !held {
		if t.settled {
			return
		}
		if t.at == nil {
			t.at = map[K]int{}
		}
		if t.keep != nil {
			key = t.keep(key)
		}
		at = len(t.scored)
		t.at[key] = at
		t.scored = append(t.scored, tallied[K]{key: key})
	}
	t.scored[at].score += score
	t.top = max(t.top, t.scored[at].score)
}

// least is what the last of the best limit documents scores, and zero with
// fewer than that.
func (t *tally[K]) least(limit int) float64 {
	if len(t.scored) < limit {
		return 0
	}
	return t.best(limit)[limit-1].score
}

// settle lets go of the documents that cannot be among the best limit when all the
// terms left can add is left, and takes in no other from then on: one not seen yet
// can gain no more than that either. The best it answers in the end, and what each
// scores, are what weighing every list whole answers. It answers what a document must
// come to for the best: what the last of them scores so far ([tally.least]), or nothing
// while the terms left can add as much as any has scored.
func (t *tally[K]) settle(limit int, left float64) (least float64) {
	if left >= t.top {
		return 0
	}
	least = t.least(limit)
	if left >= least {
		return least
	}
	t.settled = true
	t.scored = slices.DeleteFunc(t.scored, func(one tallied[K]) bool { return one.score+left < least })
	clear(t.at)
	for i, one := range t.scored {
		t.at[one.key] = i
	}
	return least
}

// better orders the better of two first, and of two as good as tie says.
func (t *tally[K]) better(a, b tallied[K]) int {
	if by := cmp.Compare(b.score, a.score); by != 0 {
		return by
	}
	return t.tie(a.key, b.key)
}

// best is the highest-scoring limit documents, best first.
func (t *tally[K]) best(limit int) []tallied[K] {
	return t.bestOf(limit, func(tallied[K]) bool { return true })
}

// bestOf is the best limit of those documents that are among some, best first.
//
// A PARTIAL SELECTION rather than a full sort: a broad query touches every
// document holding a common term, and sorting them all to take ten is work
// proportional to the corpus on every search. The best so far are a heap with the last of
// them on top, which is all that most documents are compared with: FROM THE LAST ONE TAKEN
// IN BACK, since of a room's messages as good the newest is the better and came last.
//
// SIZED BY WHAT IT HOLDS, never by the limit: a limit is the caller's
// number, and one sized straight into an allocation made a search asked for a
// billion hits over three matches allocate gigabytes before it ranked any.
func (t *tally[K]) bestOf(limit int, among func(tallied[K]) bool) []tallied[K] {
	var out []tallied[K]
	for _, one := range slices.Backward(t.scored) {
		switch {
		case limit <= 0 || len(out) == limit && one.score < out[0].score || !among(one):
		case len(out) < limit:
			out = append(out, one)
			for at := limit/2 - 1; at >= 0 && len(out) == limit; at-- {
				t.sink(out, at)
			}
		case t.better(one, out[0]) < 0:
			out[0] = one
			t.sink(out, 0)
		}
	}
	slices.SortFunc(out, t.better)
	return out
}

// sink moves one document down a heap to where neither under it is worse.
func (t *tally[K]) sink(heap []tallied[K], at int) {
	for {
		worst := at
		for under := 2*at + 1; under <= 2*at+2 && under < len(heap); under++ {
			if t.better(heap[worst], heap[under]) < 0 {
				worst = under
			}
		}
		if worst == at {
			return
		}
		heap[at], heap[worst] = heap[worst], heap[at]
		at = worst
	}
}
