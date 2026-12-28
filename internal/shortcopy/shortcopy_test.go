package shortcopy

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

var noon = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// held is member's copy of a stream of three, msgs messages up to last, which its server writes.
func held(member string, msgs, first, last uint64) streamCopy {
	return streamCopy{member: idOf(member), group: "S-1", members: ids("a", "b", "c"),
		msgs: msgs, first: first, last: last, firstAt: noon.Add(-time.Hour), at: noon, writes: writingOn}
}

// stopped is c as one that its server no longer writes, and untold one of which it didn't say.
func stopped(c streamCopy) streamCopy { c.writes = writingStopped; return c }
func untold(c streamCopy) streamCopy  { c.writes = writingUntold; return c }

func with(c streamCopy, change func(*streamCopy)) streamCopy {
	change(&c)
	return c
}

// What two counts say: a difference larger than the distance between the two last
// sequences is a loss, a smaller one is open, and what a member drops in its own time is
// not a loss, or one only once it stands.
func TestWhatTwoCountsProve(t *testing.T) {
	t.Parallel()
	day := func(c streamCopy, first time.Time) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor, c.firstAt = 24*time.Hour, first })
	}
	lease := func(c streamCopy, age time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor, c.firstAt = 45*time.Second, noon.Add(-age) })
	}
	clock := func(c streamCopy, ahead time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.at = c.at.Add(ahead) })
	}
	old := noon.Add(-24*time.Hour + time.Second)
	for name, c := range map[string]struct {
		own, other streamCopy
		want       verdict
	}{
		"as many":                  {held("a", 266, 1, 266), held("b", 266, 1, 266), verdict{compared: true}},
		"more":                     {held("a", 266, 1, 266), held("b", 197, 70, 266), verdict{compared: true}},
		"a block lost":             {held("a", 197, 70, 266), held("b", 266, 1, 266), verdict{compared: true, missing: 69}},
		"behind by as many":        {held("a", 200, 1, 200), held("b", 266, 1, 266), verdict{compared: true, open: true}},
		"behind, and a block lost": {held("a", 131, 70, 200), held("b", 266, 1, 266), verdict{compared: true, missing: 69}},
		"ahead, and a block lost":  {held("a", 201, 70, 270), held("b", 266, 1, 266), verdict{compared: true, missing: 61}},
		"a loss the distance hides": {held("a", 265, 1, 270), held("b", 266, 1, 266),
			verdict{compared: true, open: true}},
		"another stream of the name": {held("a", 197, 70, 266),
			with(held("b", 266, 1, 266), func(c *streamCopy) { c.group = "S-2" }), verdict{}},
		"a server outside the group": {held("a", 197, 70, 266), held("d", 266, 1, 266), verdict{}},
		"no copy there":              {held("a", 197, 70, 266), streamCopy{}, verdict{}},
		"a mailbox": {with(held("a", 9, 1, 266), func(c *streamCopy) { c.dropsOnAcks = true }), held("b", 12, 1, 266),
			verdict{compared: true, missing: 3, settles: true}},

		"expiring, its start gone a moment earlier": {day(held("a", 197, 70, 266), old.Add(5*time.Second)),
			day(held("b", 266, 1, 266), old), verdict{compared: true}},
		"expiring, its start gone by a clock minutes ahead": {clock(day(held("a", 197, 70, 266), old.Add(5*time.Minute)), 5*time.Minute),
			day(held("b", 266, 1, 266), old), verdict{compared: true}},
		"expiring, more of its start gone than its clock is ahead": {clock(day(held("a", 197, 70, 266), old.Add(7*time.Minute)), 5*time.Minute),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 69, settles: true}},
		"expiring, its start gone with its clock behind": {clock(day(held("a", 197, 70, 266), old.Add(5*time.Minute)), -5*time.Minute),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 69}},
		"expiring, hours gone from its start": {day(held("a", 197, 70, 266), old.Add(5*time.Hour)),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 69, settles: true}},
		"expiring, everything gone": {day(held("a", 0, 267, 266), time.Time{}),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 266, settles: true}},
		"expiring, more gone than its start": {day(held("a", 150, 70, 266), old.Add(5*time.Second)),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 116}},
		"expiring, nothing near its age": {day(held("a", 197, 70, 266), noon.Add(-time.Hour)),
			day(held("b", 266, 1, 266), noon.Add(-2*time.Hour)), verdict{compared: true, missing: 69}},
		"a lease renewed late, far from its end": {lease(held("a", 197, 70, 266), 2*time.Second),
			lease(held("b", 266, 1, 266), 20*time.Second), verdict{compared: true, missing: 69}},
		"a lease gone by a clock seconds ahead": {clock(lease(held("a", 197, 70, 266), 38*time.Second), 6*time.Second),
			lease(held("b", 266, 1, 266), 44*time.Second), verdict{compared: true}},
		"a lease about to expire": {lease(held("a", 197, 70, 266), 41*time.Second),
			lease(held("b", 266, 1, 266), 44*time.Second), verdict{compared: true}},
	} {
		if got := judge(c.own, c.other); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func copies(c streamCopy, leads bool) map[string]streamCopy {
	c.leads = leads
	return map[string]streamCopy{"S": c}
}

// A short leader hands over at the first look, to the member that holds more; a short copy
// that doesn't lead hands over nothing. The same member gets the lead again a minute later at
// the soonest, but within seconds where it wasn't elected, and at once where its server
// started anew.
func TestAShortLeaderHandsOverAtOnceAndNotAgainWithinAMinute(t *testing.T) {
	t.Parallel()
	short := held("a", 197, 70, 266)
	whole := func(server string) map[string]streamCopy {
		return copies(with(held("b", 266, 1, 266), func(c *streamCopy) { c.server = server }), false)
	}
	r := recordOf("a")
	if hand, _ := r.look(copies(short, false), whole("first"), noon); len(hand) != 0 {
		t.Fatalf("a copy that doesn't lead handed over %+v", hand)
	}
	for name, c := range map[string]struct {
		winner, server string
		sooner, after  time.Duration
	}{
		"the member led":            {"b", "first", handOverEvery - time.Second, handOverEvery},
		"it wasn't elected":         {"c", "first", relookEvery - time.Second, relookEvery},
		"it led and then restarted": {"b", "second", -1, time.Second},
	} {
		r := recordOf("a")
		hand, _ := r.look(copies(short, true), whole("first"), noon)
		if len(hand) != 1 || hand[0].stream != "S" || hand[0].to != "b" || hand[0].missing != 69 {
			t.Fatalf("the short leader hands over %+v, want S to b for 69", hand)
		}
		r.elected("S", idOf(c.winner), noon)
		r.elected("S", idOf("a"), noon)
		if c.sooner > 0 {
			if hand, _ = r.look(copies(short, true), whole(c.server), noon.Add(c.sooner)); len(hand) != 0 {
				t.Errorf("%s: handed over again after %s: %+v", name, c.sooner, hand)
			}
		}
		if !r.unsettled(noon.Add(lookEvery - time.Second)) {
			t.Errorf("%s: a short leader isn't looked at again soon", name)
		}
		if hand, _ = r.look(copies(short, true), whole(c.server), noon.Add(c.after)); len(hand) != 1 {
			t.Errorf("%s: after %s the short leader hands over %+v, want S again", name, c.after, hand)
		}
	}
}

// A member that never wins the lead it is given is tried ever more rarely, down to once a
// minute: each try leaves the stream without a leader for a moment. Its server's next start,
// and a lead it does win, begin anew.
func TestAHandOverInVainIsTriedEverMoreRarely(t *testing.T) {
	t.Parallel()
	short := copies(held("a", 197, 70, 266), true)
	r, server, now := recordOf("a"), "first", noon
	wait := func() time.Duration {
		whole := copies(with(held("b", 266, 1, 266), func(c *streamCopy) { c.server = server }), false)
		for since := time.Duration(0); since <= 2*handOverEvery; since += relookEvery {
			if hand, _ := r.look(short, whole, now.Add(since)); len(hand) == 1 {
				now = now.Add(since)
				return since
			}
		}
		t.Fatal("handed over no more")
		return 0
	}
	first := func(what string) {
		for i, want := range []time.Duration{0, relookEvery, 2 * relookEvery, 4 * relookEvery, 8 * relookEvery, handOverEvery, handOverEvery} {
			if got := wait(); got != want {
				t.Fatalf("%s, hand-over %d comes after %s, want %s", what, i, got, want)
			}
		}
	}
	first("a first start")
	server = "second"
	first("the next start")
	r.elected("S", idOf("b"), now)
	if got := wait(); got != handOverEvery {
		t.Errorf("a member that led gets the lead again after %s, want %s", got, handOverEvery)
	}
	if got := wait(); got != relookEvery {
		t.Errorf("after a lead it won, the next in vain is tried again after %s, want %s", got, relookEvery)
	}
}

// A member looks at its copies every few seconds while the counts may still move: for a
// minute after it is elected, and after another was away, whoever leads.
func TestAFreshCopyIsLookedAtEveryFewSeconds(t *testing.T) {
	t.Parallel()
	whole, b := held("a", 266, 1, 266), copies(held("b", 266, 1, 266), false)
	for name, c := range map[string]struct {
		leads bool
		after func(r *record)
		want  bool
	}{
		"nothing happened":         {true, func(*record) {}, false},
		"this member was elected":  {true, func(r *record) { r.elected("S", idOf("a"), noon) }, true},
		"another member was":       {true, func(r *record) { r.elected("S", idOf("b"), noon) }, false},
		"a member was away":        {true, func(r *record) { clear(r.heard); r.unheard("", noon) }, true},
		"away, and led by another": {false, func(r *record) { clear(r.heard); r.unheard("", noon) }, true},
	} {
		r := recordOf("a")
		r.look(copies(whole, c.leads), b, noon.Add(-time.Second))
		c.after(r)
		r.look(copies(whole, c.leads), b, noon)
		if got := r.unsettled(noon.Add(lookEvery - time.Second)); got != c.want {
			t.Errorf("%s: unsettled within a minute is %t, want %t", name, got, c.want)
		}
		if r.unsettled(noon.Add(lookEvery)) {
			t.Errorf("%s: still unsettled a minute later", name)
		}
	}
}

// A mailbox's counts differ for a moment with every acknowledgement, so its lead moves
// only once looks a minute apart found a difference and none between them found it gone.
// Two looks with a silence between them are two moments, not one loss.
func TestAMailboxesLeadMovesOnceTheDifferenceStands(t *testing.T) {
	t.Parallel()
	mailbox := func(member string, msgs, last uint64) streamCopy {
		return with(held(member, msgs, 1, last), func(c *streamCopy) { c.dropsOnAcks = true })
	}
	short, whole, open := mailbox("a", 9, 266), mailbox("a", 12, 266), mailbox("a", 9, 263)
	for name, c := range map[string]struct {
		// between is what the looks after the first find, one every relookEvery;
		// nil is a member that doesn't answer.
		between func(at time.Duration) *streamCopy
		hand    int
	}{
		"there at every look": {func(time.Duration) *streamCopy { return &short }, 1},
		"gone at one look": {func(at time.Duration) *streamCopy {
			if at == lookEvery/2 {
				return &whole
			}
			return &short
		}, 0},
		"open or unanswered at two looks in a row": {func(at time.Duration) *streamCopy {
			switch at {
			case lookEvery / 2:
				return &open
			case lookEvery/2 + relookEvery:
				return nil
			}
			return &short
		}, 1},
		"seen again after a silence": {func(time.Duration) *streamCopy { return nil }, 0},
	} {
		r, hands := recordOf("a"), 0
		look := func(own streamCopy, at time.Duration) {
			hand, _ := r.look(copies(own, true), copies(mailbox("b", 12, 266), false), noon.Add(at))
			hands += len(hand)
		}
		look(short, 0)
		for at := relookEvery; at < lookEvery; at += relookEvery {
			if own := c.between(at); own != nil {
				look(*own, at)
			}
		}
		if hands != 0 {
			t.Errorf("%s: handed over %d times before a minute", name, hands)
		}
		if look(short, lookEvery); hands != c.hand {
			t.Errorf("%s: handed over %d times after a minute, want %d", name, hands, c.hand)
		}
	}
}

// An election asks again while the counts are open, a bounded number of times, and only
// for a stream it won.
func TestAnElectionAsksAgainABoundedNumberOfTimes(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	behind, ahead := held("a", 200, 1, 200), copies(held("b", 266, 1, 266), false)
	if _, again := r.look(copies(behind, true), ahead, noon); again {
		t.Fatal("asked again with no election")
	}
	r.elected("S", idOf("a"), noon)
	if _, again := r.look(copies(behind, false), ahead, noon); again {
		t.Fatal("asked again for a stream this member doesn't lead")
	}
	asked := 0
	for range 2 * electionAsks {
		if _, again := r.look(copies(behind, true), ahead, noon); again {
			asked++
		}
	}
	if asked != electionAsks {
		t.Errorf("one election asked again %d times, want %d", asked, electionAsks)
	}
}

// A short copy is reported once looks a minute apart found it, until it holds as much
// again. A member that stops answering, or whose counts are open, says nothing of it: not
// known is not whole. A member the group no longer counts takes its word with it.
func TestAShortCopyIsReportedUntilItIsWhole(t *testing.T) {
	t.Parallel()
	short, whole := held("a", 197, 70, 266), held("b", 266, 1, 266)
	later := noon.Add(lookEvery)
	start := func(until time.Time) *record {
		r := recordOf("a")
		for at := noon; !at.After(until); at = at.Add(relookEvery) { //fixedwait:stated the instants the test looks at
			r.look(copies(short, false), copies(whole, false), at)
		}
		return r
	}
	if r := start(later.Add(-relookEvery)); len(r.short(noon)) != 0 || !r.unsettled(later) {
		t.Errorf("before a minute %+v is reported, unsettled %t; want nothing and true", r.short(noon), r.unsettled(later))
	}
	r := start(later)
	if got := r.short(noon); len(got) != 1 || !reflect.DeepEqual(got[0], Short{Stream: "S", Member: "b", Missing: 69, Since: noon, Whole: []string{"b"}, member: idOf("b")}) {
		t.Fatalf("after a minute %+v is reported, want S, 69 that b holds", got)
	}
	if !r.unsettled(later) {
		t.Error("a copy that stays short is not looked at every few seconds")
	}
	for name, c := range map[string]struct {
		own, others map[string]streamCopy
		want        int
	}{
		"the member answers without the stream": {copies(short, false), map[string]streamCopy{}, 1},
		"the counts are open": {copies(short, false),
			copies(with(whole, func(c *streamCopy) { c.last, c.msgs = 400, 300 }), false), 1},
		"it is still short an hour on":   {copies(short, false), copies(whole, false), 1},
		"it holds as much again":         {copies(with(whole, func(c *streamCopy) { c.member = idOf("a") }), false), copies(whole, false), 0},
		"the stream is gone from here":   {map[string]streamCopy{}, copies(whole, false), 0},
		"the member is out of the group": {copies(with(short, func(c *streamCopy) { c.members = ids("a", "c") }), false), copies(whole, false), 0},
	} {
		r := start(later)
		r.look(c.own, c.others, noon.Add(time.Hour))
		if got := r.short(noon); len(got) != c.want {
			t.Errorf("%s: %+v is reported, want %d", name, got, c.want)
		}
	}
}

// One look proves no loss that stands: the member it was compared with may have been
// stopped at that very moment, and nothing says what a next look had found.
func TestOneLookRaisesNoAlarm(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	short, whole := copies(held("a", 197, 70, 266), false), copies(held("b", 266, 1, 266), false)
	r.look(short, whole, noon)
	if late := noon.Add(lookEvery); r.unsettled(late) {
		t.Error("a member silent for a minute is still asked every few seconds")
	}
	if got := r.short(noon); len(got) != 0 {
		t.Errorf("one look reports %+v", got)
	}
	r.look(short, whole, noon.Add(time.Hour))
	if got := r.short(noon); len(got) != 0 {
		t.Errorf("two looks an hour apart report %+v", got)
	}
}

// A member that joins may hold what this one lost, so each knows whose copies it hasn't
// compared since it last asked: of every stream it holds, not its own, and until the
// member's answer names the stream.
func TestAMemberKnowsWhichCopiesItHasNotCompared(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	whole := held("a", 266, 1, 266)
	b, c := copies(held("b", 266, 1, 266), false), copies(held("c", 266, 1, 266), false)
	r.look(copies(whole, false), b, noon)
	if !r.unheard("", noon) || !r.unheard(idOf("c"), noon) {
		t.Error("a member that leads nothing waits for no copy, and may be short itself")
	}
	r.look(copies(whole, true), b, noon)
	if !r.unheard("", noon) || !r.unheard(idOf("c"), noon) || r.unheard(idOf("b"), noon) || r.unheard(idOf("a"), noon) || r.unheard(idOf("z"), noon) {
		t.Errorf("after b's answer: any %t, a %t, b %t, c %t, z %t; want c's alone unheard",
			r.unheard("", noon), r.unheard(idOf("a"), noon), r.unheard(idOf("b"), noon), r.unheard(idOf("c"), noon), r.unheard(idOf("z"), noon))
	}
	r.look(copies(whole, true), map[string]streamCopy{}, noon)
	if !r.unheard(idOf("c"), noon) {
		t.Error("an answer that doesn't name the stream passed for its copy")
	}
	r.look(copies(whole, true), c, noon)
	if r.unheard("", noon) {
		t.Error("every copy compared, and one still waited for")
	}
	clear(r.heard)
	r.look(map[string]streamCopy{}, b, noon)
	if !r.unheard("", noon) {
		t.Error("a member whose server doesn't report its copy yet waits for no comparison")
	}
	r.look(map[string]streamCopy{}, map[string]streamCopy{}, noon)
	if r.unheard("", noon) {
		t.Error("a member that no longer holds the stream still waits for a copy")
	}
}

// The member that holds the most more is the one named, a stream at a time.
func TestAShortCopyNamesTheMemberThatHoldsTheMost(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	own := copies(held("a", 100, 1, 266), false)
	for at := time.Duration(0); at <= lookEvery; at += relookEvery {
		r.look(own, copies(held("b", 197, 70, 266), false), noon.Add(at))
		r.look(own, copies(held("c", 266, 1, 266), false), noon.Add(at))
	}
	if got := r.short(noon); len(got) != 1 || got[0].Member != "c" || got[0].Missing != 166 {
		t.Errorf("%+v is reported, want S once, 166 that c holds", got)
	}
}

// The members nobody may stop are named: the one that holds the most, whether it answers
// or not, and each whose last answer holds as much. One that is short as well, whose
// counts are open or that holds none isn't.
func TestAShortCopyNamesTheWholeOnes(t *testing.T) {
	t.Parallel()
	other := held("e", 266, 1, 266)
	other.group = "another"
	r := recordOf("a")
	for _, c := range []streamCopy{held("b", 266, 1, 266), held("c", 197, 70, 266), held("d", 270, 1, 270), other, held("f", 260, 1, 260)} {
		c.members = ids("a", "b", "c", "d", "e", "f")
		r.said[c.member] = report{at: noon, copies: copies(c, false)}
	}
	r.said[idOf("g")] = report{at: noon, copies: map[string]streamCopy{}}
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	own := copies(held("a", 197, 70, 266), false)
	weighAll(r, own, noon)
	if got := r.short(noon); len(got) != 1 || !slices.Equal(got[0].Whole, []string{"b", "d"}) {
		t.Errorf("reported %+v, want b and d named as whole", got)
	}
	// An hour later b is away, d has taken more, and c, short as this one, counts more than b did.
	later := noon.Add(time.Hour)
	for _, c := range []streamCopy{held("d", 1270, 1, 1270), held("c", 1197, 70, 1266)} {
		c.members = ids("a", "b", "c", "d", "e", "f")
		r.said[c.member] = report{at: later, copies: copies(c, false)}
	}
	weighAll(r, copies(held("a", 1197, 70, 1266), false), later)
	if got := r.short(later); len(got) != 1 || !slices.Equal(got[0].Whole, []string{"b", "d"}) {
		t.Errorf("with b away %+v, want b and d named as before", got)
	}
}

// A COPY COUNTED AS WHOLE BESIDE THIS ONE IS WEIGHED ANEW WHEN THIS ONE TURNS OUT TO BE SHORT: as
// full as a short copy is short, and the member that holds more is the only whole one then.
func TestACopyAsFullAsAShortOneIsNotWhole(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	own, fullest := copies(held("a", 197, 70, 266), false), copies(held("b", 266, 1, 266), false)
	third := copies(held("c", 197, 70, 266), true)
	hear := func(member string, theirs map[string]streamCopy, now time.Time) {
		r.hears(idOf(member), "", theirs, now)
		r.look(own, theirs, now)
	}
	hear("c", third, noon)
	if got := r.full["S"][idOf("c")]; got != copyWhole {
		t.Fatalf("before anybody held more, c's copy counts as %q", got)
	}
	r.known["S"] = known{Stream: "S", Since: noon} // Told of from the first look on.
	now := noon.Add(time.Hour)                     // c is away by then.
	hear("b", fullest, now)
	if b, c := r.full["S"][idOf("b")], r.full["S"][idOf("c")]; b != copyWhole || c != copyLacking || !r.copyFirst("S", idOf("b"), now) || r.copyFirst("S", idOf("c"), now) {
		t.Errorf("b's copy counts as %q, c's as %q; copied first: b's %t, c's %t", b, c, r.copyFirst("S", idOf("b"), now), r.copyFirst("S", idOf("c"), now))
	}
}

// THE ONLY WHOLE COPY STAYS THE ONLY ONE WHILE ITS MEMBER IS AWAY: the others go on taking
// messages, and a short copy soon counts more than the whole one did. Whoever starts that
// member is told to copy its store first. Back, it is judged by what it holds then.
func TestTheOnlyWholeCopyIsStillNamedWhenItsMemberIsAway(t *testing.T) {
	t.Parallel()
	r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), leader(held("c", 197, 70, 266)), noon)
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	const start = "copy its stream.store_dir, then start it"
	whole := func(now time.Time, want ...string) {
		t.Helper()
		weighAll(r, own, now)
		if got := r.short(noon); len(got) != 1 || !slices.Equal(got[0].Whole, want) {
			t.Errorf("reported %+v, want %q named as whole", got, want)
		}
	}
	whole(noon, "b")
	later := noon.Add(time.Hour)
	own["S"] = with(held("a", 1197, 70, 1266), func(c *streamCopy) { c.copies = 3 })
	c := with(leader(held("c", 1197, 70, 1266)), func(c *streamCopy) { c.copies = 3 })
	r.said[idOf("c")] = report{at: later, copies: map[string]streamCopy{"S": c}, since: noon, stood: map[string]time.Time{"S": later}}
	whole(later, "b")
	if _, why := r.spare("S", own, before(250), later); !strings.HasSuffix(why, start) {
		t.Errorf("with b away: %q, want %q", why, start)
	}
	r.said[idOf("b")] = report{at: later, copies: map[string]streamCopy{"S": with(held("b", 1266, 1, 1266), func(c *streamCopy) { c.copies = 3 })}, since: later}
	r.said[idOf("c")].copies["S"] = with(c, func(c *streamCopy) { c.msgs, c.first = 1266, 1 })
	whole(later, "b", "c")
}

// A MEMBER THAT HOLDS NO MORE THAN THIS SHORT ONE NOW IS NOT CALLED WHOLE any longer, though the
// one that holds the most is away and there is nothing else to hold it against.
// Nor while that one stands still, which measures nobody.
func TestACopyThatShrankWhileTheFullestIsAwayIsNotCalledWhole(t *testing.T) {
	t.Parallel()
	for _, b := range []streamCopy{held("b", 266, 1, 266), stopped(held("b", 266, 1, 266))} {
		shrinksBeside(t, b)
	}
}

func shrinksBeside(t *testing.T, b streamCopy) {
	t.Helper()
	r, own := threeCopies(held("a", 197, 70, 266), b, leader(held("c", 266, 1, 266)), noon)
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	still := b.writes == writingStopped
	for _, c := range []struct {
		now  time.Time
		copy streamCopy
		want []string
	}{{noon, r.said[idOf("c")].copies["S"], []string{"b", "c"}}, {noon.Add(time.Hour), with(held("c", 197, 70, 266), func(c *streamCopy) { c.copies = 3 }), []string{"b"}}} {
		r.said[idOf("c")] = report{at: c.now, copies: map[string]streamCopy{"S": c.copy}, since: noon}
		if still {
			// b answers on, and is named as whole at neither look.
			r.said[idOf("b")] = report{at: c.now, copies: r.said[idOf("b")].copies, since: noon}
			c.want = slices.DeleteFunc(c.want, func(name string) bool { return name == "b" })
		}
		weighAll(r, own, c.now)
		if got := r.short(c.now); len(got) != 1 || !slices.Equal(got[0].Whole, c.want) {
			t.Errorf("c holds %d messages, b standing still %t: reported %+v, want %q named as whole", c.copy.msgs, still, got, c.want)
		}
	}
}

// A server's report is read into copies of the engine's own account alone, and a stream
// with no raft group is no copy of anything.
func TestCopiesInReadsTheEnginesReplicatedStreams(t *testing.T) {
	t.Parallel()
	stream := func(name, group string) server.StreamDetail {
		return server.StreamDetail{Name: name, RaftGroup: group,
			Cluster: &server.ClusterInfo{RaftGroup: "S-1", Leader: "a", LeaderSince: &noon, Replicas: peers("b", "c")},
			Config:  &server.StreamConfig{MaxAge: time.Minute, Retention: server.InterestPolicy},
			State:   server.StreamState{Msgs: 5, FirstSeq: 2, LastSeq: 9, FirstTime: noon}}
	}
	info := &server.JSInfo{ID: "started once", Now: noon.Add(time.Second), AccountDetails: []*server.AccountDetail{
		{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{stream("S", "S-1"), stream("ONE", ""), stream("NOBODY", "S-3")}},
		{Id: "OTHER", Streams: []server.StreamDetail{stream("T", "S-2")}},
	}}
	// A member that is listed without its id: nobody can tell who is in that group.
	info.AccountDetails[0].Streams[2].Cluster.Replicas = []*server.PeerInfo{peers("b")[0], {Name: "c"}}
	got, _ := copiesIn(info, "a")
	if len(got) != 1 {
		t.Fatalf("read %d copies, want S alone: %+v", len(got), got)
	}
	s := got["S"]
	if !s.leads || s.leader != idOf("a") || s.group != "S-1" || len(s.members) != 3 || s.msgs != 5 || s.first != 2 || s.last != 9 ||
		!s.firstAt.Equal(noon) || !s.at.Equal(info.Now) || s.server != info.ID || s.keepsFor != time.Minute || !s.dropsOnAcks {
		t.Errorf("S reads as %+v", s)
	}
	// A stream of one copy has no group and a leader all the same. One whose log closed while
	// it led goes on naming itself, without since when.
	cluster := info.AccountDetails[0].Streams[0].Cluster
	for _, c := range []struct {
		group, leader, member, want string
	}{{"", "a", "a", "a"}, {"S-1", "a", "a", ""}, {"S-1", "a", "b", "a"}, {"S-1", "", "a", ""}} {
		cluster.RaftGroup, cluster.Leader, cluster.LeaderSince = c.group, c.leader, nil
		want := peerID("")
		if c.want != "" {
			want = idOf(c.want)
		}
		got, _ := copiesIn(info, c.member)
		if s := got["S"]; s.leader != want || s.leads != (c.want == c.member) {
			t.Errorf("%s, naming %q in group %q without since when, reads as led by %q, by itself %t; want %q",
				c.member, c.leader, c.group, s.leader, s.leads, c.want)
		}
	}
	if none, _ := copiesIn(nil, "a"); len(none) != 0 {
		t.Error("no report read as copies")
	}
}

// A STREAM MADE ANEW UNDER ITS NAME HAS NOTHING OF THE OLD ONE'S, whether a look came between the two or the last run noted it: its
// copy here is whole, and is called short neither by what was found of the old one nor at the first look that differs.
//
// Mutation: go by the name alone; or by the last look's group alone, or by the last run's.
func TestAStreamMadeAnewHasNothingOfTheOldOnes(t *testing.T) {
	t.Parallel()
	b := idOf("b")
	mailbox := func(member, group string, msgs uint64) map[string]streamCopy {
		return copies(with(mail(member, msgs), func(c *streamCopy) { c.group = group }), member == "b")
	}
	for name, was := range map[string]func(r *record) (now time.Time){
		"found by this run": func(r *record) (now time.Time) {
			for now = noon; !now.After(noon.Add(lookEvery)); now = now.Add(relookEvery) { //fixedwait:stated the case gives both instants
				r.before = mailbox("a", "S-1", 980)
				r.look(mailbox("a", "S-1", 980), mailbox("b", "S-1", 990), now)
			}
			r.closer[versus{pair{"S", idOf("c")}, b}], r.rest[versus{pair{"S", idOf("c")}, b}] = closeLook{began: now}, now.Add(lookEvery)
			return now
		},
		"noted by the last run": func(r *record) time.Time {
			r.recall(map[string]known{"S": {Stream: "S", Group: "S-1", Member: b, Missing: 10, Since: noon.Add(-time.Hour)}}, nil)
			return noon
		},
	} {
		r := recordOf("a")
		now := was(r)
		if _, short := r.fullest("S"); !short {
			t.Fatalf("%s: the old stream's copy isn't short", name)
		}
		r.before = mailbox("a", "S-2", 990)
		r.look(mailbox("a", "S-2", 990), mailbox("b", "S-2", 990), now)
		if member, short := r.fullest("S"); short || r.shortHere("S") || len(r.standing()) > 0 {
			t.Errorf("%s: the new one's whole copy is short of %s's: %+v", name, r.names[member], r.standing())
		}
		if len(r.closer)+len(r.rest) > 0 {
			t.Errorf("%s: looks at the old one's copies are kept: %v, %v", name, r.closer, r.rest)
		}
		r.before = mailbox("a", "S-2", 989)
		r.look(mailbox("a", "S-2", 989), mailbox("b", "S-2", 990), now.Add(relookEvery))
		if r.shortHere("S") || len(r.standing()) > 0 {
			t.Errorf("%s: the new one's copy is said to be short at the first look that differs: %+v", name, r.standing())
		}
	}
}
