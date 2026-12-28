package shortcopy

import (
	"reflect"
	"testing"
	"time"
)

// A COPY THAT ITS MEMBER NO LONGER WRITES IS ONE OF THE LAST WHOLE ONES until another is known to hold as much and is
// up: a start cuts it down to what the others hold. What was seen of theirs before says whether that is known, and
// of whose it can't be told, who has to be up for that, or up for longer.
//
// Mutation: name none where another was whole once, though it is down, or behind, or its streams are off; name one
// that is still written, or that a whole copy elsewhere makes up for; take one of which nothing is known for one that
// lacks messages; or have a wait promised for one that is up and can't be compared.
func TestAStoppedCopyIsTheLastWholeOneUntilAnotherHoldsAsMuch(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const last = 266
	// other is what was heard of another member: how full its copy was as this one was written, and how far it goes.
	type other struct {
		is           fullness
		last         uint64
		silent, up   time.Duration // since when it has said nothing, and for how long it had been up
		off, foreign bool          // its streams are switched off, or it showed no copy of this one
	}
	long := settledFor + time.Minute
	for name, tc := range map[string]struct {
		mine streamCopy
		b, c other
		// off is whether this member's own server switched its streams off.
		off  bool
		want []Last
	}{
		"every other one lacks messages": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyLacking, last: last, up: long},
			want: []Last{{Stream: "S", Lacking: []string{"b", "c"}}}},
		"one of them is down": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyLacking, last: last, up: long, silent: long},
			want: []Last{{Stream: "S", Lacking: []string{"b", "c"}}}},
		"one was whole and is down": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyWhole, last: last, up: long, silent: long},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}, Down: []string{"c"}}}},
		"one was whole, isn't as far, and has only just come back": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyWhole, last: last - 9, up: time.Minute},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}, New: []string{"c"}}}},
		"one was never compared": {b: other{is: copyLacking, last: last, up: long}, c: other{last: last, up: long},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}}}},
		"one was never compared, and has only just come back": {b: other{is: copyLacking, last: last, up: long}, c: other{last: last, up: time.Minute},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}}}},
		"one was whole, and its streams are off": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyWhole, last: last, up: long, off: true},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}}}},
		"nobody was ever compared, and both are down": {b: other{silent: long, foreign: true}, c: other{silent: long, foreign: true},
			want: []Last{{Stream: "S", Untold: []string{"b", "c"}}}},
		"one has just started, with its streams off": {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyWhole, last: last, up: time.Second, off: true},
			want: []Last{{Stream: "S", Lacking: []string{"b"}, Untold: []string{"c"}}}},
		"one is whole, up, and goes as far":            {b: other{is: copyLacking, last: last, up: long}, c: other{is: copyWhole, last: last, up: long}},
		"one is whole, and has taken on for long":      {b: other{silent: long}, c: other{is: copyWhole, last: last - 9, up: long}},
		"this one is written":                          {mine: held("a", last, 1, last), b: other{is: copyLacking, last: last}, c: other{is: copyLacking, last: last}},
		"it is the only one there is":                  {mine: stopped(with(held("a", last, 1, last), func(c *streamCopy) { c.members = ids("a") }))},
		"this one is written, but its streams are off": {mine: held("a", last, 1, last), off: true, b: other{is: copyLacking, last: last, up: long}, c: other{is: copyLacking, last: last, up: long}, want: []Last{{Stream: "S", Lacking: []string{"b", "c"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := recordOf("a")
			if tc.mine.group == "" {
				tc.mine = stopped(held("a", last, 1, last))
			}
			// Both were there once this one stood still.
			r.full["S"], r.groups["S"], r.still["S"] = map[peerID]fullness{}, ids("a", "b", "c"), now.Add(-time.Hour)
			for member, o := range map[string]other{"b": tc.b, "c": tc.c} {
				at := now.Add(-o.silent)
				said := report{at: at, since: at.Add(-o.up), came: at.Add(-o.up), off: o.off, stood: map[string]time.Time{"S": at}}
				if !o.foreign && !o.off {
					said.copies = copies(held(member, o.last, 1, o.last), false)
				}
				r.said[idOf(member)], r.full["S"][idOf(member)] = said, o.is
			}
			if got := r.lastOnes(copies(tc.mine, false), tc.off, now); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%+v, want %+v", got, tc.want)
			}
		})
	}
}
