package queue_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
)

const mib = 1 << 20

// A DRAIN TAKES EVENTS IN ORDER UNTIL ONE WOULD PASS ITS COUNT OR ITS BYTES, the first
// always, and nothing behind that one; a failed batch it holds a part of finds its room.
//
// Mutations, each red: hold the first to the bytes; take a smaller one behind a refusal;
// count what is owed for nothing; refuse a batch's rest once the drain is full; take it
// past the bytes or the count.
func TestADrainIsFullAtItsCountOrItsBytes(t *testing.T) {
	t.Parallel()
	type event struct {
		size, owed int
		returns    bool
	}
	of := func(size int) event { return event{size: size} }
	for name, tc := range map[string]struct {
		maxBatch int
		offered  []event
		want     []bool
	}{
		"its count":                       {2, []event{of(1), of(1), of(1)}, []bool{true, true, false}},
		"its bytes":                       {9, []event{of(5 * mib), of(3 * mib), of(1)}, []bool{true, true, false}},
		"nothing behind a refusal":        {9, []event{of(5 * mib), of(4 * mib), of(1)}, []bool{true, false, false}},
		"the first though past the bytes": {9, []event{of(9 * mib), of(1)}, []bool{true, false}},
		"the first of a batch too large":  {9, []event{{size: 5 * mib, owed: 5 * mib}, of(1)}, []bool{true, true}},
		"room kept for a batch in hand":   {9, []event{of(2 * mib), {size: 3 * mib, owed: 4 * mib}}, []bool{true, false}},
		"a batch's rest though full": {9, []event{of(2 * mib), {size: 3 * mib, owed: 4 * mib},
			{size: 4 * mib, returns: true}}, []bool{true, false, true}},
		"not a batch's rest past the bytes": {9, []event{of(5 * mib), {size: 4 * mib, returns: true}}, []bool{true, false}},
		"nor past the count":                {1, []event{of(1), {size: 1, returns: true}}, []bool{true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := queue.NewFilling(tc.maxBatch)
			var got []bool
			for _, ev := range tc.offered {
				if ev.returns {
					got = append(got, f.Returns(ev.size))
					continue
				}
				got = append(got, f.Takes(ev.size, ev.owed))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the drain took %v, want %v", got, tc.want)
			}
		})
	}
}

// LANE MAIL JOINS WHAT A DRAIN STILL HOLDS ONLY WHERE IT FITS. For a conversation the
// drain holds nothing of it runs next all the same; for one it does it waits until that
// turn has run, and what came after it waits too.
//
// Mutations, each red: join whatever the size; let the later one join ahead of the one
// that waits; read the lane while one waits; forget one that waits in Rest or Replace;
// let it in only as more mail joins.
func TestLaneMailWaitsForTheRoomToJoin(t *testing.T) {
	t.Parallel()
	conversations := map[int]string{0: "x", 1: "one", 2: "one", 3: "one", 4: "one", 5: "two"}
	of := func(n, size int) *letter {
		l := newLetter(n)
		l.bytes = size
		if n >= 3 {
			queue.Prioritize(l.ev)
		}
		return l
	}
	for name, tc := range map[string]struct {
		lane    []*letter
		waits   bool // some of the lane's mail after the first join
		turns   [][]int
		laneFor int // the events a lane read may take after it
	}{
		"it fits":                        {[]*letter{of(3, mib)}, false, [][]int{{1, 2, 3}}, 9},
		"it does not":                    {[]*letter{of(3, 4*mib)}, true, [][]int{{1, 2}, {3}}, 0},
		"nor what came behind it":        {[]*letter{of(3, 4*mib), of(4, 1)}, true, [][]int{{1, 2}, {3, 4}}, 0},
		"another conversation's is next": {[]*letter{of(5, 4*mib)}, false, [][]int{{5}, {1, 2}}, 9},
		"and what came behind it waits":  {[]*letter{of(5, 4*mib), of(4, 1)}, true, [][]int{{5}, {1, 2, 4}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := queue.NewDispatch([]*letter{of(0, 1), of(1, 3*mib), of(2, 3*mib)},
				func(ev *events.Event) string {
					for n, conv := range conversations {
						if newLetter(n).ev.Timestamp.Equal(ev.Timestamp) {
							return conv
						}
					}
					return ""
				},
				func(l *letter) *events.Event { return l.ev },
				func(l *letter) queue.Attempt { return queue.Attempt{Nth: l.nth, Budget: 25} },
				(*letter).size, &queue.TriedAlone{})
			part, _ := left.Next()
			if !slices.Equal(numbers(part.Items), []int{0}) {
				t.Fatalf("the drain's first turn holds %v, want 0", numbers(part.Items))
			}
			left.Ran(part, queue.OutcomeAck)
			left.Join(tc.lane)
			if got, want := len(left.Rest()), 2+len(tc.lane); got != want {
				t.Errorf("%d are left to dispatch, want %d", got, want)
			}
			if events, _ := left.LaneRoom(9).Room(); events != tc.laneFor {
				t.Errorf("the next lane read may take %d, want %d", events, tc.laneFor)
			}
			last := tc.lane[len(tc.lane)-1]
			if !left.Replace(func(l *letter) bool { return l == last }, func(l *letter) *letter { return l }) {
				t.Errorf("the lane's %d is not found to be replaced", last.n)
			}
			var turns [][]int
			for part, ok := left.Next(); ok; part, ok = left.Next() {
				turns = append(turns, numbers(part.Items))
				left.Ran(part, queue.OutcomeAck)
			}
			if !slices.EqualFunc(turns, tc.turns, slices.Equal[[]int]) {
				t.Errorf("the turns hold %v, want %v", turns, tc.turns)
			}
		})
	}
}

// NOTHING OVERTAKES WITHIN A CONVERSATION: what is kept of one the drain holds mail of
// goes in with it, oldest first, up to a turn's count and bytes, and what came after that
// leaves the drain for the consumer to keep. Another conversation's kept mail is neither
// taken nor waited for, and a person whose message has to leave still goes before the
// rest, by the age of what they wait on among the other people's.
//
// Mutations, each red: take kept mail of any conversation; take it in the order it is
// kept; take more than a turn; run what came after mail that had no room; leave the
// person's turn its place among the others, or put it behind every other person's, or
// ahead of them all.
func TestKeptMailGoesWithItsConversation(t *testing.T) {
	t.Parallel()
	conversations := map[int]string{1: "one", 2: "one", 3: "one", 4: "one", 5: "two", 6: "one", 0: "two", 7: "four",
		8: "three", 9: "three", 10: "three", 11: "three"}
	people := []int{6, 7, 11} // a person's
	of := func(n int) *letter {
		l := newLetter(n)
		if slices.Contains(people, n) {
			queue.Prioritize(l.ev)
		}
		return l
	}
	all := func(ns []int) []*letter {
		ls := make([]*letter, len(ns))
		for i, n := range ns {
			ls[i] = of(n)
		}
		return ls
	}
	for name, tc := range map[string]struct {
		holds, kept  []int
		large        int // the one that fills a turn alone
		joins, later []int
		turns        [][]int
	}{
		"it goes in, oldest first":      {holds: []int{5, 3}, kept: []int{2, 1}, joins: []int{1, 2}, turns: [][]int{{1, 2, 3}, {5}}},
		"another's stays":               {holds: []int{5}, kept: []int{1, 2}, turns: [][]int{{5}}},
		"what came after waits":         {holds: []int{5, 3, 4}, kept: []int{1, 2}, joins: []int{1, 2}, later: []int{4}, turns: [][]int{{1, 2, 3}, {5}}},
		"for want of bytes too":         {holds: []int{5, 3}, kept: []int{1, 2}, large: 1, joins: []int{1}, later: []int{3}, turns: [][]int{{1}, {5}}},
		"newer kept mail stays kept":    {holds: []int{1, 2, 3}, kept: []int{4}, turns: [][]int{{1, 2, 3}}},
		"a person's turn takes it":      {holds: []int{0, 6}, kept: []int{1}, joins: []int{1}, turns: [][]int{{1, 6}, {0}}},
		"and goes first with none left": {holds: []int{0, 6}, kept: []int{1, 2, 3}, joins: []int{1, 2, 3}, later: []int{6}, turns: [][]int{{1, 2, 3}, {0}}},
		"ahead of a later person's":     {holds: []int{7, 6}, kept: []int{1, 2, 3}, joins: []int{1, 2, 3}, later: []int{6}, turns: [][]int{{1, 2, 3}, {7}}},
		"behind an earlier person's":    {holds: []int{11, 7}, kept: []int{8, 9, 10}, joins: []int{8, 9, 10}, later: []int{11}, turns: [][]int{{7}, {8, 9, 10}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := queue.NewDispatch(all(tc.holds), func(ev *events.Event) string {
				return conversations[ev.Timestamp.Second()]
			}, func(l *letter) *events.Event { return l.ev },
				func(l *letter) queue.Attempt { return queue.Attempt{Nth: l.nth, Budget: 25} },
				func(l *letter) int {
					if l.n == tc.large {
						return queue.MaxDrainBytes
					}
					return 1
				}, &queue.TriedAlone{})
			joins, later := left.Gather(all(tc.kept), 3)
			if !slices.Equal(numbers(joins), tc.joins) || !slices.Equal(numbers(later), tc.later) {
				t.Errorf("%v go in and %v wait, want %v and %v", numbers(joins), numbers(later), tc.joins, tc.later)
			}
			left.Take(joins)
			var turns [][]int
			for part, ok := left.Next(); ok; part, ok = left.Next() {
				turns = append(turns, numbers(part.Items))
				left.Ran(part, queue.OutcomeAck)
			}
			if !slices.EqualFunc(turns, tc.turns, slices.Equal[[]int]) {
				t.Errorf("the turns hold %v, want %v", turns, tc.turns)
			}
		})
	}
}
