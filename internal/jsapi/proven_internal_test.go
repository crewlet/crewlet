package jsapi

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// THE END OF A STREAM IS GONE BY FOR HALF A SECOND FROM WHEN IT WAS ASKED, since an answer that a replaced
// leader's copy gives by it is as old as that. A write of the process's own is as good, from when it was
// SENT. What was asked for before a caller was told otherwise is not gone by, however late it comes, nor
// does an older question take a newer one's place.
//
// Mutations: count from when the word came, or from when the write was stored; go by whatever comes after
// [Proof.End]; let an older one take a newer one's place.
func TestTheEndOfAStreamIsGoneByForAMoment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p Proof
		good := func(what string, want bool, end uint64) {
			t.Helper()
			if to, got := p.kept(); got != want || got && to.upTo != end {
				t.Errorf("%s: gone by %v up to %d, want %v up to %d", what, got, to.upTo, want, end)
			}
		}
		heard := func(last uint64, asked time.Time) {
			t.Helper()
			if err := p.keep(Index{Last: last}, asked, known{}); err != nil {
				t.Fatalf("the leader's word was not taken: %v", err)
			}
		}
		const trip = 100 * time.Millisecond
		for what, tell := range map[string]func(last uint64, asked time.Time){
			"the leader's word": heard,
			"an own write":      func(last uint64, sent time.Time) { p.Wrote(last, sent) },
		} {
			p = Proof{}
			good(what+": none yet", false, 0)
			asked := time.Now()
			time.Sleep(trip)
			tell(7, asked)
			good(what+", as it came", true, 7)
			time.Sleep(provenFor - trip - time.Millisecond)
			good(what+", at the end of it", true, 7)
			time.Sleep(time.Millisecond)
			good(what+", once it is over", false, 0)

			before := time.Now()
			time.Sleep(time.Millisecond)
			p.End()
			tell(8, before)
			good(what+", asked for before a caller was told otherwise", false, 0)
			older := time.Now()
			time.Sleep(provenFor / 2)
			tell(9, time.Now())
			tell(9, older)
			time.Sleep(provenFor / 2)
			good(what+", with an older one come after it", true, 9)
			p.End()
			good(what+", and a caller was told otherwise", false, 0)
		}
	})
}

// WHAT IS KNOWN OF A STREAM'S END IS HELD AGAINST A LEADER THAT STATES LESS, however long ago it was
// heard: the machine of one that was replaced may have been paused. Only one that states less again,
// longer after than such a leader can, is taken, so that a stream that lost its last messages, or was made
// anew by a clock that is behind, is read again. Questions that cross are not held against each other, nor
// what is known of one stream against another of its name.
//
// Mutations: let what is known go after a while; never take less, or never an older stream; count from the
// first word of less though more was stated or written since, or from one of another leader or stream; have
// a write below the end count for the end; leave out a write of meanwhile, or of just before the question,
// or hold that against a word for good or a stream made after it; hold a word to what was known as it came;
// let what is known of a stream before stand; take an older stream's word.
func TestALeaderThatStatesLessThanIsKnownIsNotTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first := time.Now()
		var p Proof
		says := func(what string, index Index, taken bool) {
			t.Helper()
			before, asked := p.known(), time.Now()
			if err := p.keep(index, asked, before); errors.Is(err, errBehind) == taken || (err == nil) != taken {
				t.Errorf("%s: a word of %d = %v, want it taken %v", what, index.Last, err, taken)
			}
		}
		upTo := func(what string, want uint64) {
			t.Helper()
			if to, good := p.kept(); !good || to.upTo != want {
				t.Errorf("%s: gone by %v up to %d, want %d", what, good, to.upTo, want)
			}
		}
		says("with nothing known", Index{Last: 5, Made: first}, true)
		p.Wrote(9, time.Now())
		p.Wrote(8, time.Now()) // told of last, though stored before
		says("before an own write", Index{Last: 8, Made: first}, false)
		says("at it", Index{Last: 9, Made: first}, true)
		p.End()
		says("before it, once a caller was told otherwise", Index{Last: 8, Made: first}, false)

		before, asked := p.known(), time.Now()
		p.Wrote(12, time.Now())
		if err := p.keep(Index{Last: 9, Made: first}, asked, before); err != nil {
			t.Errorf("a word asked for before a write that was stored meanwhile = %v, want it taken", err)
		}
		upTo("with the write's own", 12)
		if len(p.own) != 1 {
			t.Errorf("%d writes are kept, want the last alone, which shows all before it", len(p.own))
		}

		time.Sleep(time.Hour)
		says("an hour after the write", Index{Last: 11, Made: first}, false)
		time.Sleep(lessFor - time.Millisecond)
		says("while an old leader may state it", Index{Last: 11, Made: first}, false)
		says("the leader's", Index{Last: 12, Made: first}, true)
		time.Sleep(time.Millisecond)
		says("less again, after more was stated", Index{Last: 11, Made: first}, false)
		time.Sleep(lessFor)
		says("less from another leader", Index{Last: 11, Made: first, By: "another"}, false)
		p.Wrote(13, time.Now())
		p.Wrote(12, time.Now()) // told of last, and of before all that follows
		time.Sleep(lessFor)
		says("less again, after a write showed more", Index{Last: 12, Made: first, By: "another"}, false)

		// OF A STREAM THAT LOST ITS LAST MESSAGES, which this process goes on writing to, and reads seldom.
		time.Sleep(time.Millisecond)
		p.Wrote(4, time.Now())
		time.Sleep(time.Hour)
		p.Wrote(5, time.Now())
		time.Sleep(time.Millisecond)
		says("less again, before an own write", Index{Last: 4, Made: first, By: "another"}, false)
		older, asked := p.known(), time.Now()
		time.Sleep(time.Millisecond)
		p.Wrote(6, asked)
		if err := p.keep(Index{Last: 5, Made: first, By: "another"}, asked, older); err != nil {
			t.Errorf("a word of less, an hour after that leader's first = %v, want it taken", err)
		}
		upTo("with the write that was stored as it came", 6)
		if err := p.keep(Index{Last: 6, Made: first, By: "another"}, asked, older); err != nil {
			t.Errorf("another question's, that crossed that one = %v, want it taken", err)
		}

		second := time.Now().Add(time.Millisecond) // after that write, so at once
		before = p.known()
		says("of a stream made anew", Index{Last: 1, Made: second}, true)
		upTo("then", 1)
		if err := p.keep(Index{Last: 1, Made: second}, time.Now(), before); err != nil {
			t.Errorf("another question's, that crossed that one = %v, want it taken", err)
		}
		says("of the one before it", Index{Last: 99, Made: first}, false)
		says("of the new one again", Index{Last: 2, Made: second}, true)

		// OF ONE THAT IT WROTE TO BEFORE IT ASKED: from a leader that was replaced before that write.
		p.Wrote(9, time.Now())
		time.Sleep(2 * time.Millisecond)
		third := time.Now()
		p.Wrote(5, time.Now())
		p.Wrote(4, time.Now()) // told of last, though stored before
		time.Sleep(time.Millisecond)
		says("of the third, before the last own write", Index{Last: 4, Made: third}, false)
		says("of it, with that", Index{Last: 5, Made: third}, true)
		upTo("then", 5)
		first, second = second, third

		// OF ONE MADE ANEW BY A CLOCK THAT IS BEHIND, whose writes may show more than was known.
		says("of one made longer before", Index{Last: 1, Made: first.Add(-time.Millisecond)}, false)
		time.Sleep(lessFor)
		says("of one made before, by the same leader", Index{Last: 1, Made: first}, false)
		p.Wrote(8, time.Now())
		time.Sleep(lessFor)
		says("once no old leader states it", Index{Last: 2, Made: first}, true)
		upTo("then", 2)
		says("of it again", Index{Last: 3, Made: first}, true)

		before, asked = p.known(), time.Now()
		time.Sleep(time.Millisecond)
		p.Wrote(2, asked)
		time.Sleep(time.Millisecond)
		if err := p.keep(Index{Last: 1, Made: second}, asked, before); err != nil {
			t.Errorf("of a stream made anew, asked for before a write that was stored meanwhile = %v, want it taken", err)
		}
		upTo("with the write", 2)
		before, asked = p.known(), time.Now()
		p.Wrote(50, asked)
		time.Sleep(time.Millisecond)
		if err := p.keep(Index{Last: 1, Made: time.Now()}, asked, before); err != nil {
			t.Errorf("of a stream made after a write that was stored meanwhile = %v, want it taken", err)
		}
		upTo("without that write", 1)
		if p.trip > 2*time.Millisecond {
			t.Errorf("an answer is expected in %v, though none took longer than two milliseconds", p.trip)
		}
	})
}

// A SLOW ANSWER SAYS LITTLE OF THE NEXT and a quick one all: a small one that waited on a link behind a
// large message would have a silent member waited for as long.
//
// Mutations: take each as it is, or however long it was; never take a longer one; or none of a write.
func TestWhatASmallAnswerTakesFollowsTheQuickOnes(t *testing.T) {
	t.Parallel()
	var p Proof
	for _, tc := range []struct{ came, want time.Duration }{
		{4 * time.Second, tripMost},
		{40 * time.Millisecond, 40 * time.Millisecond},
		{200 * time.Millisecond, 60 * time.Millisecond},
		{40 * time.Millisecond, 40 * time.Millisecond},
		{8 * time.Second, 40*time.Millisecond + (tripMost-40*time.Millisecond)/8},
		{40 * time.Millisecond, 40 * time.Millisecond},
	} {
		if p.took(tc.came); p.trip != tc.want {
			t.Errorf("after an answer that took %v the next is expected in %v, want %v", tc.came, p.trip, tc.want)
		}
	}
	for range 40 {
		p.took(time.Second)
	}
	if p.trip < tripMost*9/10 {
		t.Errorf("after forty answers of a second each the next is expected in %v", p.trip)
	}
	// A write before any question says it as well: a node that only wrote is as far from the broker.
	var wrote Proof
	wrote.Wrote(1, time.Now().Add(-tripMost))
	if wrote.trip != tripMost {
		t.Errorf("after a first write that took %v the next answer is expected in %v", tripMost, wrote.trip)
	}
}
