package shortcopy

import (
	"cmp"
	"strings"
	"testing"
	"time"
)

// WHY NOBODY CAN TELL IS SAID AFTER TEN MINUTES, and not sooner, nor of a copy that is proven whole, known to be short or no longer written.
//
// Mutation: say it at once, for any of those, without a crash, or of a proven one until the next look.
func TestACopyThatNobodyComparedIsSaidAfterTenMinutes(t *testing.T) {
	t.Parallel()
	of := versus{pair{"S", idOf("a")}, idOf("b")}
	for name, tc := range map[string]struct {
		after time.Duration
		has   func(r *record, now time.Time)
		want  string
		// late is what it has only after the last look, and clean a stop without a crash.
		late, clean bool
	}{
		"ten minutes":                  {after: unclearFor, want: "no look could tell yet"},
		"a second less":                {after: unclearFor - time.Second},
		"proven whole since that look": {after: unclearFor, late: true, has: func(r *record, now time.Time) { r.notes(of, proof{since: now.Add(-staysFor), last: now}) }},
		"proven whole":                 {after: unclearFor, has: func(r *record, now time.Time) { r.notes(of, proof{since: now.Add(-staysFor), last: now}) }},
		"after a clean stop":           {after: unclearFor, clean: true},
		"the other is away":            {after: unclearFor, has: func(r *record, _ time.Time) { delete(r.said, of.against) }, want: "is stopped or can't be reached"},
		"its streams are off":          {after: unclearFor, has: func(r *record, now time.Time) { r.hearsOff(of.against, "", nil, now) }, want: "switched its streams off"},
		"it stopped writing it":        {after: unclearFor, has: func(r *record, now time.Time) { r.hears(of.against, "", copies(stopped(mail("b", 990)), true), now) }, want: "no longer writes its copy"},
		"a mailbox's other copy is short": {after: unclearFor, has: func(r *record, _ time.Time) {
			r.own = copies(mail("a", 990), false)
			r.weighed(pair{"S", of.against}, copyLacking, lack{Missing: 1})
		}, want: "'s copy was found short itself"},
		"a mailbox after a power cut, and a third is away": {after: unclearFor, has: func(r *record, _ time.Time) {
			r.own, r.runs[of.against] = copies(mail("a", 990), false), run{crashed: true}
			r.groups["S"] = ids("a", "b", "c")
		}, want: "member c is stopped or can't be reached, and may hold"},
		"a mailbox after a power cut, and a third is short": {after: unclearFor, has: func(r *record, _ time.Time) {
			r.own, r.runs[of.against] = copies(mail("a", 990), false), run{crashed: true}
			r.groups["S"] = ids("a", "b", "c")
			r.said[idOf("c")] = r.said[of.against]
			r.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 1})
		}, want: "member c's copy was found short, and none is proven before that one is refilled"},
		"a mailbox":                     {after: unclearFor, has: func(r *record, now time.Time) { r.own = copies(mail("a", 990), false) }, want: "not proven whole yet, which clears by itself once the mail lets up"},
		"this one is no longer written": {after: unclearFor, has: func(r *record, _ time.Time) { r.own = copies(stopped(held("a", 990, 1, 1000)), false) }},
		"known to be short": {after: unclearFor, has: func(r *record, now time.Time) {
			r.differs[pair{"S", of.against}] = difference{since: now.Add(-lookEvery), last: now, missing: 6}
		}},
		"known to be short from the last run, and the other is away": {after: unclearFor, has: func(r *record, now time.Time) {
			r.differs[pair{"S", of.against}] = difference{known: now.Add(-time.Hour), since: now, last: now, missing: 6}
			delete(r.said, of.against)
		}},
	} {
		r, began := recordOf("a"), time.Now()
		now := began.Add(tc.after)
		r.groups["S"], r.own = ids("a", "b"), copies(held("a", 990, 1, 1000), false)
		if r.runs[r.self] = (run{crashed: !tc.clean, began: began}); tc.clean {
			r.stopped = afterAStop("a").stopped
		}
		r.hears(of.against, "", copies(held("b", 990, 1, 1000), true), now)
		looks := func(at time.Time) {
			r.own["S"] = with(r.own["S"], func(c *streamCopy) { c.members = r.groups["S"] })
			r.untolds(at)
		}
		looks(began)
		if tc.has != nil && !tc.late {
			tc.has(r, now)
		}
		if looks(now); tc.late {
			tc.has(r, now)
		}
		got := r.uncomparedSince(now)
		if (len(got) == 1) != (tc.want != "") || len(got) > 0 && (!strings.Contains(got[0].Why, tc.want) || got[0].Beside != "b" || !got[0].Since.Equal(began)) {
			t.Errorf("%s: %+v, want one that says %q", name, got, tc.want)
		}
	}
}

// EACH COPY COUNTS ITS OWN TEN MINUTES, from the first look that couldn't tell of it and never from the crash, which was an hour ago here: a
// stream made since, one made anew, a copy just refilled or proven until now and one beside a new member are said ten minutes after that.
// AND ONE NOBODY CAN TELL OF GETS THERE: no other leader or name of its group, passing difference, look that names no group or time in
// which it wasn't written has it start over.
//
// Mutation: count from the crash; keep the old stream's count for the new one; or start over for any of those.
func TestEachCopyCountsItsOwnTenMinutes(t *testing.T) {
	t.Parallel()
	const change = 5 * time.Minute
	made, of := noon.Add(-2*time.Hour), versus{pair{"S", idOf("a")}, idOf("b")}
	is := func(group string, created time.Time, members ...string) func(*record) map[string]streamCopy {
		return func(*record) map[string]streamCopy {
			return copies(with(held("a", 990, 1, 1000), func(c *streamCopy) { c.group, c.created, c.members = group, created, ids(members...) }), false)
		}
	}
	same := is("S-1", made, "a", "b")
	but := func(change func(*streamCopy)) func(*record) map[string]streamCopy {
		return func(r *record) map[string]streamCopy { return map[string]streamCopy{"S": with(same(r)["S"], change)} }
	}
	for name, tc := range map[string]struct {
		first, then func(*record) map[string]streamCopy
		beside      string
		from        time.Duration
	}{
		"nothing changes": {same, same, "b", 0},
		"another leader":  {but(func(c *streamCopy) { c.leads, c.leader = true, c.member }), but(func(c *streamCopy) { c.leader = of.against }), "b", 0},
		"no leader":       {same, but(func(c *streamCopy) { c.leader = "" }), "b", 0},
		"no group named":  {same, but(func(c *streamCopy) { c.members, c.copies = ids("a"), 3 }), "b", 0},
		"one copy now":    {same, but(func(c *streamCopy) { c.members, c.copies = ids("a"), 1 }), "", 0},
		"written again":   {but(func(c *streamCopy) { c.writes = writingStopped }), same, "b", 0},
		"differs in passing": {func(r *record) map[string]streamCopy {
			r.differs[pair{"S", of.against}] = difference{since: noon, last: noon, missing: 6}
			return same(r)
		}, func(r *record) map[string]streamCopy { clear(r.differs); return same(r) }, "b", 0},
		"made since":       {func(*record) map[string]streamCopy { return nil }, same, "b", change},
		"made anew":        {same, is("S-2", noon, "a", "b"), "b", change},
		"beside a new one": {same, is("S-1", made, "a", "c"), "c", change},
		"a new name":       {same, is("S-2", made, "a", "b"), "b", 0},
		"refilled": {func(r *record) map[string]streamCopy {
			r.untold[of] = noon.Add(-time.Minute) // Nobody could tell of the short copy either.
			r.filling["S"] = Short{Stream: "S", member: of.against}
			return same(r)
		}, func(r *record) map[string]streamCopy { clear(r.filling); return same(r) }, "b", change},
		"proven until then": {func(r *record) map[string]streamCopy {
			r.full["S"] = map[peerID]fullness{of.against: copyWhole}
			r.notes(of, proof{since: noon, last: noon.Add(staysFor)})
			return same(r)
		}, func(r *record) map[string]streamCopy { clear(r.proofs); return same(r) }, "b", change},
	} {
		r := recordOf("a")
		r.runs[r.self] = run{crashed: true, began: noon.Add(-time.Hour)}
		since := noon.Add(tc.from)
		for at := noon; !at.After(since.Add(unclearFor)); at = at.Add(relookEvery) { //fixedwait:stated the case gives both instants
			own := tc.then
			if at.Before(noon.Add(change)) { //fixedwait:stated the case gives both instants
				own = tc.first
			}
			r.look(own(r), nil, at)
			got, want := r.uncomparedSince(at), tc.beside != "" && at.Equal(since.Add(unclearFor))
			if (len(got) == 1) != want || want && (got[0].Beside != tc.beside || !got[0].Since.Equal(since)) {
				t.Fatalf("%s, after %s: %+v, want one beside %s since %s: %t", name, at.Sub(noon), got, tc.beside, since, want) //fixedwait:stated the case gives both instants
			}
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
