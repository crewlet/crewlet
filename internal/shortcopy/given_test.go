package shortcopy

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// given is one look of member a: its own copy of a mailbox, none where msgs is 0, and what b and c say of theirs, over whom b leads.
type given struct {
	own    bool
	group  string    // The stream's raft group, the one the clean stop listed where it is empty.
	first  uint64    // The first message that is left, and msgs how many a holds.
	msgs   uint64    //
	last   uint64    // How far a's goes.
	ahead  uint64    // How much further the others' go.
	counts []string  // Who is in the group by the leader's word, all three where none is named.
	quiet  string    // Whose answer doesn't name the stream.
	silent string    // Who gives none.
	itself bool      // Whether a's server names only itself, as one does whose raft node hasn't started.
	alone  bool      // Whether a's is the only copy.
	made   time.Time // When the stream was.
}

// looks has r take it at now.
func (g given) looks(r *record, now time.Time) {
	members := ids("a", "b", "c")
	if g.counts != nil {
		members = ids(g.counts...)
	}
	is := func(m string, ahead uint64) streamCopy {
		return with(atWork(underLead(mail(m, g.msgs+ahead), 1, "b")), func(c *streamCopy) { // No look proves two.
			if c.members, c.first, c.last = members, g.first, g.last+ahead; g.group != "" {
				c.group = g.group
			}
			if c.created = g.made; g.alone {
				c.members, c.copies = ids("a"), 1
			}
		})
	}
	mine := map[string]streamCopy{}
	if g.own {
		mine = copies(is("a", 0), false)
	}
	if g.itself {
		mine["S"] = with(mine["S"], func(c *streamCopy) { c.members, c.copies = ids("a"), 3 })
	}
	if g.alone || g.itself {
		r.newLeads(mine, now) // By its own counts alone: nobody else answers yet.
	}
	for _, m := range []string{"b", "c"} {
		if g.silent == m || g.alone || g.itself {
			continue
		}
		theirs := copies(is(m, g.ahead), m == "b")
		if g.quiet == m {
			theirs = map[string]streamCopy{}
		}
		r.before = mine
		r.newLeads(mine, now)
		r.hears(idOf(m), "1", theirs, now)
		r.look(mine, theirs, now)
	}
}

// A COPY OF A MAILBOX THAT THIS MEMBER KNOWS NOTHING OF HAS TO MEET THE OTHERS, though none of them is in doubt: a short one may have led
// while it was filled, and whoever held its place may have been that one. A copy that the last clean stop listed, or a look found whole,
// is known, and so is one that still holds every message since the first. Nobody is asked for a closer look at those.
//
// Mutations: trust a copy by one look whoever knows it; ask for closer ones where it is noted, or holds everything; take one that is still
// behind for that, or go by what a silent one said long ago; take a note of another group or of another stream, or of a copy that another
// member had since, for one of this copy; forget the note of one that isn't listed for a look, or whose group has another name since; not
// note the only copy, or take one for it whose server names only itself.
func TestACopyWithoutANoteHasToMeetTheOthers(t *testing.T) {
	t.Parallel()
	group := mail("a", 1).group
	acked := given{own: true, first: 11, msgs: 990, last: 1000}
	all := given{own: true, first: 1, msgs: 1000, last: 1000}
	none := func(counts ...string) given { return given{first: 11, msgs: 990, last: 1000, counts: counts} }
	before := given{first: 1, msgs: 1000, last: 1000, counts: []string{"b", "c"}}
	silent := func(g *given) { g.silent = "c" }
	ahead := func(g *given) { g.ahead = 20 }
	another := acked.but(func(g *given) { g.group = "S-9" })
	for name, tc := range map[string]struct {
		listed string // The group of the copy that the last clean stop listed.
		looks  []given
		whole  string
		asks   bool
	}{
		"listed by the clean stop":                     {group, []given{acked, acked}, "a b c", false},
		"not listed":                                   {"", []given{acked, acked}, "", true},
		"not listed, and all there ever was":           {"", []given{all, all}, "a b c", false},
		"not listed, and read since it was held":       {"", []given{all, acked}, "a b c", false},
		"not listed, and a mailbox without a letter":   {"", []given{{own: true}, {own: true}}, "a b c", false},
		"not listed, all there ever was, but behind":   {"", []given{all.but(func(g *given) { g.ahead = 20 }), all}, "", true},
		"not listed, and empty while it is filled":     {"", []given{{own: true, ahead: 20}, all}, "", true},
		"not listed, and c hasn't named the stream":    {"", []given{all.but(func(g *given) { g.quiet = "c" })}, "", false},
		"c names it then":                              {"", []given{all.but(func(g *given) { g.quiet = "c" }), all}, "a b c", false},
		"all there ever was, and c silent for long":    {"", []given{before, before.but(silent), before.but(silent), all.but(silent)}, "", false},
		"and c goes further as it answers again":       {"", []given{before, before.but(silent), before.but(silent), all.but(silent), all.but(ahead)}, "", true},
		"c names it then, and goes further":            {"", []given{all.but(func(g *given) { g.quiet = "c" }), all.but(ahead)}, "", true},
		"c answers again":                              {"", []given{before, before.but(silent), before.but(silent), all.but(silent), all}, "a b c", false},
		"listed in another group":                      {"S-9", []given{acked, acked}, "", true},
		"the group has another name since":             {group, []given{acked, another}, "a b c", false},
		"the group has another name before c is heard": {group, []given{acked.but(silent), another}, "a b c", false},
		"the only copy, and then one of three":         {"", []given{acked.but(func(g *given) { g.alone = true }), another, another}, "a b c", false},
		"the only copy, and then one of a new stream":  {"", []given{acked.but(func(g *given) { g.alone = true }), another.but(func(g *given) { g.made = noon })}, "", true},
		"one of three, whose server names only itself": {"", []given{acked.but(func(g *given) { g.itself = true }), another, another}, "", true},
		"the only copy, which went elsewhere then":     {"", []given{acked.but(func(g *given) { g.alone = true }), none("b", "c"), another}, "", true},
		"made anew under its name":                     {group, []given{acked, another.but(func(g *given) { g.made = noon })}, "", true},
		"got as the server ran":                        {"", []given{none("b", "c"), acked, acked}, "", true},
		"went to another member, and came back":        {group, []given{acked, none("b", "c"), acked}, "", true},
		"went to another before the first look":        {group, []given{none("b", "c"), acked}, "", true},
		"not named for a look, and counted all along":  {group, []given{acked, none("a", "b", "c"), acked}, "a b c", false},
	} {
		r, at, asked := startedRecord("a"), noon, false
		if tc.listed != "" {
			r.stopped = map[string]rosterThen{"S": {Group: tc.listed, Members: ids("a", "b", "c")}}
		}
		for _, g := range tc.looks {
			g.looks(r, at)
			asked = asked || asks(r, at)
			at = at.Add(relookEvery)
		}
		if got := calledWhole(r); got != tc.whole || asked != tc.asks {
			t.Errorf("%s: the copies of %q are called whole and closer looks are asked for: %t; want %q and %t", name, got, asked, tc.whole, tc.asks)
		}
	}
}

// but is g with change made to it.
func (g given) but(change func(g *given)) given { change(&g); return g }

// A COPY THAT IS NEW HERE AND CAN'T BE COMPARED IS SAID AFTER TEN MINUTES: whoever had its place no longer does, and the others say
// nothing of it. Not one that the last clean stop listed, nor one that a look could tell of.
//
// Mutations: say it only after a crash; say it of a copy that is known; or go on once it is compared.
func TestANewCopyThatCantBeComparedIsSaid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mailbox, listed, comes bool
		beside                 string
	}{
		"a mailbox's":                       {mailbox: true, beside: "b c"},
		"a mailbox's, listed":               {mailbox: true, listed: true},
		"another stream's":                  {beside: "b c"},
		"another stream's, listed":          {listed: true},
		"another stream's, compared by now": {comes: true},
	} {
		r := startedRecord("a")
		mine := with(held("a", 990, 11, 1000), func(c *streamCopy) { c.members = ids("a", "b", "c") })
		if tc.mailbox {
			mine = with(mail("a", 990), func(c *streamCopy) { c.members = ids("a", "b", "c") })
		}
		if tc.listed {
			r.stopped = map[string]rosterThen{"S": {Group: mine.group, Members: ids("a", "b", "c")}}
		}
		r.own, r.groups["S"] = copies(mine, false), mine.members
		r.untolds(noon)
		if tc.comes {
			for _, m := range ids("b", "c") {
				r.judged[pair{"S", m}] = true
			}
		}
		r.untolds(noon.Add(unclearFor))
		beside := []string{}
		for _, u := range r.uncomparedSince(noon.Add(unclearFor)) {
			beside = append(beside, u.Beside)
		}
		if got := strings.Join(beside, " "); got != tc.beside || len(r.uncomparedSince(noon.Add(unclearFor-time.Second))) > 0 {
			t.Errorf("%s: after ten minutes it is said that it can't be compared beside %q, want %q, and nothing before", name, got, tc.beside)
		}
	}
}

// WHO TAKES THE PLACE OF ONE IN DOUBT HAS TO MEET THIS MEMBER: b led as d's copy was filled, and then b left the group. However well this
// member's own copy is known, d's may lack what b's did, and a removal goes by any member's word. So it is whole once the two have met, and
// not by looks that tell nothing else, a clean restart in between or not.
//
// Mutations: forget the doubt once whoever was in it is out of the group; or that d had still to meet, once e has its place; take what was
// known of an earlier copy of d's for a word on this one; go by a look in which this member's log is closed; have the stop's list not say
// who was in the group, that the copies had still to meet, or that d's had; or keep d noted once the two have met.
func TestACopyFilledBesideOneInDoubtHasToMeet(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), idOf("c")
	for name, tc := range map[string]struct {
		run   *run   // What b's next start says of the one before, nil where it goes on.
		lacks uint64 // How many messages b's copy lacks from then on.
		rests string // Whose copies met twice before d came.
		met   bool   // Whether this one and c's are to have met by then.
		whole bool
	}{
		"nobody was in doubt":               {whole: true},
		"b was restarted cleanly":           {run: &run{}, whole: true},
		"b came back from a crash":          {run: &run{crashed: true}},
		"and this copy and c's met by then": {run: &run{crashed: true}, rests: "ac", met: true},
		"and all three met":                 {run: &run{crashed: true}, rests: "abc", met: true, whole: true},
		"b's hadn't met by its own word":    {run: &run{unmet: "S"}},
		"and the other two had since":       {run: &run{unmet: "S"}, rests: "ac", met: true},
		"b's copy was short":                {lacks: 10},
		"and the two beside it had met":     {lacks: 10, rests: "ac"},
	} {
		for _, restart := range []string{"", "not, and d unseen until b was gone", "not, and d had a copy before", "not, and that one was proven", "not, and e took its place", "not, and this one's log closed for a look", "before d came", "after d came", "after e came"} {
			r, at, asked, server, lacks, last := just(), noon, false, "1", uint64(0), "d"
			closed := false // Whether this member's log is, so that its server names itself alone.
			look := func(leader string, term uint64, rests string, others ...string) {
				at = at.Add(relookEvery)
				in := func(member string) streamCopy {
					is := with(underLead(mail(member, 990), term, leader), func(c *streamCopy) { c.members = ids(append([]string{"a"}, others...)...) })
					if closed && member == "a" {
						is.members, is.copies, is.leader = ids("a"), 3, ""
						return is
					}
					if is.leader = idOf(leader); member == "b" {
						is.msgs -= lacks
					}
					if strings.Contains(rests, member) {
						return is
					}
					return atWork(is) // No look proves two.
				}
				for _, m := range others {
					theirs, its := in(m), "1"
					if theirs.leads = m == leader; m == "b" {
						its = server
					}
					shows(r, in("a"), theirs, its, at)
				}
				if !slices.Contains(others, "d") { // Its server goes on, and says that it has no copy of S.
					r.hears(idOf("d"), "1", map[string]streamCopy{}, at)
				}
				asked = asked || r.proving(idOf(last), at) || r.looking(at)
			}
			stops := func(others ...string) { // As [Watch.LeaveList] notes it, and the next start reads it.
				members := ids(append([]string{"a"}, others...)...)
				r.comes("S", with(mail("a", 990), func(c *streamCopy) { c.members = members }))
				unmet, owed := r.mustMeet["S"] && !r.met["S"], r.owes("S", members)
				if r = just(); unmet {
					r.runs[r.self] = run{unmet: "S"}
				}
				r.stopped = map[string]rosterThen{"S": {Group: mail("a", 1).group, Members: members, Owed: owed}}
			}
			if proven := restart == "not, and that one was proven"; proven || restart == "not, and d had a copy before" {
				rests := ""
				if proven {
					rests = "abcd"
					r.unmeets("S") // So that all four meet.
				}
				for range 12 {
					look("c", 1, rests, "b", "c", "d")
				}
				if got := r.metEnough("S", idOf("d")); got != proven || !r.surely("S", idOf("d")) {
					t.Errorf("premise, %s, %q: d's copy of then was proven: %t, or isn't called whole", name, restart, got)
				}
			}
			for range 3 { // Nobody is in doubt yet.
				look("c", 1, "", "b", "c")
			}
			if lacks = tc.lacks; tc.run != nil {
				server, r.runs[b] = "2", run{crashed: tc.run.crashed, unmet: tc.run.unmet, began: at}
			}
			look("b", 2, "", "b", "c")
			for range 2 * lookEvery / relookEvery {
				look("b", 2, tc.rests, "b", "c")
			}
			if got := r.metEnough("S", c) && r.metEnough("S", r.self); got != tc.met && restart != "not, and that one was proven" {
				t.Errorf("premise, %s: this copy and c's met twice before d came: %t, want %t", name, got, tc.met)
			}
			switch restart {
			case "not, and d unseen until b was gone":
			case "before d came":
				stops("b", "c")
			default:
				for range 3 { // While d's copy is filled the group counts all four.
					look("b", 2, "", "b", "c", "d")
				}
			}
			for range 3 {
				look("c", 3, "", "c", "d")
			}
			switch restart {
			case "after d came":
				stops("c", "d")
			case "not, and this one's log closed for a look":
				closed = true
				if look("c", 3, "", "c", "d"); !r.own["S"].unnamed() {
					t.Fatal("premise: this member's copy names its group")
				}
				closed = false
			case "not, and e took its place", "after e came": // Before d's copy met anybody's.
				last = "e"
				for range 3 {
					look("c", 3, "", "c", "e")
				}
			}
			if restart == "after e came" {
				stops("c", "e")
			}
			asked = false
			for range 3 {
				look("c", 3, "", "c", last)
			}
			want := tc.whole && restart != "before d came" // b left before this run heard it then, and may have been in doubt.
			if got := r.surely("S", idOf(last)); got != want || asked == want {
				t.Errorf("%s, restarted %q: %s's copy is called whole: %t, and closer looks are asked for: %t; want %t and %t", name, restart, last, got, asked, want, !want)
			}
			asked = false
			for range 12 { // That the two others meet again is no word on this one.
				look("c", 3, "ac", "c", last)
			}
			if got := r.surely("S", idOf(last)); got != want || asked == want {
				t.Errorf("%s, restarted %q: this copy and c's met, and %s's is called whole: %t, and closer looks are asked for: %t; want %t and %t", name, restart, last, got, asked, want, !want)
			}
			for range 12 {
				look("c", 3, "ac"+last, "c", last)
			}
			if noted := r.besideDoubt[pair{"S", idOf(last)}]; !r.surely("S", idOf(last)) || noted {
				t.Errorf("%s, restarted %q: %s's copy met this one twice, and isn't called whole, or still noted as filled beside one in doubt: %t", name, restart, last, noted)
			}
		}
	}
}

// A LOSS THAT WAS FOUND STAYS FOUND WHILE THIS MEMBER'S LOG IS CLOSED for a look: its server names it alone then, as while it makes the log
// anew, and that says nothing of who is in the group. Else the minute that a loss has to last would begin again, and its alarm end meanwhile.
//
// Mutation: drop what was found against each that such a look doesn't name.
func TestALossStaysFoundWhileTheLogIsClosed(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		r, at := just(), noon
		look := func(closed bool) {
			at = at.Add(relookEvery)
			mine := with(held("a", 980, 1, 1000), func(c *streamCopy) { c.copies = 3 })
			if closed {
				mine.members, mine.leader, mine.leads = ids("a"), "", false
			}
			shows(r, mine, with(held("b", 990, 1, 1000), func(c *streamCopy) { c.copies = 3 }), "1", at)
		}
		for range 2 * lookEvery / relookEvery {
			look(false)
		}
		if !r.shortHere("S") {
			t.Fatal("premise: this member's copy lacks ten for two minutes, and isn't found short")
		}
		if look(closed); r.own["S"].unnamed() != closed {
			t.Fatalf("premise: this member's copy names its group: %t", closed)
		}
		if !r.shortHere("S") {
			t.Errorf("log closed: %t: this member's copy is no longer found short in that look", closed)
		}
		if look(false); !r.shortHere("S") {
			t.Errorf("log closed: %t: this member's copy is no longer found short by the next look", closed)
		}
	}
}

// THAT ONE HAS STILL TO MEET THIS MEMBER IS IN THE STOP'S LIST, by who came since the last look as well, and only the next start here goes by it: the others take this
// member's own copy, which had met all that were there before, for as good as it was.
//
// Mutations: list only what the last look found, only who came, or every copy that one look alone found whole; or tell the others that this
// member's copy hadn't met.
func TestAStopSaysWhoHadStillToMeet(t *testing.T) {
	t.Parallel()
	b, c, d := pair{"S", idOf("b")}, pair{"S", idOf("c")}, idOf("d")
	for name, tc := range map[string]struct {
		is   func(r *record)
		owed bool
	}{
		"nobody was in doubt":                          {},
		"d was, as b's copy was filled":                {is: func(r *record) { r.runs[d] = run{server: "d1", crashed: true} }, owed: true},
		"c's copy may have been cut down":              {is: func(r *record) { r.cut[c] = cut{} }, owed: true},
		"b's copy is new, and one look found it whole": {is: func(r *record) { r.cut[b] = cut{once: true} }},
	} {
		dir, mine := t.TempDir(), mail("a", 990) // a, b and c have a copy now.
		if err := os.MkdirAll(filepath.Join(streamDir(dir, "S"), blocksDir), 0o700); err != nil {
			t.Fatal(err)
		}
		w := &Watch{ns: ownCopy{&mine}, storeDir: dir, record: recordOf("a"), stopped: writesAll}
		w.record.runs[w.record.self], w.record.runs[d] = run{server: "a1"}, run{server: "d1"}
		w.record.met["S"], w.record.counts["S"] = true, ids("a", "c", "d")
		if tc.is != nil {
			tc.is(w.record)
		}
		if err := w.LeaveList()(); err != nil {
			t.Fatal(err)
		}
		if last := BeforeStart(t.Context(), dir, "a", nil); !last.Clean || last.Unmet != "" {
			t.Errorf("%s: the start tells the others %+v, want a clean stop and no copy that hadn't met", name, last)
		}
		next := &Watch{storeDir: dir, record: startedRecord("a")}
		if err := next.recall(); err != nil {
			t.Fatal(err)
		}
		if got := next.record.stopped["S"].Owed; got != tc.owed {
			t.Errorf("%s: the next start has the copies meet: %t, want %t", name, got, tc.owed)
		}
	}
}
