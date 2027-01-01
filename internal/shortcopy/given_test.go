package shortcopy

import (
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
