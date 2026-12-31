package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// goesDown has the server drop a block of S's set while c leads the stream and its reader, and answers how many directories are set
// aside once two whole looks from at on have renewed the set.
func goesDown(t *testing.T, name string, m *mender, own map[string]streamCopy, msgs string, at time.Time) int {
	t.Helper()
	if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
		t.Fatal(err)
	}
	metSince(m)
	m.w.ns = reads{leaders: map[string]string{"r": "c"}}
	looks(t, m, own, ledBy("c", "", at.Add(-time.Second)), at, at.Add(lookEvery))
	if of, _ := m.w.wholes.sets.Of("S"); of.At.Before(at) || of.Doubt || len(of.Runs) != 3 { //fixedwait:stated the looks' own times
		t.Fatalf("%s: premise: two whole looks leave the set %+v, want it renewed and in no doubt", name, of)
	}
	aside, err := untoldIn(m.w.storeDir)
	if err != nil {
		t.Fatal(err)
	}
	return len(aside)
}

// metSince has every copy of S count as whole that a look found alike, as once each met the others twice since whatever put it in doubt
// ([record.vouched]). A mailbox's set isn't renewed before that.
func metSince(m *mender) {
	m.w.record.met["S"] = true
	maps.DeleteFunc(m.w.record.cut, func(p pair, _ cut) bool { return p.stream == "S" })
}

// anew is member a's next run, on the store of m's and with the server's start is. It hears of the others what m's did.
func anew(m *mender, is run) *mender {
	r := recordOf("a")
	r.runs, r.said, r.full = maps.Clone(m.w.record.runs), maps.Clone(m.w.record.said), m.w.record.full
	r.runs[r.self] = is
	for member, said := range r.said { // Heard from the first question on.
		said.came = said.since
		r.said[member] = said
	}
	next := menderOf(r, m.w.storeDir)
	next.w.ns, next.ends = m.w.ns, before(200)
	next.w.LeaveFree(func() (int64, error) { return 0, nil })
	return next
}

// stops ends that run in good order, and is the next one.
func stops(m *mender) *mender {
	m.w.stop = func() {}
	m.w.Close()
	is := run{server: "a2", after: m.w.record.runs[m.w.record.self].server}
	if _, strayed := m.w.record.strayed["S"]; strayed || m.w.record.looksOn("S") { // As the list says that it leaves.
		is.differs = "S"
	}
	return anew(m, is)
}

// startsAs has b or c answer on another start of its server from now on, which is that run.
func startsAs(name string, is run) func(m *mender) {
	return func(m *mender) {
		m.w.record.runs[idOf(name)] = is
		said := m.w.record.said[idOf(name)]
		said.server, said.copies = is.server, maps.Clone(said.copies)
		said.copies["S"] = with(said.copies["S"], func(c *streamCopy) { c.server = is.server })
		m.w.record.said[idOf(name)] = said
	}
}

// alikeAgain has a look find nothing missing in the copy of name, nor in this member's beside it.
func alikeAgain(m *mender, name string) {
	r := m.w.record
	r.weighed(pair{"S", idOf(name)}, copyUnseen, lack{})
	r.before = r.own
	r.look(r.own, r.said[idOf(name)].copies, noon.Add(lookEvery))
}

var kindsOfStream = map[string]func(c *streamCopy){
	"a log": nil, "a bucket": func(c *streamCopy) { c.replaces = true }, "a mailbox": func(c *streamCopy) { c.dropsOnAcks = true },
}

// AN ORDINARY RESTART SETS NOTHING ASIDE, whoever's it is and whoever leads afterwards: every copy was whole and goes on as it was, so
// what a leader had the others drop since was read, replaced, expired or over a limit. NOR DOES ONE THAT COMES AFTER A CRASH, once
// all were whole again.
//
// Mutation: ask who led; keep a mark past the renewal; or forget the run heard last at this member's own restart.
func TestAnOrdinaryRestartSetsNothingAside(t *testing.T) {
	t.Parallel()
	for kind, is := range kindsOfStream {
		for name, restarts := range map[string]func(m *mender) *mender{
			"the leader":  func(m *mender) *mender { startsAs("b", run{server: "b2", after: "b1"})(m); return m },
			"another one": func(m *mender) *mender { startsAs("c", run{server: "c2", after: "c1", differs: "R"})(m); return m },
			"this one":    func(m *mender) *mender { return anew(m, run{server: "a2", after: "a1"}) },
			"this one, and the leader meanwhile": func(m *mender) *mender {
				startsAs("b", run{server: "b2", after: "b1"})(m)
				return anew(m, run{server: "a2", after: "a1"})
			},
			"the leader twice": func(m *mender) *mender {
				startsAs("b", run{server: "b2", after: "b1"})(m)
				m.w.marks(noon)
				startsAs("b", run{server: "b3", after: "b2"})(m)
				return m
			},
			"the leader, after a crash of it": func(m *mender) *mender {
				startsAs("b", run{server: "b2"})(m)
				looks(t, m, map[string]streamCopy{"S": m.w.record.own["S"]}, nil, noon.Add(lookEvery), noon.Add(2*lookEvery))
				startsAs("b", run{server: "b3", after: "b2"})(m)
				return m
			},
			"the leader, after a look that found a copy to lack something": func(m *mender) *mender {
				m.w.record.strays(pair{"S", idOf("c")}, true, noon)
				looks(t, m, map[string]streamCopy{"S": m.w.record.own["S"]}, nil, noon.Add(lookEvery), noon.Add(2*lookEvery))
				startsAs("b", run{server: "b2", after: "b1"})(m)
				return m
			},
		} {
			m, own, _, msgs := wholeSince(t, is)
			m.w.record.own = own
			m = restarts(m)
			if n := goesDown(t, kind+", "+name, m, own, msgs, noon.Add(4*lookEvery)); n > 0 {
				t.Errorf("%s: an ordinary restart of %s leaves %d directories set aside", kind, name, n)
			}
		}
	}
}

// WHERE A COPY MAY HAVE LOST MESSAGES WHAT THE SERVER DROPS IS SET ASIDE, however alike all are by the next looks, and though this
// member starts anew before those: whoever leads steps over what its member's copy lacks, and then the others drop it too.
//
// Mutation: go by one of these less; take a start of which nobody says what came before it for a clean one; or keep the mark in
// memory alone.
func TestWhatMayHaveCostMessagesIsSetAside(t *testing.T) {
	t.Parallel()
	fewer := func(m *mender) { // c's copy lacks ten for one look, and by the next nobody has them.
		r := m.w.record
		r.before = r.own
		r.look(r.own, copies(with(r.said[idOf("c")].copies["S"], func(c *streamCopy) { c.msgs -= 10 }), false), noon.Add(relookEvery))
	}
	for name, happens := range map[string]func(m *mender){
		"a crash, or a build that doesn't say": startsAs("b", run{server: "b2"}),
		"an older store is put back":           startsAs("b", run{server: "b2", after: "b0"}),
		"a run in between that nobody heard":   startsAs("b", run{server: "b3", after: "b2"}),
		"its copy differed as it stopped":      startsAs("b", run{server: "b2", after: "b1", differs: "R S"}),
		"a crash, and a clean stop after it": func(m *mender) {
			startsAs("b", run{server: "b2"})(m)
			m.w.marks(noon.Add(lookEvery))
			startsAs("b", run{server: "b3", after: "b2"})(m)
		},
		"nobody can say which run this one's is": func(m *mender) { m.w.record.runs[m.w.record.self] = run{} },
		"the note tells of no run":               func(m *mender) { m.w.wholes.sets.Follow("S", nil, false, false) },
		"one was cut off": func(m *mender) {
			said := m.w.record.said[idOf("c")]
			said.came, said.since = noon.Add(-time.Hour), noon.Add(30*time.Second)
			m.w.record.said[idOf("c")] = said
		},
		"a copy is found short": func(m *mender) { m.w.record.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 10}) },
		"two copies differ":     fewer,
	} {
		for _, starts := range []bool{false, true} {
			m, own, _, msgs := wholeSince(t, nil)
			m.w.record.own = own
			happens(m)
			if starts { // Before the next look.
				m = stops(m)
				m.w.record.own = own
			} else {
				m.w.marks(noon.Add(lookEvery))
			}
			alikeAgain(m, "c")
			if n := goesDown(t, name, m, own, msgs, noon.Add(4*lookEvery)); n == 0 {
				t.Errorf("%s, and this member starts anew %t: nothing is set aside", name, starts)
			}
		}
	}
}

// ONCE A LOOK SHOWED THAT A COPY LACKS SOMETHING, WHO LED ACCOUNTS FOR NOTHING: it may be the leader's own, or the one of whoever leads a
// mailbox's reader, and then the same one led all along while the others dropped what it lacks. WHERE NOBODY COULD TELL IT STILL DOES, as
// in a busy fleet a few times a minute: there each such look would set files aside of which nothing is missing.
//
// Mutation: ask who led there too; ask it nowhere in doubt; or keep in memory alone what the look showed.
func TestALossThatALookShowedIsSetAsideWhoeverLed(t *testing.T) {
	t.Parallel()
	b, c, at := pair{"S", idOf("b")}, pair{"S", idOf("c")}, noon.Add(relookEvery)
	differ := func(m *mender, p pair) { // It holds ten fewer.
		r := m.w.record
		r.before = r.own
		r.look(r.own, copies(with(r.said[p.member].copies["S"], func(c *streamCopy) { c.msgs -= 10 }), p == b), at)
	}
	// Looks at so many minutes find the copy of short to hold ten fewer than the other of the two, or neither to.
	finds := func(m *mender, short peerID, minutes ...float64) {
		r := m.w.record
		for _, after := range minutes {
			now := at.Add(time.Duration(after * float64(lookEvery)))
			lacks := func(is bool) func(c *streamCopy) {
				return func(c *streamCopy) {
					if is {
						c.msgs -= 10
					}
				}
			}
			whole := r.own
			own := map[string]streamCopy{"S": with(whole["S"], lacks(short == r.self))}
			r.before = own
			r.look(own, copies(with(r.said[idOf("b")].copies["S"], lacks(short == idOf("b"))), true), now)
			m.w.marks(now)
			r.own = whole
		}
	}
	for name, is := range map[string]struct {
		happens func(m *mender)
		shown   bool
		starts  bool // A server did, which no mailbox's reader accounts for.
	}{
		"the leader's lacks something behind one entry": {shown: true, happens: func(m *mender) {
			differ(m, b)
			m.w.record.levels(b, false, false, at.Add(closeEvery))
		}},
		"so it does, and another look since showed nothing": {shown: true, happens: func(m *mender) {
			differ(m, b)
			m.w.record.levels(b, false, false, at.Add(closeEvery))
			differ(m, c)
			m.w.record.leads("S", c.member)
		}},
		"so do its letters, count after count": {shown: true, happens: func(m *mender) {
			differ(m, b)
			for i := range readsApart {
				m.w.record.levels(b, false, true, at.Add(time.Duration(i+1)*closeEvery))
			}
		}},
		"it holds fewer for a minute, and each look is given up": {shown: true, happens: func(m *mender) {
			finds(m, idOf("b"), 0, 1, 2)
		}},
		"so it does, and a look in between can't tell": {shown: true, happens: func(m *mender) {
			finds(m, idOf("b"), 0)
			r, now := m.w.record, at.Add(lookEvery/2)
			r.before = r.own
			r.look(r.own, copies(with(r.said[b.member].copies["S"], func(c *streamCopy) { c.msgs, c.last = c.msgs-10, c.last-10 }), true), now) // Behind, for all it shows.
			m.w.marks(now)
			finds(m, idOf("b"), 1, 2)
		}},
		"a look finds that again after a minute, and still goes on": {happens: func(m *mender) {
			finds(m, idOf("b"), 0, 1)
		}},
		"so does this member's, as a person is told": {shown: true, happens: func(m *mender) {
			for i := range int(lookEvery/relookEvery) + 1 {
				finds(m, m.w.record.self, float64(i)*relookEvery.Minutes())
			}
		}},
		"both are alike in between": {happens: func(m *mender) {
			finds(m, idOf("b"), 0)
			finds(m, "", 0.5)
			finds(m, idOf("b"), 1, 1.5)
		}},
		"this member's holds fewer in between": {happens: func(m *mender) {
			finds(m, idOf("b"), 0)
			finds(m, m.w.record.self, 0.5)
			finds(m, idOf("b"), 1, 1.5)
		}},
		"they are counted alike behind one entry in between": {happens: func(m *mender) {
			finds(m, idOf("b"), 0)
			m.w.record.levels(b, true, true, at.Add(closeEvery))
			finds(m, idOf("b"), 1, 1.5)
		}},
		"no look found it in between": {happens: func(m *mender) {
			finds(m, idOf("b"), 0, 3, 3.5)
		}},
		"it started anew in between": {starts: true, happens: func(m *mender) {
			finds(m, idOf("b"), 0)
			m.w.record.startedAnew(idOf("b"))
			finds(m, idOf("b"), 1, 1.5)
		}},
		"the one that held fewer began to lead": {happens: func(m *mender) {
			differ(m, c)
			m.w.record.leads("S", c.member)
		}},
		"nobody could tell in time": {happens: func(m *mender) {
			differ(m, b)
			m.w.record.givesUp(at.Add(closeFor + 2*closeGap))
		}},
		"the other one started anew before": {starts: true, happens: func(m *mender) {
			differ(m, c)
			startsAs("c", run{server: "c2", after: "c1"})(m)
			m.w.record.levels(c, true, false, at.Add(closeEvery))
		}},
		"another one's differed as it stopped": {starts: true, happens: startsAs("c", run{server: "c2", after: "c1", differs: "S"})},
	} {
		for kind, of := range kindsOfStream {
			for _, stopped := range []bool{false, true} {
				if !is.shown && (stopped || is.starts && kind == "a mailbox") {
					continue
				}
				m, own, _, msgs := wholeSince(t, of)
				m.w.record.own = own
				is.happens(m)
				if stopped { // Before the next look.
					m = stops(m)
					m.w.record.own = own
					m.w.wholes.open(m.w.storeDir)
				} else {
					m.w.marks(at.Add(closeFor))
				}
				if of, _ := m.w.wholes.sets.Of("S"); !of.Doubt {
					t.Fatalf("premise, %s, %s: nothing is in doubt", kind, name)
				}
				if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
					t.Fatal(err)
				}
				alikeAgain(m, "b")
				alikeAgain(m, "c")
				// All are proven whole, and b leads as it did.
				clear(m.w.record.differs)
				clear(m.w.record.mending)
				for _, p := range []pair{b, c} {
					m.w.record.weighed(p, copyWhole, lack{})
				}
				metSince(m)
				looks(t, m, own, nil, noon.Add(5*lookEvery), noon.Add(6*lookEvery))
				if of, _ := m.w.wholes.sets.Of("S"); of.At.Before(noon.Add(lookEvery)) || of.Short { //fixedwait:stated the looks' own times
					t.Fatalf("premise, %s, %s: two whole looks leave the set %+v", kind, name, of)
				}
				if aside, err := untoldIn(m.w.storeDir); err != nil || (len(aside) == 1) != is.shown {
					t.Errorf("%s, %s, this member started anew %t: %d directories are set aside (%v), want some %t", kind, name, stopped, len(aside), err, is.shown)
				}
			}
		}
	}
}

// WHERE TWO COUNTS DIFFER, as at one look in ten while a mailbox is read, NOTHING IS IN DOUBT IF THE COPIES ARE ALIKE BEHIND ONE ENTRY OF
// THEIR LOG: one of them dropped a message before the other did. Until that is known the short one may step over what it lacks as soon as
// it leads, and then the others drop that too, and all are alike.
//
// ONLY THE FIRST LETTER OF A MAILBOX MAY BE GONE THERE, for a moment, since a member drops that by itself once it was read.
//
// Mutation: take any later agreement for that; let one lack letters there; call it a loss at the first count; wait for it for good; forget
// who begins to lead, or which of them held fewer before, or a start; or this member's own stop.
func TestCopiesThatAreAlikeBehindOneEntryAreInNoDoubt(t *testing.T) {
	t.Parallel()
	const at = relookEvery
	fewer := func(c *streamCopy) { c.msgs -= 10 }
	differ := func(m *mender) { // b holds ten fewer.
		r := m.w.record
		r.before = r.own
		r.look(r.own, copies(with(r.said[idOf("b")].copies["S"], fewer), true), noon.Add(at))
	}
	isShort := func(m *mender) { // This one does.
		r := m.w.record
		own := map[string]streamCopy{"S": with(r.own["S"], fewer)}
		r.before = own
		r.look(own, copies(r.said[idOf("b")].copies["S"], true), noon.Add(at))
	}
	full := func(m *mender) {
		m.w.record.own = map[string]streamCopy{"S": with(m.w.record.own["S"], func(c *streamCopy) { c.msgs += 10 })}
	}
	// This one's was counted at those entries, b's at 2000, which lacks so many letters and begins so many later.
	level := func(lacks, moved, before, now uint64) func(m *mender) {
		return func(m *mender) {
			r := m.w.record
			rests := func(at uint64) map[string]streamCopy {
				return map[string]streamCopy{"S": with(r.own["S"], func(c *streamCopy) { c.place, c.readers = place{1, at}, "r" })}
			}
			r.closerAsked[idOf("b")], r.readers[idOf("b")] = question{own: rests(before)}, readers{of: map[string]string{"S": "r"}}
			theirs := with(r.said[idOf("b")].copies["S"], func(c *streamCopy) {
				c.place, c.readers, c.msgs, c.first = place{1, 2000}, "r", c.msgs-lacks, c.first+moved
			})
			m.w.answeredCloser(idOf("b"), rests(now), map[string]streamCopy{"S": theirs}, noon.Add(at+time.Second))
		}
	}
	looksOn := func(after time.Duration) func(m *mender) {
		return func(m *mender) { m.w.marks(noon.Add(at + after)) }
	}
	elects := func(stream, name string, handler func(w *Watch, m *nats.Msg)) func(m *mender) {
		return func(m *mender) {
			data, err := json.Marshal(map[string]string{"stream": stream, "consumer": "r", "leader": name, "account": server.DEFAULT_GLOBAL_ACCOUNT})
			if err != nil {
				t.Fatal(err)
			}
			handler(m.w, &nats.Msg{Data: data})
		}
	}
	alike, lacks, read, soon := level(0, 0, 2000, 2000), level(1, 0, 2000, 2000), level(1, 1, 2000, 2000), looksOn(closeFor)
	for name, c := range map[string]struct {
		happens []func(m *mender)
		stops   bool // Whether this member stops then, in good order.
		// Whether what the server dropped is kept, but for a mailbox's.
		kept, unlessMailbox bool
	}{
		"they never differ":                     {},
		"they are counted for another reason":   {happens: []func(m *mender){alike, soon}},
		"alike":                                 {happens: []func(m *mender){differ, soon, alike, soon}},
		"alike when b was asked":                {happens: []func(m *mender){differ, level(0, 0, 2000, 2001)}},
		"alike when it had answered":            {happens: []func(m *mender){differ, level(0, 0, 1999, 2000)}},
		"alike, but never behind one entry":     {happens: []func(m *mender){differ, level(0, 0, 1999, 2001)}, kept: true},
		"one lacks a letter, alike after that":  {happens: []func(m *mender){differ, lacks, alike, soon}, kept: true},
		"it lacked one when b was asked":        {happens: []func(m *mender){differ, level(1, 0, 2000, 2001), alike, soon}, kept: true},
		"it lacked one when it had answered":    {happens: []func(m *mender){differ, level(1, 0, 1999, 2000), alike, soon}, kept: true},
		"it lacks more than it begins later by": {happens: []func(m *mender){differ, level(2, 1, 2000, 2000), alike, soon}, kept: true},
		"one lacked what was just read":         {happens: []func(m *mender){differ, read, read, alike, soon}, kept: true, unlessMailbox: true},
		"it lacked that at one of two counts":   {happens: []func(m *mender){differ, level(1, 1, 2000, 2001), level(1, 1, 1999, 2000), alike, soon}, kept: true, unlessMailbox: true},
		"it lacks the first one still":          {happens: []func(m *mender){differ, read, read, read, alike, soon}, kept: true},
		"they differ again":                     {happens: []func(m *mender){differ, alike, differ, looksOn(time.Minute)}, kept: true},
		"nothing tells":                         {happens: []func(m *mender){differ, looksOn(closeFor + closeGap + time.Second)}, kept: true},
		"the short one leads a reader first":    {happens: []func(m *mender){differ, elects("S", "b", (*Watch).consumerElected), alike}, kept: true},
		"the short one leads the stream first":  {happens: []func(m *mender){differ, elects("S", "b", (*Watch).elected), alike}, kept: true},
		"the fuller one leads first":            {happens: []func(m *mender){differ, elects("S", "a", (*Watch).consumerElected), elects("S", "a", (*Watch).elected), alike}},
		"a third one leads first":               {happens: []func(m *mender){differ, elects("S", "c", (*Watch).consumerElected), alike}},
		"the short one leads another stream":    {happens: []func(m *mender){differ, elects("T", "b", (*Watch).elected), alike}},
		"the short one leads after it":          {happens: []func(m *mender){differ, alike, elects("S", "b", (*Watch).consumerElected)}},
		"this one held fewer, and leads first":  {happens: []func(m *mender){isShort, full, elects("S", "a", (*Watch).consumerElected), alike}, kept: true},
		"this one held fewer":                   {happens: []func(m *mender){isShort, full, elects("S", "b", (*Watch).consumerElected), alike, soon}},
		"b did, then this one, and b leads":     {happens: []func(m *mender){differ, isShort, full, elects("S", "b", (*Watch).consumerElected), alike}, kept: true},
		"this one did, then b, and b leads":     {happens: []func(m *mender){isShort, full, differ, elects("S", "b", (*Watch).consumerElected), alike}, kept: true},
		"the other one starts anew first":       {happens: []func(m *mender){differ, startsAs("b", run{server: "b2", after: "b1"}), alike}, kept: true},
		"this one stops first":                  {happens: []func(m *mender){differ, soon}, stops: true, kept: true},
		"alike, and this one stops":             {happens: []func(m *mender){differ, alike}, stops: true},
	} {
		for kind, is := range kindsOfStream {
			m, own, _, msgs := wholeSince(t, is)
			m.w.record.own = own
			m.w.record.groups["S"] = own["S"].members
			for _, happen := range c.happens {
				happen(m)
			}
			alikeAgain(m, "b")
			if c.stops {
				m = stops(m)
			}
			if n := goesDown(t, name, m, own, msgs, noon.Add(4*lookEvery)); (n > 0) != (c.kept && (kind != "a mailbox" || !c.unlessMailbox)) {
				t.Errorf("%s, %s: %d directories are set aside", kind, name, n)
			}
		}
	}
}

// A MEMBER THAT COMES BACK BESIDE A SHORT LEADER TAKES ITS GAPS ON, by a clean stop and start like any, and is as short as that one from its
// first look on. Nobody says that the leader lacked something, and beside it all is well. BUT THE THIRD COPY HAS MORE, so what this one had
// is set aside, though that third one is short too by the time that all are alike.
//
// Mutation: go by the leader's copy alone; or take only another's copy that holds fewer for a difference.
func TestWhatAShortLeaderTookFromAMemberThatCameBackIsSetAside(t *testing.T) {
	t.Parallel()
	for kind, is := range kindsOfStream {
		for name, gap := range map[string]func(c *streamCopy){
			"the first ten": func(c *streamCopy) { c.msgs, c.first = c.msgs-10, c.first+10 },
			"ten others":    func(c *streamCopy) { c.msgs -= 10 },
		} {
			m, own, _, msgs := wholeSince(t, is)
			m = anew(m, run{server: "a2", after: "a1"})
			startsAs("b", run{server: "b2", after: "b1"})(m)
			m.w.wholes.open(m.w.storeDir) // As its first look does.
			r, at := m.w.record, noon.Add(relookEvery)
			r.groups["S"] = own["S"].members
			rests := func(c streamCopy) map[string]streamCopy {
				return copies(with(c, func(c *streamCopy) { c.place, c.readers = place{1, 2000}, "r" }), c.leads)
			}
			mine := rests(with(own["S"], gap))
			lose := func(member string) map[string]streamCopy {
				said := r.said[idOf(member)]
				said.copies = rests(with(said.copies["S"], gap))
				r.said[idOf(member)] = said
				return said.copies
			}
			r.own, r.before = mine, mine
			r.look(mine, lose("b"), at)
			m.w.marks(at)
			if _, strayed := r.strayed["S"]; strayed || r.looksOn("S") {
				t.Fatalf("premise, %s, %s: beside the short leader's this member's copy differs", kind, name)
			}
			r.look(mine, r.said[idOf("c")].copies, at)
			r.readers[idOf("c")] = readers{of: map[string]string{"S": "r"}}
			for i := range readsApart {
				r.closerAsked[idOf("c")] = question{own: mine}
				m.w.answeredCloser(idOf("c"), mine, rests(r.said[idOf("c")].copies["S"]), at.Add(time.Duration(i+1)*closeEvery))
			}
			m.w.marks(at.Add(time.Second))
			lose("c")
			alikeAgain(m, "c")
			if n := goesDown(t, name, m, mine, msgs, noon.Add(4*lookEvery)); n == 0 {
				t.Errorf("%s, %s: nothing is set aside", kind, name)
			}
		}
	}
}

// A LOOK THAT FINDS TWO COPIES TO DIFFER GOES ON for ten seconds, whichever of the two held fewer, and asks where in its log each was
// counted. Nothing else tells whether they are alike, and nobody asks where they never differed. ALSO ON A MEMBER THAT STARTED AFTER A
// CRASH, for as long as it runs: with nobody asking every such look is given up, and leaves its stream in doubt.
//
// Mutation: go on for a mailbox alone, or where the other one held fewer; not after a crash; ask for no places; or never leave off, or
// begin with each look.
func TestALookGoesOnWhereTwoCopiesDiffer(t *testing.T) {
	t.Parallel()
	for kind, is := range kindsOfStream {
		for name, c := range map[string]struct {
			mine, theirs uint64
			want         bool
		}{"alike": {200, 200, false}, "it holds fewer": {200, 190, true}, "this one does": {190, 200, true}} {
			for _, crashed := range []bool{false, true} {
				of := func(member string, msgs uint64) map[string]streamCopy {
					c := held(member, msgs, 1, 200)
					if is != nil {
						is(&c)
					}
					return copies(c, false)
				}
				r, b := recordOf("a"), idOf("b")
				if crashed { // This one's server started after a crash an hour ago, and its copy is proven whole beside b's.
					r.runs[r.self] = run{server: "a1", crashed: true, began: noon.Add(-time.Hour)}
					r.proofs[pair{"S", r.self}] = map[peerID]proof{b: {since: noon.Add(-time.Hour), last: noon}}
					r.full["S"] = map[peerID]fullness{r.self: copyWhole} // Without it the proof goes with the first look.
				}
				r.hears(b, "b1", of("b", c.theirs), noon)
				r.before = of("a", c.mine)
				r.look(of("a", c.mine), of("b", c.theirs), noon)
				if got, asks := r.looksAt(b, noon.Add(closeEvery)), len(r.asksAbout(b, noon.Add(closeEvery))) == 1; got != c.want || asks != c.want {
					t.Errorf("%s, %s, after a crash %t: the look goes on %t, and asks for the places %t, want %t", kind, name, crashed, got, asks, c.want)
				}
				r.look(of("a", c.mine), of("b", c.theirs), noon.Add(relookEvery)) // The next one finds the same, and begins none.
				if r.levelling(pair{"S", b}, noon.Add(closeFor)) {
					t.Errorf("%s, %s, after a crash %t: it goes on after %s", kind, name, crashed, closeFor)
				}
			}
		}
	}
}

// WHILE THIS MEMBER'S OWN COPY OF A MAILBOX IS IN DOUBT AFTER A CRASH the look that proves it goes on alone: an answer that tells nothing
// neither ends it nor begins it anew, also where a look found the two copies to differ. What it counted until then would be lost.
//
// Mutation: go on until the two are level with one in doubt too.
func TestNothingEndsTheLookThatProvesACopy(t *testing.T) {
	t.Parallel()
	for name, differed := range map[string]bool{"the two never differed": false, "they did at a look": true} {
		r, b := recordOf("a"), idOf("b")
		mailbox := func(member string) streamCopy {
			return with(held(member, 200, 1, 200), func(c *streamCopy) { c.dropsOnAcks = true })
		}
		mine, of := mailbox("a"), versus{pair{"S", r.self}, b}
		r.own, r.runs[r.self] = copies(mine, false), run{server: "a1", crashed: true, began: noon}
		if differed {
			r.parts(pair{"S", b}, r.self, noon)
		}
		was := closeLook{began: noon, latest: noon, asked: 4, level: 3, short: 1, missing: 2}
		r.closer[of] = was
		r.itself("S", mine, mine, stopped(mailbox("b")), noon.Add(closeEvery))
		if got := r.closer[of]; got != was {
			t.Errorf("%s: after an answer that tells nothing the look is %+v, want it as it was, %+v", name, got, was)
		}
	}
}

// OF TWO COPIES COUNTED BEHIND ONE ENTRY OF THEIR LOG none may hold fewer, but for what expired: each member drops that by its own clock. AND
// BUT FOR THE FIRST LETTERS OF A MAILBOX, which a member may drop by itself once they were read, a moment before the others do.
//
// Mutation: compare them wherever they stood; call each that differs one that lacks something, or none of which messages expire; or call
// letters read that are gone from behind the first one, or from the end, or more than it begins later by.
func TestTwoLevelCopiesAreAlikeButForWhatExpired(t *testing.T) {
	t.Parallel()
	day := func(c *streamCopy) { c.keepsFor, c.firstAt, c.at = 24*time.Hour, noon.Add(-24*time.Hour), noon }
	at := func(member string, msgs, first uint64, is ...func(c *streamCopy)) streamCopy {
		c := with(held(member, msgs, first, 200), func(c *streamCopy) { c.place = place{1, 2000} })
		for _, change := range is {
			change(&c)
		}
		return c
	}
	mailbox, read := func(c *streamCopy) { c.dropsOnAcks = true }, func(c *streamCopy) { c.dropsOnAcks, c.readers = true, "r" }
	for name, c := range map[string]struct {
		mine, theirs streamCopy
		level, alike bool
		read         bool // Whether they may differ by what was just read.
	}{
		"the same":                                     {at("a", 200, 1), at("b", 200, 1), true, true, false},
		"one lacks ten":                                {at("a", 200, 1), at("b", 190, 1), true, false, false},
		"it goes further":                              {at("a", 200, 1), at("b", 200, 1, func(c *streamCopy) { c.place.index++ }), false, false, false},
		"nobody knows where they stood":                {at("a", 200, 1, func(c *streamCopy) { c.place = place{} }), at("b", 200, 1, func(c *streamCopy) { c.place = place{} }), false, false, false},
		"ten expired there":                            {at("a", 200, 1, day), at("b", 190, 11, day), true, true, false},
		"ten expired there, and it goes on":            {at("a", 200, 1, day), at("b", 190, 11, day, func(c *streamCopy) { c.place.index++ }), false, false, false},
		"ten expired here":                             {at("a", 190, 11, day), at("b", 200, 1, day), true, true, false},
		"ten expired there, and it lacks 9":            {at("a", 200, 1, day), at("b", 181, 11, day), true, false, false},
		"ten expired here, and it lacks 9":             {at("a", 181, 11, day), at("b", 200, 1, day), true, false, false},
		"nothing expires, and it begins later":         {at("a", 200, 1), at("b", 190, 11), true, false, false},
		"a mailbox":                                    {at("a", 200, 1, read), at("b", 200, 1, read), true, true, false},
		"a mailbox of which nobody knows who reads it": {at("a", 200, 1, mailbox), at("b", 200, 1, mailbox), false, false, false},
		"it read ten of a mailbox":                     {at("a", 200, 1, read), at("b", 190, 11, read), true, false, true},
		"this one did":                                 {at("a", 190, 11, read), at("b", 200, 1, read), true, false, true},
		"it read ten, and three were gone before":      {at("a", 197, 1, read), at("b", 190, 11, read), true, false, true},
		"it read all":                                  {at("a", 200, 1, read), at("b", 0, 201, read), true, false, true},
		"it read ten, and lacks one more":              {at("a", 200, 1, read), at("b", 189, 11, read), true, false, false},
		"this one did, and lacks one more":             {at("a", 189, 11, read), at("b", 200, 1, read), true, false, false},
		"it lacks one of a mailbox":                    {at("a", 200, 1, read), at("b", 199, 1, read), true, false, false},
		"this one read one, and it lacks one":          {at("a", 199, 2, read), at("b", 199, 1, read), true, false, false},
		"it read ten, and lacks the last one":          {at("a", 200, 1, read), at("b", 190, 11, read, func(c *streamCopy) { c.last-- }), true, false, false},
		"it read ten, and goes on":                     {at("a", 200, 1, read), at("b", 190, 11, read, func(c *streamCopy) { c.place.index++ }), false, false, false},
	} {
		if level, alike, read := c.mine.level(c.theirs), c.mine.alike(c.theirs), c.mine.readApart(c.theirs); level != c.level || alike != c.alike || read != c.read {
			t.Errorf("%s: level %t, alike %t, by what was read %t, want %t, %t and %t", name, level, alike, read, c.level, c.alike, c.read)
		}
	}
}

// TWO COPIES FOUND ALIKE AFTER ALL END WHAT ONE LOOK SAID, or the short one would hand its leads over and be in doubt until the next.
// NOT OF A MAILBOX, which was short for a minute before anybody said so, nor of a member that just crashed: those have to be proven whole.
//
// Mutation: end it for every one of them, or for none.
func TestAlikeAfterAllEndsWhatOneLookSaid(t *testing.T) {
	t.Parallel()
	for kind, is := range kindsOfStream {
		for _, crashed := range []bool{false, true} {
			for _, mine := range []bool{false, true} {
				m, own, _, _ := wholeSince(t, is)
				r, b := m.w.record, pair{"S", idOf("b")}
				theirs := r.said[b.member].copies["S"]
				if r.runs[b.member] = (run{server: "b1", crashed: crashed}); mine {
					own = map[string]streamCopy{"S": with(own["S"], func(c *streamCopy) { c.msgs -= 10 })}
				} else {
					theirs.msgs -= 10
				}
				r.before = own
				r.look(own, copies(theirs, true), noon.Add(relookEvery))
				if kind == "a mailbox" && !mine {
					r.weighed(b, copyLacking, lack{Missing: 10})
				}
				r.levels(b, true, false, noon.Add(relookEvery+time.Second))
				_, short := r.differs[b]
				if got, want := short || r.told(b) == copyLacking, kind == "a mailbox" || crashed && !mine; got != want {
					t.Errorf("%s, this one's is short %t, the other one crashed %t: it is short still %t, want %t", kind, mine, crashed, got, want)
				}
			}
		}
	}
}

// TWO COPIES THAT LACK THE SAME ARE ALIKE, AND BOTH SHORT, so the third one alone is told as whole, and its store has to be copied before
// its member starts again: beside those two it can come back as short as they are.
//
// Mutation: take one for whole that is like this member's own, though that lacks something.
func TestTwoCopiesThatLackTheSameAreNotWholeForBeingAlike(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"a log", "a bucket"} { // What is said of a mailbox's stands until it is proven whole.
		for _, away := range []bool{false, true} {
			m, own, _, _ := wholeSince(t, kindsOfStream[kind])
			r, b, c := m.w.record, pair{"S", idOf("b")}, idOf("c")
			less := func(by uint64) func(c *streamCopy) { return func(c *streamCopy) { c.msgs -= by } }
			mine, whole, theirs := map[string]streamCopy{"S": with(own["S"], less(10))}, r.said[c].copies["S"], r.said[b.member].copies["S"]
			answers := func(is streamCopy, at time.Time) {
				said := r.said[is.member]
				said.at, said.copies = at, copies(is, is.leads)
				r.said[is.member], r.before = said, mine
				r.look(mine, said.copies, at)
			}
			at := noon
			for ; at.Before(noon.Add(4 * lookEvery)); at = at.Add(relookEvery) { //fixedwait:stated the looks' own times
				if !away || at.Before(noon.Add(2*lookEvery)) { //fixedwait:stated the same
					answers(whole, at)
				}
				answers(with(theirs, less(10)), at)
			}
			answers(with(theirs, less(11)), at) // The two differ for a moment, as copies in use do.
			if !r.levelling(b, at) || r.told(b) != copyLacking || r.away(c, at) != away || !r.copyFirst("S", c, at) {
				t.Fatalf("premise, %s, the whole one away %t: b's copy counts as %q, the look at it goes on %t, c is away %t, and its store is to be copied first %t", kind, away,
					r.told(b), r.levelling(b, at), r.away(c, at), r.copyFirst("S", c, at))
			}
			if r.levels(b, true, false, at.Add(time.Second)); r.levelling(b, at.Add(time.Second)) {
				t.Fatalf("premise, %s: the look at b's goes on though the two are alike", kind)
			}
			if got := r.short(at.Add(time.Second)); len(got) != 1 || !away && !slices.Equal(got[0].Whole, []string{"c"}) {
				t.Errorf("%s, the whole one away %t: the alarm says %+v, want c's copy alone as whole", kind, away, got)
			}
			if got := r.told(b); got != copyLacking {
				t.Errorf("%s, the whole one away %t: b's copy counts as %q, though it is only as full as this one", kind, away, got)
			}
			if !r.copyFirst("S", c, at.Add(time.Second)) {
				t.Errorf("%s, the whole one away %t: its store isn't to be copied before it starts, though no other copy has everything", kind, away)
			}
		}
	}
}

// WHAT IS KNOWN OF ONE STREAM IS KNOWN OF THAT ONE ALONE, though the other one's name has its own in it: a look at that one puts off no
// renewal of this one's set, and a member that stopped while its copy of that one differed leaves no doubt about this one. Nor does this
// member's own copy of that one, of which a person is told that it is short.
//
// Mutation: have a look at any stream go on for every one; take a short copy of any for one of this; or look for a stream's name anywhere in what that run said.
func TestADoubtAboutOneStreamIsNoneAboutAnother(t *testing.T) {
	t.Parallel()
	m, own, _, _ := wholeSince(t, nil)
	r, next := m.w.record, noon.Add(2*lookEvery)
	r.own = own
	startsAs("b", run{server: "b2", after: "b1", differs: "S-2 AS"})(m)
	r.differs[pair{"S-2", idOf("c")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 10}
	looks(t, m, own, nil, noon.Add(lookEvery))
	if of, _ := m.w.wholes.sets.Of("S"); of.Doubt || !of.At.Equal(noon) {
		t.Errorf("b stopped while its copies of two others differed, and this member's of one is short: S's set is %+v, want it in no doubt, and not renewed by one look", of)
	}
	r.parts(pair{"S-2", idOf("c")}, idOf("c"), next)
	if looks(t, m, own, nil, next); !r.looksOn("S-2") {
		t.Fatal("premise: the look at the other stream is over")
	}
	if of, _ := m.w.wholes.sets.Of("S"); !of.At.Equal(next) {
		t.Errorf("while a look at another stream goes on S's set is of %s, want it renewed at %s", of.At, next)
	}
}

// NO SET IS RENEWED WHILE SUCH A LOOK GOES ON, for it would be made of a copy that may lack letters, and take the last whole one's place.
//
// Mutation: renew it.
func TestASetWaitsForTheLookToBeOver(t *testing.T) {
	t.Parallel()
	m, own, _, _ := wholeSince(t, kindsOfStream["a mailbox"])
	m.w.record.own = own
	next := noon.Add(lookEvery)
	m.w.record.parts(pair{"S", idOf("b")}, idOf("b"), next)
	for _, c := range []struct{ at, want time.Time }{{next, noon}, {next.Add(closeFor), noon}, {next.Add(closeFor + relookEvery), next.Add(closeFor + relookEvery)}} {
		looks(t, m, own, nil, c.at)
		if of, _ := m.w.wholes.sets.Of("S"); !of.At.Equal(c.want) {
			t.Errorf("%v after the counts differed the set is of %s, want %s", c.at.Sub(next), of.At, c.want) //fixedwait:stated the looks' own times
		}
	}
}

// A START SAYS WHICH RUN'S CLEAN STOP IT COMES AFTER, so that who heard of another one knows that something came between. After a crash,
// and on a new store, it names none. AND WHICH OF ITS COPIES DIFFERED FROM ANOTHER'S AS THAT RUN STOPPED, for however short a time, since it
// can lead a reader before anybody looks again.
//
// Mutation: name the run all the same; go by what the last looks called short; or list a copy without looking who left since the last look.
func TestAStartNamesTheRunItComesAfter(t *testing.T) {
	t.Parallel()
	nobody := func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("nobody there") }
	if got := BeforeStart(t.Context(), t.TempDir(), "a", nobody); got != (Ended{Clean: true}) {
		t.Errorf("a new store: %+v, want a clean stop of no run", got)
	}
	b := pair{"S", idOf("b")}
	for name, c := range map[string]struct {
		is   func(r *record)
		dirs []string
		want Ended
	}{
		"a clean stop":        {want: Ended{Clean: true, Run: "a1"}},
		"it had crashed":      {is: func(r *record) { r.runs[r.self] = run{server: "a1", crashed: true} }},
		"a stream not listed": {dirs: []string{"T"}},
		"its copy differed twenty seconds ago": {is: func(r *record) {
			r.before = copies(mail("a", 990), false)
			r.look(r.before, copies(mail("b", 1000), true), time.Now().Add(-20*time.Second))
		}, want: Ended{Clean: true, Run: "a1", Differed: "S"}},
		"another's did, and is the short one": {is: func(r *record) {
			r.before = copies(mail("a", 1000), false)
			r.look(r.before, copies(mail("b", 990), true), time.Now().Add(-20*time.Second))
		}, want: Ended{Clean: true, Run: "a1", Differed: "S"}},
		"one was found to lack something":     {is: func(r *record) { r.strays(b, true, noon) }, want: Ended{Clean: true, Run: "a1", Differed: "S"}},
		"nobody could tell what a look found": {is: func(r *record) { r.strays(b, false, noon) }, want: Ended{Clean: true, Run: "a1", Differed: "S"}},
		"it may be cut, and met nobody yet":   {is: func(r *record) { r.own = copies(mail("a", 990), false); r.unmeets("S") }, want: Ended{Clean: true, Run: "a1", Unmet: "S"}},
		"one left the group unheard, and no look came since": {is: func(r *record) {
			delete(r.met, "S")
			r.stopped = map[string]rosterThen{"S": {Group: mail("a", 990).group, Members: ids("a", "b", "c", "d")}}
		}, want: Ended{Clean: true, Run: "a1", Unmet: "S"}},
		"and the two met since": {is: func(r *record) {
			r.own = copies(mail("a", 990), false)
			r.parts(b, b.member, time.Now())
			r.levels(b, true, false, time.Now())
		}, want: Ended{Clean: true, Run: "a1"}},
	} {
		storeDir, mine := t.TempDir(), mail("a", 990)
		for _, stream := range append(c.dirs, "S") {
			if err := os.MkdirAll(filepath.Join(streamDir(storeDir, stream), blocksDir), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		w := &Watch{ns: ownCopy{&mine}, storeDir: storeDir, record: recordOf("a"), stopped: writesAll}
		w.record.runs[w.record.self] = run{server: "a1"}
		if c.is != nil {
			c.is(w.record)
		}
		if err := w.LeaveList()(); err != nil {
			t.Fatal(err)
		}
		if got := BeforeStart(t.Context(), storeDir, "a", nobody); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
		if got := BeforeStart(t.Context(), storeDir, "a", nobody); got != (Ended{}) {
			t.Errorf("%s: the start after that one: %+v, want one after a crash", name, got)
		}
	}
}

// A MAILBOX'S SET STAYS AS IT IS UNTIL ITS COPIES COUNT AS WHOLE, however often they are found alike at one look: a short leader makes the
// others like its own, and what the set still holds would go. A log's needs no more than the looks.
//
// Mutation: go by the looks alone; or by the others' copies alone, by this one's, or by those before a new leader is known to be whole.
func TestAMailboxsSetWaitsUntilItsCopiesCountAsWhole(t *testing.T) {
	t.Parallel()
	for kind, is := range kindsOfStream {
		for name, doubts := range map[string]func(r *record){
			"this one's hasn't met the others": func(r *record) { delete(r.met, "S") },
			"another one's may be cut down":    func(r *record) { r.cut[pair{"S", idOf("c")}] = cut{once: true} },
			"nobody knows if the leader is":    func(r *record) { r.led["S"] = &led{open: true, leader: idOf("b")} },
		} {
			if kind != "a mailbox" && name != "this one's hasn't met the others" {
				continue // Neither is noted of those.
			}
			m, own, _, _ := wholeSince(t, is)
			m.w.record.own = own
			doubts(m.w.record)
			looks(t, m, own, nil, noon.Add(lookEvery), noon.Add(2*lookEvery), noon.Add(3*lookEvery))
			if of, _ := m.w.wholes.sets.Of("S"); of.At.Equal(noon) != (kind == "a mailbox") {
				t.Errorf("%s, %s: the set is of %s", kind, name, of.At)
			}
			metSince(m)
			delete(m.w.record.led, "S")
			looks(t, m, own, nil, noon.Add(4*lookEvery), noon.Add(5*lookEvery))
			if of, _ := m.w.wholes.sets.Of("S"); !of.At.Equal(noon.Add(5 * lookEvery)) {
				t.Errorf("%s, %s: once all count as whole the set is of %s", kind, name, of.At)
			}
		}
	}
}
