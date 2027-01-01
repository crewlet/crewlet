package shortcopy

import (
	"slices"
	"testing"
	"time"
)

// steadyMail is a mailbox that as many letters a second come to and are dropped from, each an entry of its log.
type steadyMail int

func (l steadyMail) end(at time.Duration) uint64 {
	return 2000 + uint64(at.Milliseconds())*2*uint64(l)/1000
}

// at is member's copy of it, which lacks lost letters, as a closer look counts it: it rests where no entry comes within 5 ms.
func (l steadyMail) at(member string, at time.Duration, lost uint64) streamCopy {
	entries := l.end(at) - 2000
	drops, wrote := entries/2, entries-entries/2
	return with(mail(member, 500+wrote-drops-lost), func(c *streamCopy) {
		c.first, c.last = 1+drops, 1000+wrote
		if c.least, c.most, c.place = l.end(at), l.end(at+5*time.Millisecond), (place{}); c.least == c.most {
			c.place = place{1, c.most}
		}
	})
}

// besides is a, which looks at c's copy of a mailbox once c came back from a crash.
type besides struct {
	*Watch
	mailbox steadyMail
	began   time.Time
	after   time.Duration
}

func besideC(mailbox steadyMail) *besides {
	b := &besides{&Watch{record: recordOf("a"), closer: make(chan struct{}, 1)}, mailbox, time.Now(), time.Second}
	b.record.runs[idOf("c")] = run{crashed: true, began: b.began}
	b.regular(0)
	return b
}

// regular is one look that asks for no places.
func (b *besides) regular(lost uint64) {
	r, now := b.record, b.began.Add(b.after)
	plain := func(c streamCopy) map[string]streamCopy {
		return copies(with(c, func(c *streamCopy) { c.place, c.readers, c.most = place{}, "", 0 }), false)
	}
	r.before = copies(b.mailbox.at("a", b.after, 0), false)
	theirs := plain(b.mailbox.at("c", b.after, lost))
	r.hears(idOf("c"), "C1", theirs, now)
	r.own = plain(b.mailbox.at("a", b.after, 0))
	r.look(r.own, theirs, now)
}

// looks goes on for that long, while an answer takes way there and way back and c's copy lacks what lost says of each asking. It ends
// once is what a says of that copy, and answers how long that took.
func (b *besides) looks(long, way time.Duration, is fullness, lost func(asking int) uint64) (took time.Duration, got bool) {
	r, c := b.record, idOf("c")
	for n, from := 0, b.after; b.after-from <= long; b.after += closeEvery {
		if now := b.began.Add(b.after); b.after%lookEvery == 0 {
			b.regular(lost(n))
		} else if r.looksAt(c, now) || b.after%relookEvery == 0 && r.proving(c, now) {
			r.closerAsked[c] = question{at: now, own: copies(b.mailbox.at("a", b.after, 0), false)}
			b.answeredCloser(c, copies(b.mailbox.at("a", b.after+2*way, 0), false), copies(b.mailbox.at("c", b.after+way, lost(n)), false), now)
			n++
		}
		if r.told(pair{"S", c}) == is {
			return b.after - from, true
		}
	}
	return 0, false
}

func lacking(lost uint64) func(int) uint64 { return func(int) uint64 { return lost } }

// ONE ASKING THAT SHOWS ANOTHER MEMBER'S COPY WITH FEWER CALLS IT SHORT NO MORE THAN IT CALLS IT WHOLE: not where no other can tell, since
// mail is read all the while, and not where the next one that can shows another loss, or none.
//
// Mutation: take one asking; forget none once the copy held everything; or call a copy whole that nothing is said of.
func TestOneAskingThatShowsFewerDecidesNothing(t *testing.T) {
	t.Parallel()
	slow, quick, holdsMore := time.Second, 10*time.Millisecond, ^uint64(400)+1
	for name, tc := range map[string]struct {
		mailbox steadyMail
		way     time.Duration
		lost    map[int]uint64
		whole   bool
	}{
		"once, and no other can tell":             {mailbox: 40, way: slow, lost: map[int]uint64{60: 200}},
		"twice, and not the same":                 {mailbox: 40, way: slow, lost: map[int]uint64{10: 200, 20: 400}},
		"twice, and everything was there between": {mailbox: 40, way: quick, lost: map[int]uint64{0: 200, 2: 200}, whole: true},
		"twice, and it held more between":         {mailbox: 40, way: slow, lost: map[int]uint64{10: 200, 15: holdsMore, 20: 200}},
	} {
		b := besideC(tc.mailbox)
		if took, short := b.looks(time.Minute, tc.way, copyLacking, func(n int) uint64 { return tc.lost[n] }); short {
			t.Errorf("%s: called short after %v", name, took)
		}
		if is := b.record.proofs[pair{"S", idOf("c")}][b.record.self]; is.since.IsZero() == tc.whole {
			t.Errorf("%s: found whole once: %t, want %t", name, !is.since.IsZero(), tc.whole)
		}
	}
	b, once := besideC(40), func(asking int) uint64 { return map[int]uint64{0: 200}[asking] }
	b.looks(2*time.Second, quick, copyLacking, once)
	if took, short := b.looks(time.Minute, slow, copyLacking, once); short {
		t.Errorf("once, then everything was there, and once again when no other can tell: called short after %v", took)
	}
}

// A LOSS IS FOUND WITHIN ONE LOOK, where no mail comes as well as where it never rests. WHERE MORE IS DROPPED BETWEEN THE TWO COUNTS THAN IS
// LOST nobody can tell: the copy is called neither short nor whole until the answers are quicker.
//
// Mutation: ask for two different entries; take only copies that rest behind one entry; or take what was dropped meanwhile for a loss.
func TestALossShowsWhileMailComes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mailbox steadyMail
		lost    uint64
	}{
		"no mail": {0, 3}, "2 letters a second": {2, 3}, "40 a second": {40, 3}, "40 a second, and one is lost": {40, 1},
	} {
		if took, short := besideC(tc.mailbox).looks(time.Minute, 5*time.Millisecond, copyLacking, lacking(tc.lost)); !short || took > closeFor+relookEvery {
			t.Errorf("%s: called short: %t, after %v; want it within one look", name, short, took)
		}
	}
	b := besideC(40)
	if took, short := b.looks(3*time.Minute, time.Second, copyLacking, lacking(3)); short {
		t.Errorf("with answers that take two seconds it is called short after %v, want it left open", took)
	}
	if is := b.record.proofs[pair{"S", idOf("c")}]; len(is) > 0 || b.record.told(pair{"S", idOf("c")}) == copyWhole {
		t.Errorf("with answers that take two seconds it counts as %q, with the proofs %+v; want neither", b.record.told(pair{"S", idOf("c")}), is)
	}
	if took, short := b.looks(2*time.Minute, 5*time.Millisecond, copyLacking, lacking(3)); !short {
		t.Errorf("once they are quick it isn't called short within %v", took)
	}
}

// A LOSS THAT SHRINKS IS STILL ONE: what a copy lacks is read at the others one after the other, and dropped there alone. Until that is
// seen twice the copy counts as not compared, so nobody is let go for it.
//
// Mutation: ask for the same number twice; or let a stop go by what one asking showed.
func TestALossThatIsReadAwayIsStillOne(t *testing.T) {
	t.Parallel()
	b, c := besideC(4), pair{"S", idOf("c")}
	readAway := func(asking int) uint64 { return 45 - min(45, uint64(asking)) }
	open := func(when string, want bool) {
		r, lacks := b.record, []pair{}
		if r.told(c) == copyLacking {
			lacks = append(lacks, c) // As [record.lookAtOthers] has it.
		}
		if got := r.uncompared(comparison{whole: map[pair]bool{}}, lacks, r.own, b.began); slices.Contains(got, c) != want {
			t.Errorf("%s the copies that aren't compared are %v, with c's among them: %t", when, got, want)
		}
	}
	if took, short := b.looks(closeFor/2, 5*time.Millisecond, copyLacking, readAway); short {
		t.Fatalf("called short after %v, want a whole look", took)
	}
	open("half a look on", true)
	left := func(asking int) uint64 { return readAway(asking + int(closeFor/closeEvery)/2) }
	if took, short := b.looks(closeFor, 5*time.Millisecond, copyLacking, left); !short {
		t.Errorf("a copy whose lacking letters are read one after the other isn't called short within %v", took)
	}
	open("once it is called short", false)
}

// A LOSS GOES DOWN BY WHAT IS DROPPED, and each drop is an entry of the log. One that grew, or went down by more, is another that only this
// asking shows. So is one in another history of the log.
//
// Mutation: leave out any of the conditions.
func TestWhichTwoAskingsShowOneLoss(t *testing.T) {
	t.Parallel()
	of, now := versus{pair{"S", idOf("c")}, idOf("a")}, time.Now()
	for name, tc := range map[string]struct {
		then  span
		after time.Duration
		want  bool
	}{
		"as much, an entry on":               {span{5, 5, 101, 1, true, false}, closeEvery, true},
		"less by as many as the entries":     {span{2, 2, 103, 1, true, false}, closeEvery, true},
		"less by more than the entries":      {span{2, 2, 102, 1, true, false}, closeEvery, false},
		"more":                               {span{6, 9, 103, 1, true, false}, closeEvery, false},
		"at least as much":                   {span{5, 9, 103, 1, true, false}, closeEvery, true},
		"as much behind the same entry":      {span{5, 5, 100, 1, true, false}, closeEvery, false},
		"that, and a drop would be through":  {span{5, 5, 100, 1, true, false}, dropsWithin, true},
		"as much, the log in another term":   {span{5, 5, 101, 2, true, false}, closeEvery, false},
		"nothing that can be told":           {span{0, 5, 101, 1, true, false}, closeEvery, false},
		"nothing that is said where it goes": {span{}, closeEvery, false},
	} {
		r := recordOf("a")
		r.loses(of, span{5, 5, 100, 1, true, false}, now)
		if r.fewer[of].again {
			t.Fatal("one asking decides")
		}
		if r.loses(of, tc.then, now.Add(tc.after)); r.fewer[of].again != tc.want {
			t.Errorf("after one that showed five: %s: a loss: %t, want %t", name, r.fewer[of].again, tc.want)
		}
	}
}

// WHAT CALLS A COPY SHORT ENDS WITHOUT A PAUSE IN THE MAIL: once it holds everything it is whole by two looks half a minute apart, though the two
// copies never rest behind one entry.
//
// Mutation: take a copy for whole only where the two met.
func TestACopyCalledShortIsWholeAgainWhileMailComes(t *testing.T) {
	t.Parallel()
	for _, mailbox := range []steadyMail{0, 2, 40} {
		b := besideC(mailbox)
		if _, short := b.looks(time.Minute, 15*time.Millisecond, copyLacking, lacking(3)); !short {
			t.Fatalf("at %d letters a second it is never called short", mailbox)
		}
		if took, whole := b.looks(3*time.Minute, 15*time.Millisecond, copyWhole, lacking(0)); !whole || took > time.Minute {
			t.Errorf("at %d letters a second it is whole again: %t, after %v; want it within a minute", mailbox, whole, took)
		}
	}
}

// WHAT A COPY LACKS IS SAID BY THE LOG: at most all that came since the other was counted and isn't there, at least what that one didn't
// drop itself meanwhile. Nothing is said where the log doesn't tell which count came first.
//
// Mutation: leave out any of the conditions.
func TestWhatACopyLacksByTheLog(t *testing.T) {
	t.Parallel()
	at := func(member string, msgs, first, last, least, most uint64) streamCopy {
		return with(mail(member, msgs), func(c *streamCopy) { c.first, c.last, c.least, c.most = first, last, least, most })
	}
	before, after := at("a", 100, 1, 1000, 50, 50), at("a", 103, 3, 1005, 58, 58)
	for name, tc := range map[string]struct {
		c, before, after streamCopy
		want             span
	}{
		"everything, and nothing dropped":        {at("c", 103, 1, 1003, 53, 53), before, after, span{0, 0, 53, 1, true, false}},
		"two gone, and as many dropped after":    {at("c", 101, 3, 1003, 55, 55), before, after, span{0, 2, 55, 1, true, false}},
		"five gone, and two dropped after":       {at("c", 98, 3, 1003, 55, 55), before, after, span{3, 5, 55, 1, true, false}},
		"five gone behind one entry":             {at("c", 95, 1, 1000, 50, 50), before, after, span{5, 5, 50, 1, true, false}},
		"the second count is behind":             {at("c", 98, 3, 1003, 55, 59), before, after, span{0, 5, 59, 1, true, false}},
		"the second count is of more":            {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.msgs = 106 }), span{0, 5, 55, 1, true, false}},
		"the second count is of another group":   {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.group = "S-2" }), span{0, 5, 55, 1, true, false}},
		"it is behind the first count":           {at("c", 98, 3, 1003, 49, 55), before, after, span{}},
		"it goes less far than the first count":  {at("c", 99, 1, 999, 50, 50), before, after, span{}},
		"nobody knows where the first one stood": {at("c", 98, 3, 1003, 55, 55), with(before, func(c *streamCopy) { c.least, c.most = 0, 0 }), after, span{}},
		"it holds more":                          {at("c", 104, 1, 1003, 53, 53), before, after, span{0, 0, 53, 1, false, true}},
		"as many, but other ones":                {at("c", 103, 2, 1003, 53, 53), before, after, span{}},
		"a log that ends in another term":        {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.ends = 2 }), before, after, span{}},
		"the second count's log does":            {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.ends = 2 }), span{0, 5, 55, 1, true, false}},
		"nobody knows where the logs end":        {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.ends = 0 }), with(before, func(c *streamCopy) { c.ends = 0 }), after, span{}},
		"another group":                          {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.group = "S-2" }), before, after, span{}},
		"other consumers":                        {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.readers = "q" }), before, after, span{}},
		"nobody knows the consumers":             {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.readers = "" }), with(before, func(c *streamCopy) { c.readers = "" }), after, span{}},
	} {
		if got := tc.c.lacks(tc.before, tc.after); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// WHAT AN ASKING SHOWED OF A COPY IS FORGOTTEN WITH ITS SERVER, which takes on what it missed when it starts, and with the stream.
//
// Mutation: keep it past either.
func TestALossSeenOnceEndsWithTheServer(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(r *record){
		"its server started again": func(r *record) { r.startedAnew(idOf("c")) },
		"the stream is gone":       func(r *record) { r.forget(map[string]streamCopy{}) },
	} {
		b := besideC(40)
		b.looks(closeEvery, time.Second, copyLacking, lacking(200))
		if len(b.record.fewer) != 1 {
			t.Fatalf("after one asking that showed a loss %d are kept, want 1", len(b.record.fewer))
		}
		if ends(b.record); len(b.record.fewer) != 0 {
			t.Errorf("once %s %d are kept, want none", name, len(b.record.fewer))
		}
	}
}

// A COPY THAT IS HELD AGAINST A THIRD MEMBER'S, since this one's is short, is held against what that one said last to a closer look:
// a regular answer doesn't tell where in the log it was counted.
//
// Mutation: go by the regular answer.
func TestAThirdCopyIsHeldAgainstTheCloserCount(t *testing.T) {
	t.Parallel()
	r, c, began := recordOf("a"), pair{"S", idOf("c")}, time.Now()
	r.runs[c.member] = run{crashed: true, began: began}
	regular := with(mail("b", 990), func(c *streamCopy) { c.place, c.readers, c.least, c.most, c.ends = place{}, "", 0, 0, 0 })
	r.counted[idOf("b")] = copies(mail("b", 990), false)
	for d := time.Duration(0); d <= closeFor; d += closeEvery {
		r.weighs(c, mail("c", 982), regular, regular, began.Add(d))
	}
	if got := r.told(c); got != copyLacking || r.lacked[c].Missing != 8 {
		t.Errorf("beside b's copy, which holds eight more behind the same entry, c's counts as %q, lacking %d; want it short of 8", got, r.lacked[c].Missing)
	}
}

// WHILE NOBODY CAN TELL OF A COPY WHETHER IT LACKS LETTERS IT GETS NO READERS, who would step over them: neither from a member whose
// own copy stands still nor where the server chooses. And no lead, and nobody who wants to stop takes it for one that holds them too.
//
// Mutation: give it the readers unless it is called short; refuse them to a bucket's copy too; or take a copy that nobody can tell of
// as compared.
func TestACopyInDoubtGetsNoLead(t *testing.T) {
	t.Parallel()
	b, p := besideC(40), pair{"S", idOf("c")}
	r, whole := b.record, idOf("b")
	if took, short := b.looks(3*time.Minute, time.Second, copyLacking, lacking(3)); short {
		t.Fatalf("called short after %v, want it left open", took)
	}
	now, theirs := b.began.Add(b.after), copies(b.mailbox.at("c", b.after, 3), false)
	r.hears(p.member, "C1", theirs, now)
	if hand, _ := r.look(copies(b.mailbox.at("a", b.after, 0), true), theirs, now); len(hand)+len(r.giveUp(now)) > 0 {
		t.Errorf("a whole copy's leads are given up: %+v", hand)
	}
	if got := r.uncompared(comparison{whole: map[pair]bool{}}, nil, r.own, b.began); !slices.Contains(got, p) {
		t.Errorf("whoever wants to stop is told that %v aren't compared, want c's among them", got)
	}
	still := copies(stopped(b.mailbox.at("a", b.after, 0)), true)
	for _, before := range []time.Duration{0, 100 * time.Millisecond, time.Second, 5 * time.Second} {
		r.hears(whole, "B1", copies(b.mailbox.at("b", b.after-before, 0), false), now)
		if got := r.leaves(p.member, still, theirs, false, now); len(got) > 0 {
			t.Errorf("c gets the readers of %v, where b was counted %v before it", got, before)
		}
		if got := r.leaves(whole, still, r.said[whole].copies, true, now); len(got) > 0 {
			t.Errorf("the server chooses who gets the readers of %v, where b was counted %v before c", got, before)
		}
		if got := r.leaves(whole, still, r.said[whole].copies, false, now); !slices.Equal(got, []string{"S"}) {
			t.Errorf("b, whose copy is whole, gets the readers of %v, want S", got)
		}
	}
	// A bucket's count says it all, so there is no such doubt about it.
	bucket := func(member string) streamCopy { return held(member, 100, 1, 100) }
	r = recordOf("a")
	r.runs[p.member] = run{crashed: true, began: now}
	r.hears(p.member, "C1", copies(bucket("c"), false), now)
	if got := r.leaves(p.member, copies(stopped(bucket("a")), true), r.said[p.member].copies, false, now); !slices.Equal(got, []string{"S"}) {
		t.Errorf("c gets the readers of %v where S is a bucket, want S", got)
	}
}
