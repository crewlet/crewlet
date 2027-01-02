package shortcopy

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

// A STOP WAITS UNTIL EVERY OTHER COPY OF A MAILBOX HAS SHOWN BY THE LOG THAT NOTHING IS MISSING, and what it showed holds for a minute, as long
// as nothing happens that may cost that copy a letter. What the counts say of it, and that it was found whole, lets nobody go.
//
// Mutations: go by one copy alone; go by the counts, or by what was found whole; take it for good; let it outlive that member's start, another
// leader, another term, a refill or a loss that was found; pass over one that is up and silent; wait for one that is gone, whose streams are
// off, or beside which this member's own copy is short; or wait for a stream that isn't a mailbox, or that this member doesn't write.
func TestAStopWaitsUntilEveryCopyHasShown(t *testing.T) {
	t.Parallel()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	everyone := ids("b", "c")
	for name, tc := range map[string]struct {
		since func(r *record, mine *streamCopy) // What happened after both showed it.
		there []peerID
		later time.Duration
		want  []pair
	}{
		"both showed it":           {},
		"nearly a minute ago":      {later: shownFor - time.Second},
		"a minute ago":             {later: shownFor, want: []pair{b, c}},
		"one alone did":            {since: func(r *record, _ *streamCopy) { delete(r.shown, versus{c, r.self}) }, want: []pair{c}},
		"c's server started again": {since: func(r *record, _ *streamCopy) { r.said[c.member] = with2(r.said[c.member], "c2") }, want: []pair{c}},
		"another one leads":        {since: func(_ *record, mine *streamCopy) { mine.ledBy = c.member }, want: []pair{b, c}},
		"in another term":          {since: func(_ *record, mine *streamCopy) { mine.term++ }, want: []pair{b, c}},
		"c left the group and came back": {since: func(r *record, mine *streamCopy) {
			r.comes("S", with(*mine, func(c *streamCopy) { c.members = ids("a", "b") }))
			r.comes("S", *mine)
		}, want: []pair{c}},
		"c was found short, and whole again": {since: func(r *record, _ *streamCopy) {
			r.weighed(c, copyLacking, lack{Missing: 1, Beside: r.self})
			r.weighed(c, copyWhole, lack{})
		}, want: []pair{c}},
		"c was found short, whole again, and one asking showed it": {since: func(r *record, mine *streamCopy) {
			r.weighed(c, copyLacking, lack{Missing: 1, Beside: r.self})
			r.weighed(c, copyWhole, lack{})
			r.showsAll(c, mail("c", 990), *mine, *mine, noon)
		}},
		"this one was short beside c, and isn't any more": {since: func(r *record, _ *streamCopy) {
			delete(r.shown, versus{c, r.self})
			r.differs[c] = difference{since: noon.Add(-2 * lookEvery), last: noon}
			delete(r.differs, c)
		}, want: []pair{c}},
		"this one was, isn't any more, and one asking showed it": {since: func(r *record, mine *streamCopy) {
			delete(r.shown, versus{c, r.self})
			r.differs[c] = difference{since: noon.Add(-2 * lookEvery), last: noon}
			delete(r.differs, c)
			r.showsAll(c, mail("c", 990), *mine, *mine, noon)
		}},
		"c is found short":            {since: func(r *record, _ *streamCopy) { r.weighed(c, copyLacking, lack{Missing: 1, Beside: r.self}) }},
		"c is up and gives no answer": {since: func(r *record, _ *streamCopy) { delete(r.shown, versus{c, r.self}); r.said[c.member] = report{} }, want: []pair{c}},
		"c is gone":                   {since: func(r *record, _ *streamCopy) { delete(r.shown, versus{c, r.self}) }, there: ids("b")},
		"c has its streams off": {since: func(r *record, _ *streamCopy) {
			delete(r.shown, versus{c, r.self})
			r.said[c.member] = report{off: true}
		}},
		"this one is short beside c": {since: func(r *record, _ *streamCopy) {
			delete(r.shown, versus{c, r.self})
			r.differs[c] = difference{since: noon.Add(-2 * lookEvery), last: noon}
		}},
		"this one may be, and may not": {since: func(r *record, _ *streamCopy) {
			delete(r.shown, versus{c, r.self})
			r.differs[c] = difference{since: noon}
		}, want: []pair{c}},
		"this member no longer writes": {since: func(r *record, mine *streamCopy) { clear(r.shown); mine.writes = writingStopped }},
		"it isn't a mailbox":           {since: func(r *record, mine *streamCopy) { clear(r.shown); mine.dropsOnAcks = false }},
		"both were only found whole":   {since: func(r *record, _ *streamCopy) { clear(r.shown) }, want: []pair{b, c}},
	} {
		r, mine := recordOf("a"), with(mail("a", 990), func(c *streamCopy) { c.term, c.ledBy = 4, idOf("b") })
		r.own = copies(mine, false)
		r.comes("S", mine)
		for _, other := range []string{"b", "c"} {
			r.hears(idOf(other), other+"1", copies(mail(other, 990), other == "b"), noon)
			r.weighed(pair{"S", idOf(other)}, copyWhole, lack{})
			r.showsAll(pair{"S", idOf(other)}, mail(other, 990), mine, mine, noon)
		}
		if tc.since != nil {
			tc.since(r, &mine)
		}
		there := tc.there
		if there == nil {
			there = everyone
		}
		now := noon.Add(tc.later)
		r.stopWaits(now)
		got, over := r.unshown(copies(mine, false), there, now)
		slices.SortFunc(got, func(a, b pair) int { return slices.Index(everyone, a.member) - slices.Index(everyone, b.member) })
		if !slices.Equal(got, tc.want) || len(over) > 0 {
			t.Errorf("%s: a stop waits for %v, want %v; given up: %v", name, got, tc.want, over)
		}
	}
}

// with2 is said by a server that started since.
func with2(said report, server string) report {
	said.server = server
	return said
}

// A COPY SHOWS THAT IT LACKS NOTHING BY ONE ASKING OF THE LOG, and by its bytes where as many letters may be others: one that was lost, and
// one that the other doesn't hold. What can't be told shows nothing, and a loss raises a doubt, which refuses the stop at once.
//
// Mutations: go by the counts alone; take bytes that can't be compared for equal, or different ones for a loss; take an asking over which
// the lead changed; or let a loss by the log pass.
func TestWhatShowsThatACopyLacksNothing(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	quiet := sized(mail("a", 990), 5000)
	before, level, after := placed(0, 0, false)
	_, short, _ := placed(0, 2, false)
	_, silent, _ := placed(0, 0, true)
	more := with(level, func(c *streamCopy) { c.msgs++ })
	// A letter came between the counts of a and c, and none was read until a's second one.
	came := with(after, func(c *streamCopy) { c.msgs, c.last = level.msgs, level.last })
	first := with(before, func(c *streamCopy) { c.msgs, c.last = level.msgs, level.last }) // Nothing came between those of a and c.
	for name, tc := range map[string]struct {
		before, theirs, after streamCopy
		shown, doubted        bool
	}{
		"as many, in quiet mail":                   {quiet, sized(mail("c", 990), 5000), quiet, true, false},
		"as many, of other bytes":                  {quiet, sized(mail("c", 990), 5001), quiet, false, false},
		"as many, as the second count bears out":   {sized(before, 5000), sized(level, 5100), sized(came, 5100), true, false},
		"and as it doesn't":                        {sized(before, 5000), sized(level, 5101), sized(came, 5100), false, false},
		"as many, as the first count bears out":    {sized(first, 5100), sized(level, 5100), sized(after, 5200), true, false},
		"as many, and the first one doesn't":       {sized(first, 5100), sized(level, 5101), sized(after, 5200), false, false},
		"as many, and no count ends where it does": {before, level, after, false, false},
		"two fewer":                     {before, short, came, false, true},
		"its server doesn't say where":  {before, silent, after, false, false},
		"one more than there should be": {before, more, came, false, false},
		"another one leads since":       {quiet, sized(mail("c", 990), 5000), with(quiet, func(c *streamCopy) { c.ledBy = idOf("c") }), false, false},
		"in another term since":         {quiet, sized(mail("c", 990), 5000), with(quiet, func(c *streamCopy) { c.term++ }), false, false},
	} {
		r := metTwice()
		r.stopWaits(noon)
		r.showsAll(c, tc.theirs, tc.before, tc.after, noon)
		if shown, _ := r.wantsShown(versus{c, r.self}, tc.after, noon); shown != tc.shown {
			t.Errorf("%s: it is shown that nothing is missing: %t, want %t", name, shown, tc.shown)
		}
		if doubted := r.told(c) == copyLacking; doubted != tc.doubted {
			t.Errorf("%s: the copy is in doubt: %t, want %t", name, doubted, tc.doubted)
		}
	}
}

// NO STOP WAITS WITHOUT AN END for a copy that shows nothing: after ten minutes of asking it counts as not compared, by its member and mailbox,
// and holds nobody up. Whoever asks for the first time waits anew, however long ago another one gave up.
//
// Mutations: never give it up, or sooner; count from the first asking of an earlier stop; or go on without a rest after that.
func TestAStopThatWaitsInVainGoesAfterTenMinutes(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	r, mine := recordOf("a"), mail("a", 990)
	r.own, r.groups["S"] = copies(mine, false), mine.members
	r.hears(c.member, "c1", copies(mail("c", 990), false), noon)
	asks := func(at time.Time) (waits, over bool) {
		staysHeard(r, c.member, at)
		r.stopWaits(at)
		w, o := r.unshown(copies(mine, false), ids("c"), at)
		return slices.Contains(w, c), slices.Contains(o, c)
	}
	for at := time.Duration(0); at <= hurriesFor+time.Minute; at += 5 * time.Second {
		now := noon.Add(at)
		waits, over := asks(now)
		if late := at >= hurriesFor; waits == late || over != late {
			t.Fatalf("after %s the stop waits: %t, and has given up: %t", at, waits, over)
		}
		if !slices.Contains(r.asksAbout(c.member, now), "S") {
			t.Fatalf("after %s the copy isn't asked about", at)
		}
		if looks, regular := r.looksAt(c.member, now), r.proving(c.member, now); looks == regular || regular != (at >= hurriesFor) {
			t.Fatalf("after %s it is asked about without a rest: %t, and with the regular looks: %t", at, looks, regular)
		}
	}
	gone := noon.Add(hurriesFor + time.Minute + asksWithin)
	staysHeard(r, c.member, gone)
	if r.looksAt(c.member, gone) || r.proving(c.member, gone) {
		t.Error("the copy is asked about though no stop waits any more")
	}
	if waits, over := asks(gone); !waits || over {
		t.Errorf("a later stop waits: %t, and has given up at once: %t", waits, over)
	}
}

// WHOEVER ASKS FOR A STOP IS TOLD OF A COPY THAT SHOWS NOTHING by its member and mailbox: first as one to wait for, and after ten minutes as
// not compared. It never counts as whole meanwhile, for a member that wants to leave the cluster either.
//
// Mutations: say neither; or count it as whole.
func TestACopyThatShowsNothingIsNamedToWhoeverStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mine := mail("a", 990)
		says := map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(with(mail("c", 990), func(c *streamCopy) {
			c.place, c.least, c.most, c.ends = place{}, 0, 0, 0
		}), false)}}
		w := answering(t, func(time.Duration) streamCopy { return mine }, func(time.Duration) map[string]report { return says })
		for asked, began := 0, time.Now(); asked < 2; time.Sleep(5 * time.Second) {
			w.mu.Lock()
			w.record.stopWaits(time.Now())
			for member, said := range says { // What a closer look asks for.
				w.record.showsAll(pair{"S", idOf(member)}, said.copies["S"], mine, mine, time.Now())
			}
			w.mu.Unlock()
			got, err := w.OthersLack(t.Context())
			if err != nil || len(got.Lacking) > 0 {
				t.Fatalf("%+v, %v; want nobody found short", got, err)
			}
			waits, uncompared := got.Unshown["S"], got.Uncompared["S"]
			switch late := time.Since(began) > hurriesFor; {
			case !late && asked == 0 && slices.Equal(waits, []string{"c"}) && len(uncompared) == 0:
				asked = 1
			case late && len(waits) == 0 && slices.Equal(uncompared, []string{"c"}):
				asked = 2
			case late:
				t.Fatalf("after %s a stop waits for %q, and %q weren't compared; want c not compared", time.Since(began), waits, uncompared)
			case !slices.Equal(waits, []string{"c"}):
				t.Fatalf("after %s a stop waits for %q, want c", time.Since(began), waits)
			}
			if held, err := w.Held(t.Context(), nil, true); err != nil || len(held) != 1 || !slices.Equal(held[0].Whole, []string{string(idOf("b"))}) ||
				!slices.Equal(held[0].Uncompared, []string{string(idOf("c"))}) {
				t.Fatalf("one that wants to leave is told %+v, %v; want b whole and c not compared", held, err)
			}
		}
	})
}

// showsWhole has an asking show now that member's copy lacks nothing of beside's.
func showsWhole(r *record, member, beside string, mine streamCopy, now time.Time) {
	r.shows(versus{pair{"S", idOf(member)}, idOf(beside)}, mail(member, 990), mail(beside, 990), mail(beside, 990), mine, now)
}

// A REFILL ASKS FOR WHAT IT WAITS FOR: whether the other copy that stays lacks nothing of the leader's. By the counts that one is whole one moment
// and can't be told the next, and no look at it came, so neither the short copy was made anew nor a person told that there were two: for good.
// Now a closer look decides it, without a rest, one way or the other.
//
// Mutations: ask for nothing; take its answers for a meeting with this member's own copy alone; ask the one member and not the leader, or not once ten minutes are over; let what it waits for be judged by the counts; or go on asking once it shows.
func TestARefillAsksForWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	const both = `members "a" and "c" have short copies: restart member a, which is then filled at its start, and no other until its copy is whole`
	b, c := idOf("b"), pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		lost uint64
		want string
	}{"the other one is whole": {}, "it is short as well": {3, both}} {
		now := time.Now()
		mine := with(mail("a", 987), func(c *streamCopy) { c.term, c.ledBy = 1, b })
		leads, theirs := leader(mail("b", 990)), mail("c", 990-tc.lost)
		r, own := threeCopies(mine, leads, theirs, now)
		w := &Watch{record: r, closer: make(chan struct{}, 1)}
		r.own, r.groups["S"] = own, mine.members
		r.cut[c] = cut{} // It may have been cut down beside a leader, so it has to meet this one's copy, which is short.
		wereAsked(r, own, "b", "c")
		r.differs[pair{"S", b}] = difference{since: now.Add(-70 * time.Second), last: now, missing: 3}
		lacksBeside(r, "b", 3, now)
		if _, why := r.spare("S", own, before(1000), now); why != comparedFirst {
			t.Fatalf("%s: before anybody knows it the alarm says %q", name, why)
		}
		for _, member := range []peerID{b, c.member} {
			if !r.looksAt(member, now) || !slices.Contains(r.asksAbout(member, now), "S") {
				t.Errorf("%s: %s isn't asked for what the refill waits for", name, r.names.of(member))
			}
		}
		of := versus{c, b}
		waits := r.shown[of]
		r.shown[of] = shown{missed: true, asked: now.Add(-hurriesFor), wanted: now}
		if r.looksAt(b, now) || !r.proving(b, now) {
			t.Errorf("%s: after ten minutes the leader isn't asked with the regular looks alone", name)
		}
		r.shown[of] = waits
		for at := time.Duration(0); at <= closeFor; at += closeEvery {
			for _, said := range []streamCopy{leads, theirs} {
				r.closerAsked[said.member] = question{own: own}
				w.answeredCloser(said.member, own, map[string]streamCopy{"S": said}, now.Add(at))
			}
		}
		now = now.Add(closeFor)
		lacksBeside(r, "b", 3, now)
		if _, why := r.spare("S", own, before(1000), now); why != tc.want {
			t.Errorf("%s: after a closer look the alarm says %q, want %q", name, why, tc.want)
		}
		if tc.want != "" {
			now = now.Add(asksWithin) // Nobody wants to know it any more.
		}
		if asks := len(r.hurriesTo(now)) > 0; asks {
			t.Errorf("%s: it is asked for though it is decided", name)
		}
	}
}

// A LOSS THAT NOBODY SAW LETS NOBODY GO. b lost two letters while it ran, and holds two that the others don't, so that every count of it
// agrees. On that word one of the others stopped, b led meanwhile and stepped over what it lacks, and the one that came back dropped it too: a
// minute and a half after the loss the last member that held the two was free to stop. Each of these two stops waits now, until b's log stands
// where its letters can be told.
//
// Mutation: go by the counts.
func TestALossThatTheCountsHideLetsNobodyGo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost map[string]uint64
		want []string
	}{
		"the first stop, which has b lead":           {map[string]uint64{"b": 2, "c": 0}, []string{"b"}},
		"the second, of the last one that holds all": {map[string]uint64{"b": 2, "c": 2}, []string{"b", "c"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rests, mine := false, mail("a", 990)
				says := func(time.Duration) map[string]report {
					out := map[string]report{}
					for member, lost := range tc.lost {
						is := mail(member, 990-lost)
						if lost > 0 && !rests { // As many entries of the log behind as it lacks letters, each of which drops one.
							is = with(mail(member, 990), func(c *streamCopy) { c.place.index, c.least, c.most = 2000-lost, 2000-lost, 2000-lost })
						}
						out[member] = report{copies: copies(is, false)}
					}
					return out
				}
				w := answering(t, func(time.Duration) streamCopy { return mine }, says)
				asks := func() (Others, error) {
					w.mu.Lock()
					w.record.stopWaits(time.Now())
					for member, said := range says(0) { // What a closer look asks for.
						w.record.showsAll(pair{"S", idOf(member)}, said.copies["S"], mine, mine, time.Now())
					}
					w.mu.Unlock()
					return w.OthersLack(t.Context())
				}
				got, err := asks()
				if err != nil || len(got.Lacking)+len(got.Uncompared) > 0 || !slices.Equal(got.Unshown["S"], tc.want) {
					t.Fatalf("%+v, %v; want nobody found short, and the stop to wait for %q", got, err, tc.want)
				}
				rests = true
				if got, err = asks(); err != nil || !slices.Equal(got.Lacking["S"], tc.want) {
					t.Errorf("once their logs rest: %+v, %v; want %q found short", got, err, tc.want)
				}
			})
		})
	}
}

// THE LIMIT THAT STAYS: where letters come and go without a pause, more is dropped between any two counts than b lost, so no asking tells b's
// copy from a whole one, or c's, which is whole. Whoever stops isn't let go beside them, and is told after ten minutes that they couldn't be
// compared. A doubt at the very end may take it one minute longer.
//
// Mutation: let what shows nothing pass without that.
func TestMailWithoutAPauseEndsAsNotCompared(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const mailbox, way = steadyMail(250), 2 * time.Millisecond
		lost, began := map[string]uint64{"b": 1, "c": 0}, time.Now()
		says := func(after time.Duration) map[string]report {
			out := map[string]report{}
			for member, n := range lost {
				out[member] = report{copies: copies(mailbox.at(member, after, n), false)}
			}
			return out
		}
		w := answering(t, func(after time.Duration) streamCopy { return mailbox.at("a", after, 0) }, says)
		for ; time.Since(began) < hurriesFor+shownFor+asksWithin; time.Sleep(5 * time.Second) {
			at := time.Since(began)
			w.mu.Lock()
			w.record.stopWaits(time.Now())
			for member, said := range says(at + way) { // What a closer look asks for.
				w.record.showsAll(pair{"S", idOf(member)}, said.copies["S"], mailbox.at("a", at, 0), mailbox.at("a", at+2*way, 0), time.Now())
			}
			w.mu.Unlock()
			got, err := w.OthersLack(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			waits, all := slices.Concat(got.Lacking["S"], got.Unshown["S"]), []string{"b", "c"}
			slices.Sort(waits)
			if at < hurriesFor-asksWithin && !slices.Equal(slices.Compact(waits), all) || at >= hurriesFor-asksWithin && len(waits) == 0 && !slices.Equal(got.Uncompared["S"], all) {
				t.Fatalf("after %s: %+v; want the stop to wait for b and c, and both as not compared after about ten minutes", at, got)
			}
			if len(waits) == 0 {
				return
			}
		}
		t.Fatal("the stop still waits after eleven and a half minutes")
	})
}

// WHAT AN ASKING FOUND AT THE END OF THE TEN MINUTES HOLDS NO STOP UP FOR TEN MORE, where no look can decide it, BUT FOR ITS FIRST MINUTE ALWAYS: a
// stop that has waited for something else for as long would else drop a true doubt as it came.
//
// Mutations: give a doubt up by its own age alone; as soon as one is found while a stop waits; or as soon as the stop has asked for ten minutes.
func TestALateDoubtEndsWithTheWaitOfTheStop(t *testing.T) {
	t.Parallel()
	of, mine := versus{pair{"S", idOf("c")}, idOf("a")}, mail("a", 990)
	for name, tc := range map[string]struct{ found, ends time.Duration }{
		"at the third minute":       {3 * time.Minute, hurriesFor},
		"a second before the tenth": {hurriesFor - time.Second, hurriesFor - time.Second + shownFor},
		"at the thirtieth":          {30 * time.Minute, 30*time.Minute + shownFor},
	} {
		r := recordOf("a")
		r.own = copies(mine, false)
		r.hears(of.member, "c1", copies(mail("c", 990), false), noon)
		for after := time.Duration(0); after <= tc.ends; after += time.Second {
			now := noon.Add(after)
			r.wantsShown(of, mine, now)
			if after == tc.found {
				r.glimpses(of.pair, lack{Missing: 1, Beside: r.self}, now)
			}
			if r.forgetsGlimpsed(now); after >= tc.found && r.onlyGlimpsed(of.pair) != (after < tc.ends) {
				t.Fatalf("%s: after %s the copy is in doubt: %t; want that until %s", name, after, r.onlyGlimpsed(of.pair), tc.ends)
			}
		}
	}
}

// A COPY'S LATE DOUBTS HAVE ONE MINUTE BETWEEN THEM, as long as the stop goes on asking: the counts of a whole one are fewer now and then, and an asking
// that saw nothing missing had the next doubt begin anew, so a stop beside six copies waited six minutes longer. What the log shows holds it up by
// then too, and has a minute of its own, once.
//
// Mutations: give each late doubt its minute, or each after the copy showed that it lacks nothing; end what the log showed with the others' minute, or as it comes; let the log show it again and
// again; only while the copy is asked about without a rest; or have the looks rest meanwhile.
func TestTheLateDoubtsOfACopyShareOneMinute(t *testing.T) {
	t.Parallel()
	const (
		first = hurriesFor + 10*time.Second
		ends  = first + shownFor
		shows = ends + 5*time.Second
		loses = shows + shownFor + 2*closeFor // No longer asked about without a rest.
	)
	of, mine := versus{pair{"S", idOf("c")}, idOf("a")}, mail("a", 990)
	r := recordOf("a")
	r.own, r.met["S"] = copies(mine, false), true
	r.hears(of.member, "c1", copies(mail("c", 990), false), noon)
	r.weighed(of.pair, copyWhole, lack{})
	for after := time.Duration(0); after <= loses+2*shownFor; after += 5 * time.Second {
		now := noon.Add(after)
		staysHeard(r, of.member, now)
		r.wantsShown(of, mine, now)
		r.forgetsGlimpsed(now)
		switch after {
		case first, first + 40*time.Second:
			r.glimpses(of.pair, lack{Missing: 1, Beside: r.self}, now)
		case first + 20*time.Second: // An asking saw nothing missing.
			r.showsAll(of.pair, mail("c", 990), mine, mine, now)
			r.weighed(of.pair, copyWhole, lack{})
		case shows:
			r.showsAll(of.pair, mail("c", 990), mine, mine, now)
		case loses, loses + shownFor + 5*time.Second:
			r.showsAll(of.pair, mail("c", 989), mine, mine, now)
		}
		want := after >= first && after < first+20*time.Second || after >= first+40*time.Second && after < ends || after >= loses && after < loses+shownFor
		if got := r.onlyGlimpsed(of.pair); got != want {
			t.Fatalf("after %s the copy is in doubt: %t, want %t", after, got, want)
		}
		if quick := slices.Contains(r.hurriesTo(now), of.member); after > loses && quick != (after < loses+shownFor) {
			t.Fatalf("after %s it is asked about without a rest: %t", after, quick)
		}
		if past := r.pastDoubt(of.pair, now); past != (after >= ends && (after < loses || after >= loses+shownFor)) && after < loses {
			t.Fatalf("after %s its counts raise no more doubt: %t", after, past)
		}
	}
}

// WHAT THE LOG SHOWS OF A COPY THAT IS IN DOUBT BY THE COUNTS HAS ITS OWN MINUTE TOO. The counts see a loss first as a rule, and the stop went seconds
// after the log had shown it.
//
// Mutation: leave a doubt that stands as it is.
func TestTheLogTakesADoubtByTheCountsOver(t *testing.T) {
	t.Parallel()
	const (
		first = hurriesFor + 10*time.Second
		shows = first + shownFor - 5*time.Second
	)
	of, mine := versus{pair{"S", idOf("c")}, idOf("a")}, mail("a", 990)
	r := recordOf("a")
	r.own, r.met["S"] = copies(mine, false), true
	r.hears(of.member, "c1", copies(mail("c", 990), false), noon)
	r.weighed(of.pair, copyWhole, lack{})
	for after := time.Duration(0); after <= shows+shownFor; after += 5 * time.Second {
		now := noon.Add(after)
		staysHeard(r, of.member, now)
		r.wantsShown(of, mine, now)
		r.forgetsGlimpsed(now)
		switch after {
		case first:
			r.glimpses(of.pair, lack{Missing: 1, Beside: r.self}, now)
		case shows, shows + 20*time.Second:
			r.showsAll(of.pair, mail("c", 989), mine, mine, now)
		}
		if got, want := r.onlyGlimpsed(of.pair), after >= first && after < shows+shownFor; got != want {
			t.Fatalf("after %s the copy is in doubt: %t, want %t", after, got, want)
		}
	}
}

// WHOEVER STOPS GOES PAST COUNTS THAT HAVE HAD THEIR MINUTE.
//
// Mutation: ask only whether a doubt was given up.
func TestAStopGoesPastCountsThatHadTheirMinute(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		doubted time.Duration // How long ago the first late doubt came, 0 where none did.
		want    []string
	}{
		"none came before":             {want: []string{"c"}},
		"one came half a minute ago":   {doubted: shownFor / 2, want: []string{"c"}},
		"one came more than one since": {doubted: shownFor + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				fewer := with(mail("c", 980), func(c *streamCopy) { c.place, c.least, c.most, c.ends = place{}, 0, 0, 0 })
				w := answering(t, func(time.Duration) streamCopy { return mail("a", 990) }, func(time.Duration) map[string]report {
					return map[string]report{"b": {copies: copies(mail("b", 990), false)}, "c": {copies: copies(fewer, false)}}
				})
				now, of := time.Now(), versus{pair{"S", idOf("c")}, idOf("a")}
				is := shown{missed: true, wanted: now, asked: now.Add(-hurriesFor - 2*shownFor)}
				if tc.doubted > 0 {
					is.doubted = now.Add(-tc.doubted)
				}
				w.record.shown[of] = is
				if got, err := w.OthersLack(t.Context()); err != nil || !slices.Equal(got.Lacking["S"], tc.want) || slices.Contains(got.Uncompared["S"], "c") == (len(tc.want) > 0) {
					t.Errorf("%+v, %v; want %q found short, and c else as not compared", got, err, tc.want)
				}
			})
		})
	}
}

// WHAT A COPY SHOWED GETS OLD, AND THE TEN MINUTES GO ON. b and c show that they lack nothing by turns, and never both within one minute, so none
// of them is ever asked for in vain for ten: the stop waits for the one or the other until then, and goes. But not at the very moment at which what b
// showed gets old: it is asked about without a rest for the length of a look before, which finds in quiet mail what it lost since.
//
// Mutations: begin the ten minutes anew where a copy shows it; go as soon as what it showed is old; or ask about it with the regular looks by then.
func TestTheTenMinutesGoOnThroughWhatACopyShowed(t *testing.T) {
	t.Parallel()
	r, mine := recordOf("a"), mail("a", 990)
	r.own, r.groups["S"] = copies(mine, false), mine.members
	for _, other := range []string{"b", "c"} {
		r.hears(idOf(other), other+"1", copies(mail(other, 990), false), noon)
	}
	for after := time.Duration(0); after <= hurriesFor+5*time.Minute; after += 5 * time.Second {
		now := noon.Add(after)
		for i, other := range []string{"b", "c"} {
			staysHeard(r, idOf(other), now)
			if after%(4*time.Minute) == time.Duration(2*i+1)*time.Minute {
				r.showsAll(pair{"S", idOf(other)}, mail(other, 990), mine, mine, now)
			}
		}
		r.stopWaits(now)
		waits, over := r.unshown(copies(mine, false), ids("b", "c"), now)
		if after >= hurriesFor && after < hurriesFor+closeFor && !slices.Contains(r.hurriesTo(now), idOf("b")) {
			t.Fatalf("after %s b isn't asked about without a rest, though what it showed has just got old", after)
		}
		if goes := len(waits) == 0; goes != (after >= hurriesFor+closeFor) {
			t.Fatalf("after %s the stop waits for %v; want it to go after %s", after, waits, hurriesFor+closeFor)
		} else if goes {
			if len(over) != 2 {
				t.Fatalf("it goes with %v as not compared, want b and c", over)
			}
			return
		}
	}
}

// A REFILL HAS TEN MINUTES ANEW WITH EACH THING THE OTHER COPY SHOWS, since it waits for that however long it takes: it goes on being asked for without
// a rest, where a stop would go without it.
//
// Mutation: let its ten minutes go on, as those of a stop.
func TestARefillIsAskedForWithoutARestAfterWhatWasShown(t *testing.T) {
	t.Parallel()
	c, b := pair{"S", idOf("c")}, idOf("b")
	for name, shows := range map[string]bool{"c showed it once in between": true, "it never did": false} {
		r, mine := recordOf("a"), mail("a", 989)
		r.hears(c.member, "c1", copies(mail("c", 990), false), noon)
		now := noon
		for ; now.Sub(noon) <= hurriesFor+lookEvery; now = now.Add(5 * time.Second) { //fixedwait:stated the instants at which the refill asks
			if shows && now.Equal(noon.Add(hurriesFor/2)) {
				r.shows(versus{c, b}, mail("c", 990), mail("b", 990), mail("b", 990), mine, now)
			}
			r.wantsShown(versus{c, b}, mine, now)
		}
		if quick := slices.Contains(r.hurriesTo(now), c.member); quick != shows {
			t.Errorf("%s: after eleven minutes c is asked without a rest: %t, want %t", name, quick, shows)
		}
	}
}

// WHAT MAY HAVE TAKEN LETTERS FROM A COPY SINCE IT SHOWED THAT IT LACKS NOTHING BEGINS ITS TEN MINUTES ANEW, and once. So does a loss that was found
// and is over, and a copy is asked for ten minutes of its own after it was away. A doubt begins nothing: they come again and again.
//
// Mutations: let them go on over each of these; begin them at every asking after one; begin them anew by a doubt; or count once for the whole stop.
func TestWhatBeginsTheTenMinutesAnew(t *testing.T) {
	t.Parallel()
	const late = hurriesFor - 5*time.Second
	c := pair{"S", idOf("c")}
	type step func(r *record, mine *streamCopy, now time.Time)
	for name, tc := range map[string]struct {
		steps map[time.Duration]step
		away  time.Duration // Until when only b is there.
		want  time.Duration
	}{
		"nothing happened":   {want: hurriesFor},
		"another one leads":  {steps: map[time.Duration]step{late: func(_ *record, mine *streamCopy, _ time.Time) { mine.ledBy = idOf("b") }}, want: late + hurriesFor},
		"in another term":    {steps: map[time.Duration]step{late: func(_ *record, mine *streamCopy, _ time.Time) { mine.term++ }}, want: late + hurriesFor},
		"c's server started": {steps: map[time.Duration]step{late: func(r *record, _ *streamCopy, _ time.Time) { r.said[c.member] = with2(r.said[c.member], "c2") }}, want: late + hurriesFor},
		"one asking doubts c": {steps: map[time.Duration]step{late: func(r *record, _ *streamCopy, now time.Time) {
			r.glimpses(c, lack{Missing: 1, Beside: r.self}, now)
		}}, want: hurriesFor},
		"c was short for a moment": {steps: map[time.Duration]step{
			late: func(r *record, _ *streamCopy, _ time.Time) {
				r.weighed(c, copyLacking, lack{Missing: 1, Beside: r.self})
			},
			late + 10*time.Second: func(r *record, _ *streamCopy, _ time.Time) { r.weighed(c, copyWhole, lack{}) },
		}, want: late + 10*time.Second + hurriesFor},
		"this one was, beside c": {steps: map[time.Duration]step{
			late: func(r *record, _ *streamCopy, now time.Time) {
				r.differs[c] = difference{since: now.Add(-2 * lookEvery), last: now}
			},
			late + 10*time.Second: func(r *record, _ *streamCopy, _ time.Time) { delete(r.differs, c) },
		}, want: late + 10*time.Second + hurriesFor},
		"c was away until the twentieth": {away: 2 * hurriesFor, want: 3 * hurriesFor},
	} {
		r, mine := recordOf("a"), with(mail("a", 990), func(c *streamCopy) { c.term, c.ledBy = 4, idOf("a") })
		r.comes("S", mine)
		for _, other := range []string{"b", "c"} {
			r.hears(idOf(other), other+"1", copies(mail(other, 990), false), noon)
		}
		for after := time.Duration(0); ; after += 5 * time.Second {
			now := noon.Add(after)
			staysHeard(r, idOf("b"), now)
			staysHeard(r, c.member, now)
			if after == 8*time.Minute {
				r.showsAll(c, mail("c", 990), mine, mine, now)
			}
			if does := tc.steps[after]; does != nil {
				does(r, &mine, now)
			}
			r.own = copies(mine, false)
			there := ids("b", "c")
			if after < tc.away {
				there = ids("b")
			}
			r.stopWaits(now)
			_, over := r.unshown(copies(mine, false), there, now)
			if goes := slices.Contains(over, c); goes != (after == tc.want) || goes {
				if !goes || after != tc.want {
					t.Errorf("%s: after %s the stop goes on without c: %t; want that after %s", name, after, goes, tc.want)
				}
				break
			}
		}
	}
}

// A NEW COPY HOLDS A STOP UP FOR AS LONG AS IT IS BEING FILLED, AND FOR TEN MINUTES ONCE IT IS, where no look finds it whole after that, and a
// mailbox's is asked about without a rest in those, however long the stop has waited by then. Filled is one that goes as far as this member's own
// did when somebody first wanted to stop beside it: under mail a whole one is a few messages behind whenever it is asked.
//
// Mutations: give it no end; count from the first asking; hold it against what this member holds by now, or held while it was unfilled itself;
// wait for good for one that says nothing any more; or go by how long the stop has waited for when to ask without a rest.
func TestANewCopyHoldsAStopUpForTenMinutesOnceItIsFilled(t *testing.T) {
	t.Parallel()
	const every = 5 * time.Second
	c := pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		mail     uint64                               // How many messages come between two askings.
		goes     func(at time.Duration) (last uint64) // How far c's copy goes, of 1000 and what came.
		unfilled time.Duration                        // Until when this member's own was.
		silent   time.Duration                        // Since when c says nothing.
		filled   time.Duration                        // The last asking at which it is taken for one that is being filled.
	}{
		"filled from the start": {goes: func(time.Duration) uint64 { return 1000 }},
		"filled after twenty minutes": {goes: func(at time.Duration) uint64 {
			if at <= 2*hurriesFor {
				return 999
			}
			return 1000
		}, filled: 2 * hurriesFor},
		"a few behind at every asking": {mail: 50, goes: func(at time.Duration) uint64 { return 1000 + 50*uint64(at/every) - 3 }},
		"this one was unfilled itself": {goes: func(time.Duration) uint64 { return 1000 }, unfilled: 3 * time.Minute, filled: 3 * time.Minute},
		"silent while it was filled": {goes: func(time.Duration) uint64 { return 500 }, silent: 3 * time.Minute,
			filled: 3*time.Minute + asksWithin - 2*every},
	} {
		for _, mailbox := range []bool{true, false} {
			if tc.silent > 0 && !mailbox {
				continue // Nobody waits for one that gives no answer and may lack nothing that is acknowledged.
			}
			r, ends := recordOf("a"), tc.filled+hurriesFor
			for at := time.Duration(0); at <= ends+time.Minute; at += every {
				now := noon.Add(at)
				of := func(member string, last uint64) map[string]streamCopy {
					return copies(with(mail(member, 990), func(c *streamCopy) { c.last, c.dropsOnAcks = last, mailbox }), member == "b")
				}
				own := of("a", 1000+tc.mail*uint64(at/every))
				if at == 0 {
					r.comes("S", own["S"])
				}
				mine := own["S"]
				mine.unfilled = at <= tc.unfilled && tc.unfilled > 0
				r.own, r.before = own, map[string]streamCopy{"S": mine}
				r.hears(idOf("b"), "b1", of("b", mine.last), now)
				if tc.silent == 0 || at < tc.silent {
					r.hears(c.member, "c1", of("c", tc.goes(at)), now)
				}
				if at == 0 {
					r.arrived[c] = true
				}
				r.stopWaits(now)
				waits, over := r.unshown(own, ids("b", "c"), now)
				coming, late := r.comingIn(comparison{}, nil, own, now, now)
				waited, named := slices.Contains(append(coming, waits...), c), slices.Contains(append(over, late...), c)
				if goes := at >= ends; waited == goes || named != goes {
					t.Fatalf("%s, a mailbox: %t: after %s the stop waits for it: %t, and it counts as not compared: %t; want it to go after %s",
						name, mailbox, at, waited, named, ends)
				}
				quick := at < ends && (at < hurriesFor || at > tc.filled)
				if got := slices.Contains(r.hurriesTo(now), c.member); mailbox && got != quick {
					t.Fatalf("%s: after %s it is asked about without a rest: %t, want %t", name, at, got, quick)
				}
			}
		}
	}
}

// A COPY'S OWN TEN MINUTES COUNT FOR ITS LOOKS TOO, where the stop has waited for longer for something else: they don't rest. One asking by which
// it lacks something is a doubt that refuses the stop, also once its ten minutes are over.
//
// Mutations: let the looks rest, or have no asking raise a doubt, by how long the stop has waited.
func TestACopysOwnTenMinutesCountForItsLooks(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	before, lacks, after := placed(0, 3, false)
	for name, there := range map[string][]peerID{"c was there all along": ids("c"), "c came back after eleven minutes": nil} {
		r, now := metTwice(), noon
		for ; now.Sub(noon) <= hurriesFor+lookEvery; now = now.Add(5 * time.Second) { //fixedwait:stated the instants at which the stop asks
			r.stopWaits(now)
			r.unshown(copies(before, false), there, now)
		}
		r.stopWaits(now)
		r.unshown(copies(before, false), ids("c"), now)
		r.rest[of] = now.Add(lookEvery)
		own := there == nil
		if r.rests(of, now) == own {
			t.Errorf("%s: its looks rest: %t, want %t", name, own, !own)
		}
		r.shows(of, lacks, before, after, after, now)
		if _, doubted := r.glimpsed[of.pair]; !doubted {
			t.Errorf("%s: an asking by which it lacks something raises no doubt", name)
		}
	}
}

// ONE ASKING BY WHICH A NEW COPY LACKS NOTHING ENDS THAT IT IS NEW, in doubt or not, since the log and the bytes say more than two meetings by counts.
// The doubt stays, with what it has to meet. Not where this member's own was unfilled itself, nor where the new one doesn't go as far.
//
// Mutations: take no showing for it; only that of a copy in no doubt; or one beside a copy that was unfilled.
func TestACopyThatShowsItLacksNothingIsNewNoMore(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		theirs streamCopy
		before streamCopy
		ends   bool
	}{
		"it lacks nothing":               {mail("c", 990), mail("a", 990), true},
		"this one's was unfilled itself": {mail("c", 990), with(mail("a", 990), func(c *streamCopy) { c.unfilled = true }), false},
		"it lacks a letter":              {mail("c", 989), mail("a", 990), false},
		"it goes less far":               {with(mail("c", 989), func(c *streamCopy) { c.last-- }), mail("a", 990), false},
	} {
		r, mine := recordOf("a"), mail("a", 990)
		r.own = copies(mine, false)
		r.comes("S", mine)
		r.hears(c.member, "c1", copies(tc.theirs, false), noon)
		r.arrived[c], r.cut[c] = true, cut{}
		r.showsAll(c, tc.theirs, tc.before, mine, noon)
		if r.arrived[c] == tc.ends || !r.mayBeCut(c) {
			t.Errorf("%s: it is new: %t, and in doubt: %t; want %t, and the doubt to stay", name, r.arrived[c], r.mayBeCut(c), !tc.ends)
		}
	}
}

// A STOP BESIDE MANY COPIES GOES AFTER ABOUT TEN MINUTES, HOWEVER RARELY AN ASKING CAN TELL, with every copy whole: three mailboxes and two other
// members, counts that seem short at one question in five, and looks of which so many in ten thousand tell. Each copy may hold it up for the one
// minute of a late doubt, one after the other, and no longer: a doubt that was given up doesn't come again at once.
//
// Mutations: begin the ten minutes anew where a copy shows it, for the stop or for a doubt; or forget at once that a doubt was given up.
func TestAStopBesideManyCopiesGoesAfterAboutTenMinutes(t *testing.T) {
	t.Parallel()
	for _, tells := range []int{625, 150, 20, 0} {
		for seed := range uint64(3) {
			if took := stopsBeside(3, tells, seed, time.Hour); took > hurriesFor+6*shownFor+asksWithin {
				t.Errorf("%d in ten thousand askings tell, seed %d: the stop goes after %s", tells, seed, took)
			}
		}
	}
}

// stopsBeside is after how long a stop goes beside two members that hold whole copies of so many mailboxes, or most.
func stopsBeside(mailboxes, tells int, seed uint64, most time.Duration) time.Duration {
	rng := rand.New(rand.NewPCG(seed, uint64(tells)))
	r, others := recordOf("a"), ids("b", "c")
	says := func(member string, silent bool) map[string]streamCopy {
		out := map[string]streamCopy{}
		for i := range mailboxes {
			out[strconv.Itoa(i)] = with(mail(member, 990), func(c *streamCopy) {
				if silent && rng.IntN(10_000) >= tells {
					c.place, c.least, c.most, c.ends = place{}, 0, 0, 0
				}
			})
		}
		return out
	}
	own := says("a", false)
	r.own = own
	for _, other := range []string{"b", "c"} {
		r.hears(idOf(other), other+"1", says(other, false), noon)
	}
	for stream, mine := range own {
		r.comes(stream, mine)
		r.met[stream] = true // Long ago, so that an asking by which nothing is missing ends a doubt.
		for _, member := range others {
			r.weighed(pair{stream, member}, copyWhole, lack{})
		}
	}
	w, asks := &Watch{record: r, closer: make(chan struct{}, 1)}, time.Duration(0)
	for after := time.Duration(0); after < most; after += closeEvery {
		now := noon.Add(after)
		for _, other := range []string{"b", "c"} {
			if staysHeard(r, idOf(other), now); r.looksAt(idOf(other), now) || after%relookEvery == 0 {
				r.closerAsked[idOf(other)] = question{own: own}
				w.answeredCloser(idOf(other), own, says(other, true), now)
			}
		}
		if after < asks {
			continue
		}
		asks = after + 3*time.Second + time.Duration(rng.IntN(4000))*time.Millisecond
		r.stopWaits(now)
		r.forgetsGlimpsed(now)
		waits, _ := r.unshown(own, others, now)
		goes := len(waits) == 0
		for stream := range own {
			for _, member := range others {
				p := pair{stream, member}
				if rng.IntN(5) == 0 && !r.pastDoubt(p, now) && r.told(p) != copyLacking { // As [Watch.OthersLack] does.
					r.glimpses(p, lack{Missing: 1, Beside: r.self}, now)
				}
				goes = goes && r.told(p) != copyLacking
			}
		}
		if goes {
			return after
		}
	}
	return most
}

// A COPY THAT ONE ASKING FOUND SHORT HOLDS A STOP UP FOR TEN MINUTES IN ALL, as one that shows nothing does.
//
// Mutation: wait for what it shows only once the doubt is given up.
func TestADoubtAndTheWaitRunTogether(t *testing.T) {
	t.Parallel()
	p, mine := pair{"S", idOf("c")}, mail("a", 990)
	r := recordOf("a")
	r.own, r.groups["S"] = copies(mine, false), mine.members
	r.hears(p.member, "c1", copies(mail("c", 990), false), noon)
	r.glimpses(p, lack{Missing: 1, Beside: r.self}, noon)
	for at := time.Duration(0); at <= hurriesFor+time.Minute; at += 5 * time.Second {
		now := noon.Add(at)
		staysHeard(r, p.member, now)
		r.stopWaits(now)
		r.forgetsGlimpsed(now)
		_, over := r.unshown(copies(mine, false), ids("c"), now)
		if late := at >= hurriesFor; slices.Contains(over, p) != late || r.onlyGlimpsed(p) == late {
			t.Fatalf("after %s: given up: %t, in doubt: %t", at, slices.Contains(over, p), r.onlyGlimpsed(p))
		}
	}
}

// THE TWO THAT STAY ARE HELD BESIDE EACH OTHER WHICHEVER ANSWERS FIRST. While mail comes no two askings find a log at one place, and where the
// leader's answer always came last, the other one's was held against the leader's count of the asking before: a refill waited for good.
//
// Mutations: compare them only once the one that has to show it answers; take a count of an asking long past; or date what it shows by the
// leader's answer.
func TestTheTwoThatStayAreComparedWhicheverAnswersFirst(t *testing.T) {
	t.Parallel()
	of, mine := versus{pair{"S", idOf("c")}, idOf("b")}, mail("a", 987)
	at := func(member string, round uint64) streamCopy { // Each asking finds ten letters more, of which all were read.
		return with(mail(member, 990), func(c *streamCopy) {
			c.last += 10 * round
			c.place.index, c.least, c.most = 2000+40*round, 2000+40*round, 2000+40*round
		})
	}
	for name, tc := range map[string]struct {
		order []string
		apart time.Duration // How long the second answer took.
		shown bool
	}{
		"the leader first":                {[]string{"b", "c"}, 0, true},
		"the leader last":                 {[]string{"c", "b"}, 0, true},
		"the leader last, a second later": {[]string{"c", "b"}, time.Second, true},
		"the leader last, and much later": {[]string{"c", "b"}, closeGap + time.Second, false},
	} {
		r := recordOf("a")
		r.own = copies(mine, false)
		r.wantsShown(of, mine, noon)
		w, now := &Watch{record: r, closer: make(chan struct{}, 1)}, noon
		for _, member := range []string{"b", "c"} {
			r.hears(idOf(member), member+"1", copies(at(member, 0), member == "b"), noon)
		}
		first := now
		for round := uint64(1); round <= 3; round++ {
			first = now.Add(closeEvery)
			for i, member := range tc.order {
				now = first.Add(time.Duration(i) * tc.apart)
				r.closerAsked[idOf(member)] = question{own: r.own}
				w.answeredCloser(idOf(member), r.own, copies(at(member, round), member == "b"), now)
			}
		}
		if shown, _ := r.wantsShown(of, mine, now); shown != tc.shown || shown && !r.shown[of].at.Equal(first) {
			t.Errorf("%s: shown: %t, at %s; want %t, as of its own answer", name, shown, r.shown[of].at.Sub(noon), tc.shown) //fixedwait:stated both are counted from noon by this row
		}
	}
}

// ANOTHER SHORT COPY IS FOUND BESIDE THE LEADER'S WHICHEVER ANSWERS FIRST, or the alarm never says which of two to restart: each was compared
// for a minute first, over and over, and no stop went on.
//
// Mutations: judge it only once it answers itself; at any other member's answer; or judge one that is in no doubt.
func TestTwoShortCopiesAreToldApartWhicheverAnswersFirst(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), pair{"S", idOf("c")}
	at := func(member string, msgs, round uint64) streamCopy { // Each asking finds ten letters more, of which all were read.
		return with(mail(member, msgs), func(c *streamCopy) {
			c.last += 10 * round
			c.place.index, c.least, c.most = 2000+40*round, 2000+40*round, 2000+40*round
			c.term, c.ledBy = 1, b
		})
	}
	for name, tc := range map[string]struct {
		order   []string
		lost    uint64
		late    uint64 // How many entries of the log further the leader was counted.
		doubted bool
		want    fullness
	}{
		"the leader first":              {[]string{"b", "c"}, 3, 0, true, copyLacking},
		"the leader last":               {[]string{"c", "b"}, 3, 0, true, copyLacking},
		"the leader last, always later": {[]string{"c", "b"}, 3, 1, true, copyUnseen},
		"and the copy is whole":         {[]string{"c", "b"}, 0, 0, true, copyUnseen},
		"and nobody doubts it":          {[]string{"c", "b"}, 3, 1, false, copyWhole},
	} {
		now := time.Now()
		r, own := threeCopies(at("a", 987, 0), leader(at("b", 990, 0)), at("c", 990-tc.lost, 0), now)
		w := &Watch{record: r, closer: make(chan struct{}, 1)}
		r.own, r.groups["S"] = own, own["S"].members
		r.differs[pair{"S", b}] = difference{since: now, near: spell{since: now.Add(-70 * time.Second), last: now}, missing: 3}
		if r.full["S"] = map[peerID]fullness{b: copyWhole, c.member: copyWhole}; tc.doubted {
			delete(r.full["S"], c.member)
			r.cut[c] = cut{}
			r.wantsShown(versus{c, b}, own["S"], now)
		}
		for round := uint64(1); round <= uint64(closeFor/closeEvery)+1; round++ {
			now = now.Add(closeEvery)
			mine := copies(at("a", 987, round), false)
			for _, member := range tc.order {
				said := at("c", 990-tc.lost, round)
				if member == "b" {
					said = leader(with(at("b", 990, round), func(c *streamCopy) {
						c.place.index, c.least, c.most = c.place.index+tc.late, c.least+tc.late, c.most+tc.late
					}))
				}
				r.closerAsked[said.member] = question{own: mine}
				w.answeredCloser(said.member, mine, map[string]streamCopy{"S": said}, now)
			}
		}
		if told := r.told(c); told != tc.want {
			t.Errorf("%s: the other one is called %q, want %q", name, told, tc.want)
		}
	}
}

// A COPY IS HELD AGAINST THE ONE THAT VOUCHES FOR IT, whoever else answers: beside another that is in doubt too, and holds more than the
// others, a whole one is found short.
//
// Mutation: judge it at any other member's answer.
func TestAnAnswerJudgesOnlyTheCopiesHeldAgainstIt(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r, own := threeCopies(mail("a", 990), leader(mail("b", 990)), mail("c", 993), now)
	r.own, r.groups["S"] = own, own["S"].members
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	for _, p := range []pair{b, c} {
		r.runs[p.member] = run{crashed: true}
	}
	if beside := r.witness("S", b.member, now); beside != r.self {
		t.Fatalf("the copy is held against %v's, want this member's own", beside)
	}
	for round := uint64(1); round <= uint64(closeFor/closeEvery)+1; round++ {
		now = now.Add(closeEvery)
		for member, msgs := range map[string]uint64{"b": 990, "c": 993} {
			r.counted[idOf(member)] = map[string]lastCount{"S": {with(mail(member, msgs), func(c *streamCopy) {
				c.place.index, c.least, c.most = 2000+40*round, 2000+40*round, 2000+40*round
				c.term = 1
			}), now}}
		}
		r.weighsAlong("S", c.member, now)
	}
	if told := r.told(b); told == copyLacking {
		t.Errorf("a whole copy is called %q beside one that holds more than the others", told)
	}
}

// A DIFFERENCE ENDS ONCE THE TWO COPIES MET TWICE, whether the other one vouches or not: it may not before it met this one. Where it doesn't,
// this one isn't whole by that, and has to meet them all. A leader whose copy held more than the others for some minutes left two whole
// copies called short for twenty.
//
// Mutations: wait for the other one to vouch; end it after one meeting; or take this one for done meeting all the same.
func TestADifferenceEndsWithoutTheOthersWord(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		met, open  bool
		apart      time.Duration
		want, done bool // Whether it ends, and this copy has met every other one then.
	}{
		"it vouches":                            {met: true, apart: staysFor, want: true, done: true},
		"it waits for this one":                 {open: true, apart: staysFor, want: true},
		"it waits for this one, and met once":   {open: true},
		"it doesn't, and this one met the rest": {met: true, open: true, apart: staysFor, want: true},
		"it doesn't, and they met once":         {met: true, open: true, done: true},
	} {
		now := time.Now()
		r, own := threeCopies(mail("a", 990), leader(mail("b", 990)), mail("c", 990), now)
		r.own, r.groups["S"] = own, own["S"].members
		b := pair{"S", idOf("b")}
		r.differs[b] = difference{since: now.Add(-3 * lookEvery), last: now.Add(-2 * lookEvery), missing: 2}
		if r.mending[b] = now.Add(-lookEvery); !tc.met {
			r.unmeets("S")
		}
		r.notes(versus{pair{"S", r.self}, b.member}, proof{since: now.Add(-tc.apart), last: now, open: tc.open})
		if ends := r.mends(b, true, now); ends != tc.want || r.met["S"] != tc.done {
			t.Errorf("%s: the difference ends: %t, want %t, and it has met them all: %t, want %t", name, ends, tc.want, r.met["S"], tc.done)
		}
	}
}
