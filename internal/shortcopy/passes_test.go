package shortcopy

import (
	"maps"
	"testing"
	"time"
)

// A MEMBER THAT STOPS SAYS WHO GETS ITS LEADS WHERE IT KNOWS BETTER THAN THE SERVER: a copy that counts as whole, where another doesn't.
// One that it may have cut down itself, leading short, comes only before those that are short: another that nobody is sure of may alone
// hold the letters. A bucket's count says it all.
//
// Mutation: name one in doubt, not looked at, away, standing still or of another group; take one that may have been cut down for whole,
// for short, or for better than one that nobody is sure of; name one where all are alike; or pass on a bucket's.
func TestAStopPassesItsLeadsToTheCopyBestKnownToBeWhole(t *testing.T) {
	t.Parallel()
	type is struct {
		crashed, unseen, cut, short, away bool
		change                            func(*streamCopy)
	}
	further := func(c *streamCopy) { c.last += 5 }
	stands := func(c *streamCopy) { c.writes = writingStopped }
	for name, tc := range map[string]struct {
		b, c   is
		d      *is
		bucket bool
		want   string
	}{
		"c came back from a crash":                   {c: is{crashed: true}, want: "b"},
		"c goes further in the log":                  {c: is{crashed: true, change: further}, want: "b"},
		"no look reached c yet":                      {c: is{unseen: true}, want: "b"},
		"c is short":                                 {c: is{short: true}, want: "b"},
		"c stands still":                             {c: is{change: stands}, want: "b"},
		"c may have been cut down":                   {c: is{cut: true}, want: "b"},
		"c may have been, and goes further":          {c: is{cut: true, change: further}, want: "b"},
		"both are whole":                             {},
		"both came back from a crash":                {b: is{crashed: true}, c: is{crashed: true}},
		"no look reached b yet, and c crashed":       {b: is{unseen: true}, c: is{crashed: true}},
		"no look reached b yet, and c is short":      {b: is{unseen: true}, c: is{short: true}},
		"b may have been cut down, c is short":       {b: is{cut: true}, c: is{short: true, change: further}, want: "b"},
		"b may have been cut down, c stands still":   {b: is{cut: true}, c: is{change: stands}, want: "b"},
		"a cut b down, and no look reached c yet":    {b: is{cut: true}, c: is{unseen: true}},
		"a cut b down, and c came back from a crash": {b: is{cut: true}, c: is{crashed: true}},
		"a cut b down, c is short, d isn't known":    {b: is{cut: true}, c: is{short: true}, d: &is{unseen: true}},
		"both may have been cut down":                {b: is{cut: true}, c: is{cut: true}},
		"c, which crashed, is away":                  {c: is{crashed: true, away: true}},
		"b is away":                                  {b: is{away: true}, c: is{crashed: true}},
		"b stands still":                             {b: is{change: stands}, c: is{crashed: true}},
		"b is of another group":                      {b: is{change: func(c *streamCopy) { c.group = "S-2" }}, c: is{short: true}},
		"a bucket":                                   {c: is{crashed: true}, bucket: true},
	} {
		now, r := time.Now(), recordOf("a")
		others := map[string]is{"b": tc.b, "c": tc.c}
		if tc.d != nil {
			others["d"], r.names[idOf("d")] = *tc.d, "d"
		}
		of := func(member string, change func(*streamCopy)) streamCopy {
			c := mail(member, 500)
			if tc.bucket {
				c = held(member, 100, 1, 100)
			}
			if c.leads = member == "a"; tc.d != nil {
				c.members = ids("a", "b", "c", "d")
			}
			if change != nil {
				change(&c)
			}
			return c
		}
		for member, is := range others {
			id, at := idOf(member), now
			if is.away {
				at = now.Add(-2 * freshFor)
			}
			r.runs[id] = run{crashed: is.crashed, began: now}
			r.hears(id, member+"1", copies(of(member, is.change), false), at)
			switch p := (pair{"S", id}); {
			case is.short:
				r.weighed(p, copyLacking, lack{Missing: 1})
			case !is.unseen:
				r.weighed(p, copyWhole, lack{})
				if is.cut {
					r.cut[p] = cut{}
				}
			}
		}
		want := map[string]string{}
		if tc.want != "" {
			want["S"] = tc.want
		}
		if got := r.passes(copies(of("a", nil), true), now); !maps.Equal(got, want) {
			t.Errorf("%s: the leads go to %v, want %v", name, got, want)
		}
	}
}

// OF TWO WHOLE ONES THE ONE THAT GOES FURTHER IN THE LOG IS NAMED, for the other would have to be given what it lacks first.
//
// Mutation: take the first one.
func TestOfTwoWholeCopiesTheFurtherOneIsNamed(t *testing.T) {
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
			r.weighed(pair{"S", idOf(member)}, copyWhole, lack{})
		}
		if got := r.passes(five("a", 0), now); got["S"] != further {
			t.Errorf("the leads go to %q, want %s, which goes further", got["S"], further)
		}
	}
}
