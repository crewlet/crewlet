package shortcopy

import (
	"testing"
	"time"
)

// A COPY THAT WAS FOUND SHORT STAYS SO UNTIL THE VERY FIND IS REFUTED, not until chance has the two counted that it was found between:
// under busy mail few askings can tell, and a whole copy refused stops for nine minutes after it had met every other one twice.
//
//   - Found beside this member's own, it isn't short any more once it met that one twice, as long as that one is the copy it was. It proves
//     none then, and isn't whole by that, for this one may lack the same.
//   - Found beside a third, it is whole once this member's met that one, and it met this one again AFTER THAT. Before, the two may be alike
//     for lacking as much each, and only a letter that is read meanwhile tells them apart.
//   - Found beside a third that this member's own is short of, it isn't short any more once it met that third twice: it was made anew from it.
//     Else each of two short members waited for the other, and this one was never made anew.
//
// Mutations: let a find beside a third go by this one alone; or one beside the copy that this member had before; leave out the order, or the
// second meeting; or go by a third that was found short itself, or that is away, or
// beside which this member's own copy isn't short.
func TestAFindEndsWithWhatRefutesIt(t *testing.T) {
	t.Parallel()
	type asking struct {
		at     time.Duration
		member string
		msgs   uint64
	}
	const a, later = 990, 40 * time.Second
	b := pair{"S", idOf("b")}
	for name, tc := range map[string]struct {
		beside   string
		anew     bool // This member's copy was made anew after the find.
		started  bool // This member started anew after it, and knows of it by its note.
		third    bool // The third was found short as well.
		short    bool // This member's own was found short beside the third.
		askings  []asking
		want     fullness
		forThird bool // Whether b vouches for the third.
	}{
		"beside this one, met twice":                   {beside: "a", askings: []asking{{0, "b", a}, {later, "b", a}}, want: copyUnseen},
		"beside this one, met once":                    {beside: "a", askings: []asking{{0, "b", a}}, want: copyLacking},
		"beside the one this member had before":        {beside: "a", anew: true, askings: []asking{{0, "b", a}, {later, "b", a}}, want: copyLacking},
		"beside the one of this member's last run":     {beside: "a", started: true, askings: []asking{{0, "b", a}, {later, "b", a}}, want: copyLacking},
		"beside a third that is away":                  {beside: "c", askings: []asking{{0, "b", a}, {later, "b", a}}, want: copyLacking},
		"beside a third, all alike, in order":          {beside: "c", askings: []asking{{0, "c", a}, {5 * time.Second, "b", a}, {later, "c", a}, {later + 5*time.Second, "b", a}}, want: copyWhole, forThird: true},
		"beside a third that was met only after":       {beside: "c", askings: []asking{{0, "b", a}, {later, "b", a}, {later + 5*time.Second, "c", a}, {2*later + 5*time.Second, "c", a}}, want: copyLacking},
		"beside a third that was met once":             {beside: "c", askings: []asking{{0, "c", a}, {5 * time.Second, "b", a}, {later + 5*time.Second, "b", a}}, want: copyLacking},
		"beside a third that comes back and has it":    {beside: "c", askings: []asking{{0, "b", a}, {later, "b", a}, {3 * lookEvery, "c", a + 1}, {3*lookEvery + later, "c", a + 1}, {3*lookEvery + later + 5*time.Second, "b", a}}, want: copyLacking},
		"beside a third that was found short itself":   {beside: "c", third: true, askings: []asking{{0, "c", a}, {5 * time.Second, "b", a}, {later, "c", a}, {later + 5*time.Second, "b", a}}, want: copyLacking},
		"beside a third that this one is short of":     {beside: "c", short: true, askings: []asking{{0, "c", a + 3}, {5 * time.Second, "b", a + 3}, {later, "c", a + 3}, {later + 5*time.Second, "b", a + 3}}, want: copyUnseen},
		"beside a third that this one is, met once":    {beside: "c", short: true, askings: []asking{{0, "c", a + 3}, {5 * time.Second, "b", a + 3}}, want: copyLacking},
		"beside a third that this one is, both short":  {beside: "c", short: true, third: true, askings: []asking{{0, "c", a + 3}, {5 * time.Second, "b", a + 3}, {later, "c", a + 3}, {later + 5*time.Second, "b", a + 3}}, want: copyLacking},
		"beside a third that holds more than this one": {beside: "c", askings: []asking{{0, "c", a + 3}, {5 * time.Second, "b", a + 3}, {later, "c", a + 3}, {later + 5*time.Second, "b", a + 3}}, want: copyLacking},
	} {
		r, began := recordOf("a"), time.Now()
		mine := mail("a", a)
		r.groups["S"], r.own = ids("a", "b", "c"), copies(mine, false)
		r.unmeets("S")
		c := pair{"S", idOf("c")}
		r.weighed(c, copyUnseen, lack{})
		if tc.third {
			r.weighed(c, copyLacking, lack{Missing: 1, Messages: a, Last: 1000, Beside: idOf("b")})
		}
		r.weighed(b, copyLacking, lack{Missing: 1, Messages: a, Last: 1000, Beside: idOf(tc.beside)})
		if tc.short {
			r.differs[c] = difference{since: began.Add(-70 * time.Second), last: began, missing: 3}
		}
		if tc.anew {
			r.unmeets("S")
		}
		if tc.started {
			r.learn("S", r.rosterOf("S", ids("a", "b", "c")))
		}
		for _, is := range tc.askings {
			theirs := mail(is.member, is.msgs)
			r.before = copies(mine, false)
			r.hears(theirs.member, is.member+"1", copies(theirs, false), began.Add(is.at))
			r.look(copies(mine, false), copies(theirs, false), began.Add(is.at))
		}
		if got := r.told(b); got != tc.want {
			t.Errorf("%s: b's copy counts as %q, want %q", name, got, tc.want)
		}
		if got := r.vouches(versus{c, b.member}); got != tc.forThird {
			t.Errorf("%s: b vouches for c: %t, want %t", name, got, tc.forThird)
		}
	}
}

// ONE CLOSER LOOK THAT FINDS THIS MEMBER'S OWN COPY SHORT TAKES NOTHING FROM WHAT THAT MET, for under mail it finds a whole one short now and
// then, and two meetings took minutes. BUT WHILE IT MAY BE RIGHT NO OTHER COPY IS WHOLE for being like this one, by a meeting from before it
// either. What ends that is a second such look, which takes everything, or that none comes.
//
// Mutations: void the meetings at the first look; or let this copy vouch meanwhile.
func TestOneFindTakesNoMeetings(t *testing.T) {
	t.Parallel()
	r, began := recordOf("a"), time.Now()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	r.groups["S"], r.own = ids("a", "b", "c"), copies(mail("a", 990), false)
	r.unmeets("S")
	met := proof{since: began.Add(-time.Minute), last: began, open: true}
	own := pair{"S", r.self}
	r.notes(versus{own, b.member}, met)
	r.notes(versus{own, c.member}, met)
	if !r.vouches(versus{b, r.self}) {
		t.Fatal("a copy that met every other one doesn't vouch")
	}
	finds := func(at time.Duration) {
		for d := time.Duration(0); d <= closeFor; d += closeEvery {
			now := began.Add(at + d)
			more := atWork(mail("b", 993))
			r.loses(versus{own, b.member}, span{least: 3, most: 3, at: 2000, ends: 1, tells: true}, now)
			r.itself("S", atWork(mail("a", 990)), atWork(mail("a", 990)), more, now)
		}
	}
	finds(time.Second)
	if len(r.proofs[own]) != 2 {
		t.Errorf("one look that found this copy short left %d of its 2 meetings", len(r.proofs[own]))
	}
	if r.vouches(versus{b, r.self}) {
		t.Error("a copy vouches that the latest look found short")
	}
	d := r.differs[b]
	delete(r.differs, b)
	if !r.vouches(versus{b, r.self}) {
		t.Error("once nothing came of the find the copy has to meet the others anew")
	}
	r.differs[b] = d
	if finds(time.Second + lookEvery + closeFor); len(r.proofs[own]) != 0 {
		t.Errorf("two looks found this copy short, and %d of its meetings stand", len(r.proofs[own]))
	}
	r.notes(versus{own, c.member}, met)
	if finds(time.Second + 2*(lookEvery+closeFor)); len(r.proofs[own]) != 0 {
		t.Error("a third look found this copy short, and what it met between stands")
	}
}

// WHO MET WHOM FIRST IS READ FROM WHAT THIS MEMBER'S OWN COPY MET, twice each. That the third's was proven beside this one says that the two
// are alike, and not since when.
//
// Mutation: go by the later meeting alone, or by one.
func TestTheOrderIsOfTheOwnCopysMeetings(t *testing.T) {
	t.Parallel()
	now := time.Now()
	b, c := pair{"S", idOf("b")}, pair{"S", idOf("c")}
	twice, once := proof{since: now.Add(-time.Minute), last: now, open: true}, proof{since: now.Add(-time.Minute), last: now.Add(-time.Minute), open: true}
	for name, tc := range map[string]struct {
		own  *proof
		want bool
	}{"twice": {&twice, true}, "once": {&once, false}, "by the third's alone": {nil, false}} {
		r := recordOf("a")
		r.groups["S"], r.own = ids("a", "b", "c"), copies(mail("a", 990), false)
		own := pair{"S", r.self}
		r.weighed(c, copyUnseen, lack{})
		r.weighed(b, copyLacking, lack{Missing: 1, Beside: c.member})
		r.notes(versus{own, b.member}, twice)
		r.notes(versus{c, r.self}, twice)
		if tc.own != nil {
			r.notes(versus{own, c.member}, *tc.own)
		}
		if got := r.metEvery("S", r.self); got != tc.want {
			t.Errorf("the third met %s: this member's copy met every one: %t, want %t", name, got, tc.want)
		}
	}
}
