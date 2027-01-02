package shortcopy

import (
	"testing"
	"time"
)

// placed is an asking while mail comes and goes, the nth: this member's copy before it, c's in between and this member's after, each behind
// an entry of its own, so that they never meet. c's lacks lost letters, and no server says where its log stands where silent.
func placed(n int, lost uint64, silent bool) (before, c, after streamCopy) {
	at := func(member string, msgs, last, entry uint64) streamCopy {
		shift := uint64(10 * n)
		return with(mail(member, msgs), func(c *streamCopy) {
			c.last, c.place, c.least, c.most = last+shift, place{}, entry+shift, entry+shift
			if silent {
				c.least, c.most, c.ends = 0, 0, 0
			}
		})
	}
	return at("a", 990, 1000, 2000), at("c", 991-lost, 1001, 2001), at("a", 992, 1003, 2004)
}

// metTwice is a's record once c's copy met its own twice, long ago.
func metTwice() *record {
	r := recordOf("a")
	for _, ago := range []time.Duration{time.Hour, time.Hour / 2} {
		looksLong(r, mail("a", 990), mail("c", 990), noon.Add(-ago))
	}
	return r
}

// WHAT A STOP'S ASKING FINDS BY THE COUNTS IS A DOUBT, AND THE LOG DECIDES IT: one asking by which nothing is missing ends it, two that show a
// loss make a find of it that only two meetings end, and looks that can't tell leave it what it is. ONE ASKING IS ENOUGH ONLY FOR A COPY IN NO
// OTHER DOUBT: one that was started or refilled since has to meet another twice, as ever.
//
// Mutations: have a meeting end it alone; have one asking end it after a start, after a refill or after a crash; have one that shows a loss
// make a find of it; have a look that can't tell do so; or keep what the copy met before such a find, which refutes it.
func TestTheLogDecidesWhatAStopsAskingFound(t *testing.T) {
	t.Parallel()
	const level, lost, silent = 0, 3, -1
	c := pair{"S", idOf("c")}
	looks := func(what ...int) []int { return what }
	for name, tc := range map[string]struct {
		since     func(r *record) // What happened to the copy before.
		asked     []int           // What each asking shows, closeEvery apart.
		want      fullness
		glimpsed  bool
		askedLong bool // The askings go on, silent, until the look is over.
	}{
		"nothing is missing":         {asked: looks(level), want: copyWhole},
		"at the third that can tell": {asked: looks(silent, silent, level), want: copyWhole},
		"no asking can tell":         {asked: looks(silent), askedLong: true, want: copyLacking, glimpsed: true},
		"one shows a loss":           {asked: looks(lost), askedLong: true, want: copyLacking, glimpsed: true},
		"two show a loss":            {asked: looks(lost, lost), askedLong: true, want: copyLacking},
		"two do, and it met this member's own before": {since: func(r *record) {
			r.notes(versus{c, r.self}, proof{since: noon.Add(-time.Hour), last: noon.Add(-time.Minute)})
		}, asked: looks(lost, lost), askedLong: true, want: copyLacking},
		"its member was started since":      {since: func(r *record) { r.cut[c] = cut{} }, asked: looks(level), want: copyLacking, glimpsed: true},
		"its member came back from a crash": {since: func(r *record) { r.runs[c.member] = run{crashed: true} }, asked: looks(level), want: copyLacking, glimpsed: true},
		"this member's own may lack some": {since: func(r *record) {
			r.differs[pair{"S", idOf("b")}] = difference{near: spell{since: noon, last: noon}}
		}, asked: looks(level), want: copyLacking, glimpsed: true},
		"two showed a loss before, none now": {since: func(r *record) {
			for at := range 2 {
				r.loses(versus{c, r.self}, span{least: 3, most: 3, at: 1900 + uint64(at), ends: 1, tells: true}, noon.Add(-time.Minute))
			}
		}, asked: looks(silent), askedLong: true, want: copyLacking, glimpsed: true},
		"it was refilled since": {since: func(r *record) { r.arrived[c] = true }, asked: looks(level), want: copyLacking, glimpsed: true},
	} {
		r := metTwice()
		if tc.since != nil {
			tc.since(r)
		}
		r.glimpses(c, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self}, noon)
		asked := tc.asked
		for tc.askedLong && len(asked) <= int(closeFor/closeEvery) {
			asked = append(asked, silent)
		}
		for n, shows := range asked {
			before, theirs, after := placed(n, uint64(max(shows, 0)), shows == silent)
			r.weighs(c, theirs, after, before, noon.Add(time.Duration(n)*closeEvery))
		}
		if _, glimpsed := r.glimpsed[c]; r.told(c) != tc.want || glimpsed != tc.glimpsed {
			t.Errorf("%s: the copy is %q, and only glimpsed: %t; want %q and %t", name, r.told(c), glimpsed, tc.want, tc.glimpsed)
		}
	}
}

// WHAT A COPY HAS MET STAYS while it is only doubted, and so does what the others met of it. One that was started since loses it, as by any find.
//
// Mutations: end it for a mere doubt; or keep it after a start.
func TestADoubtTakesNoMeetingAway(t *testing.T) {
	t.Parallel()
	for name, started := range map[string]bool{"only doubted": false, "started since": true} {
		r, c := metTwice(), pair{"S", idOf("c")}
		r.notes(versus{c, r.self}, proof{since: noon.Add(-time.Minute), last: noon})
		if started {
			r.cut[c] = cut{}
		}
		r.glimpses(c, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self}, noon)
		if kept := r.proofs[c][r.self].twice(); kept == started {
			t.Errorf("%s: what it met is kept: %t", name, kept)
		}
	}
}

// NO STOP WAITS WITHOUT AN END FOR A LOG THAT NOBODY TELLS OF: what no look could decide in ten minutes counts as not compared, and the next
// asking doesn't begin anew. What was decided before stays as it was.
//
// Mutations: give it up never, or sooner; forget at once that it was; give up a find; or have a find after that count as given up too.
func TestADoubtThatNobodyDecidesIsGivenUp(t *testing.T) {
	t.Parallel()
	c := pair{"S", idOf("c")}
	for name, tc := range map[string]struct {
		found       bool
		after       time.Duration
		foundAfter  bool // The log showed a loss after that.
		want        fullness
		over, noted bool
	}{
		"before ten minutes":  {after: hurriesFor - time.Second, want: copyLacking, noted: true},
		"after ten":           {after: hurriesFor, want: copyUnseen, over: true, noted: true},
		"after twenty":        {after: 2 * hurriesFor, want: copyUnseen},
		"found short by then": {found: true, after: 2 * hurriesFor, want: copyLacking},
		"found short later":   {after: hurriesFor, foundAfter: true, want: copyLacking},
	} {
		r := metTwice()
		r.glimpses(c, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self}, noon)
		if tc.found {
			r.weighed(c, copyLacking, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self})
		}
		for at := time.Duration(0); at <= tc.after; at += time.Second {
			r.forgetsGlimpsed(noon.Add(at))
		}
		if tc.foundAfter {
			r.weighed(c, copyLacking, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self})
		}
		is, noted := r.glimpsed[c]
		if r.told(c) != tc.want || is.over != tc.over || noted != tc.noted {
			t.Errorf("%s: the copy is %q, given up: %t, noted: %t; want %q, %t and %t", name, r.told(c), is.over, noted, tc.want, tc.over, tc.noted)
		}
	}
}

// A DOUBTED COPY IS LOOKED AT WITHOUT A REST WHILE A STOP WAITS, also right after the two met, and such a look may find it short as well.
//
// Mutations: rest until the two can prove it, as for others; rest while nobody waits no more either; or have it only prove a copy whole.
func TestADoubtIsLookedAtAtOnce(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	for _, waits := range []bool{false, true} {
		r := metTwice()
		r.glimpses(of.pair, lack{Missing: 3, Messages: 990, Last: 1000, Beside: r.self}, noon)
		r.rest[of] = noon.Add(lookEvery)
		r.notes(of, proof{since: noon, last: noon})
		if waits {
			r.stopWaits(noon)
		}
		if r.rests(of, noon) == waits {
			t.Errorf("a stop waits: %t, and the next look rests: %t", waits, !waits)
		}
		if !waits {
			continue
		}
		for n := range int(closeFor/closeEvery) + 1 {
			before, theirs, after := placed(n, 3, false)
			r.weighs(of.pair, theirs, after, before, noon.Add(time.Duration(n)*closeEvery))
		}
		if _, glimpsed := r.glimpsed[of.pair]; r.told(of.pair) != copyLacking || glimpsed {
			t.Errorf("a look for a stop that shows a loss leaves the copy %q, only glimpsed: %t", r.told(of.pair), glimpsed)
		}
	}
}

// ONE ASKING BY WHICH NOTHING IS MISSING ENDS A LOOK AT A DOUBTED COPY, and no other: one that was found short, or whose member came back from a
// crash, is looked at until the time is up or the two meet. Nor does one beside a copy that may lack as much itself.
//
// Mutations: end the look at a find too; at a copy after a crash; or whoever it is held against.
func TestOneAskingEndsOnlyALookAtADoubt(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("c")}, idOf("a")}
	for name, tc := range map[string]struct{ glimpsed, crashed, short, want bool }{
		"only doubted":        {glimpsed: true, want: true},
		"found short":         {},
		"doubted after crash": {glimpsed: true, crashed: true},
		"beside a short one":  {glimpsed: true, short: true},
	} {
		r, lacks := metTwice(), lack{Missing: 3, Messages: 990, Last: 1000, Beside: idOf("a")}
		r.runs[of.member] = run{crashed: tc.crashed}
		if tc.short {
			r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-2 * lookEvery), last: noon, missing: 3}
		}
		if r.weighed(of.pair, copyLacking, lacks); tc.glimpsed {
			r.glimpses(of.pair, lacks, noon)
		}
		if _, _, over := r.looksCloser(of, verdict{compared: true, open: true, by: span{at: 2001, ends: 1, tells: true}}, noon); over != tc.want {
			t.Errorf("%s: an asking by which nothing is missing ends the look: %t, want %t", name, over, tc.want)
		}
	}
}

// A COPY THAT WAS MADE ANEW STARTS WITHOUT OLD NOTES, or the loss that the log showed of the one before is found of it at each look: no stop
// went on for a minute and a half beside one that was level with both others. So the first look at it says nothing of a loss, and nor does one
// that showed it again where the copy was out and back between two looks.
//
// Mutations: keep what the log showed of the one before; or go by what an earlier look's askings did.
func TestAFilledCopyIsNotShortForWhatTheOneBeforeLacked(t *testing.T) {
	t.Parallel()
	for name, seen := range map[string]bool{"its member was seen out of the group": true, "it was out and back between two looks": false} {
		r, b, c := metTwice(), idOf("b"), pair{"S", idOf("c")}
		in := func(members ...string) streamCopy {
			return with(mail("a", 990), func(c *streamCopy) { c.members, c.copies = ids(members...), 3 })
		}
		r.comes("S", in("a", "b", "c"))
		for n := range 2 {
			lost := span{least: 1, most: 1, at: 1900 + uint64(n), ends: 1, tells: true}
			for _, of := range []versus{{c, r.self}, {c, b}, {pair{"S", r.self}, c.member}, {pair{"S", r.self}, b}} {
				r.loses(of, lost, noon.Add(-time.Minute))
			}
		}
		if seen {
			r.comes("S", in("a", "b"))
		}
		r.comes("S", in("a", "b", "c"))
		if kept := len(r.fewer); kept != map[bool]int{true: 1, false: 4}[seen] {
			t.Errorf("%s: %d notes are left, %v", name, kept, r.fewer)
		}
		delete(r.full["S"], c.member)
		for n := range int(closeFor/closeEvery) + 1 {
			before, theirs, after := placed(n, 0, true)
			r.weighs(c, theirs, after, before, noon.Add(time.Duration(n)*closeEvery))
		}
		if r.told(c) == copyLacking {
			t.Errorf("%s: the first look at it, which can't tell, finds it short", name)
		}
	}
}
