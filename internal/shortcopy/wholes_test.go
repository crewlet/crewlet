package shortcopy

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// reads is member a's server whose stream S has a consumer for each of leaders, by name, that this one leads.
type reads struct {
	ownServer
	leaders map[string]string
}

func (r reads) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	s := server.StreamDetail{Name: "S"}
	for name, leads := range r.leaders {
		s.Consumer = append(s.Consumer, &server.ConsumerInfo{Name: name, Config: &server.ConsumerConfig{Durable: name}, Cluster: &server.ClusterInfo{Leader: leads}})
	}
	// ONE THAT KEEPS NOTHING, and is another at each look.
	s.Consumer = append(s.Consumer, &server.ConsumerInfo{Name: time.Now().String(), Config: &server.ConsumerConfig{AckPolicy: server.AckNone}})
	return &server.JSInfo{AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{s}}}}, nil
}

// wholeSince is member a, which keeps two blocks of stream S under storeDir, at a look at noon that found the three
// copies whole. is changes what a, b and c hold then.
func wholeSince(t *testing.T, is func(c *streamCopy)) (m *mender, own map[string]streamCopy, storeDir, msgs string) {
	t.Helper()
	storeDir, msgs = blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	of := func(name string) streamCopy {
		c := with(held(name, 200, 1, 200), func(c *streamCopy) { c.server, c.created = name+"1", noon.Add(-time.Hour) })
		if is != nil {
			is(&c)
		}
		return c
	}
	b := with(leader(of("b")), func(c *streamCopy) { c.ledFor = time.Hour })
	r, own := threeCopies(of("a"), b, of("c"), noon)
	m = menderOf(r, storeDir)
	m.w.ns = reads{leaders: map[string]string{"r": "b"}}
	m.w.LeaveFree(func() (int64, error) { return 0, nil })
	m.ends = before(200)
	m.renews(t.Context(), own, noon)
	if of, kept := m.w.wholes.sets.Of("S"); !kept || !of.At.Equal(noon) {
		t.Fatalf("premise: three whole copies leave the set %+v, kept %v", of, kept)
	}
	return m, own, storeDir, msgs
}

// hears has every other member of m's report again at now, as change leaves it.
func hears(m *mender, now time.Time, change func(member string, said *report)) {
	for _, name := range []string{"b", "c"} {
		said := m.w.record.said[idOf(name)]
		said.at = now
		if change != nil {
			change(name, &said)
		}
		m.w.record.said[idOf(name)] = said
	}
}

func inside(t *testing.T, dir string) []string {
	t.Helper()
	names, _, err := lastwhole.BlocksIn(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// THE SET IS RENEWED ONLY WHILE EVERY COPY IS THERE AND COUNTS AS WHOLE: made of anything less it would be a short copy's
// blocks that take the last whole one's place.
//
// Mutation: renew it by this member's own copy; by the counts of now alone; or without a member that is away.
func TestASetIsRenewedOnlyWhileEveryCopyIsWhole(t *testing.T) {
	t.Parallel()
	next := noon.Add(lookEvery)
	short := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.msgs, c.first = 100, 101 }) }
	for name, c := range map[string]struct {
		change func(r *record, own map[string]streamCopy, others func(change func(member string, said *report)))
		want   bool
	}{
		"all whole": {want: true},
		"one short": {change: func(_ *record, _ map[string]streamCopy, others func(func(string, *report))) {
			others(func(member string, said *report) {
				if member == "c" {
					said.copies = copies(short(said.copies["S"]), false)
				}
			})
		}},
		"this one short": {change: func(_ *record, own map[string]streamCopy, _ func(func(string, *report))) {
			own["S"] = short(own["S"])
		}},
		"one away": {change: func(_ *record, _ map[string]streamCopy, others func(func(string, *report))) {
			others(func(member string, said *report) {
				if member == "c" {
					said.at = noon
				}
			})
		}},
		"one that was away, not seen whole since": {change: func(r *record, _ map[string]streamCopy, _ func(func(string, *report))) {
			r.cut[pair{"S", idOf("c")}] = cut{}
		}},
		"this one after a crash, not proven yet": {change: func(r *record, _ map[string]streamCopy, _ func(func(string, *report))) {
			r.runs[r.self] = run{crashed: true}
		}},
	} {
		m, own, storeDir, msgs := wholeSince(t, nil)
		hears(m, next, nil)
		if c.change != nil {
			c.change(m.w.record, own, func(change func(string, *report)) { hears(m, next, change) })
		}
		if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
			t.Fatal(err)
		}
		m.ends.next()
		m.renews(t.Context(), own, next)
		of, _ := m.w.wholes.sets.Of("S")
		if got := of.At.Equal(next); got != c.want {
			t.Errorf("%s: renewed %v, want %v", name, got, c.want)
		}
		if got := inside(t, m.w.wholes.sets.Blocks("S")); slices.Contains(got, "1.blk") == c.want {
			t.Errorf("%s: the set holds %q", name, got)
		}
		if got, want := m.w.Kept().Streams, map[bool]int{true: 0, false: 1}[c.want]; got != want {
			t.Errorf("%s: %d streams have blocks that only this member keeps, want %d (%s)", name, got, want, storeDir)
		}
	}
}

// WHAT THE SERVER DROPPED GOES FROM THE SET ONLY WHERE IT IS KNOWN WHY, and else is set aside: a leader whose copy is short makes
// it drop what no other copy has, and by the next look all are alike.
//
// Mutation: go by the leader's name alone, or by the group; take a mailbox for a log; forget what a consumer's leader or
// a server's start was; or let every block go.
func TestWhatADroppedBlockHeldIsAccountedForOrKept(t *testing.T) {
	t.Parallel()
	next := noon.Add(lookEvery)
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	leads := func(name string, since time.Duration) func(m *mender) {
		return func(m *mender) {
			hears(m, next, func(member string, said *report) {
				said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.ledFor = since }), member == name)
			})
		}
	}
	for name, c := range map[string]struct {
		is     func(c *streamCopy)
		change func(m *mender)
		kept   bool
	}{
		"the same leader ever since":                       {},
		"another leader since":                             {change: leads("c", time.Second), kept: true},
		"another leader, by its own word from before then": {change: leads("c", lookEvery+time.Second), kept: true},
		"the same leader, elected again":                   {change: leads("b", time.Second), kept: true},
		"another stream of that name": {change: func(m *mender) {
			leads("c", time.Second)(m)
			hears(m, next, func(member string, said *report) {
				said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.group, c.created = "S-2", noon }), member == "c")
			})
		}},
		"a mailbox": {is: mailbox},
		"a mailbox, one consumer led by another": {is: mailbox, kept: true, change: func(m *mender) {
			m.w.ns = reads{leaders: map[string]string{"r": "c"}}
		}},
		"a mailbox, one consumer gone": {is: mailbox, kept: true, change: func(m *mender) { m.w.ns = reads{} }},
		"a mailbox, one server started since": {is: mailbox, kept: true, change: func(m *mender) {
			hears(m, next, func(member string, said *report) {
				said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.server = member + "2" }), member == "b")
			})
		}},
		"a mailbox where nothing waited, one server started since": {is: func(c *streamCopy) { c.dropsOnAcks, c.msgs, c.first = true, 0, 201 },
			change: func(m *mender) {
				hears(m, next, func(member string, said *report) {
					said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.server = member + "2" }), member == "b")
				})
			}},
		"a mailbox, by a run of this member that is new": {is: mailbox, kept: true, change: func(m *mender) { m.w.wholes = wholes{} }},
	} {
		m, own, storeDir, msgs := wholeSince(t, c.is)
		hears(m, next, nil)
		if c.change != nil {
			c.change(m)
		}
		if said := m.w.record.said[idOf("c")].copies["S"]; said.group == "S-2" {
			own["S"] = with(own["S"], func(c *streamCopy) { c.group, c.created = said.group, said.created })
		}
		if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
			t.Fatal(err)
		}
		m.ends.next()
		m.renews(t.Context(), own, next)
		aside, err := setAsideIn(storeDir, never, next)
		if err != nil || len(aside) > 1 || (len(aside) == 1) != c.kept {
			t.Errorf("%s: set aside are %+v (%v), want some %v", name, aside, err, c.kept)
			continue
		}
		if got := inside(t, m.w.wholes.sets.Blocks("S")); !slices.Equal(got, []string{"2.blk"}) {
			t.Errorf("%s: the set holds %q, want what the server has", name, got)
		}
		if !c.kept {
			continue
		}
		a := aside[0]
		if got := inside(t, filepath.Join(a.dir, blocksDir)); a.Outcome != outcomeUntold || a.Held == nil || a.Held.Messages != 200 || !slices.Equal(got, []string{"1.blk"}) {
			t.Errorf("%s: %q is set aside as %+v, want the dropped block and what the copy held", name, got, a)
		}
	}
}

// BLOCKS THAT NOBODY CAN TELL OF GO AS A SHORT COPY'S DO, after three whole days, but count as no try to make a copy anew, raise no
// alarm, and are told of in one sum. They go first where the volume runs out of room, as what the sets hold beside the server.
//
// Mutation: count them among the tries, or the old blocks of copies; keep them for good; keep them on a full volume, or have
// the sets go whole; or let a refill wait for the room they take.
func TestUntoldBlocksTakeNoRoomThatOthersNeed(t *testing.T) {
	t.Parallel()
	for name, full := range map[string]func(m *mender){
		"room enough":   nil,
		"a full volume": func(m *mender) { m.w.LeaveFree(func() (int64, error) { return 1 << 62, nil }) },
		"no room for a refill": func(m *mender) {
			if why := m.w.lacksRoom(streamCopy{bytes: 1 << 62}); why == "" {
				t.Error("premise: a refill finds room for any copy")
			}
		},
	} {
		m, own, storeDir, msgs := wholeSince(t, nil)
		next := noon.Add(lookEvery)
		hears(m, next, func(member string, said *report) {
			said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.ledFor = time.Second }), member == "c")
		})
		if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
			t.Fatal(err)
		}
		m.ends.next()
		m.renews(t.Context(), own, next)
		if err := os.Remove(filepath.Join(msgs, "2.blk")); err != nil { // While a member is away, from here on.
			t.Fatal(err)
		}
		if full != nil {
			full(m)
		}
		at := next.Add(3 * lookEvery)
		m.renews(t.Context(), own, at)
		if _, err := m.keep(t.Context(), own, at); err != nil {
			t.Fatal(err)
		}
		m.renews(t.Context(), own, at.Add(lookEvery))
		want := Kept{Streams: 1, Bytes: 6, Goes: at.Add(lookEvery).Add(keepFor),
			Dirs: []string{filepath.Join(storeDir, lastwhole.Dir), filepath.Join(storeDir, AsideDir)}}
		left := []string{"2.blk"}
		if full != nil {
			want, left = Kept{GivenUp: 1}, nil
		}
		if got := m.w.Kept(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: kept is %+v, want %+v", name, got, want)
		}
		if got := inside(t, m.w.wholes.sets.Blocks("S")); !slices.Equal(got, left) {
			t.Errorf("%s: the set holds %q, want %q", name, got, left)
		}
		if said, short := m.w.SetAside(), m.w.Short(); len(said)+len(short) > 0 {
			t.Errorf("%s: told of as a copy's old blocks %+v, or as short %+v", name, said, short)
		}
		aside, err := setAsideIn(storeDir, never, at)
		if err != nil || (len(aside) == 0) != (full != nil) {
			t.Fatalf("%s: set aside are %+v (%v)", name, aside, err)
		}
		if why := refusal(m.untold["S"], own["S"]); full == nil && (len(m.untold["S"]) != 1 || why != "") {
			t.Errorf("%s: %d untold, and a copy isn't made anew since %q", name, len(m.untold["S"]), cmp.Or(why, "nothing"))
		}
	}
}

// A SET KEEPS TO ITS STREAM while a member is away: one whose raft group got another name is found by that at the next start, and one
// whose stream is deleted goes, for nobody will ever see its copies whole.
//
// Mutation: leave either out; take a deleted stream for one that nobody answered for; or note nothing on the disk.
func TestASetFollowsItsStreamWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(own map[string]streamCopy)
		says   error
		group  string // What the set is of at the next start, none where it is gone.
	}{
		"nothing changed":            {group: "S-1"},
		"its group got another name": {change: func(own map[string]streamCopy) { own["S"] = with(own["S"], func(c *streamCopy) { c.group = "S-9" }) }, group: "S-9"},
		"deleted, and made anew": {change: func(own map[string]streamCopy) {
			own["S"] = with(own["S"], func(c *streamCopy) { c.group, c.created = "S-9", noon })
		}, group: "S-1"},
		"deleted":                     {change: func(own map[string]streamCopy) { delete(own, "S") }, says: jetstream.ErrStreamNotFound},
		"held no more, and no answer": {change: func(own map[string]streamCopy) { delete(own, "S") }, says: context.DeadlineExceeded, group: "S-1"},
	} {
		m, own, storeDir, _ := wholeSince(t, nil)
		m.w.streams = noStreams{err: c.says}
		next := noon.Add(lookEvery)
		hears(m, next, func(member string, said *report) {
			if said.copies = nil; member == "c" {
				said.at = noon
			}
		})
		if c.change != nil {
			c.change(own)
		}
		m.ends.next()
		m.renews(t.Context(), own, next)
		sets, err := lastwhole.Open(storeDir)
		if of, kept := sets.Of("S"); err != nil || of.Group != c.group || kept != (c.group != "") {
			t.Errorf("%s: the next start finds the set %+v, kept %v (%v), want one of group %q", name, of, kept, err, c.group)
		}
	}
}

// ONCE A MINUTE, though the watch looks every five seconds: a set is renewed, and the group asked whether a stream is there that
// nobody says anything of.
//
// Mutation: do either at every look.
func TestASetIsSeenToOnceAMinute(t *testing.T) {
	t.Parallel()
	m, own, _, _ := wholeSince(t, nil)
	asks := 0
	m.w.streams = askedStreams{asks: &asks}
	look := func(at time.Time, copies bool) lastwhole.Copy {
		hears(m, at, func(_ string, said *report) {
			if !copies {
				said.copies = nil
			}
		})
		m.ends.next()
		m.renews(t.Context(), own, at)
		of, _ := m.w.wholes.sets.Of("S")
		return of
	}
	if of := look(noon.Add(relookEvery), true); !of.At.Equal(noon) {
		t.Errorf("a set of %s is renewed at %s", noon, of.At)
	}
	if of := look(noon.Add(lookEvery), true); !of.At.Equal(noon.Add(lookEvery)) {
		t.Errorf("a minute later the set is still of %s", of.At)
	}
	delete(own, "S")
	for i, want := range []int{1, 1, 2} {
		at := noon.Add(2*lookEvery + []time.Duration{0, relookEvery, lookEvery}[i])
		if look(at, false); asks != want {
			t.Errorf("by %s the group was asked %d times whether the stream is there, want %d", at.Format(time.TimeOnly), asks, want)
		}
	}
}

// askedStreams counts how often it is asked for a stream, and refuses, which nobody asks again.
type askedStreams struct {
	jetstream.JetStream
	asks *int
}

func (s askedStreams) Stream(context.Context, string) (jetstream.Stream, error) {
	*s.asks++
	return nil, errors.New("refused")
}

// A STREAM THAT THIS MEMBER HOLDS NO MORE leaves no set, whoever holds it now, and one that is deleted neither.
//
// Mutation: go by this member's own copies for which sets there are.
func TestASetGoesWithTheCopy(t *testing.T) {
	t.Parallel()
	m, own, storeDir, msgs := wholeSince(t, nil)
	next := noon.Add(lookEvery)
	delete(own, "S")
	hears(m, next, func(member string, said *report) {
		said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.members, c.copies = ids("b", "c"), 2 }), member == "b")
	})
	if err := os.RemoveAll(filepath.Dir(msgs)); err != nil {
		t.Fatal(err)
	}
	m.ends.next()
	m.renews(t.Context(), own, next)
	if aside, err := setAsideIn(storeDir, never, next); err != nil || len(aside) > 0 {
		t.Errorf("set aside are %+v (%v), want nothing under the leader of then", aside, err)
	}
	if got := m.w.wholes.sets.Streams(); len(got) > 0 {
		t.Errorf("there are sets of %q, want none", got)
	}
	if _, err := os.Stat(filepath.Join(storeDir, lastwhole.Dir)); !os.IsNotExist(err) {
		t.Errorf("%s is still there (%v)", lastwhole.Dir, err)
	}
}

// EVERY MEMBER KEEPS ITS SETS RENEWED, one that refills nothing too, as in a maintenance mode, which lasts for as long as
// somebody works.
//
// Mutation: renew them beside the refiller alone, or beside what stands in for it.
func TestEveryMemberRenewsItsSets(t *testing.T) {
	t.Parallel()
	whole := with(held("a", 266, 1, 266), func(c *streamCopy) { c.copies = 3 })
	for name, refills := range map[string]bool{"one that refills": true, "one that refills nothing": false} {
		storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
		synctest.Test(t, func(t *testing.T) {
			w := answering(t, func(time.Duration) streamCopy { return whole }, func(time.Duration) map[string]report {
				return map[string]report{"b": {copies: copies(with(whole, func(c *streamCopy) { c.member = idOf("b") }), true)},
					"c": {copies: copies(with(whole, func(c *streamCopy) { c.member = idOf("c") }), false)}}
			})
			w.storeDir = storeDir
			if refills {
				w.Refill(t.Context(), 0)
				defer func() { w.stopMending(); w.mending.Wait() }()
			} else {
				go w.tidy(t.Context())
			}
			for range 3 * lookEvery / relookEvery {
				w.askEveryone() // As the watch does by itself, which doesn't run here.
				time.Sleep(relookEvery)
			}
			synctest.Wait()
		})
		sets, err := lastwhole.Open(storeDir)
		if err != nil {
			t.Fatal(err)
		}
		if got := inside(t, sets.Blocks("S")); !slices.Equal(got, []string{"1.blk", "2.blk"}) {
			t.Errorf("%s: the set of its stream holds %q, want both blocks", name, got)
		}
	}
}

// A MEMBER THAT RUNS ALONE FROM NOW ON has nobody to be compared with, so its sets go, but not one that holds what its
// server no longer does: that may be the only copy left of it.
//
// Mutation: keep every set, or none.
func TestAMemberAloneKeepsOnlyWhatItsServerLacks(t *testing.T) {
	t.Parallel()
	for name, drops := range map[string]bool{"its server has all": false, "its server dropped a block": true} {
		_, _, storeDir, msgs := wholeSince(t, nil)
		if drops {
			if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
				t.Fatal(err)
			}
		}
		if err := Forget(storeDir); err != nil {
			t.Fatal(err)
		}
		sets, err := lastwhole.Open(storeDir)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := len(inside(t, sets.Blocks("S"))), map[bool]int{true: 2, false: 0}[drops]; got != want {
			t.Errorf("%s: its set keeps %d blocks, want %d", name, got, want)
		}
	}
}
