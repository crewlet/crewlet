package shortcopy

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

// underLead is c with what its own server's log says: its term, and who leads it.
func underLead(c streamCopy, term uint64, leader string) streamCopy {
	c.term, c.ledBy = term, idOf(leader)
	return c
}

// ledFleet is member a's record of a mailbox that a, b and c hold whole and a met them all of, as it was at noon. c leads its log.
func ledFleet() *record {
	r := recordOf("a")
	r.groups["S"], r.own = ids("a", "b", "c"), copies(underLead(mail("a", 990), 1, "c"), false)
	for _, m := range ids("b", "c") {
		p := pair{"S", m}
		r.runs[m], r.judged[p] = run{began: noon.Add(-time.Hour)}, true
		r.hears(m, "1", copies(mail(nameOf(m), 990), false), noon)
		r.weighed(p, copyWhole, lack{})
	}
	r.newLeads(r.own, noon)
	r.newLeads(r.own, noon.Add(time.Millisecond)) // The same lead still, so what they said at noon came before the next one.
	return r
}

// hearsFrom has r take member's answer, whose copy is alike, at a moment when its own log says what mine does.
func hearsFrom(r *record, mine streamCopy, member, server string, at time.Time) {
	theirs := copies(mail(member, mine.msgs), false)
	r.before = copies(mine, false)
	r.newLeads(copies(mine, false), at)
	r.hears(idOf(member), server, theirs, at)
	r.look(copies(mine, false), theirs, at)
}

// calledWhole is whose copies r calls whole.
func calledWhole(r *record) string {
	out := []string{}
	for _, m := range []string{"a", "b", "c"} {
		if r.surely("S", idOf(m)) {
			out = append(out, m)
		}
	}
	return strings.Join(out, " ")
}

// A SERVER THAT NAMES ITSELF ALONE FOR A LOOK, as while it makes its copy anew, tells nothing of who leads: what was known is held against
// the next look that names the group. A mailbox that keeps one copy has nobody to lead it.
//
// Mutation: forget who led where the group counts one.
func TestALookThatNamesNobodyForgetsNoLeader(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		copies      int
		term        uint64
		leader      string
		open, known bool
	}{
		"b leads since":       {copies: 3, term: 2, leader: "b", open: true, known: true},
		"c leads again since": {copies: 3, term: 2, leader: "c", open: true, known: true},
		"c still leads":       {copies: 3, term: 1, leader: "c", known: true},
		"it keeps one copy":   {copies: 1},
	} {
		r := ledFleet()
		alone := with(mail("a", 990), func(c *streamCopy) { c.members, c.copies, c.leads, c.leader = ids("a"), tc.copies, true, c.member })
		r.newLeads(copies(alone, false), noon.Add(lookEvery))
		if _, known := r.led["S"]; known != tc.known {
			t.Errorf("%s: who led is known after the look that names nobody: %v, want %v", name, known, tc.known)
		}
		if !tc.known {
			continue
		}
		r.newLeads(copies(underLead(mail("a", 990), tc.term, tc.leader), false), noon.Add(2*lookEvery))
		if open := r.leadOpen("S"); open != tc.open {
			t.Errorf("%s: its lead is to be judged: %v, want %v", name, open, tc.open)
		}
	}
}

// A SHORT LEADER MAKES THE OTHERS SHORT as it hands mail out, with no start and no silence. So nothing is called whole from the moment a new
// leader is there until it has answered, and what was met before it ends where its copy doesn't count as whole. Where a leader
// can't be named, each member may be it.
//
// Mutations: go on with what was met; call a copy whole before the leader has answered, or have one vouch for another; let a stop
// go by a look before it; go by the leader's name where a term went by unseen, or where the name stays; wait for one that gives no
// answer; take one that may have been cut down for whole; or wait a minute for the leader's answer.
func TestANewLeaderInDoubtEndsWhatWasMet(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		crashed string // Who came back from a crash meanwhile.
		silent  string
		cut     string // Whose server started beside one whose copy nobody can vouch for, so its own may have been cut down.
		term    uint64
		leader  string
		met     bool
	}{
		"it is whole":                               {term: 2, leader: "b", met: true},
		"it came back from a crash":                 {crashed: "b", term: 2, leader: "b"},
		"it may have been cut down itself":          {cut: "b", term: 2, leader: "b"},
		"another one did":                           {crashed: "b", term: 1, leader: "c", met: true},
		"a term went by unseen":                     {crashed: "b", term: 3, leader: "c"},
		"a term went by unseen, and this one leads": {crashed: "b", term: 3, leader: "a"},
		"its name stays though the term moved":      {crashed: "b", term: 2, leader: "c"},
		"this member itself leads":                  {crashed: "b", term: 2, leader: "a", met: true},
		"a term went by unseen, and all are whole":  {term: 7, leader: "c", met: true},
		"it gives no answer":                        {silent: "b", term: 2, leader: "b"},
	} {
		r, at := ledFleet(), noon.Add(relookEvery)
		if whole := calledWhole(r); whole != "a b c" {
			t.Fatalf("%s: before that %q are called whole, want all three", name, whole)
		}
		if tc.cut != "" {
			r.cut[pair{"S", idOf("c")}] = cut{}
			r.doubts(idOf(tc.cut), func(string) bool { return false })
			delete(r.cut, pair{"S", idOf("c")})
		}
		mine := underLead(mail("a", 990), tc.term, tc.leader)
		r.newLeads(copies(mine, false), at)
		r.heard = map[pair]bool{{"S", idOf("b")}: true, {"S", idOf("c")}: true}
		waits := tc.term > 1 && (tc.leader != "a" || tc.term > 2)
		if again := r.unheard("", at); again != waits {
			t.Errorf("%s: everyone is asked again at once: %t, want %t", name, again, !again)
		}
		whole, vouches := calledWhole(r), r.vouches(versus{pair{"S", idOf("c")}, idOf("b")})
		if waits && (whole != "" || vouches) {
			t.Errorf("%s: %q are called whole before the new leader has answered, and b vouches for c: %t", name, whole, vouches)
		}
		for _, after := range []time.Duration{time.Second, freshFor + 2*time.Second} {
			for _, m := range []string{"b", "c"} {
				server := "1"
				if m == tc.crashed {
					r.runs[idOf(m)], server = run{crashed: true, began: at}, "2"
				}
				if m != tc.silent {
					hearsFrom(r, mine, m, server, at.Add(after))
				}
			}
		}
		if r.met["S"] != tc.met {
			t.Errorf("%s: what this member's copy met before stands: %t, want %t", name, r.met["S"], tc.met)
		}
		if whole := calledWhole(r); (whole != "") != tc.met {
			t.Errorf("%s: %q are called whole once all that answer have", name, whole)
		}
	}
	r, c, at := ledFleet(), pair{"S", idOf("c")}, noon.Add(relookEvery)
	r.cut[c], r.runs[idOf("b")] = cut{once: true}, run{crashed: true, began: at}
	seemed := r.seemsWhole(c)
	hearsFrom(r, underLead(mail("a", 990), 2, "b"), "b", "2", at)
	if seems := r.seemsWhole(c); !seemed || seems {
		t.Errorf("a stop goes by the one look at c's copy: %t, and still once a leader in doubt may have cut that down: %t", seemed, seems)
	}
}

// A NAME THAT COMES LATER IS JUDGED THEN. A member that votes knows the new term before it knows who won it, and one that has just
// started knows no leader at first.
//
// Mutation: judge a term by the leader that was named before it; take the first one that is named for one that was there; or judge
// a term whose leader was never named by the next one's.
func TestALeaderIsJudgedOnceItIsNamed(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]streamCopy{"a vote": underLead(mail("a", 990), 2, "c"), "a start": underLead(mail("a", 990), 2, "c")} {
		r, at := ledFleet(), noon.Add(relookEvery)
		if first.ledBy = ""; name == "a start" {
			delete(r.led, "S")
		}
		r.runs[idOf("b")] = run{crashed: true, began: noon}
		hearsFrom(r, first, "b", "2", at)
		hearsFrom(r, first, "c", "1", at)
		if whole := calledWhole(r); whole != "" || !r.met["S"] {
			t.Errorf("%s: with no leader named %q are called whole, and what was met stands: %t; want none, and it stands", name, whole, r.met["S"])
		}
		hearsFrom(r, underLead(first, 2, "b"), "b", "2", at.Add(time.Second))
		if r.met["S"] {
			t.Errorf("%s: what was met before stands though the leader came back from a crash", name)
		}
	}
	r, at, mine := ledFleet(), noon.Add(relookEvery), underLead(mail("a", 990), 2, "a")
	mine.ledBy = ""
	r.runs[idOf("b")] = run{crashed: true, began: noon}
	hearsFrom(r, mine, "b", "2", at)
	for _, m := range []string{"b", "c"} {
		hearsFrom(r, underLead(mine, 3, "a"), m, map[string]string{"b": "2", "c": "1"}[m], at.Add(time.Second))
	}
	if r.met["S"] {
		t.Error("what was met before stands, though one that came back from a crash may have led while no leader was named")
	}
}

// ONE THAT LED FOR A MOMENT IS JUDGED TOO, though another leads before it has answered, or it never does: what it cut down the next
// leader needn't have. A refill in between makes it no better, for what it had cut down stays short. Nobody else is judged: a member
// that is only away led nothing, and keeps none in doubt.
//
// Mutations: judge the last leader alone, or everyone; count one that led twice as two; or judge one again once that is done.
func TestEachLeaderIsJudgedThoughTheNextOneIsThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		crashed, silent string
		again           bool     // Whether b's server started once more before it answers, cleanly and with its copy filled.
		leaders         []string // One a second, each in the next term.
		met, spared     bool     // Whether what was met before stands, and whether b's copy needn't be met again.
	}{
		"it is back from a crash":              {crashed: "b", leaders: []string{"b", "c"}, spared: true},
		"and gone again":                       {crashed: "b", silent: "b", leaders: []string{"b", "c"}, spared: true},
		"and refilled before it answers":       {crashed: "b", again: true, leaders: []string{"b", "c"}},
		"and led once more, by turns":          {crashed: "b", leaders: []string{"b", "c", "b"}, spared: true},
		"and the third one leads":              {crashed: "b", leaders: []string{"b", "c", "a"}, spared: true},
		"it is whole":                          {leaders: []string{"b", "c"}, met: true},
		"it is whole, and another one is away": {silent: "c", leaders: []string{"b", "a"}, met: true},
	} {
		r, at, mine := ledFleet(), noon.Add(relookEvery), streamCopy{}
		if tc.crashed != "" {
			r.runs[idOf(tc.crashed)] = run{crashed: true, began: at}
		}
		for i, leader := range tc.leaders {
			mine, at = underLead(mail("a", 990), uint64(2+i), leader), at.Add(time.Second)
			r.newLeads(copies(mine, false), at)
			if whole := calledWhole(r); whole != "" {
				t.Errorf("%s: %q are called whole while %s leads and nobody has answered", name, whole, leader)
			}
		}
		if tc.again { // It goes on as one that came back from a crash until its copy met every other one ([Watch.LeaveList]).
			r.runs[idOf("b")] = run{crashed: true, began: at, refilled: map[string]time.Time{"S": at}}
		}
		for _, after := range []time.Duration{time.Second, freshFor + 2*time.Second} {
			for _, m := range []string{"b", "c"} {
				server := "1"
				if m == tc.crashed {
					server = "2"
				}
				if m != tc.silent {
					hearsFrom(r, mine, m, server, at.Add(after))
				}
			}
		}
		r.newLeads(copies(mine, false), at.Add(freshFor+3*time.Second))
		if spared := r.needsNot("S", r.self, idOf("b")); r.met["S"] != tc.met || spared != tc.spared {
			t.Errorf("%s: what was met before stands: %t, want %t; b's copy needn't be met: %t, want %t", name, r.met["S"], tc.met, spared, tc.spared)
		}
		if whole := calledWhole(r); (whole != "") != tc.met || len(r.led["S"].before) > 0 {
			t.Errorf("%s: %q are called whole once all that answer have, and still to be judged: %v", name, whole, r.led["S"].before)
		}
	}
}

// A COPY THAT ITS MEMBER NO LONGER WRITES MAY BE THE LAST WHOLE ONE once a member came back from a crash and led: that one may have
// had the others drop what it lacks, this copy stands still and meets none of them again, and once mail was read their count tells
// nothing either. That doesn't end by itself. Where the leader stayed, or nothing was read, the member goes.
//
// Mutation: put no copy in doubt beside one that stands still, or end that doubt by time; or keep the member where nobody new led,
// or where the others still show all that this copy holds.
func TestAStoppedCopyMayBeTheLastWholeOneAfterALeaderInDoubt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		bLeads bool
		read   uint64 // How much b's copy, and c's, lost of what a's holds, by a reader or by b's lead.
		want   []Last
	}{
		"c leads on, and mail is read":        {read: 30},
		"b leads, and nothing is read":        {bLeads: true},
		"b leads, and mail is read meanwhile": {bLeads: true, read: 30, want: []Last{{Stream: "S", Untold: []string{"b", "c"}}}},
	} {
		for _, answers := range [][]string{{"b", "c"}, {"c", "b"}} { // Whose word comes first tells nothing.
			r := ledFleet()
			mine := stopped(underLead(mail("a", 990), 1, "c"))
			r.own = copies(mine, false)
			r.standsStill(r.own, false, noon)
			if got := r.lastOnes(r.own, false, noon.Add(time.Second)); got != nil {
				t.Fatalf("%s: before the crash: %+v, want none", name, got)
			}
			back := noon.Add(relookEvery)
			r.runs[idOf("b")] = run{crashed: true, began: back}
			if tc.bLeads {
				mine = underLead(mine, 2, "b")
			}
			own := copies(mine, false)
			for at := back; !at.After(back.Add(time.Hour)); at = at.Add(lookEvery / 2) { //fixedwait:stated the instants the test looks at
				r.newLeads(own, at)
				for _, m := range answers {
					server := map[string]string{"b": "2", "c": "1"}[m]
					shown := mail(m, 990-tc.read)
					shown.first += tc.read
					theirs := copies(shown, false)
					r.hears(idOf(m), server, theirs, at)
					r.look(own, theirs, at)
				}
			}
			if got := r.lastOnes(own, false, back.Add(time.Hour)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s, %s answers first: an hour after b came back: %+v, want %+v", name, answers[0], got, tc.want)
			}
		}
	}
}

// ONE LOOK THAT FINDS A COPY ALIKE ENDS NO DOUBT. While a mailbox is read a short copy holds as many as a whole one now and then, so
// one that its member's start or a leader may have cut down meets another twice, half a minute apart. What it met before that is void.
// So does one that is made for the first time, by a leader that may be short, though its member's server never started anew.
//
// Mutations: call it whole after one look, or the new one alone; keep what it met before.
func TestACopyThatMayBeCutIsWholeAfterTwoMeetings(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), pair{"S", idOf("c")}
	for name, comes := range map[string]func(r *record){
		"it may have come back beside a short one": func(r *record) {
			r.notes(versus{c, r.self}, proof{since: noon.Add(-staysFor), last: noon})
			r.said[b] = report{at: noon.Add(-lookEvery), copies: r.said[b].copies, server: "1"}
			r.said[c.member] = report{at: noon, came: noon, copies: r.said[c.member].copies, before: r.said[c.member].copies, server: "1"}
			r.doubts(b, func(string) bool { return true }) // b crashed, and c started after it was last heard.
		},
		"it started beside one that was found whole at one look alone": func(r *record) {
			r.notes(versus{c, r.self}, proof{since: noon.Add(-staysFor), last: noon})
			r.cut[pair{"S", b}] = cut{once: true}
			r.startedAnew(c.member)
		},
		"it is made for the first time beside one in doubt": func(r *record) {
			r.runs[b] = run{crashed: true, began: noon}
			delete(r.full["S"], c.member)
			r.said[c.member] = report{at: noon, came: noon.Add(-time.Hour), server: "1"}
		},
	} {
		r := ledFleet()
		comes(r)
		if r.countsWhole(c) || r.proofs[c][r.self].stands() {
			t.Fatalf("%s: c's copy counts as whole: %t, or what it met before stands; want it in doubt", name, r.countsWhole(c))
		}
		for _, look := range []struct {
			after time.Duration
			whole bool
		}{{relookEvery, false}, {2 * relookEvery, false}, {relookEvery + staysFor, true}} {
			hearsFrom(r, underLead(mail("a", 990), 1, "c"), "c", "1", noon.Add(look.after))
			if r.countsWhole(c) != look.whole {
				t.Errorf("%s: %s on, found alike at each look, c's copy counts as whole: %t, want %t", name, look.after, !look.whole, look.whole)
			}
		}
	}
	r := ledFleet()
	delete(r.full["S"], c.member)
	r.said[c.member] = report{at: noon, came: noon.Add(-time.Hour), server: "1"}
	if hearsFrom(r, underLead(mail("a", 990), 1, "c"), "c", "1", noon.Add(relookEvery)); !r.countsWhole(c) {
		t.Error("c's copy is made while nobody is in doubt, was found alike at one look, and doesn't count as whole")
	}
}

// UNDER MAIL THE CLOSER LOOKS AT SUCH A COPY ONLY WAIT UNTIL THE TWO MEET. A look in between shows fewer here or there, by what is on
// its way, and a whole copy that is looked at for long enough would be called short by that.
//
// Mutations: judge it by the closer looks as one back from a crash; or look no closer at it.
func TestACopyThatMayBeCutIsOnlyMetByTheCloserLooks(t *testing.T) {
	t.Parallel()
	r, c := ledFleet(), pair{"S", idOf("c")}
	w := &Watch{record: r, closer: make(chan struct{}, 1)}
	r.cut[c], r.met["S"] = cut{}, true
	delete(r.proofs, c)
	if theirs, _ := r.open("S", c.member, noon); !theirs {
		t.Fatal("c's copy may have been cut down, and is looked at no closer")
	}
	asks := func(mine, theirs streamCopy, at time.Duration) {
		r.closerAsked[c.member] = question{at: noon.Add(at), own: copies(mine, false)}
		w.answeredCloser(c.member, copies(underLead(mine, 1, "c"), false), copies(theirs, false), noon.Add(at))
	}
	at := time.Duration(0)
	for ; at < 2*closeFor; at += closeEvery {
		asks(atWork(mail("a", 990)), atWork(mail("c", 985)), at)
	}
	if r.told(c) != copyWhole || r.isShort("S", c.member) {
		t.Fatalf("under mail c's copy counts as %q, or is found short; want it as it was", r.told(c))
	}
	at += lookEvery
	for _, whole := range []bool{false, true} {
		asks(mail("a", 990), mail("c", 990), at)
		if at += staysFor; r.countsWhole(c) != whole {
			t.Errorf("met once more, c's copy counts as whole: %t, want %t", !whole, whole)
		}
	}
}

// WHICH CLOSER LOOKS ONLY WAIT UNTIL TWO COPIES MEET. At one that has just come they do, for under mail it shows fewer by what is on its way.
// One that is back from a crash is judged by them although a new leader may have cut it down too: else a loss stays unfound under mail.
//
// Mutations: judge a new copy by what such a look shows; or have one that is in doubt only meet.
func TestACloserLookJudgesACopyInDoubtAndOnlyMeetsANewOne(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	asks := func(r *record, mine, theirs streamCopy, at time.Time) {
		w := &Watch{record: r, closer: make(chan struct{}, 1)}
		r.closerAsked[c.member] = question{at: at, own: copies(mine, false)}
		w.answeredCloser(c.member, copies(underLead(mine, 1, "c"), false), copies(theirs, false), at)
	}

	r := ledFleet()
	r.arrived[c] = true
	if theirs, _ := r.open("S", c.member, noon); !theirs {
		t.Fatal("c's copy has just come, and is looked at no closer")
	}
	at := noon
	for ; at.Before(noon.Add(2 * closeFor)); at = at.Add(closeEvery) { //fixedwait:stated the instants it has a look at
		asks(r, atWork(mail("a", 990)), atWork(mail("c", 985)), at)
	}
	if r.told(c) != copyWhole || !r.arrived[c] {
		t.Errorf("under mail the copy that has just come counts as %q, and as new: %t; want it as it was", r.told(c), r.arrived[c])
	}
	if asks(r, mail("a", 990), mail("c", 990), at.Add(lookEvery)); r.arrived[c] {
		t.Error("the copy that came was found alike, and still counts as new")
	}

	b := besideC(40)
	b.record.cut[c] = cut{}
	if _, short := b.looks(50*time.Second, 10*time.Millisecond, copyLacking, lacking(200)); !short {
		t.Error("back from a crash and under a new leader, the copy lacks messages, and the closer looks don't call it short")
	}
}

// WHILE A CLOSER LOOK GOES ON, THE REGULAR ONES ASK FOR NONE: it asks every [closeEvery] by itself, and begins again where its answers got
// lost.
//
// Mutation: ask beside it.
func TestNoneIsAskedForACloserLookWhileOneGoesOn(t *testing.T) {
	t.Parallel()
	r, c := ledFleet(), pair{"S", idOf("c")}
	r.cut[c], r.met["S"] = cut{}, true
	delete(r.proofs, c)
	if !r.proving(c.member, noon) {
		t.Fatal("c's copy may have been cut down, and c isn't asked")
	}
	r.closer[versus{c, r.self}] = closeLook{latest: noon}
	if r.proving(c.member, noon.Add(closeGap)) {
		t.Error("c is asked beside the look that goes on")
	}
	if !r.proving(c.member, noon.Add(closeGap+time.Second)) {
		t.Error("the look got no answer for so long that it has to begin again, and c isn't asked")
	}
}

// A DEAD MEMBER'S LAST LEAD KEEPS NOBODY IN DOUBT. b comes back from a crash, leads and is gone for good: what the others may have
// lost to it, it lacks itself, so they need only meet each other, however often it crashed before. A leader that was itself cut
// down by it alone hands on nothing further. THAT ENDS ONCE b's COPY MAY HAVE BEEN FILLED: then it may be the only one that holds
// what they lost, as may the first of two such leaders.
//
// Mutations: have it met as any other; never, whatever it says of a refill, or whatever this member missed or finds; take another
// stream's refill for this one's; count a lead of one that it cut down for a second one, or that of one that lost more itself for
// none; leave out one that this member's own copy hadn't met before.
func TestTheOneLeaderInDoubtNeedntBeMetAgain(t *testing.T) {
	t.Parallel()
	const led = relookEvery // After noon.
	says := func(stream string, after time.Duration) func(*record) {
		return func(r *record) {
			r.runs[idOf("b")] = run{crashed: true, began: noon.Add(led), refilled: map[string]time.Time{stream: noon.Add(after)}}
		}
	}
	for name, tc := range map[string]struct {
		before func(r *record)        // Before it leads.
		then   func(r *record)        // Ten seconds after it did, when it answers once more.
		mine   func(mine *streamCopy) // What this member's own copy shows from then on for ten seconds.
		term   uint64                 // The term from then on.
		leader string
		deaf   bool // Whether this member hears nobody for half a minute after that.
		whole  bool
	}{
		"it is gone":                            {whole: true},
		"and all came back from a crash before": {before: func(r *record) { r.runs[r.self], r.runs[idOf("c")] = run{crashed: true}, run{crashed: true} }, whole: true},
		"its copy was refilled since":           {then: says("S", led+time.Second)},
		"it was before this member knew it led": {then: says("S", 2*time.Second)},
		"some of its copies were":               {then: says("", led+time.Second)},
		"it was refilled before it led":         {then: says("S", -time.Hour), whole: true},
		"another stream's was since":            {then: says("T", led+time.Second), whole: true},
		"the group had one copy fewer":          {mine: func(c *streamCopy) { c.lowered = true }},
		"a member was on its way":               {mine: func(c *streamCopy) { c.moving = true }},
		"it was out of the group":               {mine: func(c *streamCopy) { c.members = ids("a", "c") }},
		"nobody was heard for a while":          {deaf: true},
		"it holds what this copy lacks":         {then: func(r *record) { r.differs[pair{"S", idOf("b")}] = difference{known: noon} }},
		"it led twice before it answered":       {before: func(r *record) { r.newLeads(copies(underLead(mail("a", 990), 5, "b"), false), noon.Add(time.Second)) }, term: 9, leader: "b", whole: true},
		"it crashed and led once more":          {then: func(r *record) { r.startedAnew(idOf("b")) }, term: 3, leader: "b", whole: true},
		"c led after it":                        {term: 3, leader: "c", whole: true},
		"c crashed too, and led after it": {then: func(r *record) {
			r.runs[idOf("c")] = run{crashed: true, began: noon.Add(led)}
			r.startedAnew(idOf("c"))
		}, term: 3, leader: "c"},
		"this copy hadn't met them all": {before: func(r *record) { delete(r.met, "S") }},
	} {
		r, at := ledFleet(), noon.Add(led)
		if tc.before != nil {
			tc.before(r)
		}
		r.runs[idOf("b")] = run{crashed: true, began: at}
		mine := underLead(mail("a", 990), 2, "b")
		hearsFrom(r, mine, "b", "2", at)
		hearsFrom(r, mine, "c", "1", at)
		for after := relookEvery; after <= 3*lookEvery; after += relookEvery {
			now := at.Add(after)
			shows := mine
			if after == 2*relookEvery {
				if tc.then != nil {
					tc.then(r)
				}
				if tc.term > 0 {
					mine = underLead(mine, tc.term, tc.leader)
				}
				hearsFrom(r, mine, "b", "2", now)
				if tc.term > 0 && tc.leader == "c" {
					hearsFrom(r, mine, "c", "1", now)
				}
			}
			if tc.mine != nil && after >= 2*relookEvery && after <= 4*relookEvery {
				tc.mine(&shows)
			}
			if tc.deaf && after >= 2*relookEvery && after < 8*relookEvery {
				r.newLeads(copies(mine, false), now)
				continue
			}
			hearsFrom(r, shows, "c", "1", now)
			if spared := r.needsNot("S", r.self, idOf("b")); after == 8*relookEvery && !tc.whole && spared {
				t.Errorf("%s: b's copy still needn't be met", name)
			}
		}
		if whole := r.surely("S", r.self); whole != tc.whole {
			t.Errorf("%s: three minutes on this member calls its own copy whole: %t, want %t", name, whole, tc.whole)
		}
	}
	for answers, want := range map[time.Duration]bool{relookEvery: true, 2*lookEvery + relookEvery: false} {
		r, at, mine := ledFleet(), noon.Add(led), copies(underLead(mail("a", 990), 2, "b"), false)
		r.newLeads(mine, at)
		r.runs[idOf("b")] = run{crashed: true, began: at}
		for m, server := range map[string]string{"b": "2", "c": "1"} {
			r.hears(idOf(m), server, copies(mail(m, 990), false), at.Add(answers))
		}
		r.newLeads(mine, at.Add(answers+time.Second))
		if spared := r.needsNot("S", r.self, idOf("b")); spared != want {
			t.Errorf("all answer %s after it led: b's copy needn't be met: %t, want %t", answers, spared, want)
		}
	}
}

// A LEADER THAT NEVER ANSWERS IS TO BE MET AFTER A LONG SILENCE. This member's log named no leader and it heard nobody for longer than two looks
// are apart. Then it hears c, and b leads without a word. b's copy may have been filled meanwhile, so it may hold what the others lost.
//
// Mutations: spare it however long nobody was heard; or go by the last silence alone.
func TestALeaderThatNeverAnswersIsToBeMetAfterALongSilence(t *testing.T) {
	t.Parallel()
	for silent, want := range map[time.Duration]bool{relookEvery: true, 2*lookEvery + relookEvery: false} {
		r, began := ledFleet(), noon.Add(time.Second)
		for after := time.Duration(0); after < silent; after += relookEvery {
			r.newLeads(copies(with(mail("a", 990), func(c *streamCopy) { c.term = 2 }), false), began.Add(after))
		}
		mine := with(mail("a", 990), func(c *streamCopy) { c.term = 2 })
		hearsFrom(r, mine, "c", "1", began.Add(silent))
		mine = underLead(mine, 3, "b")
		for after := relookEvery; after <= 4*relookEvery; after += relookEvery {
			hearsFrom(r, mine, "c", "1", began.Add(silent+after))
		}
		if spared := r.needsNot("S", r.self, idOf("b")); spared != want {
			t.Errorf("after %s without a word b's copy needn't be met: %t, want %t", silent, spared, want)
		}
	}
}

// A MEMBER SAYS WHICH COPIES IT HAD MADE ANEW, AND WHEN, at each start, however long before that: a start that nobody heard of is told
// of by the next. By this member's clock, as its start is. Past a hundred it names the newest and speaks for the rest at once.
//
// NOT WHAT IT SET ASIDE OF WHOLE COPIES, for none was made anew there.
//
// Mutations: name none, or those too; take its clock for this one's; name them all, or say nothing of those that it leaves out; take a word that
// can't be read for none.
func TestAMemberSaysWhichCopiesWereMadeAnew(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	told, now := began.Add(time.Minute), began.Add(-3*time.Hour)
	became := outcomeOpen
	says := func(aside map[string]time.Duration) (run, string) {
		storeDir, metadata := t.TempDir(), RunBy("b:1")
		for stream, before := range aside {
			a := known{Stream: stream, Group: "S-1"}.aside(storeDir, began.Add(-before))
			a.Outcome = became
			if err := os.MkdirAll(a.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := a.note(); err != nil {
				t.Fatal(err)
			}
		}
		Begun(metadata, storeDir, Ended{Clean: true}, began)
		return runOf("b1", metadata, told, now), metadata[refillsKey]
	}
	if is, body := says(nil); body != "" || !is.refilledAt("S").IsZero() {
		t.Errorf("with none made anew it says %q, and S's was at %s", body, is.refilledAt("S"))
	}
	if is, _ := says(map[string]time.Duration{"S": time.Hour}); !is.refilledAt("S").Equal(now.Add(-time.Hour-time.Minute)) || !is.refilledAt("T").IsZero() {
		t.Errorf("S's was made anew at %s by this member's clock and T's at %s; want 61 minutes before the answer, and never", is.refilledAt("S"), is.refilledAt("T"))
	}
	became = outcomeUntold
	if _, body := says(map[string]time.Duration{"S": time.Hour}); body != "" {
		t.Errorf("of blocks of a whole copy it says %q", body)
	}
	became = outcomeWhole
	many := map[string]time.Duration{}
	for i := range refillsTold + 2 {
		many[fmt.Sprintf("S%03d", i)] = time.Duration(i+1) * time.Minute
	}
	is, _ := says(many)
	if got, rest := len(is.refilled), now.Add(-time.Duration(refillsTold+2)*time.Minute); got != refillsTold+1 || !is.refilledAt("other").Equal(rest) {
		t.Errorf("of %d it names %d, and any other was made anew by %s; want %d, and %s", len(many), got-1, is.refilledAt("other"), refillsTold, rest)
	}
	metadata := RunBy("b:1")
	metadata[refillsKey] = "S, a while ago"
	if at := runOf("b1", metadata, told, now).refilledAt("S"); !at.Equal(now) {
		t.Errorf("where its word can't be read S's copy was made anew by %s, want until now", at)
	}
}

// asksInOrder is a's server, which notes what it was asked.
type asksInOrder struct {
	ownCopy
	asked *[]string
}

func (s asksInOrder) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) {
	*s.asked = append(*s.asked, "counts")
	return s.ownCopy.Jsz(opts)
}

func (s asksInOrder) Raftz(opts *server.RaftzOptions) *server.RaftzStatus {
	*s.asked = append(*s.asked, "terms")
	return s.ownCopy.Raftz(opts)
}

// EACH READING OF THE OWN COPIES TELLS OF A NEW LEADER, whoever asks for it, so no answer rests on what was met before one. The terms are
// read after the counts: a leader that came between the two would be missed the other way round. No log but a mailbox's is asked for.
//
// Mutation: read the terms first; or leave them to the looks.
func TestAReadingOfTheOwnCopiesTellsOfANewLeader(t *testing.T) {
	t.Parallel()
	for _, mailbox := range []bool{true, false} {
		mine, asked := underLead(mail("a", 990), 2, "b"), []string{}
		mine.dropsOnAcks = mailbox
		w := &Watch{ns: asksInOrder{ownCopy{&mine}, &asked}, stopped: writesAll, storeDir: t.TempDir(), record: ledFleet()}
		own, err := w.ownCopies()
		if err != nil {
			t.Fatal(err)
		}
		want := map[bool][]string{true: {"counts", "terms"}, false: {"counts"}}[mailbox]
		if !slices.Equal(asked, want) {
			t.Errorf("of a mailbox (%t) its server is asked for %v, want %v", mailbox, asked, want)
		}
		if c := own["S"]; mailbox && (c.term != 2 || c.ledBy != idOf("b") || calledWhole(w.record) != "") {
			t.Errorf("read in term %d, led by %q, %q are called whole; want term 2 led by b, and none", c.term, nameOf(c.ledBy), calledWhole(w.record))
		}
	}
}

// A COPY THAT LOST LETTERS WHILE ITS SERVER RAN IS IN DOUBT ONCE IT LEADS, though it had been whole for long: the others drop what it
// steps over, all are alike then, and the one that is away may hold the rest alone. That it is short shows before, at looks a minute apart or
// behind two entries of the log. A copy that shows a few letters less now and then, as under mail, stays whole.
//
// Mutations: let what was whole once last whatever the looks show since; keep what the own copy met though it was found short; make
// nothing of counts that differ behind two entries; or put a leader in doubt for one look.
func TestALeaderFoundShortBeforeItLedIsInDoubt(t *testing.T) {
	t.Parallel()
	const all, left = 990, 980
	for name, tc := range map[string]struct {
		short  string        // Whose copy loses ten letters.
		shows  time.Duration // For how long that shows before it leads.
		level  bool          // Both are counted behind one entry meanwhile.
		starts bool          // Its server restarts cleanly before it leads.
		mended bool          // It is found alike again behind one entry before it leads.
		now    int           // It shows them less at each so many looks alone, for it lost none.
		whole  string
	}{
		"another one's, for over a minute":              {short: "b", shows: lookEvery + 2*relookEvery},
		"the same, and it restarts before":              {short: "b", shows: lookEvery + 2*relookEvery, starts: true},
		"another one's, counted behind one entry twice": {short: "b", shows: 2 * relookEvery, level: true},
		"this one's, for over a minute":                 {short: "a", shows: lookEvery + 2*relookEvery},
		"this one's, counted behind one entry twice":    {short: "a", shows: 2 * relookEvery, level: true},
		"the same, and it was made up for":              {short: "a", shows: 2 * relookEvery, level: true, mended: true, whole: "a b"},
		"none, but it shows less now and then":          {short: "b", shows: 10 * time.Minute, now: 3, whole: "a b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := &Watch{record: ledFleet(), closer: make(chan struct{}, 1)}
			r, at, server := w.record, noon.Add(relookEvery), "1"
			look := func(mine, theirs streamCopy) {
				own, others := copies(mine, false), copies(theirs, false)
				r.before = own
				r.newLeads(own, at)
				r.hears(idOf("b"), server, others, at)
				r.look(own, others, at)
			}
			counts := map[string]uint64{"a": all, "b": all}
			for n, led := 1, at.Add(tc.shows); at.Before(led); n, at = n+1, at.Add(relookEvery) { //fixedwait:stated the instants the test looks at
				counts[tc.short] = left
				if tc.now > 0 && n%tc.now != 0 {
					counts[tc.short] = all
				}
				mine, theirs := underLead(mail("a", counts["a"]), 1, "c"), mail("b", counts["b"])
				look(mine, theirs)
				for i := range 4 { // They differ behind two entries, and are alike behind two more.
					if !tc.level || i >= 2 && !tc.mended {
						break
					}
					if i >= 2 {
						mine.msgs, theirs.msgs = all, all
					}
					mine.place, theirs.place = place{1, 2000 + uint64(i)}, place{1, 2000 + uint64(i)}
					own := copies(mine, false)
					r.closerAsked[idOf("b")] = question{at: at, own: own}
					w.answeredCloser(idOf("b"), own, copies(theirs, false), at.Add(time.Duration(i+1)*closeEvery))
				}
			}
			if tc.starts {
				server = "2"
				r.runs[idOf("b")] = run{began: at}
				look(underLead(mail("a", all), 1, "c"), mail("b", left))
				at = at.Add(relookEvery)
			}
			holds, whole := uint64(left), 0
			if tc.whole != "" {
				holds = all
			}
			if tc.now > 0 { // By chance again as it begins to lead.
				look(underLead(mail("a", all), 2, tc.short), mail("b", left))
				at = at.Add(relookEvery)
			}
			for end := at.Add(10 * time.Minute); at.Before(end); at = at.Add(relookEvery) { //fixedwait:stated the instants the test looks at
				look(underLead(mail("a", holds), 2, tc.short), mail("b", holds))
				if got := strings.TrimSuffix(calledWhole(r), " c"); got == tc.whole {
					whole++
				} else if tc.whole == "" {
					t.Fatalf("%s after it led, c being away, the copies of %q are called whole", at.Sub(end.Add(-10*time.Minute)), got) //fixedwait:stated the instants the test looks at
				}
			}
			if l := r.led["S"]; tc.whole == "" && l.but == r.self {
				t.Error("this member's own copy needn't be met again, by itself")
			}
			if tc.whole != "" && whole < 117 {
				t.Errorf("the copies of %q are called whole in %d of 120 answers", tc.whole, whole)
			}
		})
	}
}

// A LEADER THAT NOBODY HEARS IN TIME IS IN DOUBT UNTIL IT ANSWERS, not for good: it counted as whole before, and a server that ran on or
// stopped cleanly lost nothing by then. So all is as if it had answered at once, for a copy that is written and one that isn't any more,
// which can meet none anew. ONE THAT CRASHED stays in doubt.
//
// ONLY WHAT ITS SILENCE ENDED COMES BACK: nothing that another one ended which led as well and was short, nor where it held fewer itself
// before that or was filled again since, nor while the group has one copy fewer for a refill.
//
// Mutations: judge a silent leader for good; bring all back whatever else happened: a crash, a loss that was seen, a refill, another
// leader; or before all that may have led are heard; or not what was met.
func TestALeaderHeardLateIsJudgedByItsAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		terms   []string // Who leads, a second apart, "" where the term goes by unseen.
		away    time.Duration
		crashed bool
		runsOn  bool // b's server, which was cut off or too busy.
		// before is what happened until it led, meanwhile until it is heard, and then with its answer.
		before, meanwhile, then func(r *record, mine *streamCopy, at time.Time)
		cAway                   bool   // Nobody hears c from the lead on.
		unmet                   bool   // This member's copy hadn't met the others before.
		writes                  bool   // Of a copy that is written alone.
		but                     string // Who needn't be met before and after.
		whole                   bool
	}{
		"it stops for half a minute, and another one leads": {terms: []string{"b", "c"}, away: 30 * time.Second, whole: true},
		"the same, and nobody saw who led between":          {terms: []string{"", "c"}, away: 30 * time.Second, whole: true},
		"it leads on, and is silent for a while":            {terms: []string{"b"}, away: 15 * time.Second, runsOn: true, whole: true},
		"it crashes":                                        {terms: []string{"b", "c"}, away: 30 * time.Second, crashed: true},
		"it crashes, and nobody saw who led":                {terms: []string{"", "c"}, away: 30 * time.Second, crashed: true},
		"c is silent as well, and stays away":               {terms: []string{"b", "c"}, away: 30 * time.Second, cAway: true},
		"c was in doubt before, and leads after it": {terms: []string{"b", "c"}, away: 30 * time.Second, before: func(r *record, _ *streamCopy, _ time.Time) {
			c := pair{"S", idOf("c")}
			r.puts(c, r.said[c.member].copies["S"])
			r.led["S"].then[c.member] = stood{held: r.led["S"].then[c.member].held}
		}},
		"c needn't be met since a lead before": {terms: []string{"b", "c"}, away: 30 * time.Second, but: "c", writes: true, whole: true, before: func(r *record, _ *streamCopy, at time.Time) {
			r.led["S"].but, r.led["S"].from = idOf("c"), at
		}},
		"this one was cut off meanwhile": {terms: []string{"b", "c"}, away: 30 * time.Second, writes: true, meanwhile: func(r *record, _ *streamCopy, _ time.Time) {
			r.unmeets("S")
		}},
		"its copy is filled again, and none had met": {terms: []string{"b", "c"}, away: 30 * time.Second, unmet: true, then: func(r *record, _ *streamCopy, at time.Time) {
			r.runs[idOf("b")] = run{began: at, refilled: map[string]time.Time{"S": at}}
		}},
		"one copy fewer for a while, and none had met": {terms: []string{"b", "c"}, away: 30 * time.Second, unmet: true, meanwhile: func(_ *record, mine *streamCopy, _ time.Time) {
			mine.lowered = !mine.lowered
		}},
		"it showed fewer at two looks before": {terms: []string{"b", "c"}, away: 30 * time.Second, before: func(r *record, _ *streamCopy, at time.Time) {
			r.shorter[pair{"S", idOf("b")}] = difference{since: at.Add(-relookEvery), last: at}
		}},
		"it showed fewer at one look": {terms: []string{"b", "c"}, away: 30 * time.Second, whole: true, before: func(r *record, _ *streamCopy, at time.Time) {
			r.shorter[pair{"S", idOf("b")}] = difference{since: at, last: at}
		}},
		"its copy is filled again as it starts": {terms: []string{"b", "c"}, away: 30 * time.Second, then: func(r *record, _ *streamCopy, at time.Time) {
			r.runs[idOf("b")] = run{began: at, refilled: map[string]time.Time{"S": at}}
		}},
		"its copy hadn't met the others as it stopped": {terms: []string{"b", "c"}, away: 30 * time.Second, then: func(r *record, _ *streamCopy, at time.Time) {
			r.runs[idOf("b")] = run{began: at, unmet: "S"}
		}},
		"the group has one copy fewer for a while": {terms: []string{"b", "c"}, away: 30 * time.Second, meanwhile: func(_ *record, mine *streamCopy, _ time.Time) {
			mine.lowered = !mine.lowered
		}},
		"c crashes meanwhile, and leads once b is heard": {terms: []string{"b", "a"}, away: 30 * time.Second, runsOn: true, writes: true, meanwhile: func(r *record, _ *streamCopy, at time.Time) {
			if !r.runs[idOf("c")].crashed {
				r.runs[idOf("c")] = run{crashed: true, began: at}
			}
		}, then: func(r *record, mine *streamCopy, back time.Time) {
			if !r.said[idOf("b")].at.Before(back) && mine.ledBy != idOf("c") { //fixedwait:stated the instants the test looks at
				mine.term, mine.ledBy = mine.term+1, idOf("c")
			}
		}},
		"c, which leads after it, crashed and is short": {terms: []string{"b", "c"}, away: 30 * time.Second, meanwhile: func(r *record, mine *streamCopy, at time.Time) {
			if r.runs[idOf("c")].crashed {
				return
			}
			r.runs[idOf("c")] = run{crashed: true, began: at}
			mine.term++
		}},
	} {
		for _, stands := range []bool{false, true} {
			if tc.writes && stands || tc.unmet && !stands {
				continue
			}
			r, at := ledFleet(), noon.Add(relookEvery)
			if tc.unmet {
				delete(r.met, "S")
			}
			mine, heard, met := underLead(mail("a", 990), 1, "c"), false, false
			look := func(m, server string) {
				own := mine
				if stands {
					own = stopped(mine)
				}
				theirs := mail(m, 990)
				if stands { // What was read since, this one's copy still holds.
					theirs.msgs, theirs.first = theirs.msgs-30, theirs.first+30
				}
				r.before = copies(own, false)
				r.standsStill(r.before, false, at)
				r.newLeads(r.before, at)
				r.hears(idOf(m), server, copies(theirs, false), at)
				if m == "b" && !heard {
					heard, met = true, r.met["S"]
				}
				r.look(copies(own, false), copies(theirs, false), at)
			}
			if tc.before != nil {
				tc.before(r, &mine, at)
			}
			serverOfC := "1"
			for _, leads := range tc.terms {
				if mine.term++; leads != "" {
					mine.ledBy = idOf(leads)
					r.newLeads(copies(mine, false), at)
				}
				at = at.Add(time.Second)
			}
			back, server := at.Add(tc.away), "2"
			if tc.runsOn {
				server = "1"
			}
			for ; !at.After(back.Add(relookEvery)); at = at.Add(relookEvery) { //fixedwait:stated the instants the test looks at
				if at.Before(back) { //fixedwait:stated the instants the test looks at
					if tc.meanwhile != nil && at.After(back.Add(-tc.away/2)) { //fixedwait:stated the instants the test looks at
						tc.meanwhile(r, &mine, at)
					}
					if r.runs[idOf("c")].crashed {
						serverOfC = "2"
					}
					if !tc.cAway {
						look("c", serverOfC)
					}
					continue
				}
				if mine.lowered = false; !tc.runsOn {
					r.runs[idOf("b")] = run{crashed: tc.crashed, began: back}
				}
				if tc.then != nil {
					tc.then(r, &mine, back)
				}
				if look("b", server); !tc.cAway {
					look("c", serverOfC)
				}
			}
			got := calledWhole(r) == "a b c"
			if stands {
				got = r.lastOnes(copies(stopped(mine), false), false, at) == nil
			} else if is := calledWhole(r); !tc.whole && is != "" {
				t.Errorf("%s: %q count as whole, and nobody met a leader in doubt since", name, is)
			}
			if tc.but != "" && !r.needsNot("S", r.self, idOf(tc.but)) {
				t.Errorf("%s: %s, which needn't be met before, has to be now", name, tc.but)
			}
			if tc.whole && !met {
				t.Errorf("%s, this one's copy is stopped: %t; a stop as b is heard says that this copy hadn't met the others", name, stands)
			}
			if got != tc.whole {
				t.Errorf("%s, this one's copy is stopped: %t; once b is heard again all is as before: %t, want %t", name, stands, got, tc.whole)
			}
		}
	}
}
