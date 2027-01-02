package shortcopy

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// word is what a member's server says of its copy, at so long after this member's own stood still.
type word struct {
	at      time.Duration
	member  string
	server  string
	crashed bool
	c       streamCopy
}

// WHOLE IS A WORD ON ONE COPY, AND ANY START CAN PUT ANOTHER IN ITS PLACE: what was written without it a member takes on from
// whoever leads by then, with the gaps of a short leader's. Once this member's own copy stands still no look compares another
// with it, so one whose member was away since is the last whole one's equal by what it shows after that alone: as many
// messages as it held before. But where nobody's copy is short or unknown there is none to be cut down to, whoever
// restarts, and in whatever order. A member that is down is named for its start only where that can tell, and cuts nothing.
//
// Mutation: go on counting a copy as whole after a clean start; believe the first word after one, before it caught up; take
// one that holds fewer for whole; forget that a third one crashed while it came back; have a start cost a copy its
// word where nobody's is short; or name a member that is down though its copy ended before this one stood still.
func TestACopyIsWholeAfterAStartByWhatItShowsSince(t *testing.T) {
	t.Parallel()
	const minute = time.Minute
	log := func(member string, msgs, first, last uint64) streamCopy { return held(member, msgs, first, last) }
	box := func(member string, msgs, first, last uint64) streamCopy {
		return with(held(member, msgs, first, last), func(c *streamCopy) { c.dropsOnAcks = true })
	}
	// By the time that this one stood still node b lacked ten, or was never compared, or held all.
	lacks := word{-minute, "b", "B1", false, log("b", 990, 11, 1000)}
	unseen := word{0, "b", "B1", false, log("b", 990, 11, 1000)}
	whole := word{-minute, "b", "B1", false, log("b", 1000, 1, 1000)}
	left := word{-minute, "c", "C1", false, log("c", 900, 1, 900)} // It went down before the last hundred were written.
	stayed := word{-minute, "c", "C1", false, log("c", 1000, 1, 1000)}
	bLater := func(w word, at time.Duration) word { w.at = at; return w }
	back := func(at time.Duration, c streamCopy) word { return word{at, "c", "C2", false, c} }
	crashed := func(w word) word { w.crashed = true; return w }
	want := func(lacking, untold, down, fresh []string) []Last {
		return []Last{{Stream: "S", Lacking: lacking, Untold: untold, Down: down, New: fresh}}
	}
	b, c, both := []string{"b"}, []string{"c"}, []string{"b", "c"}
	for name, tc := range map[string]struct {
		words []word
		box   bool
		want  []Last
	}{
		"it comes back as the short leader has it": {words: []word{lacks, left, bLater(lacks, 5*minute), back(5*minute, log("c", 990, 11, 1000))},
			want: want(both, nil, nil, nil)},
		"it comes back, and hasn't caught up yet": {words: []word{lacks, left, bLater(lacks, 5*minute), back(5*minute, log("c", 900, 1, 900))},
			want: want(b, c, nil, c)},
		"it comes back as it went, for it is behind, and is cut down then": {words: []word{lacks, left, bLater(lacks, 5*minute), back(5*minute, log("c", 900, 1, 900)),
			back(5*minute+5*time.Second, log("c", 990, 11, 1000))}, want: want(both, nil, nil, nil)},
		"it comes back as it went": {words: []word{lacks, stayed, bLater(lacks, 5*minute), back(5*minute, log("c", 1000, 1, 1000))}},
		"it comes back as it went, and more was written": {words: []word{lacks, stayed, bLater(word{0, "b", "B1", false, log("b", 995, 11, 1005)}, 5*minute),
			back(5*minute, log("c", 1005, 1, 1005))}},
		"it comes back with fewer than it held, and more than the short one": {words: []word{lacks, stayed, bLater(lacks, 5*minute), back(5*minute, log("c", 995, 6, 1000))},
			want: want(b, c, nil, nil)},
		"it wasn't heard for minutes, and lacks what the short one lacks": {words: []word{lacks, left, bLater(lacks, 5*minute), {5 * minute, "c", "C1", false, log("c", 990, 11, 1000)}},
			want: want(both, nil, nil, nil)},
		"it comes back beside one that was never compared": {words: []word{unseen, left, bLater(unseen, 5*minute), back(5*minute, log("c", 990, 11, 1000))},
			want: want(nil, both, nil, nil)},
		"it comes back as it went beside one that was never compared": {words: []word{unseen, stayed, bLater(unseen, 5*minute), back(5*minute, log("c", 1000, 1, 1000))}},
		"a mailbox's comes back with fewer letters":                   {box: true, words: []word{lacks, stayed, bLater(lacks, 5*minute), back(5*minute, log("c", 990, 11, 1000))}, want: want(nil, both, nil, nil)},
		"a mailbox's comes back as it went":                           {box: true, words: []word{lacks, stayed, bLater(lacks, 5*minute), back(5*minute, log("c", 1000, 1, 1000))}},
		"it comes back from a crash as it went, by one look":          {words: []word{lacks, stayed, bLater(lacks, 5*minute), crashed(back(5*minute, log("c", 1000, 1, 1000)))}, want: want(b, c, nil, c)},
		"it comes back from a crash and stays as it went": {words: []word{lacks, stayed, bLater(lacks, 5*minute), crashed(back(5*minute, log("c", 1000, 1, 1000))),
			crashed(back(5*minute+staysFor, log("c", 1000, 1, 1000)))}},

		// To hold as much again says nothing of a copy that no look had found whole.
		"one that was never compared comes back as it went": {words: []word{lacks, bLater(stayed, 0), bLater(lacks, 5*minute), back(5*minute, log("c", 1000, 1, 1000))},
			want: want(b, c, nil, nil)},
		"a mailbox's that was never compared does": {box: true, words: []word{lacks, bLater(stayed, 0), bLater(lacks, 5*minute), back(5*minute, log("c", 1000, 1, 1000)),
			back(5*minute+staysFor, log("c", 1000, 1, 1000))}, want: want(nil, both, nil, nil)},
		"one that was never compared is down again, and so is one that was whole": {words: []word{whole, bLater(left, 0), crashed(word{2 * minute, "b", "B2", false, log("b", 1000, 1, 1000)}),
			back(2*minute, log("c", 900, 1, 900)), crashed(word{2*minute + staysFor, "b", "B2", false, log("b", 1000, 1, 1000)}),
			crashed(word{2*minute + 2*staysFor, "b", "B2", false, log("b", 1000, 1, 1000)}), {12 * minute, "", "", false, streamCopy{}}},
			want: want(nil, both, b, nil)},

		// Where nobody's is short, letters are read and nobody asks where they went.
		"nobody's is short, and each restarts": {box: true, words: []word{whole, stayed, back(minute, log("c", 800, 201, 1000)),
			{2 * minute, "b", "B2", false, log("b", 700, 301, 1000)}, back(3*minute, log("c", 600, 401, 1000))}},
		"nobody's is short, and both restart at once": {box: true, words: []word{whole, stayed, {minute, "b", "B2", false, log("b", 700, 301, 1000)}, back(minute, log("c", 800, 201, 1000)),
			back(3*minute, log("c", 600, 401, 1000))}},
		"another crashed while it was away, and may lead": {words: []word{whole, left, bLater(whole, 0), back(2*minute, log("c", 900, 1, 900)),
			crashed(word{3 * minute, "b", "B2", false, log("b", 990, 11, 1000)}), back(3*minute, log("c", 990, 11, 1000))}, want: want(nil, both, nil, nil)},

		"it is down, and was there as this one stood still": {words: []word{lacks, stayed, bLater(lacks, time.Second), bLater(stayed, 5*time.Second), bLater(lacks, 5*minute)}, want: want(b, c, c, nil)},
		"it is down since before this one stood still":      {words: []word{lacks, left, bLater(lacks, 5*minute)}, want: want(b, c, nil, nil)},
		"both are down, and nobody's is short":              {words: []word{whole, left, {5 * minute, "", "", false, streamCopy{}}}, want: want(nil, both, both, nil)},
		"it is down, and had come back with fewer":          {words: []word{lacks, stayed, back(minute, log("c", 995, 6, 1000)), bLater(lacks, 5*minute)}, want: want(b, c, nil, nil)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, mine, now := recordOf("a"), log("a", 1000, 1, 1000), noon
			for _, w := range tc.words {
				if mine = log("a", w.c.last, 1, w.c.last); w.at >= 0 {
					mine = stopped(log("a", 1000, 1, 1000))
				}
				if tc.box {
					mine.dropsOnAcks, w.c = true, box(w.member, w.c.msgs, w.c.first, w.c.last)
				}
				if now = noon.Add(w.at); w.member == "" {
					r.standsStill(copies(mine, false), false, now)
					continue
				}
				r.runs[idOf(w.member)], r.before = run{crashed: w.crashed}, copies(mine, false)
				r.hears(idOf(w.member), w.server, copies(w.c, false), now)
				r.look(copies(mine, false), copies(w.c, false), now)
			}
			got := r.lastOnes(copies(mine, false), false, now)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%+v, want %+v", got, tc.want)
			}
			for _, member := range ids("b", "c") {
				if noted := r.rosterOf("S", ids("b", "c"))[member]; noted.Copy == copyWhole && !r.countsWhole(pair{"S", member}) {
					t.Errorf("the next start is told that %s's copy is whole", noted.Name)
				}
			}
		})
	}
}

// A COPY THAT NO LOOK JUDGED MAY HAVE BEEN CUT DOWN BY ITS MEMBER'S START AS ANY OTHER, and while mail comes looks judge none for minutes. So
// it doesn't vouch for the short one that it was cut down to, which is like it at every look: this member's own, that stands still, goes on as
// the last that may be whole. But where nobody was in doubt a restart costs no such copy anything, and has nobody asked any closer.
//
// Mutations: put only copies in doubt that were found whole, of the member that started, or of those that did since a crashed one was last
// heard; or put them in doubt after any start.
func TestACopyNobodyJudgedVouchesForNoneItMayHaveBeenCutTo(t *testing.T) {
	t.Parallel()
	box := func(member string, msgs, first, last uint64) streamCopy {
		return with(held(member, msgs, first, last), func(c *streamCopy) { c.dropsOnAcks = true })
	}
	type step struct {
		after     time.Duration
		mine      streamCopy
		server    string
		crashed   bool
		theirs    streamCopy
		cut, asks bool // Whether the copy is in doubt then, and whether anything is asked closer.
	}
	const second = time.Second
	mine, still := box("a", 20, 1, 20), stopped(box("a", 40, 1, 40))
	first := []step{ // While mail comes, as this member has just started.
		{second, box("a", 15, 1, 15), "B1", false, box("b", 12, 1, 12), false, false},
		{second, box("a", 15, 1, 15), "C1", false, box("c", 13, 1, 13), false, false},
	}
	short, like := box("b", 26, 17, 42), box("c", 26, 17, 42)
	for name, tc := range map[string]struct {
		steps []step
		last  bool
	}{
		"the short one comes back first": {last: true, steps: []step{
			{5 * second, mine, "B2", true, box("b", 4, 17, 20), true, true},
			{5 * second, mine, "B2", true, box("b", 4, 17, 20), true, true},
			{5 * second, still, "B2", true, short, true, true},
			{second, still, "C2", false, like, true, true},
		}},
		"it comes back second": {last: true, steps: []step{
			{5 * second, box("a", 18, 1, 18), "C2", false, box("c", 15, 1, 15), false, false},
			{5 * second, mine, "B2", true, box("b", 4, 17, 20), true, true},
			{5 * second, still, "B2", true, short, true, true},
			{second, still, "C2", false, like, true, true},
		}},
		"both restart, and nobody crashed": {steps: []step{
			{5 * second, box("a", 30, 1, 30), "B2", false, box("b", 27, 1, 27), false, false},
			{5 * second, box("a", 33, 1, 33), "C2", false, box("c", 30, 1, 30), false, false},
			{time.Minute, box("a", 40, 1, 40), "B3", false, box("b", 37, 1, 37), false, false},
		}},
	} {
		r, now := startedRecord("a"), noon
		w := &Watch{record: r, closer: make(chan struct{}, 1)}
		look := func(s step) {
			now = now.Add(s.after)
			member, own := s.theirs.member, copies(s.mine, false)
			r.runs[member], r.before = run{crashed: s.crashed, began: now}, own
			r.hears(member, s.server, copies(s.theirs, false), now)
			r.look(own, copies(s.theirs, false), now)
			if r.looksAt(member, now) || r.proving(member, now) {
				r.closerAsked[member] = question{at: now, own: own}
				behind := func(c streamCopy) map[string]streamCopy {
					return copies(with(c, func(c *streamCopy) { c.place = place{1, c.last} }), false)
				}
				w.answeredCloser(member, behind(s.mine), behind(s.theirs), now)
			}
		}
		for _, s := range append(first, tc.steps...) {
			look(s)
			if r.told(pair{"S", s.theirs.member}) == copyWhole {
				t.Fatalf("%s: %s's copy was found whole, and it is to be one that no look could judge", name, s.theirs.member)
			}
			if _, cut := r.cut[pair{"S", s.theirs.member}]; cut != s.cut {
				t.Errorf("%s: after the answer of %s's server %s its copy is in doubt: %t, want %t", name, s.theirs.member, s.server, cut, s.cut)
			}
			if asks := r.looking(now) || r.proving(idOf("b"), now) || r.proving(idOf("c"), now); asks != s.asks {
				t.Errorf("%s: after the answer of %s's server %s anything is asked closer: %t, want %t", name, s.theirs.member, s.server, asks, s.asks)
			}
		}
		if !tc.last {
			continue
		}
		for range 2 * int(time.Minute/relookEvery) {
			for _, s := range []step{{relookEvery / 2, still, "C2", false, like, true, true}, {relookEvery / 2, still, "B2", true, short, true, true}} {
				look(s)
				if got := r.lastOnes(copies(still, false), false, now); len(got) != 1 {
					t.Fatalf("%s: two copies that lack the same are alike, and this member says %+v of its own, want it among the last", name, got)
				}
			}
		}
	}
}

// So it is where a copy's member was only heard, by somebody's asking, and no look has held any copy of the stream against another yet: the
// doubt outlasts the looks that follow. One heard for the first time is in none.
//
// Mutation: forget it with the next look, as a doubt about a stream that none was ever judged of; or doubt whoever is heard first.
func TestTheDoubtAboutACopyThatWasOnlyHeardLasts(t *testing.T) {
	t.Parallel()
	r, c := startedRecord("a"), pair{"S", idOf("c")}
	own := copies(with(held("a", 20, 1, 20), func(c *streamCopy) { c.dropsOnAcks = true }), false)
	r.look(own, nil, noon)
	for i, is := range []struct {
		member, server string
		crashed, doubt bool
	}{{"c", "C1", false, false}, {"b", "B1", false, false}, {"b", "B2", true, false}, {"c", "C2", false, true}} {
		now := noon.Add(time.Duration(i+1) * time.Second)
		r.runs[idOf(is.member)] = run{crashed: is.crashed, began: now}
		r.hears(idOf(is.member), is.server, copies(with(held(is.member, 20, 1, 20), func(c *streamCopy) { c.dropsOnAcks = true }), false), now)
		r.look(own, nil, now)
		if _, cut := r.cut[c]; cut != is.doubt {
			t.Errorf("once %s's server %s answered c's copy is in doubt: %t, want %t", is.member, is.server, cut, is.doubt)
		}
	}
}

// A COPY THAT HOLDS MORE THAN THIS MEMBER'S OWN IS NONE THAT A START CUT DOWN TO LESS, whatever else is known of it: a member
// that starts with a short copy, and then no longer writes it, may be restarted while the others are up.
//
// Mutation: have only a look that finds two copies alike end the doubt.
func TestACopyThatHoldsMoreThanTheOneHereMakesUpForIt(t *testing.T) {
	t.Parallel()
	r, mine := recordOf("a"), held("a", 990, 11, 1000)
	r.learn("S", groupIs(map[string]fullness{"b": copyWhole, "c": copyWhole})) // By its last run, which is no look of this one.
	for i := range 4 {
		if i > 1 {
			mine = stopped(mine)
		}
		for _, c := range []streamCopy{held("b", 1000, 1, 1000), held("c", 1000, 1, 1000)} {
			now := noon.Add(time.Duration(i) * relookEvery)
			r.before = copies(mine, false)
			r.hears(c.member, "since", copies(c, false), now)
			r.look(copies(mine, false), copies(c, false), now)
		}
	}
	if got := r.lastOnes(copies(mine, false), false, noon.Add(3*relookEvery)); len(got) > 0 {
		t.Errorf("%+v, want none of its copies to be one of the last", got)
	}
}

// A MEMBER WHOSE SERVER SWITCHED ITS STREAMS OFF HAS NO COPY TO SHOW, and goes by its own as they were last seen: another's
// that was away since is judged beside those all the same.
//
// Mutation: look at nothing while they are off.
func TestAMemberWithItsStreamsOffSeesWhatAStartCut(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		msgs, first uint64
		last        int
	}{
		"it holds what it did":              {1000, 1, 0},
		"it holds what the short one holds": {990, 11, 1},
	} {
		w := &Watch{ns: ownCopy{switchedOff}, stopped: writesAll, storeDir: t.TempDir(), record: recordOf("a")}
		own, before := copies(held("a", 1000, 1, 1000), false), time.Now().Add(-time.Minute)
		for _, c := range []streamCopy{held("b", 990, 11, 1000), held("c", 1000, 1, 1000)} {
			w.record.before = own
			w.record.hears(c.member, "before", copies(c, false), before)
			w.record.look(own, copies(c, false), before)
		}
		for _, c := range []streamCopy{held("b", 990, 11, 1000), held("c", tc.msgs, tc.first, 1000)} {
			c.leader = idOf("a")
			info, err := ownCopy{&c}.Jsz(nil)
			if err != nil {
				t.Fatal(err)
			}
			by := &server.ServerInfo{Name: nameOf(c.member), ID: "since", Metadata: map[string]string{}}
			info.ID, w.record.healths[c.member] = by.ID, health{server: by.ID, told: true}
			Begun(by.Metadata, t.TempDir(), Ended{Clean: true}, before)
			body, err := json.Marshal(server.ServerAPIJszResponse{Server: by, Data: info})
			if err != nil {
				t.Fatal(err)
			}
			w.answered(&nats.Msg{Data: body})
		}
		if got := w.Last(); len(got) != tc.last {
			t.Errorf("%s: %+v, want %d of its copies to be one of the last", name, got, tc.last)
		}
	}
}
