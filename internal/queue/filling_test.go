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
			if later := left.Join(tc.lane, nil); len(later) != 0 {
				t.Errorf("with nothing kept, %v were told to wait for a later drain", numbers(later))
			}
			if got, want := len(left.Rest()), 2+len(tc.lane); got != want {
				t.Errorf("%d are left to dispatch, want %d", got, want)
			}
			if events, _ := left.LaneRoom(9).Room(); events != tc.laneFor {
				t.Errorf("the next lane read may take %d, want %d", events, tc.laneFor)
			}
			last := tc.lane[len(tc.lane)-1]
			if !left.Replace(func(l *letter) bool { return l == last }, last) {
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

// LANE MAIL FOLLOWS WHAT IS KEPT OF ITS OWN CONVERSATION, and joins ahead of what is kept
// of any other. Kept lane mail holds none up: it came after what is joining.
//
// Mutations, each red: join it all; have it follow whatever is kept; count kept lane mail.
func TestLaneMailFollowsItsConversationsKeptMail(t *testing.T) {
	t.Parallel()
	lane := func(n int) *letter {
		l := newLetter(n)
		queue.Prioritize(l.ev)
		return l
	}
	conv := func(ev *events.Event) string {
		for n, of := range map[int]string{1: "one", 2: "one", 3: "one", 4: "two", 5: "one"} {
			if newLetter(n).ev.Timestamp.Equal(ev.Timestamp) {
				return of
			}
		}
		return ""
	}
	for name, tc := range map[string]struct {
		kept, later []int
		laneKept    bool
		turns       [][]int
	}{
		"some of its own is kept": {kept: []int{2}, later: []int{3}, turns: [][]int{{4}, {1}}},
		"its own lane mail is":    {kept: []int{5}, laneKept: true, turns: [][]int{{1, 3}, {4}}},
		"nothing is":              {turns: [][]int{{1, 3}, {4}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			left := queue.NewDispatch([]*letter{newLetter(1)}, conv, func(l *letter) *events.Event { return l.ev },
				func(l *letter) queue.Attempt { return queue.Attempt{Nth: l.nth, Budget: 25} },
				(*letter).size, &queue.TriedAlone{})
			var kept []*letter
			for _, n := range tc.kept {
				if l := newLetter(n); tc.laneKept {
					kept = append(kept, lane(n))
				} else {
					kept = append(kept, l)
				}
			}
			if later := numbers(left.Join([]*letter{lane(3), lane(4)}, kept)); !slices.Equal(later, tc.later) {
				t.Errorf("%v wait behind what is kept, want %v", later, tc.later)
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
