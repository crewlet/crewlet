package shortcopy

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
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
		return copies(with(c, func(c *streamCopy) { c.place, c.least, c.most = place{}, 0, 0 }), false)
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
// Mutation: take one asking; forget none once the copy held everything, or once it met the other; or call a copy whole that nothing is said of.
func TestOneAskingThatShowsFewerDecidesNothing(t *testing.T) {
	t.Parallel()
	slow, quick := time.Second, 10*time.Millisecond
	for name, tc := range map[string]struct {
		mailbox steadyMail
		way     time.Duration
		lost    map[int]uint64
		whole   bool
	}{
		"once, and no other can tell":             {mailbox: 40, way: slow, lost: map[int]uint64{60: 200}},
		"twice, and not the same":                 {mailbox: 40, way: slow, lost: map[int]uint64{10: 200, 20: 400}},
		"twice, and everything was there between": {mailbox: 40, way: quick, lost: map[int]uint64{0: 200, 2: 200}},
		"never, and the two meet":                 {mailbox: 2, way: quick, whole: true},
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
	b = besideC(2)
	b.looks(2*time.Second, quick, copyLacking, once)
	if r := b.record; r.proofs[pair{"S", idOf("c")}][r.self].since.IsZero() || len(r.fewer) > 0 {
		t.Errorf("once, and then the two met: the loss is still noted in %d, with the proofs %+v", len(r.fewer), r.proofs)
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

// WHAT CALLS A COPY SHORT ENDS WHILE SOME MAIL COMES: once it holds everything it is whole by two looks half a minute apart, where the two copies
// met behind one entry.
//
// Mutation: take no look for one that met the other.
func TestACopyCalledShortIsWholeAgainWhileMailComes(t *testing.T) {
	t.Parallel()
	for _, mailbox := range []steadyMail{0, 2} {
		b := besideC(mailbox)
		if _, short := b.looks(time.Minute, 15*time.Millisecond, copyLacking, lacking(3)); !short {
			t.Fatalf("at %d letters a second it is never called short", mailbox)
		}
		if took, whole := b.looks(3*time.Minute, 15*time.Millisecond, copyWhole, lacking(0)); !whole || took > time.Minute {
			t.Errorf("at %d letters a second it is whole again: %t, after %v; want it within a minute", mailbox, whole, took)
		}
	}
}

// NO COUNT PROVES A COPY WHOLE THAT DIDN'T MEET ANOTHER. A member that crashed may still hold letters read long ago, and as many as it lacks
// and the others dropped meanwhile. Then it holds what the other one had and all that was written since, twice here, half a minute apart.
//
// Mutation: call it whole by the log again.
func TestLettersReadLongAgoDoNotMakeACopyWhole(t *testing.T) {
	t.Parallel()
	r, c, began := recordOf("a"), pair{"S", idOf("c")}, time.Now()
	r.runs[c.member] = run{crashed: true, began: began}
	at := func(member string, msgs, last, entry uint64) streamCopy {
		return with(mail(member, msgs), func(c *streamCopy) {
			c.last, c.place, c.least, c.most = last, place{1, entry}, entry, entry
		})
	}
	// c lacks three, and holds thirty that were read. Between the two counts 28 came and 27 were read, and then 24 and 21.
	for _, is := range []struct {
		after        time.Duration
		mine, theirs streamCopy
	}{
		{0, at("a", 209, 2286, 5361), at("c", 237, 2314, 5416)},
		{34 * time.Second, at("a", 212, 3699, 8184), at("c", 236, 3723, 8229)},
	} {
		if by := is.theirs.lacks(is.mine, is.mine); !by.tells || by.most > 0 {
			t.Fatalf("after %v it lacks %+v by the log, want nothing at most", is.after, by)
		}
		r.weighs(c, is.theirs, is.mine, is.mine, began.Add(is.after))
	}
	if got := r.told(c); got == copyWhole || len(r.proofs[c]) > 0 {
		t.Errorf("a copy that lacks three letters counts as %q, with the proofs %+v", got, r.proofs[c])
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
	hourOld := with(before, func(c *streamCopy) { c.firstAt = noon.Add(-time.Hour) })
	for name, tc := range map[string]struct {
		c, before, after streamCopy
		want             span
	}{
		"everything, and nothing dropped":        {at("c", 103, 1, 1003, 53, 53), before, after, span{0, 0, 53, 1, true, false}},
		"two gone, and as many dropped after":    {at("c", 101, 3, 1003, 55, 55), before, after, span{0, 2, 55, 1, true, false}},
		"five gone, and two dropped after":       {at("c", 98, 3, 1003, 55, 55), before, after, span{3, 5, 55, 1, true, false}},
		"five gone behind one entry":             {at("c", 95, 1, 1000, 50, 50), before, after, span{5, 5, 50, 1, true, false}},
		"two of five may be too old":             {anHour(at("c", 98, 3, 1003, 55, 55)), hourOld, after, span{1, 5, 55, 1, true, false}},
		"two of five behind one entry may be":    {anHour(at("c", 95, 3, 1000, 50, 50)), hourOld, after, span{3, 5, 50, 1, true, false}},
		"the second count is behind":             {at("c", 98, 3, 1003, 55, 59), before, after, span{0, 5, 59, 1, true, false}},
		"the second count is of more":            {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.msgs = 106 }), span{0, 5, 55, 1, true, false}},
		"the second count is of another group":   {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.group = "S-2" }), span{0, 5, 55, 1, true, false}},
		"it is behind the first count":           {at("c", 98, 3, 1003, 49, 55), before, after, span{}},
		"it goes less far than the first count":  {at("c", 99, 1, 999, 50, 50), before, after, span{}},
		"nobody knows where the first one stood": {at("c", 98, 3, 1003, 55, 55), with(before, func(c *streamCopy) { c.least, c.most = 0, 0 }), after, span{}},
		"it holds more":                          {at("c", 104, 1, 1003, 53, 53), before, after, span{0, 0, 53, 1, false, true}},
		"as many, but other ones":                {at("c", 103, 2, 1003, 53, 53), before, after, span{}},
		"as many behind one entry":               {sized(at("c", 100, 1, 1000, 50, 50), 5000), sized(before, 5000), after, span{0, 0, 50, 1, true, false}},
		"as many behind one entry, other bytes":  {sized(at("c", 100, 1, 1000, 50, 50), 5001), sized(before, 5000), after, span{}},
		"a log that ends in another term":        {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.ends = 2 }), before, after, span{}},
		"the second count's log does":            {at("c", 98, 3, 1003, 55, 55), before, with(after, func(c *streamCopy) { c.ends = 2 }), span{0, 5, 55, 1, true, false}},
		"nobody knows where the logs end":        {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.ends = 0 }), with(before, func(c *streamCopy) { c.ends = 0 }), after, span{}},
		"another group":                          {with(at("c", 98, 3, 1003, 55, 55), func(c *streamCopy) { c.group = "S-2" }), before, after, span{}},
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
	regular := with(mail("b", 990), func(c *streamCopy) { c.place, c.least, c.most, c.ends = place{}, 0, 0, 0 })
	r.counted[idOf("b")] = map[string]lastCount{"S": {mail("b", 990), began}}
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
	r.hears(whole, "B1", copies(bucket("b"), false), now)
	r.hears(p.member, "C1", copies(bucket("c"), false), now)
	if got := r.leaves(p.member, copies(stopped(bucket("a")), true), r.said[p.member].copies, false, now); !slices.Equal(got, []string{"S"}) {
		t.Errorf("c gets the readers of %v where S is a bucket, want S", got)
	}
}

// THE LEAD OF A MAILBOX GOES ONCE TWO ASKINGS SHOWED BY THE LOG THAT THIS MEMBER'S COPY LACKS LETTERS, to a copy in no doubt. Whoever
// leads is whose state a member that starts takes on, so until then a restart of the whole one costs the letters for good. Where nothing
// is lost none shows a loss, however much is read while an answer is on its way.
//
// Mutation: move it after one asking, or only after a minute; to a copy in doubt; by the count after the answer; or forget no loss once
// the copy held everything.
func TestAMailboxesLeadGoesByTheLog(t *testing.T) {
	t.Parallel()
	quick, slow, always := 5*time.Millisecond, time.Second, func(int) bool { return true }
	for name, tc := range map[string]struct {
		mailbox steadyMail
		way     time.Duration
		lost    uint64
		when    func(asking int) bool
		crashed bool
		// want is the asking that moves it, -1 for none of the forty.
		want int
	}{
		"2 letters a second":                      {mailbox: 2, way: quick, lost: 3, when: always, want: 1},
		"40 a second":                             {mailbox: 40, way: quick, lost: 1, when: always, want: 1},
		"more lost than read meanwhile":           {mailbox: 40, way: slow, lost: 200, when: always, want: 1},
		"more read meanwhile than lost":           {mailbox: 40, way: slow, lost: 3, when: always, want: -1},
		"no mail, and a drop may be on its way":   {mailbox: 0, way: quick, lost: 3, when: always, want: int(dropsWithin / closeEvery)},
		"once":                                    {mailbox: 40, way: quick, lost: 3, when: func(n int) bool { return n == 7 }, want: -1},
		"twice, and everything was there between": {mailbox: 40, way: quick, lost: 3, when: func(n int) bool { return n == 7 || n == 9 }, want: -1},
		"to a copy in doubt":                      {mailbox: 40, way: quick, lost: 3, when: always, crashed: true, want: -1},
		"nothing lost, 2 a second":                {mailbox: 2, way: slow, when: always, want: -1},
		"nothing lost, 40 a second":               {mailbox: 40, way: slow, when: always, want: -1},
	} {
		r, p, began, got := recordOf("a"), pair{"S", idOf("b")}, time.Now(), -1
		r.runs[p.member] = run{crashed: tc.crashed, began: began}
		for n := 0; n < 40 && got < 0; n++ {
			at, lost := time.Second+time.Duration(n)*closeEvery, uint64(0)
			if tc.when(n) {
				lost = tc.lost
			}
			mine := with(tc.mailbox.at("a", at+2*tc.way, lost), func(c *streamCopy) { c.leads = true })
			hand, lacks := r.lacksCloser(p, mine, tc.mailbox.at("a", at, lost), tc.mailbox.at("b", at+tc.way, 0), began.Add(at))
			if lacks && lost == 0 {
				t.Errorf("%s: found short at asking %d, and nothing is lost", name, n)
			}
			if len(hand) > 0 {
				got = n
			}
		}
		if got != tc.want {
			t.Errorf("%s: the lead goes at asking %d, want %d", name, got, tc.want)
		}
	}
}

// WHERE BOTH COPIES STOOD BEHIND ONE ENTRY WHATEVER THIS MEMBER'S HAS FEWER IS TAKEN FOR LOST, though as many were read since the
// question: once a second asking shows it too its consumers go, and the lead with them. To a copy in doubt neither goes by that, for that
// one may hold letters that nobody waits for.
//
// Mutation: leave the later count out; give the consumers up at the first asking, or beside a copy in doubt; or keep them.
func TestACountBehindOneEntryShowsALossToo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost    uint64
		crashed bool
		// want is the asking that gives the consumers up, -1 for none of the forty.
		want int
	}{
		"one lost":                      {lost: 1, want: 1},
		"one lost, beside one in doubt": {lost: 1, crashed: true, want: -1},
		"nothing lost":                  {want: -1},
	} {
		r, mailbox, p, began, got := recordOf("a"), steadyMail(40), pair{"S", idOf("b")}, time.Now(), -1
		var last time.Time
		r.runs[p.member] = run{crashed: tc.crashed, began: began}
		for n := 0; n < 40 && got < 0; n++ {
			at := time.Second + time.Duration(n)*closeEvery
			later := at + 100*time.Millisecond
			last = began.Add(later)
			mine := with(mailbox.at("a", later, tc.lost), func(c *streamCopy) { c.leads = true })
			hand, lacks := r.lacksCloser(p, mine, mailbox.at("a", at, tc.lost), mailbox.at("b", later, 0), last)
			if lacks != (len(hand) > 0) {
				t.Errorf("%s: at asking %d the consumers go: %v, and the lead: %+v, want both or neither", name, n, lacks, hand)
			}
			if lacks {
				got = n
			}
		}
		if got != tc.want || (len(r.giveUp(last)) > 0) != (tc.want >= 0) {
			t.Errorf("%s: the consumers go at asking %d, want %d", name, got, tc.want)
		}
	}
}

// WHERE EVERY COPY IS IN DOUBT, as after a crash of all, THE READERS GO ALL THE SAME, to one not found short: this member's own stands
// still and meets none, so the doubt may never end, and their mail would wait for good. So too where the one in no doubt wouldn't get
// them: it is away, stands still itself, is of another group or not counted in this one, or lacks letters. And past settledFor.
//
// Mutation: pass every copy in doubt over; wait for one in no doubt that wouldn't get them; or wait for longer.
func TestReadersWaitForNoDoubtThatMayNeverEnd(t *testing.T) {
	t.Parallel()
	whole, other := idOf("b"), idOf("c")
	for name, tc := range map[string]struct {
		crashed, away, still, short, fewer bool
		// but changes b's and c's copy, and waited is for how long a's stands still.
		but    func(b, c *streamCopy)
		waited time.Duration
		// named is who gets them by name, and chosen whether they go where the server chooses.
		named  []peerID
		chosen bool
	}{
		"b is in no doubt":              {named: []peerID{whole}},
		"all crashed":                   {crashed: true, named: []peerID{whole, other}, chosen: true},
		"all crashed, and c's is short": {crashed: true, short: true, named: []peerID{whole}},
		"b is away":                     {away: true, named: []peerID{other}, chosen: true},
		"b's stands still too":          {still: true, named: []peerID{other}, chosen: true},
		"b's shows fewer than c's":      {fewer: true, named: []peerID{other}},
		"b's is of another group":       {but: func(b, _ *streamCopy) { b.group = "S-2" }, named: []peerID{other}, chosen: true},
		"b isn't counted in the group":  {but: func(_, c *streamCopy) { c.members = ids("a", "c") }, named: []peerID{whole, other}, chosen: true},
		"not for two minutes yet":       {waited: settledFor - time.Second, named: []peerID{whole}},
		"for two minutes":               {waited: settledFor, named: []peerID{whole, other}, chosen: true},
	} {
		b := besideC(40)
		r, now := b.record, b.began.Add(b.after)
		r.runs[whole] = run{crashed: tc.crashed, began: b.began}
		of, seen, lost := b.mailbox.at("b", b.after, 0), now, uint64(0)
		if tc.fewer {
			of = b.mailbox.at("b", b.after, 300)
		}
		if tc.still {
			of = stopped(of)
		}
		if tc.waited > 0 {
			r.still["S"] = now.Add(-tc.waited)
		}
		if tc.away {
			seen = now.Add(-2 * freshFor)
		}
		if tc.short {
			lost = 300
		}
		theirs := b.mailbox.at("c", b.after, lost)
		if tc.but != nil {
			tc.but(&of, &theirs)
		}
		r.hears(whole, "B1", copies(of, false), seen)
		r.hears(other, "C1", copies(theirs, false), now)
		mine := copies(stopped(b.mailbox.at("a", b.after, 0)), true)
		var named []peerID
		for _, member := range []peerID{whole, other} {
			if member == whole && tc.away {
				continue // It answers nobody, so nobody asks.
			}
			if len(r.leaves(member, mine, r.said[member].copies, false, now)) > 0 {
				named = append(named, member)
			}
		}
		if !slices.Equal(named, tc.named) {
			t.Errorf("%s: the readers go to %v, want %v", name, named, tc.named)
		}
		if chosen := len(r.leaves(other, mine, r.said[other].copies, true, now)) > 0; chosen != tc.chosen {
			t.Errorf("%s: they go where the server chooses: %v, want %v", name, chosen, tc.chosen)
		}
	}
}

// READERS THAT WENT TO A COPY IN DOUBT, WHILE NONE WAS IN NO DOUBT, STAY THERE once another is proven whole: theirs is written, and
// nothing says that it is short. Only what this member still leads goes to the proven one then, so nobody goes back and forth.
//
// Mutation: have a member give up its readers for its own doubt; or go on handing them to the one in doubt.
func TestReadersStayWhereTheyWentOnceAnotherIsProven(t *testing.T) {
	t.Parallel()
	b := besideC(40)
	now, whole, other := b.began.Add(b.after), idOf("b"), idOf("c")
	count := func(member string, own bool) map[string]streamCopy {
		return copies(b.mailbox.at(member, b.after, 0), own)
	}
	here, there := b.record, recordOf("c")
	for _, r := range []*record{here, there} {
		for _, member := range []peerID{idOf("a"), whole, other} {
			r.runs[member] = run{crashed: true, began: b.began}
		}
		r.hears(whole, "B1", count("b", false), now)
	}
	here.hears(other, "C1", count("c", false), now)
	mine := copies(stopped(b.mailbox.at("a", b.after, 0)), true)
	goes := func(member peerID) bool {
		return len(here.leaves(member, mine, here.said[member].copies, false, now)) > 0
	}
	if !goes(whole) || !goes(other) {
		t.Errorf("while nobody is in no doubt the readers go to b: %v, and to c: %v, want both", goes(whole), goes(other))
	}
	for _, r := range []*record{here, there} {
		r.proofs[pair{"S", whole}] = map[peerID]proof{other: {since: now.Add(-time.Hour), last: now}}
		if is := r.doubtOf("S", whole); is != doubtNone {
			t.Fatalf("b's copy is in doubt %v once it is proven, want in none", is)
		}
	}
	if !goes(whole) || goes(other) {
		t.Errorf("once b is proven what is left here goes to b: %v, and to c: %v, want b alone", goes(whole), goes(other))
	}
	there.look(count("c", true), count("b", false), now)
	if left := append(there.giveUp(now), there.leaves(whole, count("c", true), count("b", false), false, now)...); len(left) > 0 {
		t.Errorf("c gives up the readers of %v that went to it, want none", left)
	}
}

// A MEMBER WHOSE OWN LIST OF STREAMS STOPPED TOO KEEPS ITS READERS WHILE ONE COPY IS IN DOUBT BESIDE ONE IN NONE, for its server chooses
// who gets them. Its restart, the remedy its alarm names, ends that before the doubt or settledFor does: with the list written again it
// names who gets them, the one in no doubt, also where the stream itself isn't written yet.
//
// Mutation: let the server choose while a copy is in doubt beside one in none; or take every stop for one of the list.
func TestARestartFreesTheReadersThatADoubtKept(t *testing.T) {
	t.Parallel()
	b := besideC(40)
	now, whole, doubted := b.began.Add(b.after), idOf("b"), idOf("c")
	still := copies(stopped(b.mailbox.at("a", b.after, 0)), true)
	b.record.hears(whole, "B1", copies(b.mailbox.at("b", b.after, 0), false), now)
	b.record.hears(doubted, "C1", copies(b.mailbox.at("c", b.after, 3), false), now)
	goes := func(stops ...stoppedwrites.Stop) (to []peerID) {
		_, unlisted := stoppedOf(stops)
		for _, member := range []peerID{whole, doubted} {
			if len(b.record.leaves(member, still, b.record.said[member].copies, unlisted, now)) > 0 {
				to = append(to, member)
			}
		}
		return to
	}
	stream, list := stoppedwrites.Stop{Scope: stoppedwrites.Stream, Stream: "S"}, stoppedwrites.Stop{Scope: stoppedwrites.Metadata}
	if to := goes(stream, list); len(to) > 0 {
		t.Errorf("before the restart the readers go to %v, want nobody while the server chooses", to)
	}
	if to := goes(stream); !slices.Equal(to, []peerID{whole}) {
		t.Errorf("after the restart the readers go to %v, want b, whose copy is in no doubt", to)
	}
}

// WHAT THE OTHER HOLDS BEYOND ALL THAT THIS MEMBER'S COPY HAD AND ALL THAT CAME SINCE IS TAKEN FOR LOST HERE. What was dropped here
// meanwhile may be lost too. Where the logs can't be held against each other nothing is said, and without a later count only the least.
//
// Mutation: leave out any of the conditions, or what was written or dropped meanwhile.
func TestWhatTheOwnCopyLacksByTheLog(t *testing.T) {
	t.Parallel()
	at := func(member string, msgs, first, last, least, most uint64) streamCopy {
		return with(mail(member, msgs), func(c *streamCopy) { c.first, c.last, c.least, c.most = first, last, least, most })
	}
	before, other, after := at("a", 100, 1, 1000, 50, 50), at("b", 105, 1, 1003, 53, 54), at("a", 101, 3, 1005, 58, 58)
	in := func(c streamCopy, change func(c *streamCopy)) streamCopy { return with(c, change) }
	old := func(c streamCopy, age time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.firstAt = noon.Add(-age) })
	}
	from := func(c streamCopy, first uint64) streamCopy {
		return anHour(with(c, func(c *streamCopy) { c.first = first }))
	}
	least := span{2, 105, 54, 1, true, false}
	for name, tc := range map[string]struct {
		before, other, after streamCopy
		want                 span
	}{
		"two, and four dropped here meanwhile":  {before, other, after, span{2, 6, 54, 1, true, false}},
		"the other dropped more than is lost":   {before, at("b", 102, 1, 1003, 53, 54), after, span{0, 3, 54, 1, true, false}},
		"nothing, and nothing was dropped here": {before, at("b", 103, 1, 1003, 53, 54), at("a", 105, 1, 1005, 58, 58), span{0, 0, 54, 1, true, false}},
		"fewer there":                           {before, at("b", 90, 1, 1003, 53, 54), at("a", 105, 1, 1005, 58, 58), span{0, 0, 54, 1, true, false}},
		"the later count is behind":             {before, other, in(after, func(c *streamCopy) { c.least = 53 }), least},
		"the later count goes less far":         {before, other, in(after, func(c *streamCopy) { c.last = 1002 }), least},
		"the later count is of another group":   {before, other, in(after, func(c *streamCopy) { c.group = "S-2" }), least},
		"the later count's log is another":      {before, other, in(after, func(c *streamCopy) { c.ends = 2 }), least},
		"two that may be too old":               {from(before, 3), old(other, time.Hour), after, span{0, 6, 54, 1, true, false}},
		"one of them may be":                    {from(before, 2), old(other, time.Hour), after, span{1, 6, 54, 1, true, false}},
		"neither is old enough":                 {from(before, 3), old(other, time.Hour-expiryMargin-time.Second), after, span{2, 6, 54, 1, true, false}},
		"two behind one entry may be":           {before, old(at("b", 103, 1, 1005, 58, 58), time.Hour), anHour(after), span{0, 2, 58, 1, true, false}},
		"behind one entry":                      {before, at("b", 103, 1, 1005, 58, 58), after, span{2, 2, 58, 1, true, false}},
		"the other may be behind":               {before, at("b", 103, 1, 1005, 57, 58), after, span{0, 2, 58, 1, true, false}},
		"the later count goes further":          {before, at("b", 103, 1, 1004, 58, 58), after, span{0, 3, 58, 1, true, false}},
		"filled meanwhile":                      {before, other, in(after, func(c *streamCopy) { c.msgs = 106 }), least},
		"the other is behind":                   {before, in(other, func(c *streamCopy) { c.least = 49 }), after, span{}},
		"the other goes less far":               {before, in(other, func(c *streamCopy) { c.last = 999 }), after, span{}},
		"nobody knows where this one stood":     {in(before, func(c *streamCopy) { c.least, c.most = 0, 0 }), other, after, span{}},
		"another group":                         {before, in(other, func(c *streamCopy) { c.group = "S-2" }), after, span{}},
		"a log that ends in another term":       {before, in(other, func(c *streamCopy) { c.ends = 2 }), after, span{}},
		"nobody knows where the logs end":       {in(before, func(c *streamCopy) { c.ends = 0 }), in(other, func(c *streamCopy) { c.ends = 0 }), after, span{}},
	} {
		if got := tc.before.trails(tc.other, tc.after); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// anHour is c, counted at noon, in a mailbox that drops its letters after an hour, read or not.
func anHour(c streamCopy) streamCopy {
	return with(c, func(c *streamCopy) { c.at, c.keepsFor = noon, time.Hour })
}

// unread is such a mailbox that nobody reads, with a letter every so often from noon on, and none after until where that is set.
type unread struct{ every, until time.Duration }

// at is member's copy of it so long after noon, which drops what is too old so much late and lacks the letters lost.
func (u unread) at(member string, at, late time.Duration, lost ...uint64) streamCopy {
	c, upTo := anHour(mail(member, 0)), at
	if u.until > 0 {
		upTo = min(at, u.until)
	}
	c.at, c.last, c.first = noon.Add(at), uint64(upTo/u.every), 0
	c.least, c.most = c.last+1000, c.last+1000
	for n := uint64(1); n <= c.last; n++ {
		stored := time.Duration(n) * u.every
		if at-stored >= c.keepsFor+late || slices.Contains(lost, n) {
			continue
		}
		if c.msgs++; c.first == 0 {
			c.first, c.firstAt = n, noon.Add(stored)
		}
	}
	return c
}

// EACH SERVER DROPS WHAT IS TOO OLD BY ITS OWN CLOCK, AND THE LOG DOESN'T SAY SO: of two whole copies one has fewer letters for a moment,
// again and again while they grow too old one after the other. That is no loss, here or at another member. What is missing beyond those
// is one, and so is the first letter while it is younger.
//
// Mutation: leave the age out of any of the three; or say nothing at all once the first letter is too old.
func TestALetterThatGrewTooOldIsNotLost(t *testing.T) {
	t.Parallel()
	const late = 240 * time.Millisecond
	for name, tc := range map[string]struct {
		mailbox unread
		from    time.Duration
		lost    uint64
		short   bool
	}{
		"one every second":                {mailbox: unread{every: time.Second}, from: 2 * time.Hour},
		"ten a second":                    {mailbox: unread{every: 100 * time.Millisecond}, from: 65 * time.Minute},
		"and one in the middle is lost":   {mailbox: unread{every: time.Second}, from: 2 * time.Hour, lost: 5400, short: true},
		"the first is lost, and is young": {mailbox: unread{every: time.Second}, from: time.Hour - time.Minute, lost: 1, short: true},
		"the first is lost, and is old":   {mailbox: unread{every: time.Minute}, from: time.Hour + 57*time.Second, lost: 1},
	} {
		r, p, found, lead, there := recordOf("a"), pair{"S", idOf("b")}, 0, 0, 0
		var lost []uint64
		if tc.lost > 0 {
			lost = append(lost, tc.lost)
		}
		for n := range 40 {
			at := tc.from + time.Duration(n)*closeEvery
			here := func(after time.Duration) streamCopy {
				return with(tc.mailbox.at("a", at+after, 0, lost...), func(c *streamCopy) { c.leads = true })
			}
			other := tc.mailbox.at("b", at+5*time.Millisecond, late)
			hand, lacks := r.lacksCloser(p, here(10*time.Millisecond), here(0), other, noon.Add(at))
			if lacks {
				found++
			}
			lead += len(hand)
			if here(10*time.Millisecond).lacks(other, tc.mailbox.at("b", at+15*time.Millisecond, late)).least > 0 {
				there++
			}
		}
		if (found > 0) != tc.short || (lead > 0) != tc.short || (there > 0) != tc.short {
			t.Errorf("%s: of 40 askings %d give the readers up, %d the lead, and %d find the other member's copy short; want any: %t",
				name, found, lead, there, tc.short)
		}
	}
}

// WHAT THE AGE LIMIT TOOK HERE IT TAKES AT THE OTHER MEMBER TOO, moments later. So letters lost from the start of a copy are found though the
// other's grow too old one after the other, at either member, and where nothing new comes too, so that no entry of the log tells that the
// loss shrinks. A whole copy isn't called short however long it begins later than the other.
//
// Mutation: never end the excuse; end it by how long the copy has begun later; give the other no time for what is the first now; or let the
// loss that was seen stand as it was.
func TestTheOldestLettersLostAreFound(t *testing.T) {
	t.Parallel()
	const began = 2 * time.Hour
	var oldest, middle []uint64
	for n := range uint64(60) { // What grows too old within the minute after began.
		oldest = append(oldest, 3601+n)
	}
	for n := range uint64(5) {
		middle = append(middle, 5400+n)
	}
	always, rests := unread{every: time.Second}, unread{every: time.Second, until: began - time.Minute}
	for name, tc := range map[string]struct {
		mailbox     unread
		lost        []uint64
		late, other time.Duration // How much later than its limit the copy drops a letter, and the other one.
	}{
		"nothing lost":                             {mailbox: always, other: 2 * time.Second},
		"the oldest":                               {mailbox: always, lost: oldest, other: 2 * time.Second},
		"nothing lost, and nothing new":            {mailbox: rests, other: 2 * time.Second},
		"the oldest, and nothing new":              {mailbox: rests, lost: oldest, other: 2 * time.Second},
		"some in the middle, and begins with more": {mailbox: always, lost: middle, late: 2 * time.Second},
	} {
		for _, here := range []bool{true, false} {
			r, p, given, lead := recordOf("a"), pair{"S", idOf("b")}, 0, 0
			r.said[p.member] = report{came: noon.Add(began)}
			r.runs[p.member] = run{crashed: !here, began: noon.Add(began)}
			for after := time.Duration(0); after < 40*time.Second; after += closeEvery {
				at := func(member string, d time.Duration) streamCopy {
					if (member == "a") == here {
						return tc.mailbox.at(member, began+after+d, tc.late, tc.lost...)
					}
					return tc.mailbox.at(member, began+after+d, tc.other)
				}
				now := noon.Add(began + after)
				before, theirs, mine := at("a", 0), at("b", 5*time.Millisecond), at("a", 10*time.Millisecond)
				before.leads, mine.leads = true, true
				if !here {
					r.weighs(p, theirs, mine, before, now)
					continue
				}
				hand, lacks := r.lacksCloser(p, mine, before, theirs, now)
				if lead += len(hand); lacks {
					given++
				}
			}
			if here && ((given > 0) != (tc.lost != nil) || (lead > 0) != (tc.lost != nil)) {
				t.Errorf("%s: %d askings give the readers up, and %d the lead", name, given, lead)
			}
			if short := r.told(p) == copyLacking; !here && short != (tc.lost != nil) {
				t.Errorf("%s: the other member's copy is called short: %t", name, short)
			}
		}
	}
}

// A SERVER THAT STARTED ANEW GETS THE WHOLE TIME AGAIN for what grew too old, and so does a stream that is another one now.
//
// Mutation: leave the copies' first letters out of either.
func TestWhatShouldHaveGrownTooOldIsForgotten(t *testing.T) {
	t.Parallel()
	mailbox, at := unread{every: time.Second}, 2*time.Hour
	for name, forgets := range map[string]func(r *record){
		"the other server":   func(r *record) { r.startedAnew(idOf("b")) },
		"this copy's server": func(r *record) { r.startedAnew(idOf("a")) },
		"the stream":         func(r *record) { r.forget(nil) },
	} {
		r := recordOf("a")
		r.ages(versus{pair{"S", idOf("a")}, idOf("b")}, mailbox.at("a", at, 0), mailbox.at("b", at, 2*time.Second))
		if len(r.aging) != 1 {
			t.Fatalf("%d copies are noted to begin later, want 1", len(r.aging))
		}
		if forgets(r); len(r.aging) != 0 {
			t.Errorf("%s: %d copies are still noted to begin later", name, len(r.aging))
		}
	}
}

// A LOSS SEEN ONCE IS FORGOTTEN once as many letters grew too old at the other member: the next asking that shows one shows another.
//
// Mutation: keep it with nothing left of it.
func TestALossThatGrewTooOldIsForgotten(t *testing.T) {
	t.Parallel()
	mailbox, of := unread{every: time.Second}, versus{pair{"S", idOf("a")}, idOf("b")}
	for grown, want := range map[time.Duration]uint64{2 * time.Second: 1, 3 * time.Second: 0, 4 * time.Second: 0} {
		r := recordOf("a")
		r.fewer[of] = fewer{span: span{3, 3, 2000, 1, true, false}, since: noon, again: true}
		for _, at := range []time.Duration{2 * time.Hour, 2*time.Hour + grown} {
			r.ages(of, mailbox.at("a", at, 0), mailbox.at("b", at, 2*time.Second))
		}
		if is, kept := r.fewer[of]; kept != (want > 0) || is.least != want {
			t.Errorf("%v later a loss of three is kept: %t, as one of %d; want %d", grown, kept, is.least, want)
		}
	}
}

// WHAT IS READ AT THE OTHER MEMBER TAKES NOTHING OFF IT while the letter it held first isn't too old: a loss of a few letters in a mailbox
// in use would be forgotten between any two askings. Nor does what that one held none of, where it was empty for a moment.
//
// Mutation: take off all that the other's first letter moved by; take an empty copy's for one that is too old; or go by the time of the
// first letter it held once, and not of the one it held last.
func TestALossStandsWhileMailIsRead(t *testing.T) {
	t.Parallel()
	const at = 30 * time.Minute // Nothing is too old yet.
	mailbox, of := unread{every: time.Second}, versus{pair{"S", idOf("a")}, idOf("b")}
	read := []uint64{1, 2, 3, 4}
	empty := with(mailbox.at("b", at, 0), func(c *streamCopy) { c.msgs, c.first, c.firstAt = 0, 1, time.Time{} })
	for name, before := range map[string]streamCopy{"it held them all": mailbox.at("b", at, 0), "it was empty": empty} {
		r := recordOf("a")
		r.fewer[of] = fewer{span: span{3, 3, 2000, 1, true, false}, since: noon}
		r.ages(of, mailbox.at("a", at, 0, 1, 2, 3, 4, 5, 6), before)
		r.ages(of, mailbox.at("a", at+time.Second, 0, 1, 2, 3, 4, 5, 6), mailbox.at("b", at+time.Second, 0, read...))
		if is := r.fewer[of]; is.least != 3 {
			t.Errorf("%s: with four letters read a loss of three is one of %d", name, is.least)
		}
	}
	upTo := func(last uint64) (read []uint64) {
		for n := uint64(1); n <= last; n++ {
			read = append(read, n)
		}
		return read
	}
	r, began := recordOf("a"), 59*time.Minute+30*time.Second
	r.fewer[of] = fewer{span: span{3, 3, 2000, 1, true, false}, since: noon}
	for _, asked := range []struct {
		after time.Duration
		read  uint64
	}{{0, 0}, {time.Second, 1000}, {31 * time.Second, 1004}} { // The letter it held first at the first asking is too old by the last.
		at := began + asked.after
		r.ages(of, mailbox.at("a", at, 0, upTo(1010)...), mailbox.at("b", at, 0, upTo(asked.read)...))
	}
	if is := r.fewer[of]; is.least != 3 {
		t.Errorf("with a thousand read before the first grew too old, and four after, a loss of three is one of %d", is.least)
	}
}

// A REGULAR LOOK FINDS THEM AS WELL, though it asks for no places: this member's own copy gives its readers up, and a whole one doesn't.
//
// Mutation: hold the copy as it was before the question against the other with its age limit on.
func TestARegularLookFindsTheOldestLettersLost(t *testing.T) {
	t.Parallel()
	const began = 2 * time.Hour
	var oldest []uint64
	for n := range uint64(60) {
		oldest = append(oldest, 3601+n)
	}
	mailbox := unread{every: time.Second}
	plain := func(c streamCopy, least, most uint64) map[string]streamCopy { // What a regular question and its answer say of the log.
		return copies(with(c, func(c *streamCopy) { c.place, c.least, c.most = place{}, least, most }), false)
	}
	for _, lost := range [][]uint64{nil, oldest} {
		r, given := recordOf("a"), 0
		for after := time.Duration(0); after < 40*time.Second; after += relookEvery {
			now := noon.Add(began + after)
			before, other := mailbox.at("a", began+after, 0, lost...), mailbox.at("b", began+after+5*time.Millisecond, 2*time.Second)
			r.before = plain(before, 0, before.most)
			theirs := plain(other, other.least, 0)
			r.hears(idOf("b"), "B1", theirs, now)
			r.look(plain(mailbox.at("a", began+after+10*time.Millisecond, 0, lost...), 0, 0), theirs, now)
			given += len(r.giveUp(now))
		}
		if (given > 0) != (lost != nil) {
			t.Errorf("with %d letters lost the readers are given up at %d looks", len(lost), given)
		}
	}
}

// THE OTHER MEMBER'S TIME BEGINS WITH A COUNT OF IT THAT WAS TAKEN AFTER this copy's: one that it gave a minute ago shows nothing of what
// has grown too old since.
//
// Mutation: let it begin with the count that was there.
func TestAnEarlierCountGivesNoTimeToDropLetters(t *testing.T) {
	t.Parallel()
	mailbox, at, late := unread{every: time.Second}, 2*time.Hour, 2*time.Second
	r, of := recordOf("a"), versus{pair{"S", idOf("b")}, idOf("c")}
	here, before := mailbox.at("b", at, 0), mailbox.at("c", at-time.Minute, late)
	r.ages(of, here, before)
	r.ages(of, here, before)
	if got := r.ages(of, here, mailbox.at("c", at, late)); got.keepsFor == 0 {
		t.Error("the other member had no time to drop what just grew too old, and the copy counts as short of it")
	}
}

// WHAT MOVES THE LEAD CALLS THIS MEMBER'S OWN COPY SHORT NOWHERE ELSE: a closer look at it goes by the share of its askings.
//
// Mutation: end it by what the log showed, as for another member's.
func TestTheOwnCopyIsCalledShortByTheShareAlone(t *testing.T) {
	t.Parallel()
	r, of, began := recordOf("a"), versus{pair{"S", idOf("a")}, idOf("b")}, time.Now()
	r.fewer[of] = fewer{span: span{3, 3, 2000, 1, true, false}, since: began, again: true}
	for d := time.Duration(0); ; d += closeEvery {
		all, _, over := r.looksCloser(of, verdict{compared: true, hides: true, level: true}, began.Add(d))
		if over {
			if all.missing > 0 {
				t.Errorf("a copy that every asking finds level is called short of %d", all.missing)
			}
			return
		}
		if d > 2*closeFor {
			t.Fatal("the look doesn't end")
		}
	}
}

// A LOSS THAT WAS SEEN STAYS SEEN when an asking shows more letters than there should be: that copy holds some that the others don't, which
// says nothing of the ones it lost. One by which as many are there ends it.
//
// Mutation: have more end it as well.
func TestMoreLettersEndNoLoss(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	for name, tc := range map[string]struct {
		by   span
		kept bool
	}{
		"more":    {span{at: 2010, ends: 1, more: true}, true},
		"as many": {span{at: 2010, ends: 1, tells: true}, false},
	} {
		r := recordOf("a")
		r.loses(of, span{least: 1, most: 1, at: 2000, ends: 1, tells: true}, noon)
		r.loses(of, tc.by, noon.Add(closeEvery))
		if _, kept := r.fewer[of]; kept != tc.kept {
			t.Errorf("after an asking that shows %s, the loss is kept: %t, want %t", name, kept, tc.kept)
		}
	}
}

// sized is at with its messages taking that many bytes.
func sized(at streamCopy, bytes uint64) streamCopy {
	return with(at, func(c *streamCopy) { c.bytes = bytes })
}
