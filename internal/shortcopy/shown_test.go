package shortcopy

import (
	"slices"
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
		r.shown[of] = shown{waits: now.Add(-hurriesFor), wanted: now}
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
// compared.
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
		for ; time.Since(began) < hurriesFor+3*time.Minute; time.Sleep(5 * time.Second) {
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
			waits, late := slices.Concat(got.Lacking["S"], got.Unshown["S"]), at >= hurriesFor+asksWithin
			slices.Sort(waits)
			if all := []string{"b", "c"}; !late && at < hurriesFor-asksWithin && !slices.Equal(slices.Compact(waits), all) || late && (len(waits) > 0 || !slices.Equal(got.Uncompared["S"], all)) {
				t.Fatalf("after %s: %+v; want the stop to wait for b and c, and both as not compared after ten minutes", at, got)
			}
		}
	})
}

// WHAT AN ASKING FOUND AT THE END OF THE TEN MINUTES HOLDS NO STOP UP FOR TEN MORE, where no look can decide it.
//
// Mutations: give a doubt up by its own age alone; or as soon as one is found while a stop waits.
func TestALateDoubtEndsWithTheWaitOfTheStop(t *testing.T) {
	t.Parallel()
	of, mine := versus{pair{"S", idOf("c")}, idOf("a")}, mail("a", 990)
	r := recordOf("a")
	r.own = copies(mine, false)
	r.hears(of.member, "c1", copies(mail("c", 990), false), noon)
	late := hurriesFor - time.Second
	for after := time.Duration(0); after <= late; after += time.Second {
		r.wantsShown(of, mine, noon.Add(after))
	}
	r.glimpses(of.pair, lack{Missing: 1, Beside: r.self}, noon.Add(late))
	if r.forgetsGlimpsed(noon.Add(late)); !r.onlyGlimpsed(of.pair) {
		t.Error("the doubt ended before the stop had waited for ten minutes")
	}
	if r.forgetsGlimpsed(noon.Add(hurriesFor)); r.onlyGlimpsed(of.pair) {
		t.Error("the doubt goes on past the ten minutes that the stop waits")
	}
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
