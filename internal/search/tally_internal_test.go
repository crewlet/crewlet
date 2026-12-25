package search

import (
	"cmp"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"unsafe"

	"github.com/crewlet/crewlet/internal/textindex"
)

// A KEY A TALLY KEEPS IS A COPY OF ITS OWN: one kept as a piece of the list it
// came in would hold the list, thousands of postings long, for as long as the
// search runs, and a slice weighs a key a document ([matchHeldBytes]).
//
// Mutation: keep the key as it came.
func TestATallyKeepsNoPieceOfTheListItRead(t *testing.T) {
	t.Parallel()
	list := "1 40 page:one deployed 1"
	p, err := readPosting(list, textindex.QueryTerm{Term: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	found := newPageTally()
	found.add(p.DocID, 1)
	found.add(p.DocID, 2)
	got := found.best(5)
	if len(got) != 1 || got[0] != (tallied[string]{key: "page:one", score: 3}) {
		t.Fatalf("two terms of one document tally as %+v, want one document at 3", got)
	}
	held := uintptr(unsafe.Pointer(unsafe.StringData(got[0].key)))
	from := uintptr(unsafe.Pointer(unsafe.StringData(list)))
	if held >= from && held < from+uintptr(len(list)) {
		t.Fatal("the key a tally keeps is a piece of the list it was read from")
	}
}

// THE BEST OF SOME ARE THE FIRST OF THEM ALL SORTED, at any limit, whatever order they came
// in and however many are as good, and the documents stay as they were.
//
// Mutation: compare a document with one of the best that is not the last of them, leave
// the best in the order they were picked, or pick one that is not among them.
func TestTheBestAreTheFirstOfThemAllSorted(t *testing.T) {
	t.Parallel()
	found := tally[int]{tie: cmp.Compare[int]}
	rng := rand.New(rand.NewPCG(2, 13))
	for size := range 60 {
		found.scored = make([]tallied[int], size)
		for i, key := range rng.Perm(size) {
			found.scored[i] = tallied[int]{key: key, score: float64(rng.IntN(1 + size/3))}
		}
		came := slices.Clone(found.scored)
		for _, every := range []int{1, 3} {
			among := func(one tallied[int]) bool { return one.key%every == 0 }
			sorted := slices.SortedFunc(slices.Values(came), found.better)
			sorted = slices.DeleteFunc(sorted, func(one tallied[int]) bool { return !among(one) })
			for limit := range size + 3 {
				if got, want := found.bestOf(limit, among), sorted[:min(limit, len(sorted))]; !slices.Equal(got, want) {
					t.Fatalf("the best %d of each %d. of %+v are %+v, want %+v", limit, every, came, got, want)
				}
			}
		}
		if !slices.Equal(found.scored, came) {
			t.Fatalf("picking the best of %+v left %+v", came, found.scored)
		}
	}
}

// THE BEST ARE SETTLED ONCE NO DOCUMENT BUT THOSE HELD CAN REACH THEM, never before: what the
// terms left can add must be less than the last of them scores. From then on those that
// cannot reach it are let go of, and no other is taken in.
//
// Mutation: settle while a document not seen yet may be as good, let go of one that may be
// among the best, or go on taking documents in once none can be.
func TestTheBestAreSettledOnceNoOtherCanReachThem(t *testing.T) {
	t.Parallel()
	for _, one := range []struct {
		left, least float64
		settled     bool
		held        []int
	}{
		{left: 9, least: 0, held: []int{9, 7, 5, 3, 1}},
		{left: 8, least: 7, held: []int{9, 7, 5, 3, 1}},
		{left: 7, least: 7, held: []int{9, 7, 5, 3, 1}},
		{left: 6, least: 7, settled: true, held: []int{9, 7, 5, 3, 1}},
		{left: 3, least: 7, settled: true, held: []int{9, 7, 5}},
	} {
		found := tally[int]{tie: cmp.Compare[int]}
		for _, key := range []int{9, 7, 5, 3, 1} {
			found.add(key, float64(key))
		}
		if least := found.settle(2, one.left); least != one.least || found.settled != one.settled {
			t.Errorf("with %v left to add the best two are settled: %v at %v, want %v at %v", one.left, found.settled,
				least, one.settled, one.least)
		}
		found.add(2, 1)
		found.add(5, 1)
		want := map[int]float64{2: 1}
		if one.settled {
			clear(want)
		}
		for _, key := range one.held {
			want[key] = float64(key)
		}
		want[5]++
		got := map[int]float64{}
		for _, held := range found.scored {
			got[held.key] = held.score
		}
		if !maps.Equal(got, want) {
			t.Errorf("with %v left to add the documents held are %v, want %v", one.left, got, want)
		}
	}
}

// A LINE THAT IS NO POSTING IS REFUSED, never read as a document that holds the
// term no times: a search that dropped it would answer without a page it was
// told of.
//
// Mutation: read a number that does not parse as nought.
func TestALineThatIsNoPostingIsRefused(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "page:one", "two 40 page:one ", "2 forty page:one ", "2 40 page:one"} {
		if p, err := readPosting(line, textindex.QueryTerm{Term: "deploy"}); err == nil {
			t.Errorf("%q reads as the posting %+v", line, p)
		}
	}
	p, err := readPosting("3 40 page:one deployed 1 deploys 2",
		textindex.QueryTerm{Term: "deploy", Forms: []string{"deploys"}})
	if want := (textindex.Posting{DocID: "page:one", Freq: 3, Typed: 2, Length: 40}); err != nil || p != want {
		t.Errorf("a posting with forms reads as %+v (%v), want %+v", p, err, want)
	}
}
