package jsapi

import (
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// A LEADER'S WORD IS GONE BY FOR HALF A SECOND FROM WHEN IT WAS ASKED, since an answer taken on it
// is as old as that at most; less what an answer takes to come. One that was asked for before a
// caller was told otherwise is not kept, however late it comes, nor one older than what is held.
//
// Mutations: count from when the word came; leave out the way of the answer; keep whatever comes
// after [Proof.End]; let an older one take a newer one's place.
func TestALeadersWordIsGoneByForAMoment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p Proof
		good := func(what string, arrival time.Duration, want bool) {
			t.Helper()
			if _, got := p.until("log.a", arrival); got != want {
				t.Errorf("%s: gone by %v, want %v", what, got, want)
			}
		}
		good("none was given", 0, false)

		const trip = 100 * time.Millisecond
		asked := time.Now()
		time.Sleep(trip)
		p.keep(asked, trip)
		good("as it came", 0, true)
		if end, _ := p.until("log.a", 0); end != asked.Add(provenFor) {
			t.Errorf("an answer on it may come until %v after it was asked, want %v", end.Sub(asked), provenFor)
		}
		good("for an answer whose bytes take the rest", provenFor-2*trip, false)
		time.Sleep(provenFor - 2*trip - time.Millisecond)
		good("while an answer still comes in time", 0, true)
		time.Sleep(time.Millisecond)
		good("once none does", 0, false)

		before := time.Now()
		time.Sleep(time.Millisecond)
		p.End()
		p.keep(before, 0)
		good("asked for before the caller was told otherwise", 0, false)
		older := time.Now()
		time.Sleep(provenFor / 2)
		p.keep(time.Now(), 0)
		p.keep(older, 0)
		time.Sleep(provenFor / 2)
		good("with an older one come after it, once that one would be over", 0, true)
		p.End()
		good("the caller was told otherwise", 0, false)
	})
}

// WHAT THE PROCESS WROTE IS HELD AGAINST EVERY READ OF THAT SUBJECT for as long as a leader that was
// replaced can answer, the last write of several whichever is told last; and a stream written to all
// day keeps no more of it than was written of late. For a moment the write is a leader's word as well,
// from when it was SENT, until a caller is told otherwise: then it is held against reads alone.
//
// Mutations: let [Proof.Wrote] keep whatever comes last; hold a write for [provenFor] only; count the
// word from when the write was stored; let it stand after [Proof.End]; have [Proof.End] drop the
// floor; sweep nothing.
func TestAWriteIsHeldAgainstReadsForAsLongAsAnOldLeaderAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var p Proof
		floor := func(when, subject string, want uint64) {
			t.Helper()
			if got := p.floor(subject); got != want {
				t.Errorf("%s: a read of %s is held to %d, want %d", when, subject, got, want)
			}
		}
		word := func(when string, want bool) {
			t.Helper()
			if _, got := p.until("log.a", 0); got != want {
				t.Errorf("%s: the write stands for a leader's word %v, want %v", when, got, want)
			}
		}
		floor("with nothing written", "log.a", 0)

		const trip = 100 * time.Millisecond
		sent := time.Now()
		time.Sleep(trip)
		p.Wrote("log.a", 7, sent)
		p.Wrote("log.a", 5, sent)
		floor("after two whose answers crossed", "log.a", 7)
		floor("after two whose answers crossed", "log.b", 0)
		word("as it was stored", true)
		if end, _ := p.until("log.a", 0); end != sent.Add(provenFor) {
			t.Errorf("an answer on it may come until %v after it was sent, want %v", end.Sub(sent), provenFor)
		}
		p.End()
		word("once a caller was told otherwise", false)
		floor("once a caller was told otherwise", "log.a", 7)
		time.Sleep(ownFor - time.Millisecond)
		floor("while an old leader still answers", "log.a", 7)
		word("long after", false)
		time.Sleep(time.Millisecond)
		floor("once none does", "log.a", 0)

		for i := range 10_000 {
			p.Wrote(fmt.Sprintf("log.%d", i), uint64(i)+8, time.Now())
			time.Sleep(time.Millisecond)
		}
		if most := int(2 * ownFor / time.Millisecond); len(p.wrote) > most {
			t.Errorf("%d writes are kept of ten thousand, one a millisecond; want %d at most", len(p.wrote), most)
		}
	})
}
