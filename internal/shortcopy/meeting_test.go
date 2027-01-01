package shortcopy

import (
	"cmp"
	"maps"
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

// A COPY HOLDS AT LEAST WHAT WAS APPLIED BEFORE THE COUNT, and nothing that was confirmed only after it: the other way round what came
// in between would show as lacking.
//
// Mutation: take the least from the log after the count, or the most from the one before it; or either from the wrong number.
func TestACountLiesBetweenTheTwoWordsOfItsLog(t *testing.T) {
	t.Parallel()
	from := raftLog{State: server.Follower.String(), PTerm: 3, PIndex: 72, Committed: 71, Applied: 70}
	to := raftLog{State: server.Follower.String(), PTerm: 3, PIndex: 83, Committed: 81, Applied: 80}
	all := copies(mail("a", 990), false)
	group := all["S"].group
	places(all, map[string]raftLog{group: from}, map[string]raftLog{group: to})
	if got := all["S"]; got.least != 70 || got.most != 81 {
		t.Errorf("it holds all up to %d and nothing past %d, want 70 and 81", got.least, got.most)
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
// other, so those that came back from the crash prove each other, or no copy would ever count as whole again. But not while one
// is short or away: its copy may be the only one that holds what two others lost.
//
// Mutation: let any copy vouch; or none while all are in doubt; or one that was found short; or pass over one that is away, or
// over one that is short.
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
			map[string]fullness{"b": copyLacking, "c": copyUnseen}, false},
	} {
		r, began := recordOf("a"), time.Now()
		if slices.Contains(tc.crashed, "a") {
			r = startedRecord("a")
		}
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
	if r.weighed(c, copyLacking, lack{Missing: 1}); r.vouches(versus{b, r.self}) {
		t.Error("beside a third that was found short, and may be whole, two that met prove each other")
	}
	r.proofs = map[pair]map[peerID]proof{}
	if r.vouches(versus{b, r.self}) {
		t.Error("one that met no other vouches")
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

// WHERE NOBODY VOUCHES, A COPY IN DOUBT IS HELD AGAINST THE FULLEST, and one that is short against the one it was found
// short beside, for as long as that is in the group. Where neither is there, another that isn't short serves.
//
// Mutation: hold a short one against the fullest; hold one against a copy that left the group; or against a short one.
func TestWhoACopyInDoubtIsHeldAgainst(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, tc := range map[string]struct {
		group  []string
		beside string // What d was found short beside, "" for a copy that is not short.
		short  string // Another that is short, beside b.
		mine   uint64 // This member's own, short beside b where it holds less.
		away   string
		want   string
	}{
		"one that isn't short":                       {group: []string{"a", "b", "c", "d"}, mine: 990, want: "a"},
		"a short one":                                {group: []string{"a", "b", "c", "d"}, beside: "c", mine: 990, want: "c"},
		"a short one, whose counterpart left":        {group: []string{"a", "b", "d"}, beside: "c", mine: 990, want: "a"},
		"a short one, whose counterpart is away":     {group: []string{"a", "b", "c", "d"}, beside: "c", away: "c", mine: 990, want: "a"},
		"one while the fullest is away, a short one": {group: []string{"a", "b", "c", "d", "e"}, short: "e", away: "b", mine: 940, want: "c"},
	} {
		r, d := recordOf("a"), pair{"S", idOf("d")}
		r.own, r.groups["S"] = copies(mail("a", tc.mine), false), ids(tc.group...)
		r.runs[r.self] = run{crashed: true, began: now}
		for _, member := range []string{"b", "c", "d", "e"} {
			r.runs[idOf(member)] = run{crashed: true, began: now}
			r.said[idOf(member)] = report{at: now, copies: copies(mail(member, 990), false)}
		}
		if tc.away != "" {
			r.said[idOf(tc.away)] = report{at: now.Add(-time.Hour), copies: copies(mail(tc.away, 990), false)}
		}
		if tc.mine < 990 {
			r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-lookEvery), last: now, missing: 990 - tc.mine}
		}
		if tc.beside != "" {
			r.weighed(d, copyLacking, lack{Missing: 8, Messages: 990, Beside: idOf(tc.beside)})
		}
		if tc.short != "" {
			if idOf(tc.short) > idOf(tc.want) {
				t.Fatalf("%s: %s comes before %s, so this shows nothing", name, tc.want, tc.short)
			}
			r.weighed(pair{"S", idOf(tc.short)}, copyLacking, lack{Missing: 8, Messages: 990, Beside: idOf("b")})
		}
		if got := r.witness("S", d.member, now); got != idOf(tc.want) {
			t.Errorf("%s is held against %s, want %s", name, r.names.of(got), tc.want)
		}
	}
}

// NOBODY WAITS IN A CIRCLE after a power cut: while some copies are short none of the others is proven, and once those are
// refilled each one is, however late that is, and whether this member's was among them.
//
// Mutation: leave a copy in doubt out of the looks after a while; or hold one that was short against none.
func TestAGroupIsProvenOnceItsShortCopiesAreFilled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		letters map[string]uint64
		filled  time.Duration
	}{
		"another is short":             {map[string]uint64{"a": 990, "b": 990, "c": 940}, 3 * time.Minute},
		"another is short for long":    {map[string]uint64{"a": 990, "b": 990, "c": 940}, 2 * unclearFor},
		"this one is short":            {map[string]uint64{"a": 940, "b": 990, "c": 990}, 3 * time.Minute},
		"two lack as much":             {map[string]uint64{"a": 940, "b": 940, "c": 990}, 3 * time.Minute},
		"two others lack as much":      {map[string]uint64{"a": 990, "b": 940, "c": 940}, 3 * time.Minute},
		"this one and another of five": {map[string]uint64{"a": 890, "b": 990, "c": 990, "d": 990, "e": 940}, 3 * time.Minute},
		"this one is filled first":     {map[string]uint64{"a": 940, "b": 990, "c": 890}, 8 * time.Minute},
	} {
		members := slices.Sorted(maps.Keys(tc.letters))
		in := func(c *streamCopy) { c.members, c.copies = ids(members...), len(members) }
		r, began := startedRecord("a"), time.Now()
		for _, member := range members {
			r.runs[idOf(member)] = run{crashed: true, began: began}
		}
		for d := time.Duration(0); d <= tc.filled+5*lookEvery; d += closeEvery {
			holds := func(member string) streamCopy {
				if d > tc.filled || member == "a" && name == "this one is filled first" && d > 3*time.Minute {
					return with(mail(member, 990), in)
				}
				return with(mail(member, tc.letters[member]), in)
			}
			for _, member := range members[1:] {
				theirs := holds(member)
				r.before = copies(holds("a"), false)
				r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
				r.look(copies(holds("a"), false), copies(theirs, false), began.Add(d))
			}
			for _, member := range members[1:] {
				if got := r.told(pair{"S", idOf(member)}); d <= tc.filled && got == copyWhole {
					t.Fatalf("%s: after %s %s's copy counts as whole beside one that is short", name, d, member)
				}
			}
			if d <= tc.filled && r.proven("S", ids(members...)) {
				t.Fatalf("%s: after %s this member's copy is proven beside one that is short", name, d)
			}
		}
		for _, member := range members[1:] {
			if got := r.told(pair{"S", idOf(member)}); got != copyWhole {
				t.Errorf("%s: %s's copy counts as %q five minutes after the refill, want it whole", name, member, got)
			}
		}
		if r.shortHere("S") || !r.proven("S", ids(members...)) {
			t.Errorf("%s: five minutes after the refill this member's copy is short: %t, and proven: %t", name, r.shortHere("S"), r.proven("S", ids(members...)))
		}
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

// A MEETING COUNTS FROM EITHER SIDE, whichever of the two was held against the other. One from before the other's crash
// proves its own copy still, and no more that one.
//
// Mutation: count those of one side alone; or an old one as any.
func TestAMeetingCountsFromEitherSide(t *testing.T) {
	t.Parallel()
	b, c, now := idOf("b"), idOf("c"), time.Now()
	met := proof{since: now.Add(-staysFor), last: now, readers: "r"}
	old := met
	old.past = true
	for name, tc := range map[string]struct {
		own, other *proof // Of b's copy beside c's, and of c's beside b's.
		want       bool
	}{
		"b against c": {own: &met, want: true}, "c against b": {other: &met, want: true}, "neither": {},
		"b against c, before c's crash": {own: &old, want: true}, "c against b, before b's crash": {other: &old},
	} {
		r := recordOf("a")
		r.groups["S"] = []peerID{b, c}
		if tc.own != nil {
			r.notes(versus{pair{"S", b}, c}, *tc.own)
		}
		if tc.other != nil {
			r.notes(versus{pair{"S", c}, b}, *tc.other)
		}
		if got := r.metEvery("S", b); got != tc.want {
			t.Errorf("%s: b's copy met every other: %t, want %t", name, got, tc.want)
		}
	}
}

// WHO MET NOBODY MET NOT EVERYBODY: before it is known who has a copy, one whose member crashed stays in doubt.
//
// Mutation: take a group without others for one that was met.
func TestACopyIsInDoubtBeforeItsGroupIsKnown(t *testing.T) {
	t.Parallel()
	r, b := recordOf("a"), idOf("b")
	r.runs[b] = run{crashed: true, began: time.Now()}
	if got := r.doubtOf("S", b); got != doubtCrashed {
		t.Errorf("with no group known b's copy is in doubt %v, want that of a crash", got)
	}
	r.groups["S"] = ids("b")
	if got := r.doubtOf("S", b); got != doubtCrashed {
		t.Errorf("alone in its group b's copy is in doubt %v, want that of a crash", got)
	}
}

// A LOOK AT ANOTHER COPY IS NO PROOF BESIDE IT. a came back from a crash, and b, which vouches for it, may lack the same letters
// after a clean start. So a's own is proven only once it met c too, and not while c is short, or shows more, or is away. Until
// then it is listed as not compared.
//
// Mutation: take a look for a proof; or a proof beside any one for enough; or drop the row.
func TestAnOwnCopyIsProvenOnlyBesideEveryOther(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mine, third uint64
		drops, away bool // Whether c shows as few as the two at one asking in ten, as while the mailbox is in use.
	}{
		"the third is short":                         {mine: 990, third: 940},
		"the third is away":                          {mine: 990, away: true},
		"the third holds more":                       {mine: 982, third: 990},
		"the third holds more, in a mailbox at work": {mine: 982, third: 990, drops: true},
	} {
		r, began, asked := startedRecord("a"), time.Now(), 0
		r.runs[r.self] = run{crashed: true, began: began}
		for d := time.Duration(0); d <= unclearFor; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", tc.mine), mail("c", tc.third)} {
				if asked++; theirs.member == idOf("c") && tc.away {
					continue
				} else if theirs.member == idOf("c") && tc.drops && asked/2%10 == 0 {
					theirs = atWork(mail("c", tc.mine))
				}
				r.before = copies(mail("a", tc.mine), false)
				r.hears(theirs.member, "1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", tc.mine), false), copies(theirs, false), began.Add(d))
			}
			if r.proven("S", ids("a", "b", "c")) {
				t.Fatalf("%s: after %s this member's copy is proven", name, d)
			}
		}
		r.untold[versus{pair{"S", r.self}, idOf("c")}] = began
		r.untolds(began.Add(unclearFor + lookEvery))
		if _, listed := r.untold[versus{pair{"S", r.self}, idOf("c")}]; tc.mine > tc.third && !listed {
			t.Errorf("%s: it isn't listed as not compared with c", name)
		}
	}
}

// WHAT WAS MET OF A COPY BEFORE ITS MEMBER CRASHED AGAIN says nothing of what it holds now. All three were proven after a power
// cut, and a's stands still when b and c crash again and lose as many letters each. Neither counts as whole after that.
//
// Mutation: count such a meeting on.
func TestAMeetingEndsWithTheNextCrash(t *testing.T) {
	t.Parallel()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	r, began := recordOf("a"), time.Now()
	for _, member := range []string{"a", "b", "c"} {
		r.runs[idOf(member)] = run{crashed: true, began: began}
	}
	looks := func(from, to time.Duration, mine streamCopy, letters uint64) {
		for d := from; d <= to; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", letters), mail("c", letters)} {
				r.before = copies(mine, false)
				r.hears(theirs.member, "1", copies(theirs, false), began.Add(d))
				r.look(copies(mine, false), copies(theirs, false), began.Add(d))
			}
		}
	}
	again := func(at time.Duration) {
		for _, p := range []pair{b, c} {
			r.runs[p.member] = run{crashed: true, began: began.Add(at)}
			r.startedAnew(p.member)
		}
	}
	looks(0, 2*lookEvery, mail("a", 990), 990)
	if r.told(b) != copyWhole || r.told(c) != copyWhole || !r.proven("S", ids("a", "b", "c")) {
		t.Fatalf("after a power cut b's copy counts as %q, c's as %q, and this member's is proven: %t", r.told(b), r.told(c), r.proven("S", ids("a", "b", "c")))
	}
	again(3 * lookEvery)
	if r.metEvery("S", b.member) || r.metEvery("S", c.member) {
		t.Error("one that crashed again met every other before it did")
	}
	looks(3*lookEvery, 5*lookEvery, stopped(mail("a", 990)), 890)
	if r.told(b) == copyWhole || r.told(c) == copyWhole {
		t.Errorf("beside a copy that stands still b's counts as %q and c's as %q, want neither whole", r.told(b), r.told(c))
	}
	again(6 * lookEvery)
	if looks(6*lookEvery, 8*lookEvery, mail("a", 990), 990); r.told(b) != copyWhole || r.told(c) != copyWhole {
		t.Errorf("once they met this member's again b's copy counts as %q and c's as %q, want both whole", r.told(b), r.told(c))
	}
}

// THE ALARM OF THE ONE SHORT COPY SAYS WHICH OTHERS ARE ALIKE after a power cut, since none of them counts as whole before that
// one is refilled, however long that is held up. It asks for no store to be copied, as no other member is to start.
//
// Mutation: say nothing of them; or call the ones alike that never met; or say it still once they count as whole.
func TestTheAlarmNamesTheCopiesThatAreAlike(t *testing.T) {
	t.Parallel()
	r, began := recordOf("a"), time.Now()
	for _, member := range []string{"a", "b", "c"} {
		r.runs[idOf(member)] = run{crashed: true, began: began}
	}
	looks := func(from, to time.Duration, mine uint64) {
		for d := from; d <= to; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", 990), mail("c", 990)} {
				r.before = copies(mail("a", mine), false)
				r.hears(theirs.member, "1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", mine), false), copies(theirs, false), began.Add(d))
			}
		}
	}
	short := func(at time.Duration) Short {
		if got := r.short(began.Add(at)); len(got) == 1 {
			return got[0]
		}
		return Short{}
	}
	looks(0, closeFor+staysFor/2, 982)
	if got := r.alike(pair{"S", idOf("b")}); got != nil {
		t.Errorf("before they met twice %q are said to be alike", got)
	}
	looks(closeFor+staysFor/2, 10*lookEvery, 982)
	r.held["S"] = "the volume has 100 MiB free, and a second copy beside the old one needs 1060"
	got := short(10 * lookEvery)
	if got.Missing != 8 || got.Member != "b" || len(got.Whole) > 0 || !slices.Equal(got.Alike, []string{"b", "c"}) ||
		got.Refill != "not refilled: "+r.held["S"] || got.Halt != "" {
		t.Errorf("the alarm says %+v; want 8 that b holds, b and c alike and none whole, and what holds up the refill", got)
	}
	looks(10*lookEvery, 15*lookEvery, 990)
	if got := r.short(began.Add(15 * lookEvery)); len(got) > 0 {
		t.Errorf("once it is refilled the alarm says %+v", got)
	}
	r.known["S"] = known{Stream: "S", Member: idOf("b"), Missing: 8}
	if got := short(15 * lookEvery); !slices.Equal(got.Whole, []string{"b", "c"}) || len(got.Alike) > 0 {
		t.Errorf("beside two that count as whole the alarm says %+v, want both whole", got)
	}
}

// A FIND IS UNLIKELY ONCE THE COPY HELD MORE THAN THE OTHER AT MOST ASKINGS OF A CLOSER LOOK, and a store is to be copied
// first then. One short copy in use, which shows more now and then, isn't: its store holds nothing that no other does.
//
// Mutation: take one asking with more for it; or as many as with less.
func TestAShortCopyThatShowsMoreNowAndThenIsStillShort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		more   int // Of ten askings, at how many it holds more than this member's.
		beside string
		want   bool
	}{
		"now and then": {3, "a", false}, "at half of them": {5, "a", false}, "at most of them": {9, "a", true},
		"at most of them, and it was short beside another": {9, "b", false},
	} {
		r, c, now := recordOf("a"), pair{"S", idOf("c")}, time.Now()
		r.groups["S"], r.names[c.member] = ids("a", "b", "c"), "c"
		r.weighed(c, copyLacking, lack{Missing: 8, Messages: 990, Beside: idOf(tc.beside)})
		mine := mail("a", 990)
		for i := range int(closeFor/closeEvery) + 1 {
			theirs := atWork(mail("c", 982))
			if i%10 >= 10-tc.more {
				theirs = atWork(mail("c", 995))
			}
			r.weighs(c, theirs, mine, mine, now.Add(time.Duration(i)*closeEvery))
		}
		if got := r.lacked[c].Unlikely; got != tc.want || r.copyFirst("S", c.member, now) != tc.want {
			t.Errorf("%s: the find is unlikely: %t, and the store to be copied first: %t; want both %t", name, got, r.copyFirst("S", c.member, now), tc.want)
		}
		dir := t.TempDir()
		if err := writeKnown(dir, map[string]known{"S": {Stream: "S", Group: "S-1", Members: r.rosterOf("S", ids("a", "b", "c"))}}); err != nil {
			t.Fatal(err)
		}
		if kept, err := readKnown(dir); err != nil || kept["S"].Members[c.member].Lack.Unlikely != tc.want {
			t.Errorf("%s: the note for the next start says %+v, %v; want the find unlikely: %t", name, kept["S"].Members[c.member], err, tc.want)
		}
	}
}

// ONE THAT WAS PROVEN PROVES THE NEXT AT ONCE, whichever of them is looked at first: b met a, which is in no doubt, and c met b,
// while d is away. But what was cut from a copy at its member's start stays in question beside one of which that is open too.
//
// Mutation: go over the copies once; or take c's as uncut beside one that may be cut itself.
func TestACopyThatWasProvenProvesTheNext(t *testing.T) {
	t.Parallel()
	b, c, now := pair{"S", idOf("b")}, pair{"S", idOf("c")}, time.Now()
	for _, cutToo := range []bool{false, true} {
		r := recordOf("a")
		r.own = copies(mail("a", 990), false)
		r.groups["S"] = append(ids("d", "c", "b"), r.self)
		r.runs[b.member], r.runs[c.member] = run{crashed: true, began: now}, run{crashed: true, began: now}
		met := proof{since: now.Add(-staysFor), last: now, open: true}
		r.notes(versus{b, r.self}, met)
		r.notes(versus{c, b.member}, met)
		if r.cut[c] = (cut{}); cutToo {
			r.cut[pair{"S", r.self}], r.cut[b] = cut{}, cut{}
		}
		r.vouched("S")
		if !r.proofs[b][r.self].stands() || !r.proofs[c][b.member].stands() || r.told(b) != copyWhole || r.told(c) != copyWhole {
			t.Errorf("b's copy counts as %q and c's as %q, with proofs %+v; want both proven", r.told(b), r.told(c), r.proofs)
		}
		if _, open := r.cut[c]; open != cutToo {
			t.Errorf("whether c's copy was cut is open: %t, want %t", open, cutToo)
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
// Mutation: ask who reads once for good, only once a look, or at every asking while the two differ; judge before the logs' ends are
// there; ask only for the copies in doubt; or for each log.
func TestACloserLookAsksForAllThatItJudgesBy(t *testing.T) {
	t.Parallel()
	r, b, c, now := recordOf("a"), idOf("b"), idOf("c"), time.Now()
	of := versus{pair{"S", r.self}, b}
	r.own = copies(mail("a", 990), false)
	for name, tc := range map[string]struct {
		here, there     time.Duration // Since when it is known who reads.
		byHere, byThere string        // Who does by that.
		began, other    time.Duration // Since when the looks at S go on that b is asked for, if any does.
		asks            bool
	}{
		"just asked":                         {byHere: "x", byThere: "x"},
		"asked at b long ago":                {there: closeFor, byHere: "x", byThere: "x", asks: true},
		"asked here long ago":                {here: closeFor, byHere: "x", byThere: "x", asks: true},
		"b told before a reader was made":    {there: time.Second, byHere: "x y", byThere: "x", asks: true},
		"both told before the stream was":    {here: time.Second, there: time.Second, asks: true},
		"a look has just begun that differs": {there: 2 * time.Second, byHere: "x y", byThere: "x", began: time.Second, asks: true},
		"it still differs since":             {there: time.Second, byHere: "x y", byThere: "x", began: 2 * time.Second},
		"but another look began later":       {there: 2 * time.Second, byHere: "x y", byThere: "x", began: 3 * time.Second, other: time.Second, asks: true},
	} {
		clear(r.closer)
		if tc.began > 0 {
			r.closer[of] = closeLook{began: now.Add(-tc.began), latest: now}
		}
		if tc.other > 0 {
			r.closer[versus{pair{"S", b}, r.self}] = closeLook{began: now.Add(-tc.other), latest: now}
		}
		r.readers[r.self] = readers{at: now.Add(-tc.here), of: map[string]string{"S": tc.byHere}}
		r.readers[b] = readers{at: now.Add(-tc.there), of: map[string]string{"S": tc.byThere}}
		if r.asksReaders(b, []string{"S"}, now) != tc.asks {
			t.Errorf("%s: it is asked again: %t, want %t", name, !tc.asks, tc.asks)
		}
	}
	r.readers[r.self], r.readers[b] = readers{at: now, of: map[string]string{"S": "x"}}, readers{at: now}
	if r.asksReaders(b, nil, now) {
		t.Error("with nothing looked at it is asked again where the two differ")
	}
	r.own = copies(held("a", 990, 1, 1000), false)
	if r.closer[of] = (closeLook{began: now}); r.asksReaders(b, []string{"S"}, now) {
		t.Error("it is asked again for a log, whose copies are level whoever reads it")
	}
	clear(r.closer)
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
	if got := r.groupsOf(r.asksAbout(c, now)); len(got) != 0 {
		t.Fatalf("with nothing in question c is asked about %v", got)
	}
	r.closer[versus{pair{"S", b}, c}] = closeLook{}
	if got := r.groupsOf(r.asksAbout(c, now)); !slices.Equal(got, []string{mine.group}) {
		t.Errorf("while b's copy is held against c's, c is asked about %v, want the group %q", got, mine.group)
	}
	r.own = copies(with(mine, func(c *streamCopy) { c.dropsOnAcks = false }), false)
	if got := r.groupsOf(r.asksAbout(c, now)); len(got) != 0 {
		t.Errorf("of a log, which the counts alone tell of, c is asked about %v", got)
	}
	r.parts(pair{"S", c}, c, now)
	if got := r.groupsOf(r.asksAbout(c, now)); !slices.Equal(got, []string{mine.group}) {
		t.Errorf("once the counts differed c is asked about %v, want the group %q", got, mine.group)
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
// moment, whether that one is there, was found short itself by mistake, goes after a while or never came, and what is said of it names the one that is away.
//
// Mutation: go by whether every copy is there; by one meeting, whoever that was with; or have a find by mistake rule out that
// the third's store is copied first.
func TestTwoCopiesThatLostAsMuchProveNothingWithoutTheThird(t *testing.T) {
	t.Parallel()
	const never = time.Hour
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		left  uint64        // Of a's letters and b's, where c holds 990.
		goes  time.Duration // When c is heard last.
		drops bool          // Whether c shows as few as they do at one asking in ten, as while the mailbox is in use.
		extra uint64        // What a and b hold for the first eleven seconds, or until, beyond c, of letters that nobody waits for.
		until time.Duration
	}{
		"while the third is there":               {left: 890, goes: never},
		"while the mailbox is in use":            {left: 982, goes: never, drops: true},
		"where the third was found short":        {left: 982, goes: never, drops: true, extra: 30},
		"where a quiet third was found short":    {left: 982, goes: never, extra: 30},
		"where that ended after two minutes":     {left: 982, goes: never, extra: 30, until: 125 * time.Second},
		"where that ended after three minutes":   {left: 982, goes: never, extra: 30, until: 190 * time.Second},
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
			left := tc.left
			if d < cmp.Or(tc.until, 11*time.Second) {
				left += tc.extra
			}
			for _, member := range []string{"b", "c"} {
				theirs := mail(member, left)
				if asked++; member == "c" && d > tc.goes {
					continue
				} else if member == "c" && (!tc.drops || asked/2%10 != 0) {
					theirs = mail(member, 990)
				} else if member == "c" {
					theirs = atWork(theirs)
				}
				r.before = copies(mail("a", left), false)
				r.hears(theirs.member, member+"1", copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", left), false), copies(theirs, false), began.Add(d))
			}
			r.untolds(began.Add(d))
			if own := (versus{pair{"S", r.self}, b.member}); r.told(b) == copyWhole || r.proofs[own.pair][own.against].stands() || r.doubtOf("S", r.self) == doubtNone {
				t.Fatalf("%s: after %s b's copy counts as %q, and this member's is proven beside it: %t; want neither whole", name, d, r.told(b), r.proofs[own.pair][own.against].stands())
			}
		}
		first := func(r *record, when string) {
			if !r.copyFirst("S", c.member, began.Add(unclearFor+lookEvery)) {
				t.Errorf("%s: %s c's store, which may be the only whole one, needs no copy before it starts again", name, when)
			}
		}
		first(r, "")
		if k, short := r.remembers()["S"]; short {
			dir, next := t.TempDir(), recordOf("a")
			if err := writeKnown(dir, map[string]known{"S": k}); err != nil {
				t.Fatal(err)
			}
			kept, err := readKnown(dir)
			if err != nil {
				t.Fatal(err)
			}
			next.recall(kept, nil)
			first(next, "after this member's next start")
		}
		if said := r.uncomparedSince(began.Add(unclearFor + lookEvery)); tc.goes != never && !r.shortHere("S") &&
			(len(said) != 2 || slices.ContainsFunc(said, func(u Uncompared) bool { return !strings.Contains(u.Why, "can't be reached") })) {
			t.Errorf("%s: what isn't proven is said as %+v, want it beside both others, with the one that is away", name, said)
		}
	}
}

// A MEMBER THAT STARTED BESIDE A SHORT LEADER IS SHORT TOO, however cleanly it had stopped, and its copy and the leader's are
// alike. So neither it nor who crashed takes the other's for whole while a third holds more or is away. Where all three are alike
// that is known in half a minute, and one that met them all before the crash vouches without the third. ONE THAT WAS CUT OFF SINCE
// is as after a start: it may have been cut down to a short leader's copy just the same. The looks are a minute apart then.
//
// Mutation: have a copy vouch right after its member's clean start, or by what it met before it was cut off; or another one's that nobody could tell of; or never again.
func TestACopyVouchesForNoneUntilItMetEveryOtherSinceItsStart(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		crashed string // Whose copy is in doubt, a's own or b's.
		met     bool   // Whether a met every other one before that.
		apart   bool   // Whether it did, and then heard nobody for a while.
		alone   bool   // Whether it heard c all the while.
		third   uint64 // What c holds, none where it is away.
		whole   bool
	}{
		"the one asked is as short":             {crashed: "b", third: 990},
		"and the third is away":                 {crashed: "b"},
		"who crashed is asked":                  {crashed: "a", third: 990},
		"who crashed is asked, the third away":  {crashed: "a"},
		"all are alike":                         {crashed: "b", third: 890, whole: true},
		"all are alike, and who crashed asks":   {crashed: "a", third: 890, whole: true},
		"it had met all, and the third is away": {crashed: "b", met: true, whole: true},
		"it was cut off since":                  {crashed: "b", apart: true, third: 990},
		"cut off since, the third away":         {crashed: "b", apart: true},
		"cut off since, and all are alike":      {crashed: "b", apart: true, third: 890, whole: true},
		"cut off from b alone, c away now":      {crashed: "b", apart: true, alone: true, whole: true},
	} {
		r, began, server := besideDoubt("a"), time.Now(), "1"
		if tc.met || tc.apart {
			r = recordOf("a")
		}
		if tc.apart {
			r.own, r.groups["S"] = copies(mail("a", 990), false), ids("a", "b", "c")
			before := began.Add(-3 * lookEvery)
			for _, theirs := range []streamCopy{mail("b", 990), mail("c", 990)} {
				r.hears(theirs.member, "1", copies(theirs, false), before)
				r.weighed(pair{"S", theirs.member}, copyWhole, lack{})
			}
			for _, of := range []versus{{pair{"S", idOf("a")}, idOf("b")}, {pair{"S", idOf("a")}, idOf("c")}, {pair{"S", idOf("b")}, idOf("c")}} {
				r.notes(of, proof{since: before.Add(-staysFor), last: before})
			}
			if server = "2"; tc.alone {
				staysHeard(r, idOf("c"), began)
			}
		}
		r.runs[idOf(tc.crashed)] = run{crashed: true, began: began}
		of := versus{pair{"S", idOf(tc.crashed)}, idOf(map[string]string{"a": "b", "b": "a"}[tc.crashed])}
		whole := time.Duration(-1)
		for d := time.Duration(0); d <= settledFor+lookEvery; d += closeEvery {
			for _, theirs := range []streamCopy{mail("b", 890), mail("c", tc.third)} {
				if theirs.msgs == 0 {
					continue
				}
				r.before = copies(mail("a", 890), false)
				of := "1"
				if theirs.member == idOf(tc.crashed) {
					of = server
				}
				r.hears(theirs.member, of, copies(theirs, false), began.Add(d))
				r.look(copies(mail("a", 890), false), copies(theirs, false), began.Add(d))
			}
			if whole < 0 && r.proofs[of.pair][of.against].stands() {
				whole = d
			}
		}
		if proven := whole >= 0; proven != tc.whole {
			t.Errorf("%s: the copy of %s is proven beside the other one: %t (after %s), want %t", name, tc.crashed, proven, whole, tc.whole)
		} else if within := map[bool]time.Duration{false: staysFor, true: lookEvery}[tc.apart] + 2*closeEvery; proven && whole > within {
			t.Errorf("%s: the copy of %s is proven after %s, want that within %s", name, tc.crashed, whole, within)
		}
	}
}

// THIS MEMBER WAS CUT OFF WHERE IT HEARD NOBODY, not where one member was silent, however long that took. And its copy was cut down
// meanwhile only by a leader in doubt. Or each step of a rolling upgrade, and each pause of the network, would have all copies meet anew.
//
// Mutations: take any member that wasn't heard for a while for one that this one was cut off from; or don't ask whether that is in doubt.
func TestARestartElsewhereLeavesWhatWasMet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ crashed, heardC, anew bool }{{crashed: true, anew: true}, {crashed: true, heardC: true}, {}, {heardC: true}} {
		r, b, now := recordOf("a"), idOf("b"), time.Now()
		r.own, r.groups["S"] = copies(mail("a", 990), false), ids("a", "b", "c")
		r.hears(b, "1", copies(mail("b", 990), false), now)
		r.hears(idOf("c"), "1", copies(mail("c", 990), false), now)
		if tc.heardC {
			staysHeard(r, idOf("c"), now.Add(3*lookEvery))
		}
		r.runs[b] = run{crashed: tc.crashed, began: now.Add(2 * lookEvery)}
		r.hears(b, "2", copies(mail("b", 990), false), now.Add(3*lookEvery))
		if meets := r.meetsAll("S"); meets != tc.anew {
			t.Errorf("b starts, crashed %t, and is heard after three minutes, c meanwhile %t: the copies meet anew: %v, want %v", tc.crashed, tc.heardC, meets, tc.anew)
		}
	}
}

// A MEMBER THAT HAS JUST STARTED BESIDE ONE IN DOUBT ASKS ABOUT ITS OWN COPY OF A MAILBOX until that met every other one, and vouches from that very
// meeting on. Then it asks no more. A log's is judged by its count, so nobody is asked for it.
//
// Mutation: leave its own copy out of what it asks for; or have the meeting count from the next look at another one's on.
func TestAMemberThatJustStartedMeetsTheOthers(t *testing.T) {
	t.Parallel()
	b, r, now := idOf("b"), besideDoubt("a"), time.Now()
	r.own, r.groups["S"] = copies(mail("a", 990), false), ids("a", "b")
	for _, after := range []time.Duration{0, staysFor} {
		at := now.Add(after)
		if _, mine := r.open("S", b, at); !mine || r.vouches(versus{pair{"S", b}, r.self}) {
			t.Errorf("%s after its start it asks about its own copy: %t, and vouches: %t; want it to ask first", after, mine, !mine)
		}
		r.itself("S", mail("a", 990), mail("a", 990), mail("b", 990), at)
	}
	if _, mine := r.open("S", b, now.Add(time.Hour)); mine || r.meetsAll("S") || !r.vouches(versus{pair{"S", b}, r.self}) {
		t.Errorf("once it met every other one it still asks about its own copy: %t, is still to meet them: %t, or doesn't vouch", mine, r.meetsAll("S"))
	}
	r = startedRecord("a")
	r.own, r.groups["S"] = map[string]streamCopy{"S": with(mail("a", 990), func(c *streamCopy) { c.dropsOnAcks = false })}, ids("a", "b")
	if _, mine := r.open("S", b, now); mine {
		t.Error("it asks about its own copy of a log")
	}
}

// ANOTHER ONE THAT STARTED BESIDE A SHORT COPY VOUCHES FOR NONE EITHER, though this member's own met them all before.
//
// Mutation: ask that of this member's own copy alone.
func TestACopyThatMayBeCutVouchesForNone(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("c")}, idOf("b")}
	for _, cutDown := range []bool{false, true} {
		r := recordOf("a")
		r.own, r.groups["S"] = copies(mail("a", 990), false), ids("a", "b", "c")
		if cutDown {
			r.cut[pair{"S", of.against}] = cut{}
		}
		if vouches := r.vouches(of); vouches == cutDown {
			t.Errorf("where its start may have cut b's copy (%t) it vouches: %t", cutDown, vouches)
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

// COPIES THAT PROVED EACH OTHER ARE SHORT once one of them shows more than the others do: a proof stands no longer than until a
// copy holds what they lack.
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
	looks(0, 3*lookEvery, 890)
	if r.told(c) != copyWhole || r.told(b) != copyWhole || r.doubtOf("S", r.self) != doubtNone {
		t.Fatalf("where all are alike b's copy counts as %q, c's as %q, and this member's is in doubt %d; want all three whole",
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
		r.weighed(b, copyWhole, lack{}) // It vouches for this one.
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
