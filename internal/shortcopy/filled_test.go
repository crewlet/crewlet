package shortcopy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fillCase is a's copy made anew beside b, which leads, and c, looked at every quarter of a second, and judged every five seconds.
type fillCase struct {
	mailbox  bool
	members  []string
	a, b, c  uint64 // How many messages each holds.
	known    bool   // b is known to a as short, beside c.
	crashed  bool   // b's member came back from a crash.
	doubtful bool   // And so did the third one.
	c2       uint64 // How many c's holds once it has caught up, and by when.
	caughtUp time.Duration
	ahead    bool          // c's goes further than a's, by more entries than it holds messages more.
	silent   time.Duration // For how long c's member gives no answer.
	cut      time.Duration // When a's member is cut off for three minutes, after which its copy is b's and c's member is down.
}

// judged is what a's new copy is called for the first time that it is called anything, and when.
func (f fillCase) judged(until time.Duration) (groupState, time.Duration) {
	r, began := recordOf("a"), time.Now()
	in := func(c *streamCopy) { c.members, c.copies, c.first = ids(f.members...), 3, 1 }
	is := func(m string, msgs, last uint64) streamCopy {
		if f.mailbox {
			return with(with(mail(m, msgs), in), func(c *streamCopy) { c.last, c.least, c.most, c.place.index = last, last, last, last })
		}
		return with(held(m, msgs, 1, last), in)
	}
	third := f.members[2]
	r.runs[idOf("b")] = run{began: began.Add(-time.Hour), crashed: f.crashed}
	r.runs[idOf(third)] = run{began: began.Add(-time.Hour), crashed: f.doubtful}
	r.filling["S"] = Short{Stream: "S", member: idOf("c")}
	r.unmeets("S")
	if f.known {
		r.weighed(pair{"S", idOf("b")}, copyLacking, lack{Missing: 8, Messages: f.b, Last: 1000, Own: 1000, Beside: idOf("c")})
	}
	end := before(1000)
	for d := time.Duration(0); d <= until; d += closeEvery {
		now, mine := began.Add(d), is("a", f.a, 1000)
		theirs := []streamCopy{leader(is("b", f.b, 1000))}
		switch {
		case f.cut > 0 && d < f.cut:
			theirs = []streamCopy{leader(is("b", f.b+12, 1020)), is(third, f.c, 1000)} // Nothing tells of b's yet.
		case f.cut > 0 && d < f.cut+3*lookEvery:
			theirs = nil
		case f.cut > 0:
			mine = is("a", f.b, 1000)
		case d < f.silent:
		case f.ahead:
			theirs = append(theirs, atWork(is(third, f.c+12, 1020)))
		case d < f.caughtUp:
			theirs = append(theirs, is(third, f.c, 980))
		case f.caughtUp > 0:
			theirs = append(theirs, is(third, f.c2, 1000))
		default:
			theirs = append(theirs, is(third, f.c, 1000))
		}
		for _, o := range theirs {
			r.before = copies(mine, false)
			if d%relookEvery == 0 {
				r.newLeads(copies(mine, false), now)
			}
			r.hears(o.member, "s", copies(o, o.leads), now)
			r.look(copies(mine, false), copies(o, o.leads), now)
		}
		if d%relookEvery == 0 {
			if got := r.filled("S", r.own, end, now); got != groupUnknown {
				return got, d
			}
		}
	}
	return groupUnknown, until
}

// A COPY THAT WAS MADE ANEW IS WHOLE ONCE NOBODY CAN HOLD MORE, and not for being like one other: a short one that led may have
// filled it. Whoever can't be compared is waited for, for two minutes where the one that is like it is in no doubt, and else until
// it is back or another one has its place.
//
// Mutation: take any that is like it for enough; or wait for nobody, or for good; or take one that is catching up for compared.
func TestARefilledCopyIsWholeOnceNobodyCanHoldMore(t *testing.T) {
	t.Parallel()
	const until = 6 * time.Minute
	abc, abd := []string{"a", "b", "c"}, []string{"a", "b", "d"}
	at := func(d time.Duration) [2]time.Duration { return [2]time.Duration{0, d} }
	soon, late, never := at(lookEvery), [2]time.Duration{2 * lookEvery, 2*lookEvery + staysFor}, [2]time.Duration{until, until}
	for name, tc := range map[string]struct {
		fillCase
		want   groupState
		within [2]time.Duration
	}{
		"b whole, c answers":                  {fillCase{a: 48, b: 48, c: 48}, groupWhole, soon},
		"b whole, c silent for a while":       {fillCase{a: 48, b: 48, c: 48, silent: 20 * time.Second}, groupWhole, soon},
		"b whole, c never at rest":            {fillCase{a: 48, b: 48, c: 48, ahead: true}, groupAlike, late},
		"b whole, c down":                     {fillCase{a: 48, b: 48, silent: until * 2}, groupAlike, late},
		"b whole, c short":                    {fillCase{a: 48, b: 48, c: 40}, groupWhole, soon},
		"b whole, c replaced":                 {fillCase{members: abd, a: 48, b: 48, c: 48}, groupWhole, soon},
		"b short, c answers":                  {fillCase{a: 40, b: 40, c: 48, known: true}, groupShort, soon},
		"b short, c silent for a while":       {fillCase{a: 40, b: 40, c: 48, known: true, silent: 20 * time.Second}, groupShort, soon},
		"b short, c never at rest":            {fillCase{a: 40, b: 40, c: 48, known: true, ahead: true}, groupUnknown, never},
		"b short, c down":                     {fillCase{a: 40, b: 40, known: true, silent: until * 2}, groupUnknown, never},
		"b short, c replaced":                 {fillCase{members: abd, a: 40, b: 40, c: 40, known: true}, groupWhole, soon},
		"b short, c replaced by one in doubt": {fillCase{members: abd, a: 40, b: 40, c: 40, known: true, doubtful: true}, groupWhole, soon},
		"b short, c short":                    {fillCase{a: 40, b: 40, c: 32, known: true}, groupWhole, soon},
		"b in doubt, c answers":               {fillCase{a: 40, b: 40, c: 48, crashed: true}, groupShort, soon},
		"b in doubt, c silent at first":       {fillCase{a: 40, b: 40, c: 48, crashed: true, silent: 20 * time.Second}, groupShort, soon},
		"b in doubt, c never at rest":         {fillCase{a: 40, b: 40, c: 48, crashed: true, ahead: true}, groupUnknown, never},
		"b in doubt, c down":                  {fillCase{a: 40, b: 40, crashed: true, silent: until * 2}, groupUnknown, never},
		"b in doubt, c replaced":              {fillCase{members: abd, a: 40, b: 40, c: 40, crashed: true}, groupWhole, soon},
		"b in doubt, c short":                 {fillCase{a: 40, b: 40, c: 32, crashed: true}, groupWhole, soon},
		"b short unseen, c answers":           {fillCase{a: 40, b: 40, c: 48}, groupShort, soon},
		"b short unseen, c silent":            {fillCase{a: 40, b: 40, c: 48, silent: 20 * time.Second}, groupShort, soon},
		"b short unseen, c never at rest":     {fillCase{a: 40, b: 40, c: 48, ahead: true}, groupAlike, late}, // The limit: nothing tells.
		"b short unseen, c down":              {fillCase{a: 40, b: 40, silent: until * 2}, groupAlike, late},  // And here.
		"b short unseen, c replaced":          {fillCase{members: abd, a: 40, b: 40, c: 40}, groupWhole, soon},
		"b short unseen, c short":             {fillCase{a: 40, b: 40, c: 32}, groupWhole, soon},
		// What the new copy had beside c's is gone with the cut, and so has to be what the looks found.
		"b short, a cut down to it":        {fillCase{a: 48, b: 40, c: 48, known: true, cut: lookEvery / 2}, groupUnknown, never},
		"b in doubt, a cut down to it":     {fillCase{a: 48, b: 40, c: 48, crashed: true, cut: lookEvery / 2}, groupUnknown, never},
		"b short unseen, a cut down to it": {fillCase{a: 48, b: 40, c: 48, cut: lookEvery / 2}, groupAlike, [2]time.Duration{5 * lookEvery, until}},
		"b short unseen, c catches up":     {fillCase{a: 40, b: 40, c: 28, c2: 48, caughtUp: lookEvery}, groupShort, [2]time.Duration{lookEvery, lookEvery + relookEvery}},
	} {
		for _, mailbox := range []bool{false, true} {
			if tc.mailbox = mailbox; tc.members == nil {
				tc.members = abc
			}
			got, after := tc.judged(until)
			if got != tc.want || after < tc.within[0] || after > tc.within[1] {
				t.Errorf("%s, a mailbox %t: %d after %s, want %d within %v", name, mailbox, got, after, tc.want, tc.within)
			}
		}
	}
}

// A COPY MADE ANEW MET NO OTHER, whether a start emptied it or the running member did, so this member's own vouches for none before it
// met them.
//
// Mutation: trust a copy that is on its way as the member starts.
func TestACopyOnItsWayAtAStartMetNoOther(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	r.recall(nil, []*aside{{Stream: "S", At: noon}, {Stream: "T", At: noon, Outcome: outcomeAlike}})
	if r.met["S"] || !r.mustMeet["S"] {
		t.Errorf("the copy on its way met the others: %t, and has to: %t", r.met["S"], r.mustMeet["S"])
	}
	if !r.met["T"] || r.mustMeet["T"] {
		t.Errorf("a copy whose refill is over has to meet them again: %t", r.mustMeet["T"])
	}
}

// WHAT WAS COMPARED WITH ONE OTHER ONLY IS A TRY, so that a copy found short after that is made anew once more, and nobody is told that
// the volume loses files. One that another member got is none, however little can be told of it.
//
// Mutation: note such a copy as whole; or count one that went elsewhere as a try.
func TestACopyLikeOneOtherOnlyIsATry(t *testing.T) {
	t.Parallel()
	is := func(m string, msgs, last uint64, members ...string) streamCopy {
		return with(held(m, msgs, 1, last), func(c *streamCopy) { c.members, c.copies = ids(members...), 3 })
	}
	for name, tc := range map[string]struct {
		own    map[string]streamCopy
		theirs []streamCopy
		writes uint64 // How many messages come between two looks.
		want   map[time.Duration]outcome
	}{
		"this member's, c down": {
			copies(is("a", 40, 1000, "a", "b", "c"), false), []streamCopy{leader(is("b", 40, 1000, "a", "b", "c"))}, 0,
			map[time.Duration]outcome{lookEvery: outcomeOpen, 2 * lookEvery: outcomeOpen, 3 * lookEvery: outcomeAlike},
		},
		"another one's, c further on": {
			map[string]streamCopy{}, []streamCopy{leader(is("b", 40, 1000, "b", "c", "d")), is("c", 60, 1020, "b", "c", "d"), is("d", 40, 1000, "b", "c", "d")}, 20,
			map[time.Duration]outcome{0: outcomeMoved, lookEvery: outcomeMoved, 2 * lookEvery: outcomeMoved, 3 * lookEvery: outcomeMoved},
		},
	} {
		storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one"})
		a, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Member: idOf("c"), Missing: 8, Since: noon, Members: groupIs(nil)}, noon)
		if err == nil {
			err = os.RemoveAll(filepath.Dir(msgs))
		}
		if err == nil {
			err = os.RemoveAll(GroupDir(storeDir, "S-1"))
		}
		if err != nil {
			t.Fatal(err)
		}
		m := menderOf(recordOf("a"), storeDir)
		for d := time.Duration(0); d <= 3*lookEvery; d += lookEvery {
			now := noon.Add(d)
			for _, o := range tc.theirs {
				o.msgs, o.last = o.msgs+tc.writes*uint64(d/lookEvery), o.last+tc.writes*uint64(d/lookEvery)
				m.w.record.said[o.member] = report{at: now, copies: map[string]streamCopy{"S": o}, since: noon.Add(-settledFor)}
			}
			m.ends.next()
			kept, err := m.keep(t.Context(), tc.own, now)
			if err != nil || len(kept["S"]) != 1 {
				t.Fatalf("%s: after %s %d are kept (%v)", name, d, len(kept["S"]), err)
			}
			got, asked := kept["S"][0], false
			if want, looked := tc.want[d]; looked {
				asked = true
				if short := len(m.w.Short()) > 0; got.Outcome != want || short != (want == outcomeOpen) {
					t.Errorf("%s: after %s it is noted as %q, and its alarm stands: %t; want %q", name, d, got.Outcome, short, want)
				}
			}
			if why := refusal(kept["S"], tc.own["S"]); asked && why != "" {
				t.Errorf("%s: after %s it isn't made anew again: %s", name, d, why)
			}
		}
		if got := m.w.record.likened; (len(got) > 0) != (tc.want[3*lookEvery] == outcomeOpen) {
			t.Errorf("%s: %d findings are kept of a copy that was judged", name, len(got))
		}
		if again, err := setAsideIn(storeDir, nil, never, noon.Add(3*lookEvery)); len(tc.own) > 0 && (err != nil || len(again) != 1 || again[0].Outcome != outcomeAlike) {
			t.Errorf("%s: the note in %s says %+v (%v)", name, a.dir, again, err)
		}
	}
}

// WHAT A LOOK SHOWED BESIDE THE OLD COPY SAYS NOTHING OF THE NEW ONE, and the server has the old one for a while after the refill began.
//
// Mutation: keep what was found before the new copy's first look.
func TestALookAtTheOldCopyIsNoneAtTheNewOne(t *testing.T) {
	t.Parallel()
	in := func(c *streamCopy) { c.members, c.copies = ids("a", "b", "c"), 3 }
	at := func(c streamCopy, index uint64) streamCopy {
		return with(with(c, in), func(c *streamCopy) { c.last, c.least, c.most, c.place.index = index, index, index, index })
	}
	r := recordOf("a")
	r.unmeets("S")
	old := at(mail("a", 40), 1000)
	for _, other := range []string{"b", "c"} {
		r.itself("S", old, old, at(mail(other, 40), 1000), noon)
	}
	if len(r.noMore) != 2 {
		t.Fatalf("%d copies showed no more than the old one, want 2", len(r.noMore))
	}
	own := copies(at(mail("a", 40), 1100), false)
	for _, c := range []streamCopy{leader(at(mail("b", 40), 1100)), at(mail("c", 60), 1200)} {
		r.said[c.member] = report{at: noon, copies: copies(c, c.leads), since: noon.Add(-settledFor)}
	}
	if got := r.refilled("S", own, before(1000), noon); got != groupUnknown {
		t.Errorf("the new copy's state is %d by looks at the old one, want %d", got, groupUnknown)
	}
}

// A REFILL ENDS BY WHAT THE OTHERS' COPIES MET OF THE NEW ONE TOO. Once the lead moves to it before it is judged, its own meetings are void,
// and the others' with it come first: then they all met, and this member takes no look at its own any more. What they met of the old copy,
// or before the lead moved, ends nothing, nor does one alone.
//
// Mutations: go by this member's own meetings alone; or by what is past too.
func TestARefillEndsByWhatTheOthersMet(t *testing.T) {
	t.Parallel()
	group := ids("a", "b", "c")
	for name, tc := range map[string]struct {
		old, filled, moved []string // Whose copies met a's twice: the old one, the new one, and that since the lead moved.
		want               groupState
		rests              bool // Whether a takes no look at its own copy any more.
	}{
		"all since the lead moved":  {moved: []string{"b", "c"}, want: groupWhole, rests: true},
		"all before the lead moved": {filled: []string{"b", "c"}, want: groupUnknown},
		"all met the old copy":      {old: []string{"b", "c"}, want: groupUnknown},
		"one since the lead moved":  {old: []string{"c"}, moved: []string{"b"}, want: groupUnknown},
	} {
		r, at := recordOf("a"), noon
		in := func(member string) streamCopy {
			return with(mail(member, 40), func(c *streamCopy) { c.members, c.copies = group, 3 })
		}
		own := copies(in("a"), true)
		r.own, r.groups["S"] = own, group
		meet := func(members []string) {
			for _, after := range []time.Duration{0, staysFor} {
				for _, m := range members {
					r.meetsAt(versus{pair{"S", idOf(m)}, r.self}, false, at.Add(after))
				}
			}
			at = at.Add(lookEvery)
		}
		judged := func() groupState {
			for _, m := range []string{"b", "c"} {
				r.said[idOf(m)] = report{at: at, copies: copies(in(m), false), since: noon.Add(-settledFor)}
			}
			return r.refilled("S", own, before(1000), at)
		}
		meet(tc.old)
		if got := judged(); got != groupUnknown {
			t.Fatalf("premise, %s: the new copy is %d at the first look, want %d", name, got, groupUnknown)
		}
		meet(tc.filled)
		r.endsMet("S", &led{then: map[peerID]stood{}}, group, false)
		if got := judged(); got != groupUnknown {
			t.Errorf("%s: it is %d as the lead moved, want %d", name, got, groupUnknown)
		}
		meet(tc.moved)
		if r.vouched("S"); r.met["S"] != tc.rests {
			t.Errorf("premise, %s: each met every other one: %t, want %t", name, r.met["S"], tc.rests)
		}
		if got := judged(); got != tc.want {
			t.Errorf("%s: it is %d, want %d", name, got, tc.want)
		}
	}
}

// WHOEVER SHOWS MORE THAN THE NEW COPY HOLDS IS COMPARED WITH IT ANEW, though an earlier look found the two alike: once that one is silent the
// new copy isn't whole for what it showed before. Nor does one that holds more behind the same entry of a mailbox's log count as alike.
//
// Mutation: keep what was found of it before; or leave out how many messages it holds.
func TestACopyThatShowsMoreIsComparedAnew(t *testing.T) {
	t.Parallel()
	in := func(c *streamCopy) { c.members, c.copies = ids("a", "b", "c"), 3 }
	r, own := recordOf("a"), copies(with(held("a", 40, 1, 1000), in), false)
	says := func(c streamCopy, at time.Time) {
		r.said[c.member] = report{at: at, copies: copies(c, c.leads), since: noon.Add(-settledFor)}
	}
	r.likened["S"] = &likened{held: map[peerID]bool{idOf("b"): true, idOf("c"): true}, since: noon}
	says(leader(with(held("b", 40, 1, 1000), in)), noon)
	says(with(held("c", 48, 1, 1000), in), noon)
	if got := r.filled("S", own, before(1000), noon); got != groupShort {
		t.Errorf("beside one that holds more the new copy is %d, want %d", got, groupShort)
	}
	later := noon.Add(lookEvery)
	says(leader(with(held("b", 40, 1, 1000), in)), later)
	if got := r.filled("S", own, before(1000), later); got != groupUnknown {
		t.Errorf("once that one is silent it is %d, want %d", got, groupUnknown)
	}

	for msgs, want := range map[uint64]bool{39: true, 40: true, 48: false} {
		r = recordOf("a")
		mine := with(mail("a", 40), in)
		r.itself("S", mine, mine, with(mail("c", msgs), in), noon)
		if got := r.noMore[pair{"S", idOf("c")}]; got != want {
			t.Errorf("one that holds %d behind the same entry holds no more than 40: %t, want %t", msgs, got, want)
		}
	}
}

// WHAT THE LOOKS FOUND OF A NEW COPY IS VOID ONCE THAT MAY HAVE BEEN CUT DOWN, by a start of its member or while it was cut off, and of no
// other copy's doing.
//
// Mutation: keep it through either; or drop it for a start of another member.
func TestWhatWasFoundOfANewCopyGoesWithACut(t *testing.T) {
	t.Parallel()
	for _, is := range []streamCopy{held("a", 48, 1, 1000), mail("a", 48)} {
		in := with(is, func(c *streamCopy) { c.members, c.copies = ids("a", "b", "d"), 3 })
		for name, tc := range map[string]struct {
			then func(r *record)
			left bool
		}{
			"a look":             {func(r *record) { r.forget(copies(in, false)) }, true},
			"a held no more":     {func(r *record) { r.forget(map[string]streamCopy{}) }, false},
			"d started":          {func(r *record) { r.startedAnew(idOf("d")) }, true},
			"a was cut off":      {func(r *record) { r.apart(idOf("b")) }, false},
			"a has to meet them": {func(r *record) { r.unmeets("S") }, false},
			"d's is in doubt":    {func(r *record) { r.disproves(pair{"S", idOf("d")}) }, true},
		} {
			r := recordOf("a")
			r.own, r.groups["S"] = copies(in, false), ids("a", "b", "d")
			r.likened["S"] = &likened{held: map[peerID]bool{idOf("b"): true}, since: noon}
			r.noMore[pair{"S", idOf("b")}] = true
			tc.then(r)
			if looks, closer := r.likened["S"] != nil, len(r.noMore) > 0; looks != tc.left || closer != tc.left {
				t.Errorf("%s, a mailbox %t: what the looks found is left: %t, what the closer ones did: %t; want %t", name, is.dropsOnAcks, looks, closer, tc.left)
			}
		}
	}
}
