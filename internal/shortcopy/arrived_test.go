package shortcopy

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// NOBODY STOPS BESIDE A COPY THAT IS BEING FILLED: from the moment it came into the group until a look finds it whole it is named to whoever
// asks, a refilled one, a further one, or the two that a lone one gets, also while mail or records come all the time and where this
// member restarted in between. So it is where this member's own came at the same moment, though two empty ones are alike. Then it is
// named no more. One that gives no answer isn't either, which holds up a stop by itself.
//
// Mutations: take a copy that came for one that nothing is known of; or only one that was short before; find it whole while this
// member's own goes less far than another's, or is empty and another gives no answer yet; or wait for that one where it holds something;
// name one that is silent; leave it out of the stop's list; or never find one whole.
func TestACopyThatCameIsNamedUntilItIsWhole(t *testing.T) {
	t.Parallel()
	const left, back, part, full, over = 10 * time.Second, 15 * time.Second, 30 * time.Second, 45 * time.Second, 3 * time.Minute
	log := func(member string, msgs uint64) streamCopy { return held(member, msgs, 1, 1000) }
	gaps := func(member string, msgs uint64) streamCopy { return held(member, msgs-100, 1, 1000) }
	// Everything in it was read, or went for its age: it holds as many as an empty one.
	drained := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.msgs, c.first = 0, c.last+1 }) }
	for name, tc := range map[string]struct {
		is      func(member string, msgs uint64) streamCopy
		short   bool          // Whether c's copy was found short before.
		before  []string      // Who was in the group until then, a and b where none is named.
		mine    time.Duration // When this member's own copy is full, which came with c's: zero where it was there before.
		writes  bool
		silent  bool
		restart bool          // Whether this member restarts cleanly while c's is empty.
		down    bool          // Whether c gives no answer for a while, half filled at most.
		none    bool          // Whether c's copy was there all the time.
		quiet   time.Duration // How long b gives no answer, whose copy is full.
	}{
		"a mailbox's, refilled":                  {is: mail, short: true},
		"a mailbox's that was whole":             {is: mail},
		"a log's, refilled":                      {is: log, short: true},
		"a log's, a further one":                 {is: log},
		"a log's while records come":             {is: log, writes: true},
		"a bucket's while keys are written":      {is: gaps, writes: true},
		"the ones that a lone one gets":          {is: log, before: []string{"a"}},
		"one that came with this member's own":   {is: log, mine: 35 * time.Second},
		"one that came so, and b tells later":    {is: log, mine: 35 * time.Second, quiet: 25 * time.Second},
		"a mailbox's that came so":               {is: mail, mine: 35 * time.Second, quiet: 25 * time.Second},
		"a mailbox's that is drained":            {is: func(member string, msgs uint64) streamCopy { return drained(mail(member, msgs)) }},
		"a drained one's that a lone one gets":   {is: func(member string, msgs uint64) streamCopy { return drained(mail(member, msgs)) }, before: []string{"a"}},
		"a log's that holds nothing any more":    {is: func(member string, msgs uint64) streamCopy { return drained(log(member, msgs)) }},
		"a drained one's, which came with its":   {is: func(member string, msgs uint64) streamCopy { return drained(mail(member, msgs)) }, mine: 35 * time.Second},
		"one while b is gone for good":           {is: log, quiet: time.Hour},
		"one that is silent":                     {is: log, silent: true},
		"one whose member goes down meanwhile":   {is: log, short: true, down: true},
		"a log's, and this member restarted":     {is: log, restart: true},
		"a mailbox's, and this member restarted": {is: mail, short: true, restart: true},
		"one that was there, and a restart":      {is: log, restart: true, none: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				// at is member's copy then, with how much of it there is.
				at := func(member string, after time.Duration) streamCopy {
					c := tc.is(member, 1000)
					if tc.writes { // Twenty a second: no two answers end at the same one.
						more := uint64(after / (50 * time.Millisecond)) //nolint:gosec // never below zero
						c.msgs, c.last, c.least, c.most = c.msgs+more, c.last+more, c.least+more, c.most+more
					}
					whole := c
					fills := time.Duration(0)
					if member == "c" && !tc.none {
						fills = full
					} else if member == "a" {
						fills = tc.mine
					}
					switch {
					case after >= fills:
					case after < part:
						c.msgs, c.first, c.last = 0, 0, 0
					default:
						c.msgs, c.last = whole.msgs/2, whole.last/2
					}
					c.least, c.most = c.last, c.last
					switch {
					case tc.none || after >= back:
						c.members = ids("a", "b", "c")
					case after < left && tc.short:
						c.members = ids("a", "b", "c")
					case tc.before != nil:
						c.members = ids(tc.before...)
					default:
						c.members = ids("a", "b")
					}
					if c.copies = len(c.members); tc.before != nil && after < back {
						c.copies = 1
					}
					return c
				}
				away := func(after time.Duration) bool {
					return tc.silent && after >= back || tc.down && after >= 20*time.Second && after < part
				}
				says := func(after time.Duration) map[string]report {
					out := map[string]report{}
					if after >= tc.quiet {
						out["b"] = report{copies: copies(at("b", after), true)}
					}
					if !away(after) {
						out["c"] = report{copies: map[string]streamCopy{}}
						if slices.Contains(at("a", after).members, idOf("c")) {
							out["c"] = report{copies: copies(at("c", after), false)}
						}
					}
					return out
				}
				w := answering(t, func(after time.Duration) streamCopy { return at("a", after) }, says)
				if tc.short {
					w.record.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 5, Messages: 1000, Last: 1000})
				}
				if tc.mine > 0 { // It looked before, and held none.
					w.record.lists(map[string]bool{})
					time.Sleep(back)
				}
				restarted := false
				for time.Since(began) < over {
					asked := time.Since(began)
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					answered := time.Since(began)
					if names := slices.Contains(got.Filling["S"], "c"); tc.silent && asked >= back || tc.none {
						if names || tc.none && len(got.Lacking) > 0 {
							t.Errorf("asked after %s: %+v; want c's copy named as none that is filled", asked, got)
						}
					} else if said := !away(asked) && !away(answered); !said && names {
						t.Errorf("asked after %s: %+v; want c's copy not named while it gives no answer", asked, got)
					} else if named := names || slices.Contains(got.Lacking["S"], "c"); said && !named && asked >= back && answered < full || names && asked > full+lookEvery {
						t.Errorf("asked after %s, answered after %s: %+v; want c's copy named until it is whole after %s", asked, answered, got, full)
					}
					if tc.restart && !restarted && asked >= back { // As [Watch.LeaveList] leaves it to the next start.
						restarted = true
						w.mu.Lock()
						old, mine := w.record, at("a", time.Since(began))
						old.comes("S", mine)
						then := rosterThen{Group: mine.group, Members: mine.members, Arrived: old.arriving("S", mine.members)}
						w.mu.Unlock()
						w = answering(t, func(time.Duration) streamCopy { return at("a", time.Since(began)) }, func(time.Duration) map[string]report { return says(time.Since(began)) })
						w.record.stopped = map[string]rosterThen{"S": then}
					}
					time.Sleep(3 * time.Second)
				}
			})
		})
	}
}

// A STREAM THAT NEVER HELD A MESSAGE GETS FURTHER COPIES LIKE ANY OTHER: two empty ones are alike, so nobody's stop waits until something is
// written there, which may be never.
//
// Mutations: call an empty copy unfilled whoever answered; or hold no two empty ones against each other.
func TestANewCopyOfAStreamThatNeverHeldAMessageIsWhole(t *testing.T) {
	t.Parallel()
	const grows = 15 * time.Second
	for name, is := range map[string]func(member string) streamCopy{
		"a log's": func(member string) streamCopy { return held(member, 0, 0, 0) },
		"a mailbox's": func(member string) streamCopy {
			return with(mail(member, 0), func(c *streamCopy) { c.first, c.last = 0, 0 })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				at := func(member string, after time.Duration) streamCopy {
					c := is(member)
					if c.copies = 3; after < grows {
						c.members, c.copies = ids("a"), 1
					}
					return c
				}
				w := answering(t, func(after time.Duration) streamCopy { return at("a", after) }, func(after time.Duration) map[string]report {
					out := map[string]report{"b": {copies: map[string]streamCopy{}}, "c": {copies: map[string]streamCopy{}}}
					if after >= grows {
						out["b"], out["c"] = report{copies: copies(at("b", after), true)}, report{copies: copies(at("c", after), false)}
					}
					return out
				})
				for time.Since(began) < 5*time.Minute {
					asked := time.Since(began)
					got, err := w.OthersLack(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if asked > grows+lookEvery && len(got.Filling)+len(got.Lacking) > 0 {
						t.Fatalf("asked %s after the two came: %+v; want them named no more", asked-grows, got)
					}
					time.Sleep(3 * time.Second)
				}
				if counted := w.record.counts["S"]; len(counted) != 3 {
					t.Errorf("the group is %v at the end, want all three in it", counted)
				}
			})
		})
	}
}

// AN ORDINARY START TAKES NO COPY FOR NEW, also where its log opens only after a look or two, or every restart would hold up the next one.
// What comes while the server runs is: all copies of a stream that this member got itself, and one that came between the last look and a
// stop's question.
//
// A STREAM THAT ITS SERVER LISTS WITHOUT A GROUP AT THE START, as until the cluster has assigned it, is no later one; a copy that the last
// stop noted stays noted beside it. Nor are the others' copies new to a member that refills its own, but for one that was before.
//
// Mutations: take every copy for new after a start; or after one whose log was closed, or whose group came later; none of a stream that
// comes later; forget the group during a refill, or what was new in it; or let the stop's question go by the last look.
func TestACopyIsNewOnlyWhereItCameMeanwhile(t *testing.T) {
	t.Parallel()
	in := func(stream, member string, members ...string) map[string]streamCopy {
		c := held(member, 1000, 1, 1000)
		if c.members = ids(members...); len(members) == 1 {
			c.copies = 3 // Its log is closed, so that its server names itself alone.
		}
		return map[string]streamCopy{stream: c}
	}
	r, at, nameless := startedRecord("a"), noon, map[string]bool{} // What the server lists without a group.
	look := func(mine, theirs map[string]streamCopy) {
		at = at.Add(relookEvery)
		r.before = mine
		listed := maps.Clone(nameless)
		for stream := range mine {
			listed[stream] = true
		}
		r.lists(listed)
		r.hears(idOf("b"), "1", theirs, at)
		r.look(mine, theirs, at)
	}
	arrived := func(after string, want ...pair) {
		t.Helper()
		got := slices.Collect(maps.Keys(r.arrived))
		slices.SortFunc(got, func(x, y pair) int { return strings.Compare(string(x.member), string(y.member)) })
		slices.SortFunc(want, func(x, y pair) int { return strings.Compare(string(x.member), string(y.member)) })
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v came, want %v", after, got, want)
		}
	}
	if look(in("S", "a", "a"), nil); !r.own["S"].unnamed() {
		t.Fatal("premise: the log is closed")
	}
	look(in("S", "a", "a", "b"), nil)
	arrived("a start whose log opened after a look")
	r = startedRecord("a")
	look(in("S", "a", "a", "b"), nil)
	arrived("an ordinary start")
	mine := in("S", "a", "a", "b", "c")
	r.lookAtOthers(&comparison{found: map[pair]difference{}, whole: map[pair]bool{}}, mine, at, at)
	arrived("a stop's question after c came", pair{"S", idOf("c")})
	delete(r.arrived, pair{"S", idOf("c")})
	maps.Copy(mine, in("T", "a", "a", "b", "c"))
	look(mine, nil)
	arrived("a stream that this member got", pair{"T", idOf("b")}, pair{"T", idOf("c")})

	none, group := map[string]streamCopy{}, in("S", "a", "a", "b", "c")
	for name, tc := range map[string]struct {
		stopped []string // Whose copies the last stop noted.
		first   map[string]bool
		want    []pair
	}{
		"a start whose streams got their group later": {first: map[string]bool{"S": true}},
		"one after a stop that noted c's":             {first: map[string]bool{"S": true}, stopped: []string{"c"}, want: []pair{{"S", idOf("c")}}},
		"one that the stream came after":              {first: map[string]bool{}, want: []pair{{"S", idOf("b")}, {"S", idOf("c")}}},
	} {
		r, nameless = startedRecord("a"), tc.first
		r.stopped = map[string]rosterThen{"S": {Group: group["S"].group, Members: ids("a", "b", "c"), Arrived: ids(tc.stopped...)}}
		look(none, nil)
		nameless = map[string]bool{}
		look(group, nil)
		arrived(name, tc.want...)
	}
	r, nameless = startedRecord("a"), map[string]bool{"S": true}
	look(none, nil)
	nameless = map[string]bool{}
	look(none, nil)
	look(group, nil)
	arrived("a start whose stream went, and came again", pair{"S", idOf("b")}, pair{"S", idOf("c")})

	for name, want := range map[string][]pair{"a refill of its own copy": nil, "one beside c's that was new": {{"S", idOf("c")}}} {
		r, nameless = startedRecord("a"), map[string]bool{}
		look(group, nil)
		if want != nil {
			r.arrived[want[0]] = true
		}
		r.filling["S"] = Short{}
		look(none, nil)
		look(none, nil)
		look(group, nil)
		arrived(name, want...)
	}
}

// WHERE KEYS ARE WRITTEN ALL THE TIME NO LOOK FINDS A COPY WHOLE that has gaps, for no two answers end at the same one. A new one has come
// there once it goes as far as the fullest did when it was asked, and lacks nothing that shows. A mailbox's hasn't by that: what it
// should hold, nobody can tell by where it ends.
//
// Mutations: wait for a whole look; take one for filled that doesn't go as far, lacks some, or is a mailbox's; or go by no copy at all, or by
// one that was unfilled.
func TestANewCopyOfAStreamAlwaysWrittenHasComeOnceItWentAsFar(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		msgs, last uint64
		change     func(c *streamCopy)
		none       bool
		unfilled   bool
		come       bool
	}{
		"as far":                 {msgs: 900, last: 1000, come: true},
		"further":                {msgs: 903, last: 1003, come: true},
		"not as far":             {msgs: 899, last: 999},
		"as far, and lacks some": {msgs: 800, last: 1000},
		"half filled, a mailbox's that holds more": {msgs: 950, last: 970, change: func(c *streamCopy) { c.dropsOnAcks = true }},
		"as far, and is a mailbox's":               {msgs: 900, last: 1000, change: func(c *streamCopy) { c.dropsOnAcks = true }},
		"this member held none then":               {msgs: 900, last: 1000, none: true},
		"its own was unfilled then":                {msgs: 900, last: 1000, unfilled: true},
	} {
		r := startedRecord("a")
		r.arrived[c] = true
		theirs, before, mine := held("c", tc.msgs, 1, tc.last), held("a", 900, 1, 1000), held("a", 905, 1, 1005)
		before.unfilled = tc.unfilled
		if tc.change != nil {
			tc.change(&theirs)
		}
		if tc.none {
			before = streamCopy{}
		}
		r.said[c.member] = report{at: noon, copies: copies(theirs, false)}
		v := beside(theirs, mine, before)
		if v.whole() && tc.msgs <= 905 {
			t.Errorf("premise, %s: one look finds it whole", name)
		}
		if r.hasCome(c, theirs, before, v); r.arrived[c] == tc.come {
			t.Errorf("%s: it is still new: %t, want %t", name, r.arrived[c], !tc.come)
		}
	}
}

// TWO NEW COPIES THAT ARE FILLED FROM ONE STATE ARE ALIKE ALL ALONG, so what counts is how far this member's own went when it asked, and not
// by then. It is unfilled while another goes further, by what was told before: by one that counts it in the group already, or is waited for.
//
// Mutations: go by the copy as it is once the answer is there; or by what one told that didn't know of it; wait for one that is gone for
// good, or where this one is empty not for all; or take one for further that is no longer written.
func TestACopyIsUnfilledWhileAnotherGoesFurther(t *testing.T) {
	t.Parallel()
	group := ids("a", "b", "c")
	for name, tc := range map[string]struct {
		mine     uint64
		told     uint64        // How far b's goes by its last answer, 0 for none of the stream.
		ago      time.Duration // When that was.
		change   func(c *streamCopy)
		unfilled bool
	}{
		"goes as far":                           {mine: 1000, told: 1000},
		"goes further, under mail":              {mine: 1003, told: 1000},
		"is half filled":                        {mine: 500, told: 1000, unfilled: true},
		"b told before it came":                 {mine: 500, told: 400, ago: relookEvery, change: func(c *streamCopy) { c.members = ids("b") }, unfilled: true},
		"b told so long ago, and nothing since": {mine: 500, told: 400, ago: lookEvery, change: func(c *streamCopy) { c.members = ids("b") }},
		"is empty, and b told nothing for long": {mine: 0, ago: time.Hour, unfilled: true},
		"b's log is closed":                     {mine: 1000, told: 1000, change: func(c *streamCopy) { c.members = ids("b"); c.copies = 3 }},
		"b's is no longer written":              {mine: 500, told: 1000, change: func(c *streamCopy) { c.writes = writingStopped }},
	} {
		r := startedRecord("a")
		at := func(member string, last uint64) streamCopy {
			c := held(member, last, 1, last)
			c.members = group
			return c
		}
		r.said[idOf("c")] = report{at: noon, copies: copies(at("c", tc.mine), false)}
		b := report{at: noon.Add(-tc.ago)}
		if tc.told > 0 {
			c := at("b", tc.told)
			if tc.change != nil {
				tc.change(&c)
			}
			b.copies = copies(c, true)
		}
		r.said[idOf("b")] = b
		own := copies(at("a", tc.mine), false)
		r.asksNow([]string{everyServer}, own, noon)
		if got := r.questions[0].own["S"].unfilled; got != tc.unfilled {
			t.Errorf("one that %s: unfilled is %t, want %t", name, got, tc.unfilled)
		}
	}
}

// WHAT WAS ASKED WHILE THIS MEMBER'S OWN WAS HALF FILLED ENDS NOTHING, though the other new copy stood at the same point and this one is
// full by the time the answer is judged: at a regular look, which is enough for a log, and at a closer one for a mailbox. Under mail the
// first question after that does, which every letter since then can't hold up.
//
// Mutations: mark no copy as a regular question is put; none as a closer one is; or end it whatever the mark says.
func TestTwoCopiesFilledAlikeDontVouchForEachOther(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	for name, mailbox := range map[string]bool{"a log's": false, "a mailbox's": true} {
		in := func(member string, last uint64) map[string]streamCopy {
			return copies(with(held(member, last, 1, last), func(c *streamCopy) {
				c.members, c.least, c.most = ids("a", "b", "c"), last, last
				if mailbox {
					c.dropsOnAcks, c.leader, c.place, c.ends = true, idOf("b"), place{1, last}, 1
				}
			}), member == "b")
		}
		r, at := startedRecord("a"), noon
		r.lists(map[string]bool{}) // It held none of the stream until now.
		w := &Watch{record: r}
		// looks is whether c's is still new after a question put while b had told of told messages, this member held asked and c as many,
		// and judged while this one held judged.
		looks := func(told, asked, judged uint64) bool {
			at = at.Add(relookEvery)
			r.hears(idOf("b"), "1", in("b", told), at)
			mine := in("a", asked)
			r.asksNow([]string{everyServer}, mine, at)
			r.before = mine
			r.hears(c.member, "1", in("c", asked), at)
			r.look(in("a", judged), in("c", asked), at)
			r.putsCloser(map[peerID]question{c.member: {at: at}}, in("a", asked), at)
			w.answeredCloser(c.member, in("a", judged), in("c", asked), at)
			return r.arrived[c]
		}
		for _, asked := range []uint64{300, 600, 999} {
			if !looks(1000, asked, 1000) {
				t.Errorf("%s: both stood at %d of 1000 when it asked, and the other counts as filled", name, asked)
			}
		}
		if looks(1300, 1305, 1308) {
			t.Errorf("%s: it is still new after both went as far as the full one, under mail", name)
		}
	}
}

// A MAILBOX'S NEW COPY HAS CLOSER LOOKS until one finds it whole, though nobody is in doubt: under steady mail a look every few seconds may
// find no two alike, and a stop would wait for the mail to let up. ONE THAT DECIDES ENDS IT. A log's needs none.
//
// Mutations: ask for none, or before a regular look was there; go on once one found it whole; end it by one that found nothing; or ask for a log's.
func TestAMailboxesNewCopyHasCloserLooks(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		is   func(member string) streamCopy
		want bool
	}{
		"a mailbox's": {is: func(m string) streamCopy { return atWork(mail(m, 990)) }, want: true},
		"a log's":     {is: func(m string) streamCopy { return held(m, 990, 11, 1000) }},
	} {
		r := just()
		in := func(member string, members ...string) streamCopy {
			return with(underLead(tc.is(member), 1, "b"), func(c *streamCopy) { c.members = ids(members...) })
		}
		at := noon
		for range 3 {
			at = at.Add(relookEvery)
			shows(r, in("a", "a", "b"), in("b", "a", "b"), "1", at)
		}
		r.comes("S", in("a", "a", "b", "c"))
		r.groups["S"] = ids("a", "b", "c")
		r.hears(c.member, "1", copies(in("c", "a", "b", "c"), false), at)
		if theirs, _ := r.open("S", c.member, at); theirs {
			t.Errorf("%s: closer looks are asked for before a regular one was there", name)
		}
		shows(r, in("a", "a", "b", "c"), with(in("c", "a", "b", "c"), func(c *streamCopy) { c.msgs, c.last = c.msgs-5, c.last-5 }), "1", at)
		if !r.arrived[c] {
			t.Errorf("premise, %s: c's copy isn't noted as new", name)
		}
		if got, _ := r.open("S", c.member, at); got != tc.want {
			t.Errorf("%s: closer looks are asked for: %t, want %t", name, got, tc.want)
		}
		if !tc.want {
			continue
		}
		r.meetsCloser(c, in("c", "a", "b", "c"), in("a", "a", "b", "c"), streamCopy{}, at)
		if !r.arrived[c] {
			t.Errorf("%s: one asking that decided nothing ended it", name)
		}
		rests := func(member string) streamCopy {
			return with(mail(member, 990), func(c *streamCopy) { c.members = ids("a", "b", "c") })
		}
		r.meetsCloser(c, rests("c"), rests("a"), rests("a"), at.Add(closeEvery))
		if r.arrived[c] {
			t.Errorf("%s: it is still new after a closer look found it whole", name)
		}
		if theirs, _ := r.open("S", c.member, at.Add(lookEvery)); theirs {
			t.Errorf("%s: it is looked at more closely still, once found whole", name)
		}
	}
}

// A NEW COPY THAT IS IN DOUBT STAYS NEW THOUGH IT SEEMS FILLED. Its member crashed before a look found it filled, came back with the end
// that it had, and lacks two letters further back. Two are read between the count of it and this member's own, so nothing seems missing.
// WERE THAT THE END OF IT, the doubt alone would hold up a stop, for two minutes, and then nothing where no closer look could tell.
//
// NOT WHERE THIS MEMBER'S OWN HELD NONE when it asked: its stop takes no letter away then, also where it is empty since it lost them.
// Whoever holds them still has the note. One that came since and isn't there yet keeps it too.
//
// Mutations: end it in doubt whatever this member's own held, or never; go by what that one holds once the answer is there; or end it
// before it goes as far.
func TestANewCopyInDoubtHasComeOnlyBesideAnEmptyOne(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	in := func(member string, msgs, last uint64) streamCopy {
		return with(atWork(mail(member, msgs)), func(c *streamCopy) { c.last, c.first = last, last-msgs+1 })
	}
	for name, look := range map[string]func(r *record, asked, mine, theirs streamCopy, at time.Time){
		"a regular look": func(r *record, asked, mine, theirs streamCopy, at time.Time) {
			r.before = copies(asked, false)
			r.hears(c.member, "2", copies(theirs, false), at)
			r.look(copies(mine, false), copies(theirs, false), at)
		},
		"a stop's question": func(r *record, asked, mine, theirs streamCopy, at time.Time) {
			r.before = copies(asked, false)
			r.asksNow([]string{everyServer}, r.before, at)
			r.hears(c.member, "2", copies(theirs, false), at)
			r.lookAtOthers(&comparison{found: map[pair]difference{}, whole: map[pair]bool{}}, copies(mine, false), at, at)
		},
	} {
		for what, tc := range map[string]struct {
			asked, mine, theirs, third streamCopy // What the one that asks held then and holds now, and the two others.
			come                       bool
		}{
			"lacks two that were read since":       {asked: in("a", 990, 1000), mine: in("a", 988, 1000), theirs: in("c", 988, 1000), third: in("b", 990, 1000)},
			"goes as far beside an empty one":      {asked: in("a", 0, 1000), mine: in("a", 0, 1000), theirs: in("c", 0, 1000), third: in("b", 0, 1000), come: true},
			"is half filled beside an empty one":   {asked: in("a", 0, 1000), mine: in("a", 0, 1000), theirs: in("c", 0, 500), third: in("b", 0, 1000)},
			"is beside one that was emptied since": {asked: in("a", 2, 1000), mine: in("a", 0, 1000), theirs: in("c", 0, 1000), third: in("b", 2, 1000)},
			"is beside one that lost them as well": {asked: in("a", 0, 1000), mine: in("a", 0, 1000), theirs: in("c", 0, 1000), third: in("b", 2, 1000), come: true},
			"is beside the one that holds them":    {asked: in("b", 2, 1000), mine: in("b", 2, 1000), theirs: in("c", 0, 1000), third: in("a", 0, 1000)},
			"is beside one that lost its end":      {asked: in("a", 0, 990), mine: in("a", 0, 1000), theirs: in("c", 0, 990), third: in("b", 2, 1000)},
			"lacks one that came since":            {asked: in("a", 0, 1000), mine: in("a", 1, 1001), theirs: in("c", 0, 1000), third: in("b", 0, 1000)},
		} {
			r := afterAStop("a")
			if tc.asked.member != r.self {
				r = afterAStop("b")
			}
			r.before = copies(tc.asked, false)
			r.hears(tc.third.member, "1", copies(tc.third, false), noon)
			r.look(copies(tc.asked, false), copies(tc.third, false), noon)
			r.runs[c.member], r.arrived[c] = run{crashed: true, began: noon}, true
			asked := copies(tc.asked, false)
			r.notesUnfilled(asked, noon) // As a question does that is put now.
			if look(r, asked["S"], tc.mine, tc.theirs, noon.Add(relookEvery)); r.arrived[c] == tc.come {
				t.Errorf("%s, one that %s: it is new still: %t", name, what, r.arrived[c])
			}
			if !r.inDoubt(versus{c, r.self}, tc.theirs) {
				t.Errorf("%s, one that %s: it is in doubt no more, though it met none", name, what)
			}
		}
	}
}
