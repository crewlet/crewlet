package shortcopy

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// A MAILBOX THAT IS READ EMPTY MAKES NO SHORT COPY WHOLE. The one that lacks eight letters drops the last ten that were
// acknowledged a moment later than the other does, so for that moment it holds more, however often it is asked.
//
// Mutation: take as many letters as the other holds, or more, for a proof.
func TestAMailboxReadEmptyMakesNoShortCopyWhole(t *testing.T) {
	t.Parallel()
	r, began, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
	r.runs[c.member] = run{crashed: true, began: began}
	letters := uint64(990)
	for d := time.Duration(0); d <= settledFor; d += closeEvery {
		stands := func(entry uint64) func(*streamCopy) { return func(c *streamCopy) { c.place = place{1, entry} } }
		r.before = copies(with(mail("a", letters), stands(5000-letters)), false)
		theirs := with(mail("c", letters-8+10), stands(5000-letters-10))
		letters--
		r.hears(c.member, "c1", copies(theirs, false), began.Add(d))
		if r.look(copies(mail("a", letters), false), copies(theirs, false), began.Add(d)); r.told(c) == copyWhole {
			t.Fatalf("after %v of a mailbox that is read empty the copy that lacks eight letters counts as whole", d)
		}
	}
}

// TWO COPIES PROVE NOTHING TO EACH OTHER unless they are of one raft group, were counted at rest behind the same entry, by
// its number and its term, under the same readers, and are alike. Each of these alone may hide letters that one lacks: an
// entry that only one has applied, the same number in another history, or what a removed reader left at one of them.
//
// Mutation: leave out any one of them.
func TestCopiesProveEachOtherOnlyWhereTheyMeet(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(c *streamCopy){
		"they meet":                 func(*streamCopy) {},
		"at work":                   func(c *streamCopy) { c.place = place{} },
		"an entry behind":           func(c *streamCopy) { c.place.index-- },
		"the entry of another term": func(c *streamCopy) { c.place.term++ },
		"another reader":            func(c *streamCopy) { c.readers = "r and one more" },
		"nobody told who reads it":  func(c *streamCopy) { c.readers = "" },
		"a letter more":             func(c *streamCopy) { c.msgs++ },
		"another first letter":      func(c *streamCopy) { c.first++ },
	} {
		mine, theirs := mail("a", 990), with(mail("c", 990), change)
		if got := theirs.meets(mine); got != (name == "they meet") || mine.meets(theirs) != got {
			t.Errorf("%s: they meet: %t, and the other way round: %t", name, got, mine.meets(theirs))
		}
		r, now, c := recordOf("a"), time.Now(), pair{"S", idOf("c")}
		r.runs[c.member] = run{crashed: true, began: now}
		looksLong(r, mine, theirs, now)
		looksLong(r, mine, theirs, now.Add(staysFor))
		if got := r.told(c); (got == copyWhole) != (name == "they meet") || got == copyLacking {
			t.Errorf("%s, at two looks half a minute apart: the copy counts as %q", name, got)
		}
	}
	if untold := with(mail("c", 990), func(c *streamCopy) { c.readers = "" }); untold.meets(untold) {
		t.Error("two whose readers nobody told of meet")
	}
	if there := with(mail("c", 990), func(c *streamCopy) { c.place = place{} }); there.meets(there) {
		t.Error("two that were both at work meet")
	}
	if there := with(mail("c", 990), func(c *streamCopy) { c.group = "S-2" }); there.meets(mail("a", 990)) {
		t.Error("copies of two raft groups meet")
	}
}

// A COPY RESTS ONLY WHERE ITS LOG SAYS THE SAME BEFORE THE COUNT AND AFTER IT, with every entry it has confirmed and applied:
// what is taken on or applied in between may be in the count or not.
//
// Mutation: go by one of the two words, or by any one of the log's three numbers.
func TestACopyRestsWhileNothingIsLeftToApply(t *testing.T) {
	t.Parallel()
	log := func(change func(*raftLog)) raftLog {
		l := raftLog{State: server.Follower.String(), PTerm: 3, PIndex: 70, Committed: 70, Applied: 70}
		change(&l)
		return l
	}
	rests := log(func(*raftLog) {})
	waits := log(func(l *raftLog) { l.PIndex = 73 })
	for name, of := range map[string][2]raftLog{
		"at its end":                             {rests, rests},
		"with entries that aren't confirmed yet": {waits, waits},
		"taking on more of them meanwhile":       {rests, waits},
	} {
		if got := between(of[0], of[1]); got != (place{3, 70}) {
			t.Errorf("a log at rest, %s, stands at %+v", name, got)
		}
	}
	for name, l := range map[string]raftLog{
		"an entry not applied yet":     log(func(l *raftLog) { l.PIndex, l.Committed = 71, 71 }),
		"an entry more, applied":       log(func(l *raftLog) { l.PIndex, l.Committed, l.Applied = 71, 71, 71 }),
		"the same number, a term more": log(func(l *raftLog) { l.PTerm = 4 }),
		"a log that closed":            log(func(l *raftLog) { l.State = server.Closed.String() }),
		"no word":                      {},
	} {
		if before, after := between(l, rests), between(rests, l); before != (place{}) || after != (place{}) {
			t.Errorf("%s: before the count it stands at %+v, after it at %+v; want neither", name, before, after)
		}
	}
	for name, l := range map[string]raftLog{
		"an entry left to apply, as of a snapshot or a batch it has in part": log(func(l *raftLog) { l.Applied = 69 }),
		"nothing confirmed, as after its log was emptied":                    log(func(l *raftLog) { l.Committed, l.Applied = 0, 0 }),
	} {
		if between(l, l) != (place{}) {
			t.Errorf("a log with %s, before the count and after it, is at rest", name)
		}
	}
}

// WHO READS A STREAM is told by the names and by what each one reads, in whatever order a server lists them.
//
// Mutation: go by the names alone, or by the order.
func TestReadersAreToldByNameAndByWhatTheyRead(t *testing.T) {
	t.Parallel()
	reads := func(name string, subjects ...string) *server.ConsumerInfo {
		return &server.ConsumerInfo{Name: name, Config: &server.ConsumerConfig{FilterSubjects: subjects}}
	}
	word := func(consumers ...*server.ConsumerInfo) string {
		return readersIn(&server.JSInfo{AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT,
			Streams: []server.StreamDetail{{Name: "S", Consumer: consumers}}}, {Id: "OTHER", Streams: []server.StreamDetail{{Name: "S"}}}}})["S"]
	}
	is := word(reads("x", "m.1", "m.2"), reads("y", "m.3"))
	if is == "" || word() == "" || is != word(reads("y", "m.3"), reads("x", "m.2", "m.1")) {
		t.Errorf("the same readers in another order: %q and %q; of a stream nobody reads: %q", is, word(reads("y", "m.3"), reads("x", "m.2", "m.1")), word())
	}
	for name, other := range map[string]string{
		"one gone":        word(reads("x", "m.1", "m.2")),
		"another subject": word(reads("x", "m.1", "m.2"), reads("y", "m.4")),
		"another name":    word(reads("x", "m.1", "m.2"), reads("z", "m.3")),
	} {
		if other == is {
			t.Errorf("%s: it is told as the same readers, %q", name, other)
		}
	}
}

// THE FIRST MEETING STANDS UNTIL THE SECOND, half a minute later or more, however many looks between them can't tell: where
// mail never pauses two copies meet now and then. WHAT CAME BETWEEN ENDS IT where that may have changed one of the two: a
// look that finds the copy short, a new start of either member, another raft group, or other readers.
//
// Mutation: drop it at a look that can't tell; keep it over any one of the others; or have a proof that stands end with
// the other member's next start.
func TestTheFirstMeetingStandsUntilTheSecond(t *testing.T) {
	t.Parallel()
	began, c := time.Now(), pair{"S", idOf("c")}
	of := versus{c, idOf("a")}
	for name, tc := range map[string]struct {
		between func(r *record, at time.Time)
		stands  bool
	}{
		"nothing": {func(*record, time.Time) {}, true},
		"looks that can't tell": {func(r *record, at time.Time) {
			for i := range 5 {
				looksLong(r, mail("a", 990), atWork(mail("c", 990)), at.Add(time.Duration(i)*lookEvery))
			}
		}, true},
		"a look that finds it short": {func(r *record, at time.Time) { looksLong(r, mail("a", 990), mail("c", 980), at) }, false},
		"a crash of its member":      {func(r *record, _ time.Time) { r.startedAnew(c.member) }, false},
		"a start of the other one":   {func(r *record, _ time.Time) { r.startedAnew(of.against) }, false},
		"another group": {func(r *record, _ time.Time) {
			r.forget(copies(with(mail("a", 990), func(c *streamCopy) { c.group = "S-2" }), false))
		}, false},
		"another reader": {func(r *record, at time.Time) {
			in := func(c *streamCopy) { c.readers = "r and one more" }
			looksLong(r, with(mail("a", 990), in), with(mail("c", 990), in), at)
		}, false},
	} {
		r := recordOf("a")
		r.runs[c.member] = run{crashed: true, began: began}
		looksLong(r, mail("a", 990), mail("c", 990), began)
		if is := r.proofs[of.pair][of.against]; is.since.IsZero() || is.stands() {
			t.Fatalf("%s: one meeting left the proof %+v, want one that doesn't stand yet", name, is)
		}
		tc.between(r, began.Add(staysFor))
		looksLong(r, mail("a", 990), mail("c", 990), began.Add(10*lookEvery))
		if got := r.proofs[of.pair][of.against].stands(); got != tc.stands || (r.told(c) == copyWhole) != tc.stands {
			t.Errorf("%s between two meetings: the proof stands: %t, and the copy counts as %q; want it to stand: %t", name, got, r.told(c), tc.stands)
		}
	}
	r := recordOf("a")
	r.notes(of, proof{since: began, last: began.Add(staysFor)})
	if r.startedAnew(of.against); !r.proofs[of.pair][of.against].stands() {
		t.Error("a copy that was proven whole is in doubt again for a start of the other member")
	}
}

// A COPY THAT IS IN DOUBT ITSELF PROVES NO OTHER, for two that lost as many letters are alike. AFTER A POWER CUT there is no
// other, so those that came back from the crash prove each other, or no copy would ever count as whole again. But not one
// that was found short, nor while a member is away: its copy may be the only one that holds what two others lost.
//
// Mutation: let any copy vouch; or none while all are in doubt; or one that was found short; or pass over one that is away.
func TestACopyInDoubtProvesNoOther(t *testing.T) {
	t.Parallel()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		crashed []string
		there   string
		letters map[string]uint64
		want    map[string]fullness
		self    bool // Whether a's own copy is proven beside b and c.
	}{
		"b alone crashed":            {[]string{"b"}, "bc", nil, map[string]fullness{"b": copyWhole, "c": copyWhole}, true},
		"a power cut":                {[]string{"a", "b", "c"}, "bc", nil, map[string]fullness{"b": copyWhole, "c": copyWhole}, true},
		"a power cut, and c is away": {[]string{"a", "b"}, "b", nil, map[string]fullness{"b": copyUnseen, "c": copyUnseen}, false},
		"a power cut, and b lost letters": {[]string{"a", "b", "c"}, "bc", map[string]uint64{"b": 980},
			map[string]fullness{"b": copyLacking, "c": copyWhole}, true},
	} {
		r, began := recordOf("a"), time.Now()
		for _, member := range tc.crashed {
			r.runs[idOf(member)] = run{crashed: true, began: began}
		}
		for d := time.Duration(0); d <= 2*lookEvery; d += closeEvery {
			for _, member := range strings.Split(tc.there, "") {
				theirs := mail(member, 990)
				if letters, lost := tc.letters[member]; lost {
					theirs.msgs = letters
				}
				r.before = copies(mail("a", 990), false)
				r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", 990), false), copies(theirs, false), began.Add(d))
			}
		}
		for member, want := range tc.want {
			if got := r.told(pair{"S", idOf(member)}); got != want {
				t.Errorf("%s: %s's copy counts as %q, want %q", name, member, got, want)
			}
		}
		if got := !r.runs[r.self].crashed || r.proven("S", ids("a", "b", "c")); got != tc.self {
			t.Errorf("%s: this member's own copy is proven whole: %t, want %t", name, got, tc.self)
		}
	}
	now, r := time.Now(), recordOf("a")
	r.groups["S"] = ids("a", "b", "c")
	r.own = copies(mail("a", 990), false)
	r.runs[r.self], r.runs[b.member] = run{crashed: true, began: now}, run{crashed: true, began: now}
	r.said[b.member], r.said[c.member] = report{at: now}, report{at: now}
	if r.vouches(versus{b, r.self}) {
		t.Error("beside c, which didn't crash, a copy that did vouches for another that did")
	}
	if r.vouches(versus{c, c.member}) {
		t.Error("a copy vouches for itself")
	}
	if got := r.witness("S", b.member, now); got != c.member {
		t.Errorf("a copy that came back from a crash is held against %s's, want c's, the only one in no doubt", r.names.of(got))
	}
	if own := (versus{pair{"S", r.self}, c.member}); !r.vouches(own) {
		t.Error("a copy that is in no doubt vouches for none")
	} else if r.notes(own, proof{since: now.Add(-staysFor), last: now}); !r.vouches(versus{b, r.self}) {
		t.Error("once it was proven itself beside c it vouches for none")
	}
	r.runs[c.member], r.proofs = run{crashed: true, began: now}, map[pair]map[peerID]proof{}
	met := proof{since: now.Add(-staysFor), last: now, open: true}
	r.notes(versus{b, r.self}, met)
	if r.vouches(versus{b, r.self}) || r.vouches(versus{pair{"S", r.self}, b.member}) {
		t.Error("where every copy came back from a crash, two prove each other that met, and never met the third")
	}
	r.notes(versus{c, r.self}, met)
	if !r.vouches(versus{b, r.self}) {
		t.Error("where every copy came back from a crash, one that met every other vouches for none")
	}
	if r.vouches(versus{b, b.member}) || r.vouches(versus{pair{"S", r.self}, r.self}) {
		t.Error("where every copy came back from a crash one vouches for itself")
	}
	delete(r.proofs, c)
	if r.weighed(c, copyLacking, lack{Missing: 1}); !r.vouches(versus{b, r.self}) {
		t.Error("beside a third that was found short two that met prove each other nothing")
	}
	r.proofs = map[pair]map[peerID]proof{}
	if r.vouches(versus{b, r.self}) {
		t.Error("one that met no other vouches, for the third was found short")
	}
	r.said[c.member] = report{at: now}
	for _, p := range []pair{b, c} {
		r.weighed(p, copyLacking, lack{Missing: 1})
	}
	for _, of := range []versus{{b, c.member}, {b, r.self}, {c, r.self}} {
		r.notes(of, met)
	}
	if r.known["S"] = (known{Stream: "S", Member: b.member, Missing: 1}); r.vouches(versus{b, c.member}) {
		t.Error("where each copy was found short beside another one, two that are alike prove each other")
	}
}

// A WHOLE GROUP IS THROUGH A POWER CUT HALF A MINUTE AFTER ITS FIRST LOOKS: what each two show of each other counts from then
// on, not only once one of them is out of doubt.
//
// Mutation: begin anew once one is; or leave the first ones that met to their next look.
func TestAWholeGroupIsProvenInHalfAMinute(t *testing.T) {
	t.Parallel()
	r, began := recordOf("a"), time.Now()
	for _, member := range []string{"a", "b", "c"} {
		r.runs[idOf(member)] = run{crashed: true, began: began}
	}
	for d := time.Duration(0); d <= staysFor+4*closeEvery; d += closeEvery {
		for _, member := range []string{"b", "c"} {
			theirs := mail(member, 990)
			r.before = copies(mail("a", 990), false)
			r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
			r.look(copies(mail("a", 990), false), copies(theirs, false), began.Add(d))
		}
	}
	if b, c := r.told(pair{"S", idOf("b")}), r.told(pair{"S", idOf("c")}); b != copyWhole || c != copyWhole || !r.proven("S", ids("a", "b", "c")) {
		t.Errorf("b's copy counts as %q, c's as %q, and this member's is proven: %t; want all three whole", b, c, r.proven("S", ids("a", "b", "c")))
	}
}

// OF FIVE THAT CAME BACK FROM A CRASH THREE ARE WHOLE, and this member's isn't: each of the three has to meet the two others,
// or one that did, and none of the short ones.
//
// Mutation: hold a copy against a short one.
func TestCopiesMeetEachOtherWhereThisMembersIsShort(t *testing.T) {
	t.Parallel()
	in := func(c *streamCopy) { c.members, c.copies = ids("a", "b", "c", "d", "e"), 5 }
	letters := map[string]uint64{"b": 990, "c": 990, "d": 990, "e": 940}
	r, began := recordOf("a"), time.Now()
	for _, member := range []string{"a", "b", "c", "d", "e"} {
		r.runs[idOf(member)] = run{crashed: true, began: began}
	}
	mine := with(mail("a", 890), in)
	for d := time.Duration(0); d <= 10*lookEvery; d += closeEvery {
		for _, member := range []string{"b", "c", "d", "e"} {
			theirs := with(mail(member, letters[member]), in)
			r.before = copies(mine, false)
			r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
			r.look(copies(mine, false), copies(theirs, false), began.Add(d))
		}
	}
	for member, holds := range letters {
		want := copyWhole
		if holds < 990 {
			want = copyLacking
		}
		if got := r.told(pair{"S", idOf(member)}); got != want {
			t.Errorf("%s's copy counts as %q, want %q", member, got, want)
		}
	}
	if !r.shortHere("S") {
		t.Error("this member's own copy isn't short")
	}
}

// A COPY THAT MET A SHORT ONE LACKS AS MUCH, unless the short one was made anew since, or it was the fuller of the two itself.
// So where the one that showed the loss has left the group, the two that are left prove each other nothing.
//
// Mutation: count every meeting with a short one, or none.
func TestAShortCopyProvesNoOtherUntilItIsFilled(t *testing.T) {
	t.Parallel()
	now := time.Now()
	met := proof{since: now.Add(-staysFor), last: now, open: true}
	a, c := idOf("a"), pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		has  func(r *record)
		of   versus // Whose copy is held against whose.
		want bool
	}{
		"this member's, short beside one that left":       {func(r *record) { r.known["S"] = known{Stream: "S", Member: idOf("b"), Missing: 9} }, versus{pair{"S", a}, c.member}, false},
		"this member's, short beside the one that is met": {func(r *record) { r.known["S"] = known{Stream: "S", Member: c.member, Missing: 9} }, versus{pair{"S", a}, c.member}, true},
		"this member's, seen short beside the one that is met": {func(r *record) {
			r.differs[c] = difference{since: now.Add(-lookEvery), last: now, missing: 9}
		}, versus{pair{"S", a}, c.member}, true},
		"this member's, filled since":                {func(r *record) { r.filling["S"] = Short{Stream: "S"} }, versus{pair{"S", a}, c.member}, true},
		"the other's, short beside one that left":    {func(r *record) { r.weighed(c, copyLacking, lack{Missing: 9, Beside: idOf("b")}) }, versus{c, a}, false},
		"the other's, short beside this member's":    {func(r *record) { r.weighed(c, copyLacking, lack{Missing: 9, Beside: a}) }, versus{c, a}, true},
		"the other's, short, and nobody knows since": {func(r *record) { r.weighed(c, copyLacking, lack{Missing: 9}) }, versus{c, a}, false},
	} {
		r := recordOf("a")
		r.groups["S"], r.own = ids("a", "c"), copies(mail("a", 990), false)
		r.runs[a], r.runs[c.member] = run{crashed: true, began: now}, run{crashed: true, began: now}
		r.notes(versus{pair{"S", a}, c.member}, met)
		r.notes(versus{c, a}, met)
		if tc.has(r); r.vouches(tc.of) != tc.want {
			t.Errorf("%s: the other one of two is in no doubt: %t, want %t", name, !tc.want, tc.want)
		}
	}
	r := recordOf("a")
	r.groups["S"], r.own = ids("a", "b", "c"), copies(mail("a", 990), false)
	r.runs[a] = run{crashed: true, began: now}
	r.weighed(pair{"S", idOf("b")}, copyLacking, lack{Missing: 9})
	r.weighed(c, copyLacking, lack{Missing: 9})
	if r.doubtOf("S", a) != doubtCrashed {
		t.Error("beside two short copies one that met none is in no doubt")
	}
	if r.vouches(versus{pair{"S", idOf("b")}, c.member}) {
		t.Error("one that never crashed and was found short vouches for another")
	}
	r = recordOf("a")
	r.groups["S"], r.own = ids("a", "c"), copies(mail("a", 990), false)
	r.runs[a], r.runs[c.member] = run{crashed: true, began: now}, run{crashed: true, began: now}
	if r.notes(versus{pair{"S", a}, c.member}, proof{since: now, last: now, open: true}); r.doubtOf("S", a) != doubtCrashed {
		t.Error("one that met every other a single time is in no doubt")
	}
}

// Mutation: note no other for a copy that is found short.
func TestACopyIsNotedWithTheOneItWasShortBeside(t *testing.T) {
	t.Parallel()
	r, c, now := recordOf("a"), pair{"S", idOf("c")}, time.Now()
	r.runs[c.member] = run{crashed: true, began: now}
	for d := time.Duration(0); d <= 3*lookEvery; d += lookEvery {
		looksLong(r, mail("a", 990), mail("c", 940), now.Add(d))
	}
	if r.told(c) != copyLacking || !r.shortBeside("S", c.member, r.self) || r.shortBeside("S", c.member, idOf("b")) {
		t.Errorf("c's copy counts as %q, and lacks %+v; want it short beside a's, and beside no other", r.told(c), r.lacked[c])
	}
	next := recordOf("a") // As the next start finds it.
	if next.learn("S", r.rosterOf("S", ids("a", "c"))); !next.shortBeside("S", c.member, next.self) {
		t.Errorf("after a restart c lacks %+v, want it short beside a's still", next.lacked[c])
	}
}

// A WHOLE COPY WAITS FOR NONE THAT STAYS SHORT: a came back from a crash and met b, which vouches for it, and c is short and never
// refilled. So a's own is proven, and no row says that nobody can tell, neither beside c nor beside b.
//
// Mutation: want a proof beside every other copy; go by one that is away as by one that was looked at; or keep the row beside c.
func TestAWholeCopyIsProvenBesideOneThatStaysShort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		third  uint64
		away   bool
		proven bool
	}{
		"the third is short": {third: 940, proven: true},
		"the third is away":  {away: true},
	} {
		r, began := recordOf("a"), time.Now()
		r.runs[r.self] = run{crashed: true, began: began}
		for d := time.Duration(0); d <= 3*lookEvery; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", 990), mail("c", tc.third)} {
				if theirs.member == idOf("c") && tc.away {
					continue
				}
				r.before = copies(mail("a", 990), false)
				r.hears(theirs.member, "1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", 990), false), copies(theirs, false), began.Add(d))
			}
		}
		if got := r.proven("S", ids("a", "b", "c")); got != tc.proven {
			t.Errorf("%s: this member's copy is proven: %t, want %t", name, got, tc.proven)
		}
		at := began.Add(4 * lookEvery)
		r.untold[versus{pair{"S", r.self}, idOf("c")}] = began
		if r.untolds(at); len(r.untold) != 0 {
			t.Errorf("%s: with b vouching for it, nobody can tell of %v", name, r.untold)
		}
	}
}

// THE OWN COPY'S PROOFS END ONCE IT IS FOUND SHORT, so that it vouches for none from then on.
//
// Mutation: leave them.
func TestAnOwnFindEndsTheOwnProofs(t *testing.T) {
	t.Parallel()
	r, b, now := recordOf("a"), pair{"S", idOf("b")}, time.Now()
	r.runs[r.self] = run{crashed: true, began: now}
	own := versus{pair{"S", r.self}, b.member}
	for d := time.Duration(0); d <= 2*lookEvery; d += relookEvery {
		if _, tell := r.differs[b].told(); !tell {
			r.notes(own, proof{since: now.Add(-staysFor), last: now.Add(d)})
		}
		r.before = copies(mail("a", 940), false)
		r.hears(b.member, "1", copies(mail("b", 990), false), now.Add(d))
		r.look(copies(mail("a", 940), false), copies(mail("b", 990), false), now.Add(d))
	}
	if !r.shortHere("S") || len(r.proofs[own.pair]) != 0 {
		t.Errorf("this member's copy is short: %t, and its proofs are %+v; want it short, and none", r.shortHere("S"), r.proofs[own.pair])
	}
}

// WHO READS IS ASKED AGAIN ONCE A LOOK, for a reader that was removed or made since changes what a member may drop, and two
// copies meet only under the same ones. AN ANSWER COUNTS ONCE IT IS ALL THERE, the logs' ends after the counts among it. And
// the group of a copy that another one is held against is asked for too.
//
// Mutation: ask who reads once for good; judge before the logs' ends are there; or ask only for the copies in doubt.
func TestACloserLookAsksForAllThatItJudgesBy(t *testing.T) {
	t.Parallel()
	r, b, c, now := recordOf("a"), idOf("b"), idOf("c"), time.Now()
	for name, tc := range map[string]struct {
		here, there time.Duration // Since when it is known who reads.
		asks        bool
	}{
		"just asked":          {0, 0, false},
		"asked at b long ago": {0, closeFor, true},
		"asked here long ago": {closeFor, 0, true},
	} {
		r.readers[r.self], r.readers[b] = readers{at: now.Add(-tc.here)}, readers{at: now.Add(-tc.there)}
		if r.asksReaders(b, now) != tc.asks {
			t.Errorf("%s: it is asked again: %t, want %t", name, !tc.asks, tc.asks)
		}
	}
	q := question{groups: []string{"g"}, from: map[string]raftLog{"g": {}}, to: map[string]raftLog{}, theirs: map[string]streamCopy{}}
	if q.said() {
		t.Error("an answer without where the log stood after the counts is taken for all of it")
	}
	if q.to["g"] = (raftLog{}); !q.said() {
		t.Error("an answer with all of it is still waited for")
	}
	mine := mail("a", 990)
	r.own, r.groups["S"] = copies(mine, false), ids("a", "b", "c")
	r.said[c] = report{at: now, copies: copies(mail("c", 990), false)}
	if got := r.asksPlaces(c, now); len(got) != 0 {
		t.Fatalf("with nothing in question c is asked about %v", got)
	}
	r.closer[versus{pair{"S", b}, c}] = closeLook{}
	if got := r.asksPlaces(c, now); !slices.Equal(got, []string{mine.group}) {
		t.Errorf("while b's copy is held against c's, c is asked about %v, want the group %q", got, mine.group)
	}
}

// A LOOK THAT FINDS A COPY SHORT ENDS WHAT ANOTHER MET OF IT TOO, but not a proof that stands.
//
// Mutation: end only what the short copy met itself; or every proof beside it.
func TestAFindEndsWhatOthersMet(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r, b, c := recordOf("a"), pair{"S", idOf("b")}, pair{"S", idOf("c")}
	r.groups["S"] = ids("a", "b", "c")
	r.notes(versus{b, c.member}, proof{since: now.Add(-staysFor), last: now, open: true})
	r.notes(versus{pair{"S", r.self}, c.member}, proof{since: now.Add(-staysFor), last: now})
	r.notes(versus{c, r.self}, proof{since: now, last: now})
	r.disproves(c)
	if len(r.proofs[c]) != 0 || len(r.proofs[b]) != 0 || !r.proofs[pair{"S", r.self}][c.member].stands() {
		t.Errorf("after c was found short the proofs are %+v, want this member's own alone", r.proofs)
	}
}

// TWO COPIES THAT LOST AS MANY LETTERS EACH ARE ALIKE, and a third holds what they lost. So neither counts as whole at any
// moment, whether that one is there, goes after a while or never came, and what is said of it names the one that is away.
//
// Mutation: go by whether every copy is there; or by one meeting, whoever that was with.
func TestTwoCopiesThatLostAsMuchProveNothingWithoutTheThird(t *testing.T) {
	t.Parallel()
	const never = time.Hour
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		left  uint64        // Of a's letters and b's, where c holds 990.
		goes  time.Duration // When c is heard last.
		drops bool          // Whether c shows as few as they do at one asking in ten, as while the mailbox is in use.
	}{
		"while the third is there":               {left: 890, goes: never},
		"while the mailbox is in use":            {left: 982, goes: never, drops: true},
		"where the third goes at once":           {left: 890},
		"where the third goes after 5 seconds":   {left: 890, goes: 5 * time.Second},
		"where the third goes after 20 seconds":  {left: 890, goes: 20 * time.Second},
		"where the third goes after 45 seconds":  {left: 890, goes: 45 * time.Second},
		"where the third goes after two minutes": {left: 982, goes: 2 * time.Minute, drops: true},
	} {
		r, began, asked := recordOf("a"), time.Now(), 0
		for _, member := range []string{"a", "b", "c"} {
			r.runs[idOf(member)] = run{crashed: true, began: began}
		}
		for d := time.Duration(0); d <= unclearFor+lookEvery; d += closeEvery {
			for _, member := range []string{"b", "c"} {
				theirs := mail(member, tc.left)
				if asked++; member == "c" && d > tc.goes {
					continue
				} else if member == "c" && (!tc.drops || asked/2%10 != 0) {
					theirs = mail(member, 990)
				} else if member == "c" {
					theirs = atWork(theirs)
				}
				r.before = copies(mail("a", tc.left), false)
				r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", tc.left), false), copies(theirs, false), began.Add(d))
			}
			r.untolds(began.Add(d))
			if own := (versus{pair{"S", r.self}, b.member}); r.told(b) == copyWhole || r.proofs[own.pair][own.against].stands() || r.doubtOf("S", r.self) == doubtNone {
				t.Fatalf("%s: after %s b's copy counts as %q, and this member's is proven beside it: %t; want neither whole", name, d, r.told(b), r.proofs[own.pair][own.against].stands())
			}
		}
		if !r.copyFirst("S", c.member, began.Add(unclearFor+lookEvery)) {
			t.Errorf("%s: c's store, which may be the only whole one, needs no copy before it starts again", name)
		}
		if said := r.uncomparedSince(began.Add(unclearFor + lookEvery)); tc.goes != never && !r.shortHere("S") &&
			(len(said) != 2 || slices.ContainsFunc(said, func(u Uncompared) bool { return !strings.Contains(u.Why, "can't be reached") })) {
			t.Errorf("%s: what isn't proven is said as %+v, want it beside both others, with the one that is away", name, said)
		}
	}
}

// AFTER A POWER CUT A MEMBER THAT NEVER COMES BACK keeps the two others in doubt for as long as it is in the group: it may hold
// what they lost. Once it is out of it, they are all there is, and prove each other.
//
// Mutation: take the group as it was.
func TestTwoCopiesProveEachOtherOnceTheThirdHasLeftTheGroup(t *testing.T) {
	t.Parallel()
	b, r, began := pair{"S", idOf("b")}, recordOf("a"), time.Now()
	r.runs[r.self], r.runs[b.member] = run{crashed: true, began: began}, run{crashed: true, began: began}
	looks := func(from, to time.Duration, members ...string) {
		in := func(c *streamCopy) { c.members = ids(members...) }
		for d := from; d <= to; d += closeEvery {
			mine, theirs := with(mail("a", 990), in), with(mail("b", 990), in)
			r.before = copies(mine, false)
			r.hears(b.member, "b1", copies(theirs, false), began.Add(d))
			r.look(copies(mine, false), copies(theirs, false), began.Add(d))
		}
	}
	looks(0, 5*lookEvery, "a", "b", "c")
	if r.told(b) == copyWhole || r.doubtOf("S", r.self) != doubtCrashed {
		t.Errorf("while the third may come back b's copy counts as %q, and this member's is in doubt %d; want both in doubt", r.told(b), r.doubtOf("S", r.self))
	}
	looks(5*lookEvery+closeEvery, 7*lookEvery, "a", "b")
	if r.told(b) != copyWhole || r.doubtOf("S", r.self) != doubtNone {
		t.Errorf("once the third has left the group b's copy counts as %q, and this member's is in doubt %d; want both whole", r.told(b), r.doubtOf("S", r.self))
	}
}

// TWO THAT PROVED EACH OTHER BESIDE A SHORT ONE ARE SHORT once that one shows more than they do: a proof stands no longer than
// until a copy holds what they lack.
//
// Mutation: hold a copy that was proven against no other.
func TestAProofEndsOnceAnotherCopyHoldsMore(t *testing.T) {
	t.Parallel()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	r, began := recordOf("a"), time.Now()
	for _, member := range []string{"a", "b", "c"} {
		r.runs[idOf(member)] = run{crashed: true, began: began}
	}
	looks := func(from, to time.Duration, third uint64) {
		for d := from; d <= to; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", 890), mail("c", third)} {
				r.before = copies(mail("a", 890), false)
				r.hears(theirs.member, "1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", 890), false), copies(theirs, false), began.Add(d))
			}
		}
	}
	looks(0, 3*lookEvery, 790)
	if r.told(c) != copyLacking || r.told(b) != copyWhole || r.doubtOf("S", r.self) != doubtNone {
		t.Fatalf("beside a third that is short, b's copy counts as %q, c's as %q, and this member's is in doubt %d; want them whole, short and whole",
			r.told(b), r.told(c), r.doubtOf("S", r.self))
	}
	looks(3*lookEvery+closeEvery, 6*lookEvery, 990)
	if !r.shortHere("S") || r.told(b) != copyLacking {
		t.Errorf("beside a third that holds more now, this member's copy is short: %t, and b's counts as %q; want both short", r.shortHere("S"), r.told(b))
	}
}

// WHAT WAS FOUND OF A MAILBOX'S COPIES ENDS once every copy is there and begins past the last letter there was then, for none
// of that time is held anywhere. Else two that seemed short beside each other would stay so for good, since neither
// may vouch for the other. What a crash left open doesn't end with it.
//
// Mutation: never end it; or while a member is away; or while one copy still holds a letter of that time.
func TestAFindEndsOnceNothingOfItIsLeft(t *testing.T) {
	t.Parallel()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	at := func(member string, first, last uint64) streamCopy {
		return with(mail(member, last-first+1), func(c *streamCopy) { c.first, c.last = first, last })
	}
	for name, tc := range map[string]struct {
		first   uint64 // Of c's copy.
		away    bool
		crashed bool // b's member.
		group   string
		filling bool
		ends    bool
		b       fullness
	}{
		"the mailbox passed on":      {first: 1500, ends: true, b: copyWhole},
		"c is away":                  {first: 1500, away: true, b: copyLacking},
		"c holds the last one still": {first: 1000, b: copyLacking},
		"c holds none of them":       {first: 1001, ends: true, b: copyWhole},
		"b came back from a crash":   {first: 1500, crashed: true, ends: true, b: copyUnseen},
		"c is of another group":      {first: 1500, group: "another", b: copyLacking},
		"a's is being filled":        {first: 1500, filling: true, b: copyLacking},
	} {
		r, began := recordOf("a"), time.Now()
		r.groups["S"] = ids("a", "b", "c")
		r.runs[b.member] = run{crashed: tc.crashed, began: began.Add(-settledFor)}
		r.differs[c] = difference{since: began.Add(-2 * lookEvery), last: began, missing: 5, past: 1000}
		r.weighed(b, copyLacking, lack{Missing: 3, Messages: 990, Last: 998, Own: 1000})
		now := began.Add(lookEvery)
		mine, theirs := at("a", 1500, 1600), atWork(at("b", 1500, 1600))
		r.said[c.member] = report{at: now, copies: copies(at("c", tc.first, 1600), false)}
		if tc.group != "" {
			r.said[c.member].copies["S"] = with(at("c", tc.first, 1600), func(c *streamCopy) { c.group = tc.group })
		}
		if tc.filling {
			r.filling["S"] = Short{Stream: "S"}
		}
		if tc.away {
			r.said[c.member] = report{at: now.Add(-3 * lookEvery), copies: r.said[c.member].copies}
		}
		for i := range 2 { // The first one ends it, and the second is by what stands then.
			r.before = copies(mine, false)
			r.hears(b.member, "b1", copies(theirs, false), now.Add(time.Duration(i)*relookEvery))
			r.look(copies(mine, false), copies(theirs, false), now.Add(time.Duration(i)*relookEvery))
		}
		if r.shortHere("S") == tc.ends || r.told(b) != tc.b {
			t.Errorf("%s: this member's alarm stands: %t, and b's copy counts as %q; want it to end: %t, and %q", name, r.shortHere("S"), r.told(b), tc.ends, tc.b)
		}
	}
	for name, tc := range map[string]struct {
		held *counts
		ends bool
	}{"what the last run knew": {&counts{Last: 1000}, true}, "it held later ones too": {&counts{Last: 1500}, false}, "nobody noted what it held": {nil, false}} {
		r, now := recordOf("a"), time.Now()
		r.groups["S"], r.own = ids("a", "b"), copies(at("a", 1500, 1600), false)
		r.said[b.member] = report{at: now, copies: copies(at("b", 1500, 1600), false)}
		r.known["S"] = known{Stream: "S", Since: now, Held: tc.held}
		r.outlived(now)
		if _, short := r.fullest("S"); short == tc.ends {
			t.Errorf("%s: the alarm stands: %t", name, short)
		}
	}
}

// THE FULLEST COPY IS NO WITNESS OF ITS OWN: where this member's is short and the fullest one came back from a crash, that
// one is whole once it met the third, which didn't crash. Else a mailbox that is read empty for a minute, in which a member
// behind on the drops holds the most, would have its short copy count as whole for being the fullest.
//
// Mutation: hold it against itself, or against this member's short one alone.
func TestTheFullestCopyIsProvenByAnother(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		third streamCopy
		want  fullness
	}{"the third is like it": {mail("b", 990), copyWhole}, "the third holds less": {mail("b", 985), copyUnseen}, "the third is at work": {atWork(mail("b", 990)), copyUnseen}} {
		r, began := recordOf("a"), time.Now()
		r.groups["S"], r.own = ids("a", "b", "c"), copies(mail("a", 980), false)
		r.runs[c.member] = run{crashed: true, began: began}
		r.known["S"] = known{Stream: "S", Member: c.member, Missing: 10, Since: began}
		for d := time.Duration(0); d <= 2*lookEvery; d += closeEvery {
			r.said[b] = report{at: began.Add(d), copies: copies(tc.third, false)}
			r.said[c.member] = report{at: began.Add(d), came: began, copies: copies(mail("c", 990), false)}
			r.weigh(copies(mail("c", 990), false), copies(mail("a", 980), false), began.Add(d))
		}
		if got := r.told(c); got != tc.want {
			t.Errorf("%s: the fullest copy counts as %q, want %q", name, got, tc.want)
		}
	}
}

// THIS MEMBER'S OWN ALARM STANDS UNTIL ITS COPY OF A MAILBOX WAS PROVEN WHOLE, not for a minute alone in which the looks found
// nothing missing: while the mailbox is read empty a copy that lacks letters shows none. A log's or a bucket's goes by the
// looks alone, as its counts can't hide a loss.
//
// Mutation: end it after the minute; or never look closer at a copy that didn't come back from a crash.
func TestAMailboxAlarmEndsWithTheProof(t *testing.T) {
	t.Parallel()
	began, b := time.Now(), pair{"S", idOf("b")}
	looks := func(r *record, theirs streamCopy, mailbox bool, from, to time.Duration) {
		mine := with(mail("a", 990), func(c *streamCopy) { c.dropsOnAcks = mailbox })
		theirs.dropsOnAcks = mailbox
		for d := from; d <= to; d += closeEvery {
			r.before = copies(mine, false)
			r.hears(b.member, "b1", copies(theirs, false), began.Add(d))
			r.look(copies(mine, false), copies(theirs, false), began.Add(d))
		}
	}
	for name, mailbox := range map[string]bool{"a mailbox": true, "a log": false} {
		r := recordOf("a")
		if looks(r, mail("b", 998), mailbox, 0, lookEvery); !r.shortHere("S") {
			t.Fatalf("%s: a copy that lacked eight messages for a minute raises no alarm", name)
		}
		if looks(r, atWork(mail("b", 990)), mailbox, lookEvery+closeEvery, 4*lookEvery); r.shortHere("S") != mailbox {
			t.Errorf("%s: after three minutes in which nothing seemed missing the alarm stands: %t, want %t", name, r.shortHere("S"), mailbox)
		}
		if looks(r, mail("b", 990), mailbox, 4*lookEvery+closeEvery, 6*lookEvery); r.shortHere("S") {
			t.Errorf("%s: the alarm stands for a copy that was proven whole", name)
		}
	}
}
