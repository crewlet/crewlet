package queue_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

// A TURN TAKES WHAT ITS CONSUMER SAYS IT HOLDS, oldest first and always one, and what
// failed together goes first and whole, ahead of an older message that came late.
//
// Mutations, each red: never ask; ask about each in turn from the first; take what failed
// together by its instants alone; let a failed turn's part go in where the whole does not;
// take nothing where the first alone is too much.
func TestATurnTakesWhatItsConsumerHolds(t *testing.T) {
	t.Parallel()
	// Letter n weighs weights[n], one where it isn't named, and a turn holds ten.
	for name, tc := range map[string]struct {
		weights map[int]int
		failed  map[int]string
		holds   []int
		turns   [][]int
		asked   int
	}{
		"all of it, asked once":               {holds: []int{0, 1, 2, 3}, turns: [][]int{{0, 1, 2, 3}}, asked: 1},
		"as many as fit, oldest first":        {weights: map[int]int{0: 4, 1: 4, 2: 4, 3: 4}, holds: []int{3, 1, 0, 2}, turns: [][]int{{0, 1}, {2, 3}}},
		"a small one overtakes nothing":       {weights: map[int]int{0: 6, 1: 6}, holds: []int{0, 1, 2}, turns: [][]int{{0}, {1, 2}}},
		"one too large is still a turn":       {weights: map[int]int{0: 99}, holds: []int{0, 1, 2}, turns: [][]int{{0}, {1, 2}}},
		"one alone is not asked about":        {weights: map[int]int{0: 99}, holds: []int{0}, turns: [][]int{{0}}, asked: 0},
		"a failed turn, and what fits it":     {failed: map[int]string{0: "a", 1: "a"}, holds: []int{0, 1, 2}, turns: [][]int{{0, 1, 2}}, asked: 1},
		"a failed turn ahead of a late one":   {weights: map[int]int{0: 4, 1: 5, 2: 5}, failed: map[int]string{1: "a", 2: "a"}, holds: []int{0, 1, 2}, turns: [][]int{{1, 2}, {0}}},
		"a second failed turn waits whole":    {weights: map[int]int{0: 4, 1: 4, 2: 1, 3: 4}, failed: map[int]string{0: "a", 1: "a", 2: "b", 3: "b"}, holds: []int{0, 1, 2, 3}, turns: [][]int{{0, 1}, {2, 3}}},
		"a failed turn that fits no more":     {weights: map[int]int{0: 4, 1: 4, 2: 4}, failed: map[int]string{0: "a", 1: "a", 2: "a"}, holds: []int{0, 1, 2}, turns: [][]int{{0, 1}, {2}}},
		"and then what is newer waits for it": {weights: map[int]int{0: 6, 1: 6}, failed: map[int]string{0: "a", 1: "a"}, holds: []int{0, 1, 2}, turns: [][]int{{0}, {1, 2}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			number, asked := map[*events.Event]int{}, 0
			var kept []*letter
			for _, n := range tc.holds {
				l := newLetter(n)
				l.failed = tc.failed[n]
				number[l.ev] = n
				kept = append(kept, l)
			}
			holds := func(evs []*events.Event) bool {
				asked++
				total, at := 0, -1
				for _, ev := range evs {
					n := number[ev]
					if n < at {
						t.Errorf("asked about %d behind %d, want a turn's own order", n, at)
					}
					at = n
					total += max(tc.weights[n], 1)
				}
				return total <= 10
			}
			var turns [][]int
			// Each drain holds what the last one put off, as a backend's does.
			for len(kept) > 0 && len(turns) <= len(tc.holds) {
				left := queue.NewDispatch(kept, func(*events.Event) string { return "one" }, bag(itsOwn), holds, &queue.TriedAlone{})
				_, later := left.Gather(nil, 20)
				part, _ := left.Next()
				turns = append(turns, numbers(part.Items))
				left.Ran(part, queue.OutcomeAck)
				if rest := left.Rest(); len(rest) > 0 {
					t.Errorf("%v stay in the drain, want them put off", numbers(rest))
				}
				kept = later
			}
			if !slices.EqualFunc(turns, tc.turns, slices.Equal[[]int]) {
				t.Errorf("the turns hold %v, want %v", turns, tc.turns)
			}
			if len(tc.turns) == 1 && asked != tc.asked {
				t.Errorf("the consumer was asked %d times, want %d", asked, tc.asked)
			}
		})
	}
}

// A QUESTION NEVER BLOCKS DELIVERY: one that panics is a turn that holds all, and one asked
// again of the same mail, before the next partition of its drain, is answered from the last.
//
// Mutations, each red: let the panic out; ask before every partition.
func TestAQuestionOfWhatATurnHoldsBlocksNothing(t *testing.T) {
	t.Parallel()
	asked := 0
	left := queue.NewDispatch(letters(3), func(*events.Event) string { return "one" }, bag(itsOwn),
		func([]*events.Event) bool {
			asked++
			panic("no answer")
		}, &queue.TriedAlone{})
	for range 3 {
		if _, later := left.Gather(nil, 20); len(later) > 0 {
			t.Errorf("%v wait, want none", numbers(later))
		}
	}
	part, _ := left.Next()
	if got := numbers(part.Items); !slices.Equal(got, []int{0, 1, 2}) {
		t.Errorf("the turn holds %v, want all three", got)
	}
	if asked != 1 {
		t.Errorf("the consumer was asked %d times, want once", asked)
	}
}

// THE KNOBS ARE ONE, whichever of the two they are set on.
//
// Mutation: copy them.
func TestOptionsThatHoldATurnFollowAReload(t *testing.T) {
	t.Parallel()
	all := queue.NewBatchOptions(0, 20)
	seat := all.Holding(func([]*events.Event) bool { return true })
	all.Set(2, 7)
	if got := seat.EffectiveMaxBatch(); got != 7 {
		t.Errorf("a turn takes %d after the reload, want 7", got)
	}
	if all.TurnHolds() != nil || seat.TurnHolds() == nil {
		t.Error("the question is on the wrong one of the two")
	}
}
