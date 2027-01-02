package shortcopy

import (
	"cmp"
	"slices"
	"strings"
	"testing"
	"time"
)

// two is member's copy of a mailbox that only a and b hold, at work and with msgs letters.
func two(member string, msgs uint64) streamCopy {
	return atWork(with(mail(member, msgs), func(c *streamCopy) { c.members, c.copies = ids("a", "b"), 2 }))
}

// nearLook has r look closer at this member's own copy beside b's from at on with asks askings, at which short ones show three letters
// missing by the log, level ones nothing, and the rest can't tell. A meeting is one at which the two are found alike.
func nearLook(r *record, asks, short, level int, meeting bool, at time.Time) {
	mine := two("a", 990)
	for i := range asks {
		other := two("b", 990)
		switch {
		case meeting && i == 20:
			mine, other = with(mine, func(c *streamCopy) { c.place = place{1, 2000} }), with(other, func(c *streamCopy) { c.place = place{1, 2000} })
		case i < short:
			other = two("b", 993)
			r.loses(versus{pair{"S", r.self}, other.member}, span{least: 3, most: 3, at: uint64(at.UnixMilli()) + uint64(i), ends: 1, tells: true}, at)
		case i >= short+level:
			other = with(two("b", 991), func(c *streamCopy) { c.last = 1003 }) // Three came since, and one of those is dropped, or lost here.
		}
		if r.itself("S", mine, mine, other, at.Add(closeFor*time.Duration(i)/time.Duration(asks-1))); len(r.closer) == 0 {
			return
		}
	}
}

// WHAT CLOSER LOOKS A MINUTE APART FIND THIS MEMBER'S OWN COPY TO LACK, IT LACKS, though every single look between them shows nothing
// missing, as under heavy mail some do. Each has to show it by the log, if only by one asking. One of them is not enough, nor is it with single ones
// that find it short, which under mail a whole one is now and then. What it found ends by one that finds the two alike.
//
// Mutations: have a single look end it; have one closer look be enough, or make a minute of it and single ones; go by the counts; take
// what an earlier look showed for the second; go on past one that finds the two alike, or that they meet; have one that can't tell end it; or have
// what one found wait for ever.
func TestAMemberFindsItsOwnCopyShortByCloserLooks(t *testing.T) {
	t.Parallel()
	type looks struct {
		at           time.Duration
		short, level int
		meeting      bool
		asks         int // 41 where it isn't said.
	}
	at := func(seconds ...int) map[time.Duration]bool {
		short := map[time.Duration]bool{}
		for _, s := range seconds {
			short[time.Duration(s)*time.Second] = true
		}
		return short
	}
	b := pair{"S", idOf("b")}
	for name, tc := range map[string]struct {
		closer []looks
		single map[time.Duration]bool // Which of the single looks find it short.
		want   bool
	}{
		"two of them":                           {closer: []looks{{short: 41}, {at: 70 * time.Second, short: 41}}, want: true},
		"two, by two askings and one":           {closer: []looks{{short: 2}, {at: 70 * time.Second, short: 1}}, want: true},
		"two, by one asking each":               {closer: []looks{{short: 1}, {at: 70 * time.Second, short: 1}}},
		"two of five askings each":              {closer: []looks{{asks: 5, short: 5}, {at: 70 * time.Second, asks: 5, short: 5}}, want: true},
		"the second shows nothing":              {closer: []looks{{short: 41}, {at: 70 * time.Second}}},
		"one of them":                           {closer: []looks{{short: 41}}},
		"one, and a single one a minute later":  {closer: []looks{{short: 41}}, single: at(15, 65)},
		"one, and every third single one":       {closer: []looks{{short: 41}}, single: at(15, 30, 45, 60, 75)},
		"one, and every other single one":       {closer: []looks{{short: 41}}, single: at(15, 25, 35, 45, 55, 65, 75, 85, 95)},
		"one between them finds the two alike":  {closer: []looks{{short: 41}, {at: 70 * time.Second, level: 30}, {at: 140 * time.Second, short: 41}}},
		"the two meet between them":             {closer: []looks{{short: 41}, {at: 70 * time.Second, short: 20, meeting: true}, {at: 140 * time.Second, short: 41}}},
		"one between them can't tell":           {closer: []looks{{short: 41}, {at: 70 * time.Second}, {at: 140 * time.Second, short: 41}}, want: true},
		"they meet once after two of them":      {closer: []looks{{short: 41}, {at: 70 * time.Second, short: 41}, {at: 140 * time.Second, short: 20, meeting: true}}, want: true},
		"the second comes four minutes after":   {closer: []looks{{short: 41}, {at: 4 * time.Minute, short: 41}}},
		"and single ones just before that":      {closer: []looks{{short: 41}, {at: 4 * time.Minute, short: 41}}, single: at(195, 200, 205, 210, 215, 220, 225, 230, 235)},
		"none of them, and single ones at last": {closer: []looks{{}}, single: at(15, 65)},
	} {
		r, began := besideDoubt("a"), time.Now()
		mine := copies(two("a", 990), false)
		r.own, r.before, r.groups["S"] = mine, mine, ids("a", "b")
		r.hears(b.member, "b1", copies(two("b", 990), false), began)
		counted := func(member string, msgs uint64) map[string]streamCopy { // As a single look needs it: where the log stood at each count.
			return copies(with(two(member, msgs), func(c *streamCopy) { c.least, c.most = 2000, 2000 }), false)
		}
		own := counted("a", 990)
		r.before = own
		for i, l := range tc.closer {
			at := began.Add(l.at)
			nearLook(r, cmp.Or(l.asks, 41), l.short, l.level, l.meeting, at)
			end := at.Add(closeFor + 18*relookEvery)
			if i+1 < len(tc.closer) {
				end = began.Add(tc.closer[i+1].at)
			}
			for single := at.Add(closeFor + relookEvery); single.Before(end); single = single.Add(relookEvery) { //fixedwait:stated the instants of the looks this test takes
				theirs := counted("b", 990)
				if tc.single[single.Sub(began)] { //fixedwait:stated the instants of the looks this test takes
					theirs = counted("b", 993)
				}
				r.rest[versus{pair{"S", r.self}, b.member}] = end // The closer looks are this test's.
				r.look(own, theirs, single)
			}
		}
		since, got := r.differs[b].told()
		if _, short := r.fullest("S"); got != tc.want || short != tc.want {
			t.Errorf("%s: a person is told that it is short: %t, and it counts as that: %t; want %t", name, got, short, tc.want)
		}
		if got && !slices.Contains(r.fuller(), b.member) {
			t.Errorf("%s: whoever stops b isn't told that it holds more", name)
		}
		if got && !since.Equal(began) {
			t.Errorf("%s: it is short since %v after the first look began", name, since.Sub(began)) //fixedwait:stated the instant a person is told
		}
	}
}

// A SERVER THAT RUNS ON LOSES LETTERS TOO, and its member finds its own copy short while mail comes, though ONE REGULAR LOOK SHOWS THAT AND
// EVERY LATER ONE HIDES IT: no start has the copy looked at, so what two askings show by the log does. By the regular looks alone it was never
// found, and its member went on calling it whole. A whole one isn't found short in ten minutes of it.
//
// Mutations: have it in no doubt for that; or take no closer look at it.
func TestAMemberFindsWhatItLostWhileItRan(t *testing.T) {
	t.Parallel()
	for _, lost := range []uint64{0, 1, 3} {
		const mailbox, way = steadyMail(60), 2 * time.Millisecond
		r, c, began := recordOf("a"), pair{"S", idOf("c")}, time.Now()
		w := &Watch{record: r, closer: make(chan struct{}, 1)}
		at := func(member string, after time.Duration, lost uint64) map[string]streamCopy {
			return copies(mailbox.at(member, after, lost), false)
		}
		plain := func(c map[string]streamCopy) map[string]streamCopy { // The regular looks ask for no places.
			return copies(with(c["S"], func(c *streamCopy) { c.place, c.least, c.most = place{}, 0, 0 }), false)
		}
		found, after := false, time.Duration(0)
		for ; !found && after < 10*time.Minute; after += closeEvery {
			now := began.Add(after)
			switch {
			case after%lookEvery == 0:
				hidden := lost
				if after > 0 {
					hidden = 0
				}
				r.before, r.own = at("a", after, hidden), plain(at("a", after, hidden))
				theirs := plain(at("c", after, 0))
				r.hears(c.member, "C1", theirs, now)
				r.look(r.own, theirs, now)
			case r.looksAt(c.member, now) || after%relookEvery == 0 && r.proving(c.member, now): // As the member asks, and not else.
				r.closerAsked[c.member] = question{at: now, own: at("a", after, lost)}
				w.answeredCloser(c.member, at("a", after+2*way, lost), at("c", after+way, 0), now)
			}
			found = r.differs[c].stands()
		}
		if found != (lost > 0) || found && after > 5*time.Minute {
			t.Errorf("%d letters lost: found %t after %v, want it within five minutes, and none where none is lost", lost, found, after)
		}
	}
}

// ONE ASKING HAS NO COPY LOOKED AT: each stop asks, and what a single one shows decides nothing. Two that show a loss do, until none does.
//
// Mutation: go by one.
func TestOneAskingHasNoCopyLookedAt(t *testing.T) {
	t.Parallel()
	r, own, now := recordOf("a"), versus{pair{"S", idOf("a")}, idOf("c")}, time.Now()
	r.look(copies(mail("a", 499), false), copies(mail("c", 500), false), now)
	for i, by := range []span{{least: 1, most: 1, at: 10, tells: true}, {least: 1, most: 1, at: 11, tells: true}, {at: 12, tells: true}} {
		r.loses(own, by, now)
		if looks := r.seemsShort(own); looks != (i == 1) {
			t.Errorf("after asking %d, which shows %d missing, its copy is looked at closer: %t", i+1, by.least, looks)
		}
	}
}

// ONE THAT WAS FOUND SHORT IS LOST TO NOBODY FOR THAT: its member gives it away only while the log shows that it lacks letters beside the
// leader's, and not more of them beside another's, and while that one leads in the same term and is in no doubt. What single askings count
// doesn't matter.
//
// Mutations: go by what was found alone, or by the log alone; by one asking of the log, or by one of long ago; take another term's, or another
// leader's; fill it from one that came back from a crash; leave out what it lacks beside another's; or go by the counts that the
// other one stays whole.
func TestACopyWronglyFoundShortIsKeptBesideAShortLeader(t *testing.T) {
	t.Parallel()
	now := time.Now()
	const nobody, compare = "no member that holds more leads the stream", "the copies are compared for a minute first"
	for name, tc := range map[string]struct {
		leads, other []uint64 // How many it lacks beside each, by the askings of the log.
		ago          time.Duration
		short        bool // Whether the other one's was found short.
		unshown      bool // No asking showed that it lacks nothing of the leader's.
		now          func(r *record, mine *streamCopy)
		want         string
	}{
		"the log shows nothing":                 {want: nobody},
		"one asking showed a loss":              {leads: []uint64{3}, want: nobody},
		"none is missing since":                 {leads: []uint64{3, 3, 0}, want: nobody},
		"that was long ago":                     {leads: []uint64{3, 3}, ago: nearFor + time.Second, want: nobody},
		"two askings showed a loss":             {leads: []uint64{3, 3}},
		"as much is missing beside the other's": {leads: []uint64{3, 3}, other: []uint64{3, 3}},
		"more is missing beside the other's":    {leads: []uint64{3, 3}, other: []uint64{5, 5}, want: "member c holds messages the leader doesn't"},
		"the other's is short too":              {leads: []uint64{3, 3}, short: true, want: `members "a" and "c" have short copies: restart member a`},
		"nobody knows whether the other's is":   {leads: []uint64{3, 3}, unshown: true, want: compare},
		"no look found it for a minute yet": {leads: []uint64{3, 3}, now: func(r *record, _ *streamCopy) {
			r.differs[pair{"S", idOf("b")}] = difference{since: now, last: now, missing: 3}
		}, want: nobody},
		"another leads since": {leads: []uint64{3, 3}, now: func(_ *record, mine *streamCopy) { mine.ledBy = idOf("c") }, want: nobody},
		"it led again since":  {leads: []uint64{3, 3}, now: func(_ *record, mine *streamCopy) { mine.term = 2 }, want: nobody},
		"the leader came back from a crash": {leads: []uint64{3, 3}, now: func(r *record, _ *streamCopy) {
			r.runs[idOf("b")] = run{crashed: true}
		}, want: compare},
		"it is, and the log shows nothing": {short: true, want: compare},
	} {
		// By the counts of this asking the leader's holds less than this member's, and the other one's more.
		r, own := threeCopies(mail("a", 990), leader(mail("b", 980)), mail("c", 1000), now)
		r.differs[pair{"S", idOf("b")}] = difference{since: now, near: spell{since: now.Add(-70 * time.Second), last: now}, missing: 3}
		for other, askings := range map[string][]uint64{"b": tc.leads, "c": tc.other} {
			for n, lost := range askings {
				r.loses(versus{pair{"S", r.self}, idOf(other)}, span{least: lost, most: lost, at: 2000 + uint64(n), ends: 1, tells: true}, now.Add(-tc.ago))
			}
		}
		if tc.short {
			r.full["S"][idOf("c")] = copyLacking
		}
		mine := with(own["S"], func(c *streamCopy) { c.term, c.ledBy = 1, idOf("b") })
		if !tc.unshown {
			showsWhole(r, "c", "b", mine, now)
		}
		if tc.now != nil {
			tc.now(r, &mine)
		}
		own["S"] = mine
		m := menderOf(r, t.TempDir())
		m.ends = before(1000)
		r.requests["S"] = request{member: r.self, since: now.Add(-asksAfter), at: now} // For as long as a person is asked after.
		if _, why := m.spareNow("S", own, now); !strings.HasPrefix(why, tc.want) || tc.want == "" && why != "" {
			t.Errorf("%s: it isn't given away for %q; want %q", name, why, tc.want)
		}
	}
}
