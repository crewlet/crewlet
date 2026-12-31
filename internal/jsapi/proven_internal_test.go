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

// WHAT IS KNOWN OF A STREAM'S END IS HELD AGAINST A LEADER THAT STATES LESS, the process's own last write
// above all, for as long as one that was replaced states anything; and no longer, so that a stream that
// lost its last messages is read again. Questions that cross are not held against each other, and nothing
// known of one stream is held against another of its name, but the word of the one before it is not taken.
//
// Mutations: hold a write for [provenFor] only, or for good; have each write renew the end; keep whatever
// write is told last; hold a word to what was known as it came; let what is known of a stream before
// stand; take an older stream's word; have [Proof.End] drop what is known.
func TestALeaderThatStatesLessThanIsKnownIsNotTaken(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		var p Proof
		says := func(what string, index Index, taken bool) {
			t.Helper()
			before, asked := p.known(), time.Now()
			if err := p.keep(index, asked, before); errors.Is(err, errBehind) == taken || (err == nil) != taken {
				t.Errorf("%s: a word of %d = %v, want it taken %v", what, index.Last, err, taken)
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
		if to, good := p.kept(); !good || to.upTo != 12 {
			t.Errorf("then gone by %v up to %d, want the write's 12", good, to.upTo)
		}
		time.Sleep(knownFor - time.Millisecond)
		says("while an old leader still answers", Index{Last: 11, Made: first}, false)
		time.Sleep(time.Millisecond)
		says("once none does", Index{Last: 11, Made: first}, true)
		if to, good := p.kept(); !good || to.upTo != 11 {
			t.Errorf("then gone by %v up to %d, want the 11 the leader has left", good, to.upTo)
		}

		// OWN WRITES BELOW WHAT WAS LOST don't hold it, however long they go on.
		p.Wrote(100, time.Now())
		for i := range uint64(4) {
			says("while it may be an old leader's", Index{Last: 95, Made: first}, false)
			p.Wrote(92+i, time.Now())
			time.Sleep(knownFor / 4)
		}
		says("of a stream that lost its last messages and is written to", Index{Last: 95, Made: first}, true)

		second := first.Add(time.Second)
		says("of a stream made anew", Index{Last: 1, Made: second}, true)
		if to, good := p.kept(); !good || to.upTo != 1 {
			t.Errorf("then gone by %v up to %d, want the new stream's 1", good, to.upTo)
		}
		says("of the one before it", Index{Last: 99, Made: first}, false)
		says("of the new one again", Index{Last: 2, Made: second}, true)
	})
}

// A SLOW ANSWER SAYS LITTLE OF THE NEXT and a quick one all: a small one that waited on a link behind a
// large message would have a silent member waited for as long.
//
// Mutations: take each as it is; never take a longer one; or none of a write.
func TestWhatASmallAnswerTakesFollowsTheQuickOnes(t *testing.T) {
	t.Parallel()
	var p Proof
	for _, tc := range []struct{ came, want time.Duration }{
		{4 * time.Second, 4 * time.Second},
		{40 * time.Millisecond, 40 * time.Millisecond},
		{8040 * time.Millisecond, 1040 * time.Millisecond},
		{40 * time.Millisecond, 40 * time.Millisecond},
	} {
		if p.took(tc.came); p.trip != tc.want {
			t.Errorf("after an answer that took %v the next is expected in %v, want %v", tc.came, p.trip, tc.want)
		}
	}
	for range 40 {
		p.took(time.Second)
	}
	if p.trip < 900*time.Millisecond {
		t.Errorf("after forty answers of a second each the next is expected in %v", p.trip)
	}
	// A write before any question says it as well: a node that only wrote is as far from the broker.
	var wrote Proof
	wrote.Wrote(1, time.Now().Add(-4*time.Second))
	if wrote.trip < 4*time.Second {
		t.Errorf("after a first write that took 4s the next answer is expected in %v", wrote.trip)
	}
}
