package shortcopy

import (
	"testing"
	"time"
)

// shows has r take what member shows, theirs, at a moment when its own log says what mine does.
func shows(r *record, mine, theirs streamCopy, server string, at time.Time) {
	r.before = copies(mine, false)
	r.newLeads(copies(mine, false), at)
	r.hears(theirs.member, server, copies(theirs, false), at)
	r.look(copies(mine, false), copies(theirs, false), at)
}

// holdsLess is member's copy as one look at it finds it now and then while mail is read: three letters that a still counts are gone.
func holdsLess(member string) streamCopy {
	return with(atWork(mail(member, 987)), func(c *streamCopy) { c.first += 3 })
}

// ONCE THE LEAD CHANGES EACH COPY IS JUDGED BY HOW IT STOOD BEFORE, not by the one look that comes next: under mail a whole one shows a
// few letters less now and then. What is news is that its member crashed or started in doubt, that it was found short, stopped being
// written or was made anew, or that this member's own was found short.
//
// Mutations: judge a new leader by the last look at it; forget how it stood at a look that shows it with less; or go by how it stood
// though one of those came since.
func TestANewLeaderIsJudgedByHowItStoodBefore(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), pair{"S", idOf("c")}
	short := func(r *record) { r.weighed(c, copyLacking, lack{Missing: 5, Messages: 990, Last: 1000}) }
	for name, tc := range map[string]struct {
		dead           bool // Whether b came back from a crash, led just before c, and is gone.
		before, unlike bool // Whether the look before c leads shows its copy with less, and whether the first ones after that do.
		since          func(r *record)
		met            bool          // Whether what was met before stands.
		spared         bool          // Whether b needn't be met again.
		whole          time.Duration // By when this member calls its own copy whole again, 0 for never.
	}{
		"c is whole":                    {met: true, whole: 2 * time.Second},
		"c shows less at first":         {unlike: true, met: true, whole: 2 * time.Second},
		"c showed less just before":     {before: true, unlike: true, met: true, whole: 2 * time.Second},
		"c was found short since":       {since: short},
		"c crashed since":               {since: func(r *record) { r.runs[c.member] = run{crashed: true}; r.startedAnew(c.member) }},
		"c stopped being written since": {since: func(r *record) { r.weighed(c, copyStopped, lack{}) }},
		"a's own was found short since": {since: func(r *record) {
			r.differs[pair{"S", b}] = difference{known: noon}
			r.newLeads(r.own, noon.Add(2*relookEvery))
			delete(r.differs, pair{"S", b})
			for _, m := range r.groups["S"] { // Each is judged anew then ([record.weighAnew]).
				if m != r.self {
					r.weighed(pair{"S", m}, copyUnseen, lack{})
				}
			}
		}},
		"c's was made anew since": {since: func(r *record) {
			r.newLeads(copies(with(r.own["S"], func(c *streamCopy) { c.members = ids("a", "b") }), false), noon.Add(2*relookEvery))
			r.weighed(c, copyUnseen, lack{})
		}},
		"the copies are those of a new group": {since: func(r *record) {
			r.newLeads(copies(with(r.own["S"], func(c *streamCopy) { c.group = "S-2" }), false), noon.Add(2*relookEvery))
			r.weighed(c, copyUnseen, lack{})
		}},
		"b led and is gone":                         {dead: true, spared: true, whole: time.Minute},
		"b led and is gone, c shows less at first":  {dead: true, unlike: true, spared: true, whole: time.Minute},
		"b led and is gone, c was found short":      {dead: true, since: short},
		"b led and is gone, c showed less and less": {dead: true, before: true, unlike: true, spared: true, whole: time.Minute},
	} {
		r, at, term := ledFleet(), noon.Add(relookEvery), uint64(1)
		if tc.before {
			shows(r, underLead(mail("a", 990), term, "c"), holdsLess("c"), "1", at)
			r.newLeads(r.own, at.Add(time.Second))
			at = at.Add(relookEvery)
		}
		if tc.dead {
			term++
			r.runs[b] = run{crashed: true, began: at}
			r.newLeads(copies(underLead(mail("a", 990), term, "b"), false), at)
			at = at.Add(300 * time.Millisecond)
		}
		mine := underLead(mail("a", 990), term+1, "c")
		if !tc.dead {
			mine.ledBy = b // c led before, so b takes over and c does once more.
			r.newLeads(copies(mine, false), at)
			mine = underLead(mine, term+2, "c")
		}
		r.newLeads(copies(mine, false), at)
		if r.own = copies(mine, false); tc.since != nil {
			tc.since(r)
		}
		whole, spared := time.Duration(0), false
		for after := time.Second; after < 10*time.Minute; after += relookEvery {
			if !tc.dead {
				shows(r, mine, mail("b", 990), "1", at.Add(after))
			}
			theirs := mail("c", 990)
			if tc.unlike && after <= freshFor+relookEvery {
				theirs = holdsLess("c")
			}
			shows(r, mine, theirs, "1", at.Add(after))
			if after == freshFor+relookEvery+time.Second && r.met["S"] != tc.met {
				t.Errorf("%s: what was met before stands: %t, want %t", name, r.met["S"], tc.met)
			}
			spared = spared || r.needsNot("S", r.self, b)
			if whole == 0 && r.surely("S", r.self) {
				whole = after
			}
		}
		if spared != tc.spared {
			t.Errorf("%s: b's copy needn't be met again: %t, want %t", name, spared, tc.spared)
		}
		if tc.whole > 0 && (whole == 0 || whole > tc.whole) || tc.whole == 0 && tc.dead && whole > 0 {
			t.Errorf("%s: this member calls its own copy whole after %s, want by %s (0s is never)", name, whole, tc.whole)
		}
	}
}

// A STOP GOES BY THE ONE LOOK AFTER A NEW LEADER TOO that was found whole by one itself: any member that started a while ago under mail
// that doesn't pause knows no more of the others. NOT AFTER ONE THAT CAME BACK FROM A CRASH,
// though this member first saw it after that and found it alike once.
//
// Mutations: put the others in doubt whoever leads; never; judge the newest leader alone; or go by one look again once the next leads.
func TestAStoppedCopyIsLetGoAfterALeaderFoundWholeOnce(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), idOf("c")
	for name, tc := range map[string]struct {
		leaders []string
		silent  peerID
		crashed peerID // Whose server came back from a crash before this one started.
		judged  bool   // Whether each was judged before the next one led.
		waits   bool
	}{
		"the leader stays":                       {},
		"c takes the lead":                       {leaders: []string{"c"}},
		"c takes it and isn't heard for a while": {leaders: []string{"c"}, silent: c},
		"c came back from a crash":               {leaders: []string{"c"}, crashed: c, waits: true},
		"c did, and b leads after it":            {leaders: []string{"c", "b"}, crashed: c, waits: true},
		"c did, and leads after b":               {leaders: []string{"b", "c"}, crashed: c, waits: true},
		"c did, and b leads once that is judged": {leaders: []string{"c", "b"}, crashed: c, judged: true, waits: true},
		"c led before, and isn't heard either":   {leaders: []string{"c", "b"}, silent: c},
		"b came back from a crash, and c leads":  {leaders: []string{"c"}, crashed: b},
	} {
		for _, answers := range [][]peerID{{b, c}, {c, b}} {
			r, mine, at, read := startedRecord("a"), underLead(mail("a", 990), 1, "b"), noon, uint64(0)
			r.runs[b], r.runs[c] = run{began: noon.Add(-time.Hour)}, run{began: noon.Add(-time.Hour)}
			if tc.crashed != "" {
				r.runs[tc.crashed] = run{crashed: true, began: noon.Add(-time.Hour)}
			}
			look := func(silent peerID) {
				at, read = at.Add(relookEvery), read+3
				on := func(c streamCopy) streamCopy { c.first, c.last = c.first+read, c.last+read; return atWork(c) }
				if mine.writes == writingOn {
					mine = underLead(on(mail("a", 990)), mine.term, nameOf(mine.ledBy))
				}
				r.newLeads(copies(mine, false), at)
				for _, m := range answers {
					if m != silent {
						shows(r, mine, on(mail(nameOf(m), 990)), "1", at)
					}
				}
			}
			for range 12 {
				look("")
			}
			for i, leader := range tc.leaders {
				mine = underLead(mine, uint64(2+i), leader)
				if r.newLeads(copies(mine, false), at.Add(time.Duration(1+i)*time.Second)); tc.judged {
					look("")
				}
			}
			for range 6 {
				look(tc.silent)
			}
			mine = stopped(mine)
			for range 12 {
				look("")
			}
			if got := r.lastOnes(copies(mine, false), false, at); (got != nil) != tc.waits {
				t.Errorf("%s, %s answers first: a minute after a's copy stopped it may be the last whole one: %+v; want that: %t", name, nameOf(answers[0]), got, tc.waits)
			}
		}
	}
}

// WHAT A COPY SHOWED COUNTS AS BEFORE THE NEXT LEAD only once this member's own log was read again and shows the same one: c may be cut
// down, and say so, a moment before a's log tells of the leader that did it. And where nobody knows what it showed before, as a has only
// just started, it isn't as it was.
//
// Mutations: take its last word whenever that came; or what it shows once the leader is judged.
func TestWhatACopyShowedBeforeALeadIsWhatCounts(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), pair{"S", idOf("c")}
	for name, r := range map[string]*record{"it was heard before": ledFleet(), "this member has just started": startedRecord("a")} {
		at := noon.Add(relookEvery)
		cutDown := with(mail("c", 960), func(c *streamCopy) { c.first += 30 })
		if name == "it was heard before" {
			shows(r, underLead(mail("a", 990), 1, "c"), cutDown, "1", at)
			r.weighed(c, copyWhole, lack{})
		} else {
			r.newLeads(copies(underLead(mail("a", 990), 1, "c"), false), at)
		}
		r.runs[b] = run{crashed: true, began: at}
		mine := underLead(mail("a", 990), 2, "b")
		r.newLeads(copies(mine, false), at.Add(time.Second))
		if name != "it was heard before" {
			r.runs[c.member] = run{began: noon.Add(-time.Hour)}
			shows(r, mine, mail("c", 990), "1", at.Add(time.Second))
		}
		shows(r, mine, mail("b", 960), "2", at.Add(time.Second))
		mine = stopped(mine)
		shown := cutDown
		if name != "it was heard before" {
			shown = mail("c", 990)
		}
		for after := relookEvery; after < 5*time.Minute; after += relookEvery {
			shows(r, mine, shown, "1", at.Add(after))
		}
		if is, doubt := r.cut[c]; !doubt || is.once || r.seemsWhole(c) {
			t.Errorf("%s: c's copy counts as one that lost nothing beside b's lead: in doubt %t, %+v", name, doubt, is)
		}
	}
}

// WHAT THIS MEMBER'S OWN COPY MET BEFORE A LEADER IN DOUBT IS VOID, as what the others met: after it the own one meets each anew, twice.
//
// Mutation: let what it met itself stand, or what the others did.
func TestWhatTheOwnCopyMetEndsWithALeaderInDoubt(t *testing.T) {
	t.Parallel()
	r, at := ledFleet(), noon.Add(relookEvery)
	for _, m := range ids("b", "c") {
		r.notes(versus{pair{"S", r.self}, m}, proof{since: noon.Add(-staysFor), last: noon})
		r.notes(versus{pair{"S", m}, r.self}, proof{since: noon.Add(-staysFor), last: noon})
	}
	mine := underLead(mail("a", 990), 2, "b")
	r.runs[idOf("b")] = run{crashed: true, began: at}
	r.newLeads(copies(mine, false), at)
	hearsFrom(r, mine, "b", "2", at)
	hearsFrom(r, mine, "c", "1", at.Add(time.Second))
	if r.met["S"] || r.surely("S", r.self) {
		t.Error("after one look a's copy counts as having met every other one, by what it met before b led")
	}
	if r.countsWhole(pair{"S", idOf("c")}) {
		t.Error("after one look c's copy counts as whole, by what that met before b led")
	}
	for after := relookEvery; after <= 2*staysFor; after += relookEvery {
		hearsFrom(r, mine, "c", "1", at.Add(after))
	}
	if !r.met["S"] {
		t.Error("a minute later a's copy hasn't met c's twice")
	}
}

// EACH MEMBER THAT MAY HAVE LED IS JUDGED, whatever comes before that: a term that went by unseen is that still once the next one is
// there, and a log that doesn't run tells of no leader at all. And a member that heard nobody for minutes before the lead can't have
// seen the copy of the one in doubt filled again.
//
// Mutations: judge the leaders by name again once one follows an unseen term; take a log that doesn't run for one whose leader stays;
// or forget how long nobody was heard once somebody is.
func TestWhatCameBeforeTheJudgementCounts(t *testing.T) {
	t.Parallel()
	b, at := idOf("b"), noon.Add(relookEvery)
	r := ledFleet()
	r.runs[b] = run{crashed: true, began: at}
	r.newLeads(copies(underLead(mail("a", 990), 3, "c"), false), at)
	mine := underLead(mail("a", 990), 4, "a")
	r.newLeads(copies(mine, false), at.Add(time.Second))
	hearsFrom(r, mine, "b", "2", at.Add(2*time.Second))
	hearsFrom(r, mine, "c", "1", at.Add(2*time.Second))
	if r.met["S"] {
		t.Error("b may have led in the term that went by unseen, and what was met before stands")
	}

	r = ledFleet()
	mine = underLead(mail("a", 990), 0, "")
	r.newLeads(copies(mine, false), at)
	hearsFrom(r, mine, "c", "1", at.Add(time.Second))
	if whole := calledWhole(r); whole != "" {
		t.Errorf("a's log doesn't run, so whoever leads now can't be told, and %q are called whole", whole)
	}
	r.runs[b] = run{crashed: true, began: at}
	mine = underLead(mail("a", 990), 1, "c")
	for _, m := range []string{"b", "c"} {
		hearsFrom(r, mine, m, map[string]string{"b": "2", "c": "1"}[m], at.Add(2*time.Second))
	}
	if !r.met["S"] {
		t.Error("a's log runs again in the same term, so nobody else led, and what was met before is void")
	}

	r, at = ledFleet(), noon.Add(2*lookEvery+relookEvery)
	r.runs[b] = run{crashed: true, began: noon}
	mine = underLead(mail("a", 990), 2, "b")
	r.newLeads(copies(mine, false), at)
	hearsFrom(r, mine, "c", "1", at.Add(time.Second))
	hearsFrom(r, mine, "c", "1", at.Add(2*time.Second))
	hearsFrom(r, mine, "b", "2", at.Add(3*time.Second))
	if r.met["S"] || r.needsNot("S", r.self, b) {
		t.Errorf("nobody was heard for two minutes, b's copy may have been filled meanwhile, and it needn't be met")
	}
}

// ONE THAT WAS IN DOUBT AS IT LED IS THAT STILL when it leads again: b, which showed fewer before that and wasn't heard then, and c,
// which b may have cut down, once b's copy was filled and is met as any other. What the others met in between is void then.
//
// Mutations: take one that nobody heard for as whole as it was before; or have c stay any better for having b alone to thank.
func TestALeaderInDoubtIsThatWhenItLeadsAgain(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), idOf("c")
	r, at := ledFleet(), noon.Add(relookEvery)
	r.shorter[pair{"S", b}] = difference{since: noon, last: at}
	mine := underLead(mail("a", 990), 2, "b")
	r.newLeads(copies(mine, false), at)
	for after := relookEvery; after <= lookEvery+staysFor; after += relookEvery {
		hearsFrom(r, mine, "c", "1", at.Add(after))
	}
	if !r.met["S"] {
		t.Fatal("a's copy and c's met for a minute, b needn't be met, and a's hasn't met all it has to")
	}
	at = at.Add(lookEvery + staysFor + relookEvery)
	mine = underLead(mine, 3, "c")
	hearsFrom(r, mine, "c", "1", at)
	mine = underLead(mine, 4, "b")
	r.newLeads(copies(mine, false), at.Add(time.Second))
	r.hears(b, "1", copies(atWork(mail("b", 990)), false), at.Add(time.Second))
	r.newLeads(copies(mine, false), at.Add(2*time.Second))
	if r.met["S"] {
		t.Error("b showed fewer and nobody heard it when it led, it leads again, and what was met in between stands")
	}

	r, at = ledFleet(), noon.Add(relookEvery)
	r.runs[b] = run{crashed: true, began: at}
	mine = underLead(mail("a", 990), 2, "b")
	r.newLeads(copies(mine, false), at)
	hearsFrom(r, mine, "b", "2", at)
	hearsFrom(r, mine, "c", "1", at.Add(relookEvery))
	r.newLeads(copies(with(mine, func(c *streamCopy) { c.lowered = true }), false), at.Add(2*relookEvery))
	mine = underLead(mine, 3, "c")
	r.newLeads(copies(mine, false), at.Add(3*relookEvery))
	hearsFrom(r, mine, "c", "1", at.Add(3*relookEvery))
	hearsFrom(r, mine, "c", "1", at.Add(relookEvery+staysFor))
	if is := r.proofs[pair{"S", r.self}][c]; is.twice() {
		t.Error("c may have been cut down by b, led since, and what a's copy met of it before that counts")
	}
}

// ONLY THIS MEMBER'S OWN COPY NEEDN'T MEET THE ONE IN DOUBT, for what it may have lost to that it lacks itself. Of another's that isn't
// known, so it meets both. And while there is such a one everyone is asked at each tick, or a refill of its copy would be missed.
//
// Mutations: spare every member's copy; or ask once a minute.
func TestTheOneInDoubtIsSparedForTheOwnCopyAlone(t *testing.T) {
	t.Parallel()
	r, at := ledFleet(), noon.Add(relookEvery)
	b, c := idOf("b"), idOf("c")
	r.runs[b] = run{crashed: true, began: at}
	mine := underLead(mail("a", 990), 2, "b")
	r.newLeads(copies(mine, false), at)
	hearsFrom(r, mine, "b", "2", at)
	hearsFrom(r, mine, "c", "1", at)
	r.disproves(pair{"S", c})
	twice := proof{since: at, last: at.Add(staysFor)}
	r.notes(versus{pair{"S", c}, r.self}, twice)
	r.notes(versus{pair{"S", r.self}, c}, twice)
	if own, theirs := r.metEvery("S", r.self), r.metEvery("S", c); !own || theirs {
		t.Errorf("a's copy and c's met twice, and b's leader's none: a's met all it has to: %t, want true; c's: %t, want false", own, theirs)
	}
	r.heard = map[pair]bool{{"S", b}: true, {"S", c}: true}
	if !r.unheard("", at.Add(staysFor)) {
		t.Error("b's copy needn't be met while it isn't filled, and everyone is asked once a minute only")
	}
}

// BESIDE A COPY THAT STANDS STILL NO LOOK IS CLOSER: that one is at no entry of the log any more, so nothing would ever meet it, and
// each such look asks forty times. Nor does what one shows beside it prove another copy that was found alike once.
//
// Mutations: look closer all the same; or take one that shows as many as it did for proven.
func TestNoCloserLookBesideACopyThatStandsStill(t *testing.T) {
	t.Parallel()
	r, c, at := ledFleet(), pair{"S", idOf("c")}, noon.Add(relookEvery)
	mine := stopped(underLead(mail("a", 990), 1, "c"))
	r.cut[c] = cut{held: mail("c", 990)}
	r.own = copies(mine, false)
	if theirs, _ := r.open("S", c.member, at); !theirs {
		t.Fatal("c's copy is in doubt, and while a's is written no look at it is closer")
	}
	r.standsStill(r.own, false, at)
	if theirs, _ := r.open("S", c.member, at); theirs {
		t.Error("c's copy is looked at closer beside one that stands still")
	}
	r.cut[c] = cut{held: mail("c", 990), once: true}
	for after := time.Duration(0); after <= lookEvery; after += relookEvery {
		hearsFrom(r, mine, "c", "1", at.Add(after))
	}
	if is, doubt := r.cut[c]; !doubt || !is.once {
		t.Errorf("c's copy was found alike once, and beside one that stands still it came to be proven: %+v, %t", is, doubt)
	}
}

// A PROVEN COPY THAT SHOWS LESS AT ONE LOOK IS PROVEN STILL at the next that finds it alike, whoever it was that it met.
//
// Mutation: have it meet others twice again.
func TestAProvenCopyIsProvenAfterALookThatShowsLess(t *testing.T) {
	t.Parallel()
	r, c, mine := ledFleet(), pair{"S", idOf("c")}, underLead(mail("a", 990), 1, "c")
	r.notes(versus{c, idOf("b")}, proof{since: noon.Add(-staysFor), last: noon})
	r.cut[pair{"S", idOf("b")}] = cut{}
	shows(r, mine, holdsLess("c"), "1", noon.Add(relookEvery))
	less := r.countsWhole(c)
	shows(r, mine, mail("c", 990), "1", noon.Add(2*relookEvery))
	if whole := r.countsWhole(c); less || !whole {
		t.Errorf("c's copy counts as whole where it shows less: %t, and once it is alike again: %t", less, whole)
	}
}

// WHAT STARTED WHILE A MEMBER THAT CRASHED WASN'T HEARD MAY HAVE BEEN CUT DOWN BY IT, and the one look that it had been found whole at
// before says nothing of that: no stop goes by it any more. Nor does one where that look was all that spoke for the copy by then.
//
// Mutations: leave a copy that one look found whole as it is then, or one that only such a look vouched for.
func TestOneLookSaysNothingOnceACrashedMemberMayHaveLed(t *testing.T) {
	t.Parallel()
	for _, once := range []bool{false, true} {
		r, b, c, mine := recordOf("a"), idOf("b"), pair{"S", idOf("c")}, underLead(mail("a", 990), 1, "c")
		r.groups["S"] = ids("a", "b", "c")
		hearsFrom(r, mine, "b", "1", noon)
		hearsFrom(r, mine, "c", "1", noon)
		hearsFrom(r, mine, "c", "2", noon.Add(relookEvery))
		if !r.countsWhole(c) {
			t.Fatal("c just started beside nobody in doubt, was found alike at one look, and doesn't count as whole")
		}
		if once {
			r.cut[c] = cut{held: mail("c", 990), once: true}
		}
		if !r.seemsWhole(c) {
			t.Fatalf("only one look vouches for c's copy: %t, and no stop goes by it", once)
		}
		r.runs[b] = run{crashed: true, began: noon.Add(2 * relookEvery)}
		hearsFrom(r, mine, "b", "2", noon.Add(2*relookEvery))
		if r.seemsWhole(c) {
			t.Errorf("b crashed, wasn't heard while c started, and a stop still goes by the one look at c's copy from before; that alone vouched for it: %t", once)
		}
	}
}
