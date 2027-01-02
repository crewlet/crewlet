package shortcopy

import (
	"testing"
	"time"
)

// WHILE A STOP WAITS NO LOOK AT A COPY RESTS: under heavy mail few askings can tell that two copies are alike, and with a minute between two
// looks a node waited for minutes more, though all were whole. Only as long as somebody asks, and for ten minutes at most, since it may
// wait for something else. And what was found alike a moment ago is looked at again when that proves it.
//
// Mutations: never skip the rest; go on once nobody asks; go on for as long as somebody does; or look again at once.
func TestNoLookRestsWhileAStopWaits(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("b")}, idOf("a")}
	every := func(from, to, step time.Duration) (at []time.Duration) {
		for ; from <= to; from += step {
			at = append(at, from)
		}
		return at
	}
	const tries = 7 * time.Second // The longest pause between two.
	for name, tc := range map[string]struct {
		asked []time.Duration // How long ago somebody asked whether this member may stop, the first one last.
		met   time.Duration   // How long ago the two met, 0 for never.
		want  bool
	}{
		"nobody asks":                             {want: true},
		"somebody asks":                           {asked: []time.Duration{0}},
		"somebody has for a while":                {asked: every(0, hurriesFor-tries, tries)},
		"somebody has for too long":               {asked: every(0, hurriesFor+tries, tries), want: true},
		"nobody asks any more":                    {asked: every(asksWithin, hurriesFor/2, tries), want: true},
		"somebody else asks after that":           {asked: append([]time.Duration{0}, every(asksWithin+tries, hurriesFor+tries, tries)...)},
		"the two met a moment ago":                {asked: []time.Duration{0}, met: staysFor - time.Second, want: true},
		"the two met, and may prove it by now":    {asked: []time.Duration{0}, met: staysFor},
		"the two met long ago, and nobody asks":   {met: staysFor, want: true},
		"the two met, after somebody had a while": {asked: every(0, 2*staysFor, tries), met: time.Second, want: true},
	} {
		r, now := recordOf("a"), noon
		for i := len(tc.asked) - 1; i >= 0; i-- {
			at := now.Add(-tc.asked[i])
			r.lookAtOthers(&comparison{}, nil, at, at)
		}
		r.rest[of] = now.Add(lookEvery / 2)
		if tc.met > 0 {
			r.notes(of, proof{since: now.Add(-tc.met), last: now.Add(-tc.met)})
		}
		if got := r.rests(of, now); got != tc.want {
			t.Errorf("%s: the next look rests: %t, want %t", name, got, tc.want)
		}
	}
}

// A LOOK TAKEN FOR A STOP CAN ONLY PROVE A COPY WHOLE. What is short is found by those that come anyway: six times as many looks would find
// as many more whole copies short by mistake, and each such find holds the next stop up.
//
// Mutations: let it find what the others do; let its askings count for the next one; or begin the rest anew after it.
func TestALookForAStopFindsNoCopyShort(t *testing.T) {
	t.Parallel()
	for member, lost := range map[string]verdict{
		"a": {compared: true, missing: 3, by: span{least: 3, most: 3, at: 1000, ends: 1, tells: true}},
		"b": {compared: true, missing: 3, by: span{least: 3, most: 3, at: 1000, ends: 1, tells: true}},
	} {
		for _, stops := range []bool{false, true} {
			r, against := recordOf("a"), idOf("b")
			if member == "b" {
				against = r.self
			}
			of, until := versus{pair{"S", idOf(member)}, against}, noon.Add(lookEvery/2)
			if stops {
				r.stopWaits(noon)
				r.rest[of] = until
			}
			var all verdict
			over := false
			for at := noon; !over; at = at.Add(closeEvery) {
				lost.by.at++
				all, _, over = r.looksCloser(of, lost, at)
			}
			if (all.missing > 0) == stops || all.open != stops {
				t.Errorf("for a stop: %t, a look at %s's copy says %+v", stops, member, all)
			}
			if _, kept := r.fewer[of]; stops && (kept || !r.rest[of].Equal(until)) {
				t.Errorf("after a look for a stop at %s's copy a loss is noted: %t, and the next one rests until %s, want %s", member, kept, r.rest[of], until)
			}
		}
	}
}
