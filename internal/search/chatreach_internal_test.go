package search

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
)

// A word's list too long to read whole, as a year of chat makes them: tests of how much
// of it a search reads, and of what looking for how far costs.

// chatListShapes is how likely a message at a point of the year says the word, by the shape
// of its list: evenly, long ago, lately, once at one end and always at the other, in
// bursts, more and more often, less and less.
var chatListShapes = map[string]func(at float64) float64{
	"evenly":                               func(float64) float64 { return 0.3 },
	"evenly, seldom":                       func(float64) float64 { return 0.05 },
	"long ago":                             func(at float64) float64 { return within(at < 0.5, 0.4, 0) },
	"long ago, seldom since":               func(at float64) float64 { return within(at < 0.5, 0.8, 0.01) },
	"lately":                               func(at float64) float64 { return within(at > 0.8, 0.5, 0) },
	"in a burst at either end":             func(at float64) float64 { return within(at < 0.1 || at > 0.97, 0.9, 0) },
	"once lately, always long ago":         func(at float64) float64 { return within(at < 0.4, 0.5, within(at > 1, 1, 0)) },
	"once long ago, always lately":         func(at float64) float64 { return within(at > 0.9, 0.9, within(at <= 0, 1, 0)) },
	"once long ago, always this week":      func(at float64) float64 { return within(at > 0.98, 0.9, within(at <= 0, 1, 0)) },
	"once long ago, always these few days": func(at float64) float64 { return within(at > 0.99, 0.9, within(at <= 0, 1, 0)) },
	"more and more":                        func(at float64) float64 { return 0.6 * at * at },
	"less and less":                        func(at float64) float64 { return 0.6 * (1 - at) * (1 - at) * (1 - at) },
	"on and off":                           func(at float64) float64 { return within(int(at*20)%2 == 0, 0.6, 0.01) },
}

// within is one value or another.
func within(is bool, yes, no float64) float64 {
	if is {
		return yes
	}
	return no
}

// memoryList is a word's list in memory: the numbers of the messages that say it, and
// which are the speaker's.
type memoryList struct {
	docs   []int64
	theirs []bool
}

func memoryListOf(rng *rand.Rand, numbers int64, says, theirs func(at float64) float64) memoryList {
	var list memoryList
	for doc := range numbers + 1 {
		at := float64(doc) / float64(numbers)
		if doc == numbers {
			at = 1.01
		}
		if rng.Float64() < says(at) {
			list.docs = append(list.docs, doc+1)
			list.theirs = append(list.theirs, rng.Float64() < theirs(at))
		}
	}
	return list
}

// cost is what reading the postings from one number to before another costs.
func (l memoryList) cost(from, to int64, narrowed bool) int64 {
	low, _ := slices.BinarySearch(l.docs, from)
	high, _ := slices.BinarySearch(l.docs, to)
	all := int64(max(0, high-low))
	if !narrowed {
		return all
	}
	theirs := l.speakers(low, high)
	return theirs + (all-theirs)/chatPassCost
}

func (l memoryList) speakers(low, high int) (n int64) {
	for _, theirs := range l.theirs[low:max(low, high)] {
		if theirs {
			n++
		}
	}
	return n
}

// listReads is what is read of a list: the stretches that fitted, newest first, what
// looking for them cost beside, and whether the list was looked at since the last of them.
type listReads struct {
	stretches [][2]int64
	beside    int64
	looked    bool
}

// reach is the list as a search has it, and what is read of it.
func (l memoryList) reach(bound, tries, rooms int64, narrowed bool) (chatReach, *listReads) {
	reads := &listReads{}
	docs := int64(len(l.docs))
	return chatReach{bound: bound, tries: tries, docs: docs, first: l.docs[0], last: l.docs[docs-1], rooms: rooms,
		read: func(_ context.Context, from, to, most int64) (chatStretch, error) {
			reads.beside += chatSeekCost * rooms
			low, _ := slices.BinarySearch(l.docs, from)
			high, _ := slices.BinarySearch(l.docs, to)
			if cost := l.cost(from, to, narrowed); cost <= most {
				reads.stretches, reads.looked = append(reads.stretches, [2]int64{from, to}), false
				return chatStretch{postings: int64(high - low), cost: cost}, nil
			}
			seen := int64(high - low)
			if stop := most + 1; narrowed {
				seen = min(seen, chatPassCost*stop)
			} else {
				seen = min(seen, stop)
			}
			reads.beside, reads.looked = reads.beside+seen/chatPassCost, true
			return chatStretch{postings: seen, cost: seen / chatPassCost, tooMuch: true}, nil
		},
		before: func(_ context.Context, doc int64) (int64, error) {
			reads.beside, reads.looked = reads.beside+chatSeekCost*rooms, true
			at, _ := slices.BinarySearch(l.docs, doc)
			if at == 0 {
				return 0, nil
			}
			return l.docs[at-1], nil
		},
	}, reads
}

// A WORD'S LIST IS READ AS FAR BACK AS ITS BOUND ALLOWS, and all of it from there on,
// however its messages lie, for everybody's and for one speaker's. What is read never costs
// more than the bound, nor looking for how far more than it may but for one last try, and as
// many numbers as the bound are always read. Three quarters of it are spent wherever it is
// one word's whole, or looking may cost three times a long question's small share; where it
// may cost no more than that share, it may be spent first, of the shapes said, and what the
// last look found is read all the same.
//
// Mutation: leave a stretch that held too many at its width, charge nothing for looking, or
// cross the years a word was not said stretch by stretch: it ends late, or read short. Stop
// where looking has cost what it may, and what it found is read by nobody.
func TestAListIsReadAsFarBackAsItsBoundAllows(t *testing.T) {
	t.Parallel()
	const numbers = 200_000
	speakers := map[string]func(at float64) float64{
		"nobody": nil,
		"seldom": func(float64) float64 { return 0.01 },
		"lately": func(at float64) float64 { return within(at > 0.9, 0.5, 0) },
		"always": func(float64) float64 { return 1 },
	}
	rng := rand.New(rand.NewPCG(3, 17))
	for _, shape := range slices.Sorted(maps.Keys(chatListShapes)) {
		for _, speaker := range slices.Sorted(maps.Keys(speakers)) {
			theirs := speakers[speaker]
			narrowed := theirs != nil
			if !narrowed {
				theirs = func(float64) float64 { return 0 }
			}
			list := memoryListOf(rng, numbers, chatListShapes[shape], theirs)
			for _, one := range []struct {
				bound, tries, rooms int64
				// short is the shapes three quarters may not be spent of.
				short []string
			}{
				{bound: 10_000, tries: 10_000, rooms: 30},
				{bound: 10_000, tries: 10_000, rooms: 100},
				{bound: 2_000, tries: 6_000, rooms: 30},
				{bound: 2_000, tries: 2_000, rooms: 30, short: []string{"long ago, seldom since", "less and less", "on and off"}},
				// Five stretches spend them, whatever they hold.
				{bound: 570, tries: 570, rooms: 30, short: slices.Collect(maps.Keys(chatListShapes))},
				// None but the first.
				{bound: 2_000, tries: 0, rooms: 30, short: slices.Collect(maps.Keys(chatListShapes))},
			} {
				name := fmt.Sprintf("a word said %s, one speaker's (%s), at %d and %d in %d rooms", shape, speaker,
					one.bound, one.tries, one.rooms)
				of, reads := list.reach(one.bound, one.tries, one.rooms, narrowed)
				from, cost, beside, err := of.back(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if of.docs <= one.bound && (from > of.first || len(reads.stretches) != 1) {
					t.Errorf("%s: its %d messages are read from %d, in %v", name, of.docs, from, reads.stretches)
				}
				// EVERY STRETCH FOLLOWS THE LAST, but for numbers the list does not hold.
				at, spent := of.last+1, int64(0)
				for _, stretch := range reads.stretches {
					if stretch[1] > at || list.cost(stretch[1], at, false) > 0 {
						t.Errorf("%s: read from %d to %d after it was read from %d", name, stretch[0], stretch[1], at)
					}
					at, spent = stretch[0], spent+list.cost(stretch[0], stretch[1], narrowed)
				}
				if list.cost(from, at, false) > 0 || spent != cost || cost > one.bound {
					t.Errorf("%s: read back to %d at a cost of %d, and answered as to %d at %d", name, at, spent, from, cost)
				}
				if beside != reads.beside || beside > one.tries+one.bound+3*chatSeekCost*one.rooms {
					t.Errorf("%s: looking for how far cost %d, and is answered as %d", name, reads.beside, beside)
				}
				if from <= of.first {
					continue
				}
				back := of.last + 1 - from
				if back < one.bound || reads.looked {
					t.Errorf("%s: its newest %d numbers are read, and it was looked at further down: %v", name, back,
						reads.looked)
				}
				// SHORT OF THREE QUARTERS ONLY WITH LOOKING SPENT, and then its last stretch is as
				// many numbers as were left of the bound, beyond the first one's.
				if cost < one.bound*3/4 && (beside <= one.tries || !slices.Contains(one.short, shape) ||
					back < 2*one.bound-cost) {
					t.Errorf("%s: %d is read, its newest %d numbers, and %d spent on looking", name, cost, back, beside)
				}
			}
		}
	}
}

// A WORD SAID EVENLY IS READ TO NINE TENTHS OF ITS BOUND IN TWO STRETCHES, the first telling
// how often it is said, however little longer than the bound its list is.
//
// Mutation: take what was read for still to come, and three quarters of the bound are read of
// a list a fifth longer.
func TestAWordSaidEvenlyIsReadInTwoStretches(t *testing.T) {
	t.Parallel()
	list := memoryListOf(rand.New(rand.NewPCG(7, 29)), 200_000, chatListShapes["evenly"],
		func(float64) float64 { return 0 })
	docs := int64(len(list.docs))
	for _, bound := range []int64{docs * 20 / 21, docs * 5 / 6, docs * 2 / 3, docs / 2, docs / 10} {
		of, reads := list.reach(bound, bound, 30, false)
		_, cost, _, err := of.back(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(reads.stretches) != 2 || cost < bound*17/20 {
			t.Errorf("of %d messages that say a word evenly %d are read at a bound of %d, in %v", docs, cost, bound,
				reads.stretches)
		}
	}
}

// A LIST IS NEVER READ FROM BEFORE THE FLOOR, the number the words before it were read from,
// nor taken to end where its statistics say it does when it does not reach so far down: the
// ends kept for a list stay put when its messages go.
//
// Mutation: read down to the list's first whatever the floor, or stop at a first that
// is gone.
func TestAListIsReadNoFurtherThanItsFloor(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(5, 23))
	list := memoryListOf(rng, 20_000, func(float64) float64 { return 0.5 }, func(float64) float64 { return 0 })
	first, last := list.docs[0], list.docs[len(list.docs)-1]
	for _, one := range []struct {
		what                      string
		bound, first, last, floor int64
	}{
		{"with a floor in it", 3_000, first, last, 18_000},
		{"with a floor past it", 3_000, first, last, 30_000},
		{"with ends far out", 3_000, 1, 400_000, 0},
		{"to be read whole, with a floor in it", 20_000, first, last, 18_000},
		{"to be read whole, with ends far out", 20_000, 1, 400_000, 0},
	} {
		of, reads := list.reach(one.bound, one.bound, 5, false)
		of.first, of.last, of.floor = one.first, one.last, one.floor
		from, cost, _, err := of.back(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(reads.stretches) > 0 && reads.stretches[len(reads.stretches)-1][0] < one.floor {
			t.Errorf("%s the list is read in %v", one.what, reads.stretches)
		}
		if read := list.cost(max(from, one.floor), of.last+1, false); read != cost {
			t.Errorf("%s reading the list from %d costs %d and is said to cost %d", one.what, from, read, cost)
		}
		if one.floor == 0 && cost < min(one.bound*3/4, int64(len(list.docs))) {
			t.Errorf("%s %d of a bound of %d is read, from %d", one.what, cost, one.bound, from)
		}
	}
}
