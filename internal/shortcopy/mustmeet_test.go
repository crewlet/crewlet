package shortcopy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// just is member a's record of a mailbox that it holds beside b and c, right after its own start.
func just() *record {
	r := startedRecord("a")
	r.stopped = map[string]rosterThen{"S": {Group: mail("a", 990).group, Members: ids("a", "b", "c")}}
	return r
}

// asks is whether r would ask b or c for a closer look at now, or one goes on.
func asks(r *record, now time.Time) bool {
	return r.proving(idOf("b"), now) || r.proving(idOf("c"), now) || r.looking(now)
}

// ONLY WHERE A MEMBER WAS IN DOUBT DO THE COPIES OF A MAILBOX HAVE TO MEET: back from a crash, short, by its own word not met since it was
// beside such a one, or out of the group before anybody here heard it. Everywhere else they are whole at the first look, and nobody is
// asked for a closer one, or a fleet with many mailboxes would do nothing else.
//
// Mutations: have them meet after any start; not wait for one that wasn't heard; ask while it isn't; take one that left unheard for one that
// was well, or one from another group for that; go by the crash of a member alone; or forget the doubt once whoever was in it is gone.
func TestOnlyAMemberInDoubtHasTheCopiesMeet(t *testing.T) {
	t.Parallel()
	b := idOf("b")
	three, two := []string{"a", "b", "c"}, []string{"a", "c"}
	for name, tc := range map[string]struct {
		runs    map[peerID]run
		before  func(r *record)
		hears   string   // Whom a hears at each look.
		members []string // Who is in the group, all three where none is named.
		then    []string // Who is from the second look on.
		whole   string   // Whose copies are called whole after three looks.
		asks    bool
	}{
		"nobody is":                           {hears: "bc", whole: "a b c"},
		"b came back from a crash":            {runs: map[peerID]run{b: {crashed: true}}, hears: "bc", asks: true},
		"b's copy hadn't met by its word":     {runs: map[peerID]run{b: {unmet: "R S"}}, hears: "bc", asks: true},
		"b's copy of another one hadn't":      {runs: map[peerID]run{b: {unmet: "SS"}}, hears: "bc", whole: "a b c"},
		"a itself did":                        {runs: map[peerID]run{idOf("a"): {crashed: true}}, hears: "bc", asks: true},
		"a's own copy hadn't met as it ended": {runs: map[peerID]run{idOf("a"): {unmet: "S"}}, hears: "bc", asks: true},
		"b's copy is short":                   {before: func(r *record) { r.weighed(pair{"S", b}, copyLacking, lack{Missing: 1}) }, hears: "bc", asks: true},
		"b isn't heard":                       {hears: "c"},
		"b left before it was heard":          {hears: "c", members: two, asks: true},
		"b left later, and wasn't heard":      {hears: "c", then: two, asks: true},
		"b was heard, and left":               {hears: "bc", then: two, whole: "a b c"},
		"b came back from a crash, and left":  {runs: map[peerID]run{b: {crashed: true}}, hears: "bc", then: two, asks: true},
		"b was in another group":              {before: func(r *record) { r.stopped["S"] = rosterThen{Group: "before", Members: ids("a", "b", "c")} }, hears: "c", members: two, whole: "a c"},
		"nobody knows who was in the group":   {before: func(r *record) { r.stopped = nil }, hears: "bc", whole: "a b c"},
	} {
		r, at := just(), noon
		for m, is := range tc.runs {
			r.runs[m] = is
		}
		if tc.before != nil {
			tc.before(r)
		}
		asked := false
		for look := range 3 {
			members := three
			if tc.members != nil {
				members = tc.members
			}
			if look > 0 && tc.then != nil {
				members = tc.then
			}
			in := func(member string) streamCopy {
				return with(atWork(underLead(mail(member, 990), 1, "c")), func(s *streamCopy) { s.members = ids(members...) }) // No look proves two.
			}
			for _, m := range tc.hears {
				if m == 'b' && len(members) < 3 {
					continue
				}
				shows(r, in("a"), in(string(m)), "1", at)
			}
			asked = asked || asks(r, at)
			at = at.Add(relookEvery)
		}
		if got := calledWhole(r); got != tc.whole || asked != tc.asks {
			t.Errorf("%s: the copies of %q are called whole and closer looks are asked for: %t; want %q and %t", name, got, asked, tc.whole, tc.asks)
		}
	}
}

// ONE LOOK IS TRUSTED FOR AS LONG AS NO COPY IS SHORT: a loss that no crash told of shows after a minute, and whoever started beside it may
// have been cut down to it before. Then c, which is alike, has to meet this one, and until then nobody is told that it is whole. A stop
// goes on by the one look.
//
// Mutations: trust on; or take what one look said of c away from the stop too.
func TestAShortCopyFoundLaterEndsWhatOneLookSaid(t *testing.T) {
	t.Parallel()
	r, at, c := just(), noon, pair{"S", idOf("c")}
	mine := underLead(mail("a", 990), 1, "c")
	for _, m := range []string{"b", "c"} {
		shows(r, mine, mail(m, 990), "1", at)
	}
	if shows(r, mine, mail("c", 990), "1", at.Add(relookEvery)); calledWhole(r) != "a b c" {
		t.Fatalf("while no copy is short those of %q are called whole, want all three", calledWhole(r))
	}
	for n := range 16 { // At work, so that no look finds two of them behind the same entry.
		at = noon.Add(time.Duration(2+n) * relookEvery)
		shows(r, atWork(mine), atWork(mail("b", 980)), "1", at)
		shows(r, atWork(mine), atWork(mail("c", 990)), "1", at)
	}
	if !r.shorter[pair{"S", idOf("b")}].stands() {
		t.Fatal("premise: b's copy lacks ten letters for over a minute, and that doesn't stand")
	}
	if r.countsWhole(c) || !r.seemsWhole(c) || r.surely("S", r.self) {
		t.Errorf("once b's copy is short c's counts as whole: %t, goes for a stop: %t, and this one's is called whole: %t; want only a stop to go by it", r.countsWhole(c), r.seemsWhole(c), r.surely("S", r.self))
	}
}

// A LEADER THAT IS ONLY SILENT IS NO REASON TO ASK. A server under load says nothing for ten seconds now and then, and closer looks at all it
// led would be more load. What it led counts as open meanwhile. Once it stays away for two minutes the others prove each other.
//
// Mutations: ask as soon as it is in doubt; or wait for it for good.
func TestALeaderThatIsOnlySilentIsNoReasonToAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		silent time.Duration
		asks   bool
	}{{15 * time.Second, false}, {2*lookEvery - relookEvery, false}, {2*lookEvery + 2*relookEvery, true}} {
		r, asked := ledFleet(), false
		mine := atWork(underLead(mail("a", 990), 2, "b")) // No look finds two of them behind the same entry.
		for d := relookEvery; d <= tc.silent; d += relookEvery {
			shows(r, mine, atWork(mail("c", 990)), "1", noon.Add(d))
			asked = asked || asks(r, noon.Add(d))
		}
		if asked != tc.asks {
			t.Errorf("b led and said nothing for %s: closer looks are asked for: %t, want %t", tc.silent, asked, tc.asks)
		}
		if got := calledWhole(r); got != "" {
			t.Errorf("b led and said nothing for %s: the copies of %q are called whole", tc.silent, got)
		}
	}
}

// NOR IS IT ONE WHERE THIS MEMBER HAS JUST STARTED, and who takes the lead then answers its first question late: once it has, all is as if it had answered at
// once. Every mailbox it leads would have to meet otherwise, after each start of a node beside one under load.
//
// Mutation: leave them to meet once it answered.
func TestALeaderSlowToAnswerAStartIsNoReasonToAsk(t *testing.T) {
	t.Parallel()
	r, at, asked := just(), noon, false
	mine := atWork(underLead(mail("a", 990), 1, "c"))
	look := func(member string) {
		at = at.Add(relookEvery)
		shows(r, mine, atWork(mail(member, 990)), "1", at)
		asked = asked || asks(r, at)
	}
	look("c")
	mine = underLead(mine, 2, "b") // It takes over, and is judged once it answers.
	for range 5 {
		if look("c"); calledWhole(r) != "" {
			t.Fatalf("b leads and wasn't heard yet: the copies of %q are called whole", calledWhole(r))
		}
	}
	for range 2 {
		look("b")
		look("c")
	}
	if got := calledWhole(r); got != "a b c" || asked {
		t.Errorf("b answered after 25 seconds, and nobody was in doubt: the copies of %q are called whole, closer looks are asked for: %t; want all three and none", got, asked)
	}
}

// NOR ARE COPIES THAT ONE LOOK UNDER MAIL TOLD LITTLE OF, once the lead changes: in a rolling restart it does while the member that just started
// has looked at the others once or twice. It wouldn't be done meeting them by its own next stop, say so, and hold up the others half a minute.
//
// Mutations: hold it against a copy that it was found whole at one look alone; or that the looks at it decided nothing.
func TestALeadThatChangesRightAfterAStartEndsNothing(t *testing.T) {
	t.Parallel()
	for name, held := range map[string][]uint64{
		"uneven at first, then alike": {985, 990},
		"uneven at every look":        {985, 984},
	} {
		r, at := just(), noon
		mine := atWork(mail("a", 990))
		mine.term = 1 // Its log still catches up, so it doesn't know yet who leads.
		look := func(member string, msgs uint64) {
			at = at.Add(relookEvery)
			shows(r, mine, atWork(mail(member, msgs)), "1", at)
		}
		for _, msgs := range held {
			look("b", msgs)
			look("c", msgs)
		}
		if !r.trusted["S"] || r.countsWhole(pair{"S", idOf("b")}) {
			t.Fatalf("premise, %s: the copies are trusted: %t, and b's counts as whole: %t; want the first alone", name, r.trusted["S"], r.countsWhole(pair{"S", idOf("b")}))
		}
		mine = underLead(mine, 2, "b")
		for range 2 {
			look("b", held[1])
			look("c", held[1])
		}
		if r.mustMeet["S"] || r.leadOpen("S") {
			t.Errorf("%s: b leads, and nobody was in doubt: the copies have to meet: %t, and its lead is open: %t; want neither", name, r.mustMeet["S"], r.leadOpen("S"))
		}
	}
}

// B WAS CUT DOWN BESIDE A, A IS REMOVED, AND B STOPS CLEANLY: nobody else tells of it then, so B's own list does, and its next start tells the
// others. Else they would give up the last whole copy for being like B's.
//
// Mutations: leave it out of the list; have the start not say it; or take a copy that says so for whole by one look.
func TestAStopSaysWhichCopiesHadNotMet(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mine := with(mail("a", 990), func(c *streamCopy) { c.members = ids("a", "c") })
	list := stopList{Run: "a1", Settled: true, Copies: map[string]stoppedCopy{
		"S": {Group: mine.group, counts: *mine.counts(), Members: groupIs(nil), Unmet: true},
		"T": {Group: "T-1", counts: *mine.counts(), Members: groupIs(nil)},
	}}
	for stream := range list.Copies {
		if err := os.MkdirAll(filepath.Join(streamDir(dir, stream), blocksDir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeList(dir, list); err != nil {
		t.Fatal(err)
	}
	last := BeforeStart(context.WithoutCancel(t.Context()), dir, "a", nil)
	if !last.Clean || last.Unmet != "S" {
		t.Fatalf("the start says %+v of a clean stop whose copy of S hadn't met the others, want that of S alone", last)
	}
	metadata := map[string]string{}
	Begun(metadata, dir, last, noon)
	if is := runOf("a2", metadata, noon, noon); is.crashed || !is.unproven("S") || is.unproven("T") {
		t.Errorf("another member reads of it: crashed %t, S has to be proven %t, T %t; want S alone", is.crashed, is.unproven("S"), is.unproven("T"))
	}
	w := &Watch{storeDir: dir, record: startedRecord("a")}
	if err := w.recall(); err != nil {
		t.Fatal(err)
	}
	if was := w.record.stopped["S"]; was.Group != mine.group || len(was.Members) != 3 {
		t.Errorf("the server that starts knows of S's group %+v, want the three members of then", was)
	}
}

// WHAT B SAYS OF ITS COPY HOLDS A'S BACK: b was cut down beside one that is gone from the group, stopped cleanly and started. Its copy is
// like this one's at every look, for whoever cut it lacked too little for a look under mail to tell. So this member's, which may be the last
// that has everything, isn't given up for it, until the two have met.
//
// Mutations: take b's word for nothing; take it for one that a single look answers; or hold a's back for good.
func TestACopyIsNotGivenUpForOneThatHadNotMet(t *testing.T) {
	t.Parallel()
	b, group := idOf("b"), func(c *streamCopy) { c.members = ids("a", "b") }
	for name, tc := range map[string]struct {
		unmet string
		meets bool
		waits bool
	}{
		"b's had met, or nobody was in doubt": {},
		"b's hadn't":                          {unmet: "S", waits: true},
		"b's hadn't, and they met since":      {unmet: "S", meets: true},
		"b's copy of another one hadn't":      {unmet: "T"},
	} {
		r, at, read := startedRecord("a"), noon, uint64(0)
		r.runs[b] = run{began: noon.Add(-time.Hour), unmet: tc.unmet}
		on := func(member string) streamCopy {
			return with(atWork(mail(member, 990)), func(c *streamCopy) { group(c); c.first, c.last = c.first+read, c.last+read })
		}
		for range 24 {
			at, read = at.Add(relookEvery), read+3
			shows(r, on("a"), on("b"), "1", at)
		}
		for range 8 {
			if at = at.Add(relookEvery); tc.meets { // The work pauses: both rest behind the same entry.
				shows(r, with(mail("a", 990), group), with(mail("b", 990), group), "1", at)
			}
		}
		mine := stopped(on("a"))
		for range 12 {
			at = at.Add(relookEvery)
			shows(r, mine, on("b"), "1", at)
		}
		if got := r.lastOnes(copies(mine, false), false, at); (got != nil) != tc.waits {
			t.Errorf("%s: a's copy stopped and may be the last whole one: %+v; want that: %t", name, got, tc.waits)
		}
	}
}

// A COPY THAT IS MADE ANEW MET NO OTHER, so this member's own has to meet every one again, however well the old one had.
//
// Mutation: let what the old one met stand as it is refilled.
func TestARefillEndsWhatTheOldCopyMet(t *testing.T) {
	r := ledFleet()
	if !r.met["S"] {
		t.Fatal("a's copy met nobody before it is filled")
	}
	(&Watch{record: r}).fills(&aside{Stream: "S"})
	if r.met["S"] || !r.mustMeet["S"] {
		t.Errorf("a's copy is made anew: what the old one met stands: %t, and it has to meet: %t", r.met["S"], r.mustMeet["S"])
	}
}
