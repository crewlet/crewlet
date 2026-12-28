package jsapi

import (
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
			if _, got := p.until(arrival); got != want {
				t.Errorf("%s: gone by %v, want %v", what, got, want)
			}
		}
		good("none was given", 0, false)

		const trip = 100 * time.Millisecond
		asked := time.Now()
		time.Sleep(trip)
		p.keep(asked, trip)
		good("as it came", 0, true)
		if end, _ := p.until(0); end != asked.Add(provenFor) {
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
