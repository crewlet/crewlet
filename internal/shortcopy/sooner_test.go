package shortcopy

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// mailGroup is member a's watch over a mailbox that it shares with b, which leads, and c, by copies as each has them so long after
// a's crash.
type mailGroup struct {
	w      *Watch
	began  time.Time
	holds  func(member string, after time.Duration) streamCopy
	asked  map[peerID]int
	silent peerID
}

func mailGroupOf(holds func(member string, after time.Duration) streamCopy) *mailGroup {
	g := &mailGroup{w: &Watch{record: recordOf("a"), closer: make(chan struct{}, 1), stopped: writesAll}, began: time.Now(), asked: map[peerID]int{}}
	g.holds = func(member string, after time.Duration) streamCopy {
		c := holds(member, after)
		c.copies, c.leads, c.leader, c.dropsOnAcks = 3, member == "b", idOf("b"), true
		return c
	}
	r := g.w.record
	r.groups["S"], r.runs[r.self] = ids("a", "b", "c"), run{crashed: true, began: g.began}
	r.full["S"] = map[peerID]fullness{idOf("b"): copyWhole, idOf("c"): copyWhole}
	for _, member := range []string{"b", "c"} {
		r.said[idOf(member)] = report{at: g.began, copies: g.of(member, 0), since: g.began.Add(-time.Hour), stood: map[string]time.Time{"S": g.began}}
	}
	return g
}

func (g *mailGroup) of(member string, after time.Duration) map[string]streamCopy {
	c := g.holds(member, after)
	return copies(c, c.leads)
}

// regular has member say what it holds at after, as every few seconds.
func (g *mailGroup) regular(member string, after time.Duration) {
	r, now := g.w.record, g.began.Add(after)
	said := r.said[idOf(member)]
	said.at, said.copies, said.stood["S"] = now, g.of(member, after), now
	r.said[idOf(member)] = said
	r.before = g.of("a", after)
	r.look(g.of("a", after), said.copies, now)
}

// answers has everybody asked at after answer, and whoever is asked for that answer, until nobody is.
func (g *mailGroup) answers(asks map[peerID]question, after time.Duration) {
	for len(asks) > 0 {
		next := map[peerID]question{}
		for member, q := range asks {
			g.asked[member]++
			if q.own = g.of("a", after); member == g.silent {
				continue
			}
			g.w.record.closerAsked[member] = q
			maps.Copy(next, g.w.answeredCloser(member, g.of("a", after), g.of(string(g.w.record.names[member]), after), g.began.Add(after)))
		}
		asks = next
	}
}

// until runs both kinds of looks from from to to, the closer ones as [Watch.run] and [Watch.keepsLooking] ask for them, and stops
// where done is.
func (g *mailGroup) until(from, to time.Duration, done func(after time.Duration) bool) (after time.Duration, is bool) {
	r := g.w.record
	for after = from; after <= to; after += closeEvery {
		now := g.began.Add(after)
		if after%relookEvery == 0 {
			for _, member := range []string{"b", "c"} {
				if idOf(member) != g.silent {
					g.regular(member, after)
				}
			}
		}
		if after%relookEvery == 0 {
			g.answers(r.nextAsked((*record).proving, now), after)
		} else if _, is := r.nextPair(now); is || r.looking(now) {
			g.answers(r.nextAsked((*record).looksAt, now), after)
		}
		if done(after) {
			return after, true
		}
	}
	return after, false
}

// why is what keeps a's copy from being refilled.
func (g *mailGroup) why(after time.Duration) string {
	_, why := g.w.record.spare("S", g.of("a", after), before(990), g.began.Add(after))
	return why
}

// always is a group whose copies hold so many letters each, all the time.
func always(a, b, c uint64) func(string, time.Duration) streamCopy {
	return func(member string, _ time.Duration) streamCopy {
		return mail(member, map[string]uint64{"a": a, "b": b, "c": c}[member])
	}
}

// A MAILBOX'S COPY THAT LOST SIX LETTERS IN A CRASH MAY GO IN ITS FIRST MINUTE, by two closer looks in a row and the proof that the
// other two are whole beside each other, and a whole one never does. Nor does one that single looks alone find short.
//
// Mutation: go by one look; prove the third only once this copy is found short twice; hold it against the leader's last regular
// answer; or wait for a minute of single looks.
func TestAMailboxCopyMayGoAsSoonAsTwoLooksSaySo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		holds       func(string, time.Duration) streamCopy
		from, until time.Duration
	}{
		"six letters short": {holds: always(984, 990, 990), from: 2*closeFor + closeFor, until: lookEvery},
		"whole":             {holds: always(990, 990, 990)},
		"short for its first five seconds": {holds: func(member string, after time.Duration) streamCopy {
			if member == "a" && after < 5*time.Second {
				return mail("a", 900)
			}
			return mail(member, 990)
		}},
		"short at every regular look, and whole at most others": {holds: func(member string, after time.Duration) streamCopy {
			if member == "a" && (after%relookEvery == 0 || after%(4*closeEvery) == 0) {
				return mail("a", 984)
			}
			return mail(member, 990)
		}},
	} {
		g := mailGroupOf(tc.holds)
		at, goes := g.until(0, 5*time.Minute, func(after time.Duration) bool { return g.why(after) == "" })
		if goes != (tc.until > 0) || goes && (at < tc.from || at > tc.until) {
			t.Errorf("%s: it may go: %t, after %v; want %t, from %v to %v", name, goes, at, tc.until > 0, tc.from, tc.until)
		}
		if goes != g.w.record.shortHere("S") {
			t.Errorf("%s: it may go: %t, and it is short: %t", name, goes, !goes)
		}
	}
}

// NOTHING GOES WHERE THE OTHER TWO AREN'T BOTH WHOLE, and a person is told what helps: which of two short copies is to be filled
// first, that the third holds what the leader lacks, or, after ten minutes, that nobody can tell and why. A RESTART IS NAMED ONLY OF
// A COPY THAT THE LOOKS FOUND SHORT.
//
// Mutation: call the third short by fewer askings than this copy; hold it beside the leader alone, or the leader beside the third; count one that can't be told as short, or as
// whole; or say nothing of it.
func TestAMailboxCopyStaysWhereTheOthersAreNotBothWhole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		holds      func(string, time.Duration) streamCopy
		why        string
		uncompared []string
	}{
		"the third is short too, and less so":   {always(974, 990, 984), `members "a" and "c" have short copies: restart member a`, nil},
		"the third is shorter":                  {always(984, 990, 974), `members "a" and "c" have short copies: restart member c`, nil},
		"the third holds what the leader lacks": {always(974, 984, 990), "member c holds messages the leader doesn't", nil},
		"nobody can tell of the third": {func(member string, after time.Duration) streamCopy {
			if member == "c" { // It got ten letters more each time, and may lack some or not.
				return with(mail("c", 985), func(c *streamCopy) { c.last = 1010 })
			}
			return always(974, 990, 0)(member, after)
		}, "c's copy is compared with the leader's first, which no look could tell since ", []string{"c beside b", "b beside c"}},
		"the third is whole, and seems short at the few askings that can tell": {func(member string, after time.Duration) streamCopy {
			if member == "c" && after%(4*closeEvery) != 0 {
				return with(mail("c", 985), func(c *streamCopy) { c.last = 1010 })
			}
			return always(974, 990, 984)(member, after)
		}, "c's copy is compared with the leader's first, which no look could tell since ", []string{"c beside b"}},
	} {
		g := mailGroupOf(tc.holds)
		if at, goes := g.until(0, unclearFor+2*lookEvery, func(after time.Duration) bool { return g.why(after) == "" }); goes {
			t.Errorf("%s: it goes after %v", name, at)
			continue
		}
		after := unclearFor + 2*lookEvery
		if why := g.why(after); !strings.Contains(why, tc.why) || strings.Contains(why, "restart") != strings.Contains(tc.why, "restart") {
			t.Errorf("%s: it stays for %q, want %q", name, why, tc.why)
		}
		var got []string
		for _, u := range g.w.record.uncomparedSince(g.began.Add(after)) {
			if got = append(got, u.Member+" beside "+u.Beside); u.Why == "" || u.Stream != "S" {
				t.Errorf("%s: %+v", name, u)
			}
		}
		slices.Sort(tc.uncompared)
		if !slices.Equal(got, tc.uncompared) {
			t.Errorf("%s: uncompared are %q, want %q", name, got, tc.uncompared)
		}
	}
}

// WHERE NO LOOK CAN TELL there is one a minute, and a member that is asked for one gets four askings a second. While two others are
// proven whole beside each other it gets eight, and both none any more once they are.
//
// Mutation: take no rest after a look that can't tell, or ten seconds where one before it found the copy short; ask one that hasn't answered yet; or go on with two that are proven.
func TestTheAskingsAreBounded(t *testing.T) {
	t.Parallel()
	perLook := int(closeFor/closeEvery) + 1
	for name, tc := range map[string]struct {
		silent, shortAtFirst bool
		most                 int
	}{
		"nobody can tell of it":     {most: 7 * perLook},
		"and one doesn't answer":    {silent: true, most: 7 * perLook},
		"after one look that could": {shortAtFirst: true, most: 12 * perLook},
	} {
		g := mailGroupOf(func(member string, after time.Duration) streamCopy {
			if member == "a" && tc.shortAtFirst && after <= settledFor+closeFor+relookEvery {
				return mail("a", 980)
			}
			if member == "a" {
				return with(mail("a", 985), func(c *streamCopy) { c.last = 1010 })
			}
			return mail(member, 990)
		})
		if tc.silent {
			g.silent = idOf("c")
		}
		g.until(settledFor, settledFor+6*time.Minute, func(time.Duration) bool { return false })
		for member, n := range g.asked {
			if n > tc.most {
				t.Errorf("%s: member %s was asked %d times in six minutes, want %d at most", name, g.w.record.names[member], n, tc.most)
			}
		}
		if g.asked[idOf("b")] < perLook {
			t.Errorf("%s: b was asked %d times", name, g.asked[idOf("b")])
		}
	}
	g := mailGroupOf(always(984, 990, 990))
	last := map[peerID]int{}
	g.until(0, 5*time.Minute, func(after time.Duration) bool {
		for member, n := range g.asked {
			if n-last[member] > 2 {
				t.Errorf("member %s was asked %d times at once %v after the crash, want 2 at most", g.w.record.names[member], n-last[member], after)
			}
		}
		last = maps.Clone(g.asked)
		return false
	})
	from := maps.Clone(g.asked)
	g.until(5*time.Minute+closeEvery, 15*time.Minute, func(time.Duration) bool { return false })
	for member, n := range g.asked {
		if n -= from[member]; n > 11*perLook {
			t.Errorf("of a copy that is short and stays member %s was asked %d times in ten minutes, want %d at most", g.w.record.names[member], n, 11*perLook)
		}
	}
}

// A LOOK AT THIS MEMBER'S OWN COPY CALLS IT SHORT only where half of its askings could tell and at most one in six of those showed it
// whole. ONE THAT CAN'T TELL NEITHER COUNTS NOR ENDS THE ROW, and one that finds it whole does.
//
// Mutation: go by the line for others' copies; count fewer askings; or let a look that can't tell end the row, or count.
func TestTwoLooksInARowFindAMailboxCopyShort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		whole, short int
		lacks        bool
	}{
		"half of them told":       {0, tellsRow, true},
		"one fewer":               {0, tellsRow - 1, false},
		"one whole in six":        {4, 20, true},
		"one in five":             {4, 16, false},
		"the others' line, which": {9, 30, false},
	} {
		if got := (closeLook{whole: tc.whole, short: tc.short}).lacks(); got != tc.lacks {
			t.Errorf("%s: short: %t, want %t", name, got, tc.lacks)
		}
	}
	const short, untold, whole, others = "short", "untold", "whole", "by the others' line"
	for name, tc := range map[string]struct {
		looks []string
		want  int
	}{
		"twice":                          {[]string{short, short}, 2},
		"once":                           {[]string{short}, 1},
		"one that can't tell between":    {[]string{short, untold, short}, 2},
		"a whole one between":            {[]string{short, whole, short}, 1},
		"short by the others' line only": {[]string{others, others, others}, 0},
		"that between two":               {[]string{short, others, short}, 2},
	} {
		r, now, of := recordOf("a"), time.Now(), versus{pair{"S", idOf("a")}, idOf("b")}
		r.own = copies(mail("a", 980), false)
		for _, look := range tc.looks {
			for i := range int(closeFor/closeEvery) + 1 {
				v := verdict{compared: true}
				if look == short || look == others && i%5 != 0 {
					v.missing, v.settles = 6, true
				} else if look == untold {
					v.hides = true
				}
				r.looksCloser(of, v, now.Add(time.Duration(i)*closeEvery))
			}
			now = now.Add(2 * lookEvery)
		}
		if got := r.rows[of]; got.times != tc.want || r.shortHere("S") != (tc.want > 1) {
			t.Errorf("%s: %+v, and short: %t; want %d in a row", name, got, r.shortHere("S"), tc.want)
		}
	}
}

// ONCE THE OLD BLOCKS ARE SET ASIDE THE COPIES ARE LOOKED AT AGAIN, for what let the copy go was found before: one that isn't
// short any more stays, one that nobody can tell of now goes by what was found, and where another's copy can't be told, or the
// node stops, nothing goes.
//
// Mutation: go by the looks from before; wait for this copy to be told; take the third for whole, or keep what was proven of it;
// or go on as the node stops.
func TestTheLastLooksAtAMailboxBeginAfterItsBlocksAreSetAside(t *testing.T) {
	t.Parallel()
	conn, _ := systemOf(t)
	untold := func(member string) streamCopy { return with(mail(member, 985), func(c *streamCopy) { c.last = 1010 }) }
	for name, tc := range map[string]struct {
		then  map[string]streamCopy
		stops bool
		why   string
		goes  bool
	}{
		"as before":              {goes: true},
		"this copy is whole":     {then: map[string]streamCopy{"a": mail("a", 990)}},
		"nobody can tell of it":  {then: map[string]streamCopy{"a": untold("a")}, goes: true},
		"nor of the third":       {then: map[string]streamCopy{"c": untold("c")}, why: "the copies are compared more closely once more first"},
		"the third is short now": {then: map[string]streamCopy{"c": mail("c", 980)}},
		"the node stops":         {stops: true, why: "this node is stopping"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var asideAt time.Duration
				g := mailGroupOf(func(member string, after time.Duration) streamCopy {
					if c, is := tc.then[member]; is && asideAt > 0 && after > asideAt {
						return c
					}
					return always(980, 990, 990)(member, after)
				})
				at, may := g.until(0, 5*time.Minute, func(after time.Duration) bool { return g.why(after) == "" })
				if !may {
					t.Fatalf("it never goes: %s", g.why(at))
				}
				asideAt = at
				time.Sleep(at)
				counts := g.of("a", at)["S"]
				g.w.ns, g.w.system, g.w.answers, g.w.record.own = ownCopy{&counts}, conn, "answers", g.of("a", at)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				keeps, end := context.WithCancel(t.Context())
				defer end()
				go g.w.keepsLooking(keeps)
				said := make(chan string, 1)
				go func() { said <- (&mender{w: g.w}).looksLast(ctx, "S") }()
				var why string
				for answered := false; !answered; {
					synctest.Wait()
					select {
					case why = <-said:
						answered = true
						continue
					default:
					}
					if tc.stops {
						stop()
					}
					g.w.mu.Lock()
					after := time.Since(g.began)
					for _, member := range []string{"b", "c"} {
						g.regular(member, after)
					}
					asks := maps.Clone(g.w.record.closerAsked)
					g.answers(asks, after)
					g.w.mu.Unlock()
					time.Sleep(closeEvery)
				}
				after := time.Since(g.began)
				if why != tc.why {
					t.Errorf("the last looks say %q after %v, want %q", why, after-at, tc.why)
				}
				if tc.then["c"].member != "" && !strings.Contains(g.why(after), "compared") && !strings.Contains(g.why(after), "short copies") {
					t.Errorf("then what was proven of the third before still stands: it stays for %q", g.why(after))
				}
				if why == "" && (g.why(after) == "") != tc.goes {
					t.Errorf("then it stays for %q, want it to go: %t", g.why(after), tc.goes)
				}
				if took := after - at; !tc.stops && tc.goes && took < closeFor || took > lastLookWithin+time.Second {
					t.Errorf("they took %v", took)
				}
				if len(g.w.record.lasts) > 0 {
					t.Errorf("looks are still asked for: %+v", g.w.record.lasts)
				}
			})
		})
	}
}

// WHY NOBODY CAN TELL IS SAID TEN MINUTES AFTER A CRASH, and not sooner, nor of a copy that is proven whole or known to be short.
//
// Mutation: say it at once, for either of those, or without a crash.
func TestACopyThatNobodyComparedIsSaidAfterTenMinutes(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("a")}, idOf("b")}
	for name, tc := range map[string]struct {
		after time.Duration
		has   func(r *record, now time.Time)
		want  string
	}{
		"ten minutes":           {after: unclearFor, want: "no look could tell yet"},
		"a second less":         {after: unclearFor - time.Second},
		"proven whole":          {after: unclearFor, has: func(r *record, now time.Time) { r.proofs[of] = proof{since: now.Add(-staysFor), last: now} }},
		"after a clean stop":    {after: unclearFor, has: func(r *record, _ time.Time) { r.runs[r.self] = run{began: r.runs[r.self].began} }},
		"the other is away":     {after: unclearFor, has: func(r *record, _ time.Time) { delete(r.said, of.against) }, want: "is stopped or can't be reached"},
		"its streams are off":   {after: unclearFor, has: func(r *record, now time.Time) { r.hearsOff(of.against, "", nil, now) }, want: "switched its streams off"},
		"it stopped writing it": {after: unclearFor, has: func(r *record, now time.Time) { r.hears(of.against, "", copies(stopped(mail("b", 990)), true), now) }, want: "no longer writes its copy"},
		"a mailbox":             {after: unclearFor, has: func(r *record, now time.Time) { r.own = copies(mail("a", 990), false) }, want: "mail is read there too fast"},
		"known to be short": {after: unclearFor, has: func(r *record, now time.Time) {
			r.differs[pair{"S", of.against}] = difference{since: now.Add(-lookEvery), last: now, missing: 6}
		}},
	} {
		r, began := recordOf("a"), time.Now()
		now := began.Add(tc.after)
		r.groups["S"], r.own = ids("a", "b"), copies(held("a", 990, 1, 1000), false)
		r.runs[r.self] = run{crashed: true, began: began}
		r.hears(of.against, "", copies(held("b", 990, 1, 1000), true), now)
		if tc.has != nil {
			tc.has(r, now)
		}
		got := r.uncomparedSince(now)
		if (len(got) == 1) != (tc.want != "") || len(got) > 0 && (!strings.Contains(got[0].Why, tc.want) || got[0].Member != "a" || got[0].Beside != "b" || !got[0].Since.Equal(began)) {
			t.Errorf("%s: %+v, want one that says %q", name, got, tc.want)
		}
	}
}

// ONLY A COPY WHOSE GROUP FITS GOES ALONG TO WHO IS ASKED NEXT, with its settings and its word on whether it is still written: any other
// would be held against as one that is.
//
// Mutation: take along what the answer has of another group.
func TestWhatIsHeldAgainstTheNextAnswerFitsItsGroup(t *testing.T) {
	t.Parallel()
	for _, group := range []string{"S-1", "S-2", ""} {
		g := mailGroupOf(always(980, 990, 990))
		b := g.w.record.said[idOf("b")]
		b.copies = copies(stopped(b.copies["S"]), true)
		g.w.record.said[idOf("b")] = b
		g.w.record.closerAsked[idOf("b")] = question{at: g.began, own: g.of("a", 0), then: []peerID{idOf("c")}}
		theirs := copies(untold(with(mail("b", 990), func(c *streamCopy) { c.group = group })), true)
		held, goes := g.w.answeredCloser(idOf("b"), g.of("a", 0), theirs, g.began)[idOf("c")].beside["S"]
		if goes != (group == "S-1") || goes && held.writes != writingStopped {
			t.Errorf("a copy of group %q goes along: %t, as %+v", group, goes, held)
		}
	}
}

// WHAT IS SET ASIDE IS SAID WITH THE DAY IT GOES, also while its directory can't be read, and no more once it is gone.
//
// Mutation: forget it at a look that couldn't read; or keep what a look that could didn't find.
func TestWhatIsSetAsideIsSaidUntilItIsGone(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	w := &Watch{record: r}
	kept := map[string][]*aside{"S": {{Stream: "S", dir: "/x/2", At: noon}, {Stream: "S", dir: "/x/1", At: noon, used: true}}, "R": {{Stream: "R", dir: "/x/0", At: noon}}}
	dirs := func() string {
		var out []string
		for _, s := range w.SetAside() {
			if out = append(out, s.Stream+" "+s.Dir); s.Goes.Before(noon.Add(keepFor)) { //fixedwait:stated the case gives both instants
				t.Errorf("%s goes at %v", s.Dir, s.Goes)
			}
		}
		return strings.Join(out, ", ")
	}
	for _, look := range []struct {
		kept   map[string][]*aside
		unread bool
		want   string
	}{{kept, false, "R /x/0, S /x/2"}, {nil, true, "R /x/0, S /x/2"}, {map[string][]*aside{"S": kept["S"]}, false, "S /x/2"}, {nil, false, ""}} {
		if r.keeps(look.kept, look.unread, noon); dirs() != look.want {
			t.Errorf("%q is said to be kept, want %q", dirs(), look.want)
		}
	}
	if got := cmp.Or(len((*Watch)(nil).SetAside()), len((*Watch)(nil).Uncompared())); got != 0 {
		t.Errorf("a node without a cluster has %d", got)
	}
}
