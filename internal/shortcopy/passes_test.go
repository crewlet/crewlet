package shortcopy

import (
	"maps"
	"testing"
	"time"
)

// A MEMBER THAT STOPS SAYS WHO GETS ITS LEADS WHERE THE SERVER COULD CHOOSE A COPY IN DOUBT: of those in no doubt the one that goes
// furthest. Where none is in doubt, or all are, it asks nothing, and a bucket's count says it all.
//
// Mutation: name one in doubt, away, standing still or of another group; name one where none is in doubt; or pass on a bucket's.
func TestAStopPassesItsLeadsToACopyInNoDoubt(t *testing.T) {
	t.Parallel()
	as := func(change func(c *streamCopy)) func(*streamCopy) { return change }
	same := as(func(*streamCopy) {})
	for name, tc := range map[string]struct {
		b, c     func(*streamCopy)
		bCrashed bool
		cClean   bool
		bAway    bool
		cAway    bool
		bucket   bool
		want     string
	}{
		"c came back from a crash":          {b: same, c: same, want: "b"},
		"c goes further in the log":         {b: same, c: as(func(c *streamCopy) { c.last += 5 }), want: "b"},
		"none is in doubt":                  {b: same, c: same, cClean: true},
		"both are":                          {b: same, c: same, bCrashed: true},
		"the one in doubt is away":          {b: same, c: same, cAway: true},
		"the one in no doubt is away":       {b: same, c: same, bAway: true},
		"the one in no doubt stands still":  {b: as(func(c *streamCopy) { c.writes = writingStopped }), c: same},
		"the one in no doubt is of another": {b: as(func(c *streamCopy) { c.group = "S-2" }), c: same},
		"a bucket":                          {b: same, c: same, bucket: true},
	} {
		now, r := time.Now(), recordOf("a")
		of := func(member string, change func(*streamCopy)) streamCopy {
			c := with(mail(member, 500), func(c *streamCopy) { c.leads = member == "a" })
			if tc.bucket {
				c = with(held(member, 100, 1, 100), func(c *streamCopy) { c.leads = member == "a" })
			}
			return with(c, change)
		}
		at := func(away bool) time.Time {
			if away {
				return now.Add(-2 * freshFor)
			}
			return now
		}
		r.runs[idOf("b")], r.runs[idOf("c")] = run{crashed: tc.bCrashed, began: now}, run{crashed: !tc.cClean, began: now}
		r.hears(idOf("b"), "B1", copies(of("b", tc.b), false), at(tc.bAway))
		r.hears(idOf("c"), "C1", copies(of("c", tc.c), false), at(tc.cAway))
		want := map[string]string{}
		if tc.want != "" {
			want["S"] = tc.want
		}
		if got := r.passes(copies(of("a", same), true), now); !maps.Equal(got, want) {
			t.Errorf("%s: the leads go to %v, want %v", name, got, want)
		}
	}
}

// OF TWO IN NO DOUBT THE ONE THAT GOES FURTHER IN THE LOG IS NAMED, for the other would have to be given what it lacks first.
//
// Mutation: take the first one.
func TestOfTwoInNoDoubtTheFurtherOneIsNamed(t *testing.T) {
	t.Parallel()
	now, r := time.Now(), recordOf("a")
	five := func(member string, further uint64) map[string]streamCopy {
		return copies(with(mail(member, 500), func(c *streamCopy) {
			c.members, c.last = []peerID{idOf("a"), idOf("b"), idOf("c"), idOf("d")}, c.last+further
		}), member == "a")
	}
	r.names[idOf("d")] = "d"
	r.runs[idOf("c")] = run{crashed: true, began: now}
	for _, further := range []string{"b", "d"} {
		for _, member := range []string{"b", "c", "d"} {
			more := uint64(0)
			if member == further {
				more = 3
			}
			r.hears(idOf(member), member+"1", five(member, more), now)
		}
		if got := r.passes(five("a", 0), now); got["S"] != further {
			t.Errorf("the leads go to %q, want %s, which goes further", got["S"], further)
		}
	}
}
