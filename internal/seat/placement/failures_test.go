package placement

import (
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
)

// failing is a node's failures of the seats at those minutes, in turn.
func failing(minutes map[string][]int) *Failures {
	f := &Failures{}
	for minute := range 60 * 48 {
		for _, handle := range []string{"a", "b", "c", "d"} {
			for _, at := range minutes[handle] {
				if at == minute {
					f.Note(began.Add(time.Duration(minute)*time.Minute), seatID(handle))
				}
			}
		}
	}
	return f
}

func after(minutes int) time.Time { return began.Add(time.Duration(minutes) * time.Minute) }

// A FAILURE COUNTS FOR A QUARTER OF AN HOUR AND TWICE AS LONG EACH TIME IN A ROW, to a day: what
// passes by itself has passed by then, and what does not is tried ever less. It is named for a day
// more, at nothing: the next is one more in a row, and the seat is the last to be tried there. A
// start ends it all.
//
// Mutations: count each for as long; start over once it lapsed; name it no more, or for good.
func TestAFailureCountsLongerEachTimeInARow(t *testing.T) {
	t.Parallel()
	a := seatID("a")
	for _, tc := range []struct {
		name   string
		failed []int
		at     int
		row    map[uuid.UUID]int
	}{
		{"once", []int{0}, 14, map[uuid.UUID]int{a: 1}},
		{"once, lapsed", []int{0}, 15, map[uuid.UUID]int{a: 0}},
		{"once, a day on", []int{0}, 15 + 24*60 - 1, map[uuid.UUID]int{a: 0}},
		{"once, and long gone", []int{0}, 15 + 24*60, nil},
		{"twice", []int{0, 20}, 49, map[uuid.UUID]int{a: 2}},
		{"twice, lapsed", []int{0, 20}, 50, map[uuid.UUID]int{a: 0}},
		{"four times", []int{0, 20, 60, 130}, 130 + 119, map[uuid.UUID]int{a: 4}},
		{"many times", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, 11 + 24*60 - 1, map[uuid.UUID]int{a: 12}},
		{"many times, a day on", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}, 11 + 24*60, map[uuid.UUID]int{a: 0}},
	} {
		f := failing(map[string][]int{"a": tc.failed})
		if got := f.Row(after(tc.at)); !maps.Equal(got, tc.row) {
			t.Errorf("%s: the row names %v, want %v", tc.name, got, tc.row)
		}
		if got := f.Count(after(tc.at), a); got != tc.row[a] {
			t.Errorf("%s: it counts %d, want %d", tc.name, got, tc.row[a])
		}
	}

	f := failing(map[string][]int{"a": {0, 20}, "b": {20}})
	f.Started(after(21), a)
	if got := f.Row(after(22)); !maps.Equal(got, map[uuid.UUID]int{seatID("b"): 1}) {
		t.Errorf("once a started, the row names %v, want b's failure alone", got)
	}
	f.Keep(func(seat uuid.UUID) bool { return seat != seatID("b") })
	if got := f.Row(after(22)); got != nil {
		t.Errorf("once b is no seat of the node's, the row names %v, want none", got)
	}
}

// A ROW NAMES THE NEWEST, AND THOSE THAT COUNT BEFORE THOSE THAT DO NOT: a node named eight that
// lapsed while it failed a ninth would be given that one again.
//
// Mutation: go by when each was alone, and the older failure that still counts is not named.
func TestARowNamesTheNewestFailuresThatCountFirst(t *testing.T) {
	t.Parallel()
	var f Failures
	old, id := seatID("old"), func(i int) uuid.UUID { return uuid.UUID{byte(i + 1)} }
	for range 4 {
		f.Note(after(0), old) // counts for two hours
	}
	want := map[uuid.UUID]int{old: 4}
	for i := range MaxFailed + 3 {
		f.Note(after(1).Add(time.Duration(i)*time.Second), id(i))
		if i >= 4 {
			want[id(i)] = 0
		}
	}
	if got := f.Row(after(60)); !maps.Equal(got, want) {
		t.Errorf("the row names %v, want %v", got, want)
	}
}

// THE NODE IS WHAT FAILS once it started none since it failed one that another node may start: for
// as long as one failure counts, and twice as long each time in a row, where those within one such
// spell are one. A seat nobody else could start says nothing of the node.
//
// Mutations: count every failure; count one of a seat no other node may start, or none that takes
// seats now; forget no start; and let one spell be as long as the next.
func TestANodeFailsUntilItStartsASeat(t *testing.T) {
	t.Parallel()
	// c may run on n1 alone, and n2 failed b too.
	b := boardOf(2)
	b.seat("a", 1)
	b.seat("b", 1)
	b.seat("c", 1, "n1")
	b.seat("d", 1)
	b.fails("n2", seatID("b"), 1)
	plan := Compute(b.seats, *b.node("n1"), b.nodes)
	for _, tc := range []struct {
		name   string
		failed map[string][]int
		at     int
		fails  bool
	}{
		{"none", nil, 0, false},
		{"one that n2 may start", map[string][]int{"a": {0}}, 14, true},
		{"which lapsed", map[string][]int{"a": {0}}, 15, false},
		{"one that no other may run", map[string][]int{"c": {0}}, 1, false},
		{"one that n2 failed too", map[string][]int{"b": {0}}, 1, false},
		{"two within a quarter of an hour", map[string][]int{"a": {0}, "d": {14}}, 15, false},
		{"one after it", map[string][]int{"a": {0}, "d": {15}}, 15 + 29, true},
		{"which lapsed too", map[string][]int{"a": {0}, "d": {15}}, 15 + 30, false},
	} {
		f := failing(tc.failed)
		if got := f.Failing(after(tc.at), plan); got != tc.fails {
			t.Errorf("%s: the node says that it fails = %v, want %v", tc.name, got, tc.fails)
		}
	}

	f := failing(map[string][]int{"a": {0}})
	f.Started(after(1), seatID("c"))
	if f.Failing(after(2), plan) {
		t.Error("a node that started a seat since still says that it fails")
	}

	b.node("n2").Closed = true
	f = failing(map[string][]int{"a": {0}})
	if f.Failing(after(1), Compute(b.seats, *b.node("n1"), b.nodes)) {
		t.Error("a node says that it fails by a seat that no other node takes now")
	}
}
