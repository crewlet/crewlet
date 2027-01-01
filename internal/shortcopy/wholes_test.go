package shortcopy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// reads is member a's server whose stream S has a consumer for each of leaders, by name, that this one leads.
type reads struct {
	ownServer
	leaders map[string]string
}

func (reads) Name() string { return "a" }

func (r reads) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	s := server.StreamDetail{Name: "S"}
	for name, leads := range r.leaders {
		s.Consumer = append(s.Consumer, &server.ConsumerInfo{Name: name, Config: &server.ConsumerConfig{Durable: name}, Cluster: &server.ClusterInfo{Leader: leads}})
	}
	// ONE THAT KEEPS NOTHING, and is another at each look.
	s.Consumer = append(s.Consumer, &server.ConsumerInfo{Name: time.Now().String(), Config: &server.ConsumerConfig{AckPolicy: server.AckNone}})
	return &server.JSInfo{AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{s}}}}, nil
}

// wholeSince is member a, which keeps two blocks of stream S under storeDir, at the second look, at noon, that found the
// three copies whole. is changes what a, b and c hold then.
func wholeSince(t *testing.T, is func(c *streamCopy)) (m *mender, own map[string]streamCopy, storeDir, msgs string) {
	t.Helper()
	m, own, storeDir, msgs = lookedAt(t, is)
	if of, kept := m.w.wholes.sets.Of("S"); !kept || !of.At.Equal(noon) {
		t.Fatalf("premise: three whole copies leave the set %+v, kept %v", of, kept)
	}
	return m, own, storeDir, msgs
}

// lookedAt is that member after those two looks, whatever they found.
func lookedAt(t *testing.T, is func(c *streamCopy)) (m *mender, own map[string]streamCopy, storeDir, msgs string) {
	t.Helper()
	storeDir, msgs = blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	of := func(name string) streamCopy {
		c := with(held(name, 200, 1, 200), func(c *streamCopy) { c.server, c.created = name+"1", noon.Add(-time.Hour) })
		if is != nil {
			is(&c)
		}
		return c
	}
	b := with(leader(of("b")), func(c *streamCopy) { c.ledSince = noon.Add(-time.Hour) })
	first := noon.Add(-lookEvery)
	r, own := threeCopies(of("a"), b, of("c"), first)
	m = menderOf(r, storeDir)
	r.runs[r.self] = run{server: "a1"}
	m.w.ns = reads{leaders: map[string]string{"r": "b"}}
	m.w.LeaveFree(func() (int64, error) { return 0, nil })
	m.ends = before(200)
	hears(m, first, nil)
	m.renews(t.Context(), own, first)
	hears(m, noon, nil)
	m.renews(t.Context(), own, noon)
	return m, own, storeDir, msgs
}

// looks has m look at each of ats, the others having answered just then, as change leaves them.
func looks(t *testing.T, m *mender, own map[string]streamCopy, change func(member string, said *report), ats ...time.Time) {
	t.Helper()
	for _, at := range ats {
		hears(m, at, change)
		m.ends.next()
		m.renews(t.Context(), own, at)
	}
}

// ledBy is the answers of others once name leads their copies of S, elected at since on the start of its server that has the
// id server, or on the one it had where that is empty.
func ledBy(name, server string, since time.Time) func(member string, said *report) {
	return func(member string, said *report) {
		said.copies = copies(with(said.copies["S"], func(c *streamCopy) {
			if c.ledSince = since; member == name && server != "" {
				c.server = server
			}
		}), member == name)
	}
}

// inDoubt marks the set of S as one of which a copy may have lost messages since.
func inDoubt(t *testing.T, m *mender) {
	t.Helper()
	of, kept := m.w.wholes.sets.Of("S")
	if !kept {
		t.Fatal("premise: there is no set")
	}
	m.w.wholes.sets.Follow("S", of.Runs, true, false)
}

// hears has every other member of m's report again at now, as change leaves it. One on another start says of no clean stop before
// that, unless its run is there already.
func hears(m *mender, now time.Time, change func(member string, said *report)) {
	for _, name := range []string{"b", "c"} {
		said := m.w.record.said[idOf(name)]
		said.at = now
		if change != nil {
			change(name, &said)
		}
		if c, holds := said.copies["S"]; holds {
			said.server = c.server // One answer has both.
		}
		if m.w.record.runs[idOf(name)].server != said.server {
			m.w.record.runs[idOf(name)] = run{server: said.server}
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
// blocks that take the last whole one's place. So does one that its broker no longer writes, however full: it takes nothing until that
// member starts again.
//
// Mutation: renew it by this member's own copy; by the counts of now alone; without a member that is away; or whether or not it is written.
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
		"one no longer written, as full as the others": {change: func(_ *record, _ map[string]streamCopy, others func(func(string, *report))) {
			others(func(member string, said *report) {
				if member == "c" {
					said.copies = copies(stopped(said.copies["S"]), false)
				}
			})
		}},
		"this one no longer written": {change: func(_ *record, own map[string]streamCopy, _ func(func(string, *report))) {
			own["S"] = stopped(own["S"])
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

// A MAILBOX'S COPY WITHOUT ITS FIRST LETTERS IS NO WHOLE ONE, whoever's it is, for as long as nobody reads them. Of
// letters that stay unread none is gone by the log, nor left out by a member that caught up.
//
// Mutation: take a mailbox's copy that begins later by what it lacks for a whole one.
func TestAMailboxWithoutItsFirstLettersIsNotKept(t *testing.T) {
	t.Parallel()
	for late, kept := range map[string]bool{"": true, "a": false, "b": false, "c": false} {
		m, own, _, _ := lookedAt(t, func(c *streamCopy) {
			if c.dropsOnAcks = true; c.member == idOf(late) {
				c.msgs, c.first = 195, 6
			}
		})
		for i := range 10 {
			looks(t, m, own, nil, noon.Add(time.Duration(i+1)*lookEvery))
		}
		if _, got := m.w.wholes.sets.Of("S"); got != kept {
			t.Errorf("the first letters are missing at %q: a whole copy is kept %t, want %t", late, got, kept)
		}
	}
}

// WHAT THE SERVER DROPPED GOES FROM THE SET ONLY WHERE IT IS KNOWN WHY, and else is set aside: a leader whose copy is short makes
// it drop what no other copy has, and by the next look all are alike.
//
// NO CLOCK SAYS WHO LED, neither the leader's, which its host may have set on since, nor this member's, which may have been set
// back: a new lead of the same member would pass for the old one.
//
// Mutation: go by the leader's name alone, by its server's start alone, or by how long it has led; go by the group; take a
// mailbox for a log; forget what a consumer's leader or a server's start was; or let every block go.
//
// ALL WITH A COPY IN DOUBT, for else nothing is ([TestAnOrdinaryRestartSetsNothingAside]).
func TestWhatADroppedBlockHeldIsAccountedForOrKept(t *testing.T) {
	t.Parallel()
	next, led := noon.Add(lookEvery), noon.Add(-time.Hour)
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	leads := func(name, server string, since time.Time) func(m *mender) {
		return func(m *mender) { hears(m, next, ledBy(name, server, since)) }
	}
	for name, c := range map[string]struct {
		is     func(c *streamCopy)
		change func(m *mender)
		kept   bool
	}{
		"the same leader ever since":                       {},
		"another leader since":                             {change: leads("c", "", next.Add(-time.Second)), kept: true},
		"another leader, by its own word from before then": {change: leads("c", "", led), kept: true},
		"the same leader, elected again":                   {change: leads("b", "", next.Add(-time.Second)), kept: true},
		"elected again before the last look, by the clock of this member, which was set back": {change: leads("b", "", noon.Add(-time.Second)), kept: true},
		"elected again on a new start, whose clock was set back to the old lead":              {change: leads("b", "b2", led), kept: true},
		"another stream of that name": {change: func(m *mender) {
			leads("c", "", next.Add(-time.Second))(m)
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
		"a mailbox where nothing waited, though a copy was found short": {is: func(c *streamCopy) { c.dropsOnAcks, c.msgs, c.first = true, 0, 201 },
			change: func(m *mender) { m.w.record.strays(pair{"S", idOf("c")}, true, noon) }},
		"a mailbox, by a run of this member that is new": {is: mailbox, kept: true, change: func(m *mender) { m.w.wholes = wholes{} }},
	} {
		m, own, storeDir, msgs := wholeSince(t, c.is)
		inDoubt(t, m)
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
		looks(t, m, own, nil, next, next.Add(lookEvery)) // Two, for a server that started since.
		aside, err := setAsideIn(storeDir, nil, never, next)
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
// alarm, and are told of in one sum. They go first where the volume runs out of room, as what the sets hold beside the server, so
// what a start sizes by the free room has both in it.
//
// Mutation: count them among the tries, or the old blocks of copies; keep them for good; keep them on a full volume; let a
// refill wait for the room they take; or leave them out of what a start counts.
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
		inDoubt(t, m)
		next := noon.Add(lookEvery)
		hears(m, next, ledBy("c", "", next.Add(-time.Second)))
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
		if got := m.w.Kept().Streams; got > 0 && full != nil {
			t.Errorf("%s: the look that let all go has %d streams in the report still", name, got)
		}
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
		if got, err := KeptBeside(storeDir); err != nil || got != want.Bytes {
			t.Errorf("%s: a start counts %d bytes that will give way (%v), want %d", name, got, err, want.Bytes)
		}
		if got := inside(t, m.w.wholes.sets.Blocks("S")); !slices.Equal(got, left) {
			t.Errorf("%s: the set holds %q, want %q", name, got, left)
		}
		if said, short := m.w.SetAside(), m.w.Short(); len(said)+len(short) > 0 {
			t.Errorf("%s: told of as a copy's old blocks %+v, or as short %+v", name, said, short)
		}
		aside, err := setAsideIn(storeDir, nil, never, at)
		if err != nil || (len(aside) == 0) != (full != nil) {
			t.Fatalf("%s: set aside are %+v (%v)", name, aside, err)
		}
		if why := refusal(m.untold["S"], own["S"]); full == nil && (len(m.untold["S"]) != 1 || why != "") {
			t.Errorf("%s: %d untold, and a copy isn't made anew since %q", name, len(m.untold["S"]), cmp.Or(why, "nothing"))
		}
	}
}

// A START EMPTIES A SHORT COPY AFTER ORDINARY RESTARTS OF ITS LEADER TOO. Each restart leaves the blocks that the bucket's members
// compacted meanwhile set aside, and none of them is a refill that came out short, however many there are. They stay beside the old copy.
//
// Mutation: count them among the tries.
func TestAStartEmptiesACopyAfterOrdinaryRestarts(t *testing.T) {
	t.Parallel()
	m, own, storeDir, msgs := wholeSince(t, func(c *streamCopy) { c.replaces = true })
	at := noon
	for i, restart := range []struct{ of, leads string }{{"b", "c"}, {"c", "b"}} {
		at = at.Add(lookEvery)
		old, written := filepath.Join(msgs, fmt.Sprintf("%d.blk", i+1)), filepath.Join(msgs, fmt.Sprintf("%d.blk", i+3))
		if err := errors.Join(os.Remove(old), os.WriteFile(written, []byte("new"), 0o600)); err != nil {
			t.Fatal(err)
		}
		since, wrote := at.Add(-time.Second), func(c *streamCopy) { c.last += 100 }
		own["S"] = with(own["S"], wrote)
		looks(t, m, own, func(member string, said *report) {
			said.copies = copies(with(said.copies["S"], func(c *streamCopy) {
				if wrote(c); member == restart.of {
					c.server = fmt.Sprintf("%s%d", member, i+2)
				}
				c.ledSince = since
			}), member == restart.leads)
		}, at)
		at = at.Add(lookEvery)
		looks(t, m, own, nil, at)
		if kept, err := setAsideIn(storeDir, nil, never, at); err != nil || len(kept) != i+1 {
			t.Fatalf("premise: after %d restarts of the leader set aside are %+v (%v)", i+1, kept, err)
		}
	}
	if err := os.Remove(filepath.Join(msgs, "3.blk")); err != nil { // While this member is stopped.
		t.Fatal(err)
	}
	kept, err := setAsideIn(storeDir, nil, never, at)
	if err != nil {
		t.Fatal(err)
	}
	left := fill(storeDir, idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}, kept,
		map[string]found{"S": {may: true, leader: leader(held("b", 200, 1, 400))}}, at.Add(lookEvery))
	if len(left) > 0 || there(msgs) {
		t.Errorf("left short: %+v; its blocks are still there: %t", left, there(msgs))
	}
	if now, err := setAsideIn(storeDir, nil, never, at.Add(lookEvery)); err != nil || len(now) != 3 {
		t.Errorf("set aside are %+v (%v), want the emptied copy beside the two", now, err)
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

// THAT A SET WENT WITH ITS STREAM IS SAID: a member that is started into another cluster by mistake drops each stream that one
// doesn't know, and what it kept of them may have been the last there was.
//
// Mutation: drop it without a word; or say it where nobody can tell.
//
//nolint:paralleltest // It reads the log, which is one for the whole process.
func TestThatASetWentWithItsStreamIsSaid(t *testing.T) {
	for name, c := range map[string]struct {
		says error
		want int
	}{"no such stream": {jetstream.ErrStreamNotFound, 1}, "it can't be told": {errors.New("refused"), 0}} {
		lines := &logLines{}
		logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
		t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
		m, own, _, _ := wholeSince(t, nil)
		m.w.streams = noStreams{err: c.says}
		delete(own, "S")
		looks(t, m, own, func(_ string, said *report) { said.copies = nil }, noon.Add(lookEvery), noon.Add(2*lookEvery))
		if said := strings.Count(lines.buf.String(), `"whole_copies_dropped"`); said != c.want {
			t.Errorf("%s: two looks say %d times that what was kept is gone, want %d", name, said, c.want)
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
	m.w.streams = askedStreams{noStreams{err: errors.New("refused")}, &asks}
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
	noStreams
	asks *int
}

func (s askedStreams) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	*s.asks++
	return s.noStreams.RequestWithContext(ctx, subject, body)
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
	looks(t, m, own, nil, next.Add(lookEvery)) // By others than those of before, so it takes a second one.
	if aside, err := setAsideIn(storeDir, nil, never, next); err != nil || len(aside) > 0 {
		t.Errorf("set aside are %+v (%v), want nothing under the leader of then", aside, err)
	}
	if got := m.w.wholes.sets.Streams(); len(got) > 0 {
		t.Errorf("there are sets of %q, want none", got)
	}
	if _, err := os.Stat(filepath.Join(storeDir, lastwhole.Dir)); !os.IsNotExist(err) {
		t.Errorf("%s is still there (%v)", lastwhole.Dir, err)
	}
}

// wholeOnThree is member a's watch, under storeDir, over a stream whose copies on a, b and c are alike.
//
//fixedwait:bubble
func wholeOnThree(t *testing.T, storeDir string) *Watch {
	t.Helper()
	whole := with(held("a", 266, 1, 266), func(c *streamCopy) { c.copies = 3 })
	of := func(name string) streamCopy { return with(whole, func(c *streamCopy) { c.member = idOf(name) }) }
	w := answering(t, func(time.Duration) streamCopy { return whole }, func(time.Duration) map[string]report {
		return map[string]report{"b": {copies: copies(of("b"), true)}, "c": {copies: copies(of("c"), false)}}
	})
	w.storeDir = storeDir
	return w
}

// EVERY MEMBER KEEPS ITS SETS RENEWED FROM ITS BROKER'S START ON, though its engine has it refill only once it has started, which
// can take long. ONE LOOP DOES THAT AT A TIME, since nothing guards the sets against a second.
//
// Mutation: renew them only where it refills; or leave the first loop running beside the one that refills.
func TestEveryMemberRenewsItsSets(t *testing.T) {
	t.Parallel()
	for name, refills := range map[string]bool{"once it refills": true, "while its engine starts": false} {
		storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
		synctest.Test(t, func(t *testing.T) {
			w := wholeOnThree(t, storeDir)
			defer func() { w.stopMending(); w.mending.Wait() }()
			if w.mends(t.Context(), false); refills {
				w.Refill(t.Context(), 0)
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

// THE LOOP THAT REFILLS WAITS FOR THE LOOK THAT IS GOING ON, for two at once would write the same sets, which nothing guards. Here
// that look takes longer than the time between two.
//
// Mutation: begin it without that wait (`w.mending.Wait()` in [Watch.mends]).
func TestTheRefillerWaitsForTheLookThatGoesOn(t *testing.T) {
	t.Parallel()
	storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	synctest.Test(t, func(t *testing.T) {
		w := wholeOnThree(t, storeDir)
		var looks atomic.Int32
		began := make(chan struct{}, 1)
		w.LeaveFree(func() (int64, error) { // Asked in the middle of a look.
			if looks.Add(1) > 1 {
				t.Error("two looks go on at once")
			}
			defer looks.Add(-1)
			select {
			case began <- struct{}{}:
			default:
			}
			time.Sleep(2 * relookEvery)
			return 0, nil
		})
		defer func() { w.stopMending(); w.mending.Wait() }()
		w.mends(t.Context(), false)
		<-began
		w.Refill(t.Context(), 0)
		if looks.Load() > 0 {
			t.Error("the loop that refills began while a look of the first one went on")
		}
		time.Sleep(2 * lookEvery)
		synctest.Wait()
	})
}

// asideAs sets blocks of stream aside that became that.
func asideAs(t *testing.T, storeDir, stream string, became outcome, blocks map[string]string) {
	t.Helper()
	a := known{Stream: stream, Group: "G"}.aside(storeDir, noon)
	a.Outcome = became
	err := os.MkdirAll(filepath.Join(a.dir, blocksDir), 0o700)
	for name, body := range blocks {
		a.Bytes += int64(len(body))
		err = errors.Join(err, os.WriteFile(filepath.Join(a.dir, blocksDir, name), []byte(body), 0o600))
	}
	if err = errors.Join(err, a.note()); err != nil {
		t.Fatal(err)
	}
}

// ONE LOOK THAT CALLS A SHORT COPY WHOLE STARTS NOTHING: what a set is renewed as is what the next look judges by, so once the wrong
// one has the short copy's new start in it, whatever its leader has the server drop later counts as accounted for. That takes two
// whole looks a minute apart, with nobody started, cut off or found short in between. A MAILBOX'S SHORT COPY IS ONE THAT NO COUNT
// CALLS SHORT, so there a look that shows the loss begins them anew, and one by answers from before it isn't the first.
//
// Mutation: renew at the first whole look; count from one before a member's start, or before it was cut off, or from a wrong one
// though a copy was found short or a loss shown since, or by answers from before that; or have a look that can't tell begin anew.
func TestTwoWholeLooksAMinuteApartRenewASet(t *testing.T) {
	t.Parallel()
	const c = "c"
	started := func(member string, said *report) {
		if member == c {
			said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.server = "c2" }), false)
		}
	}
	cutOff := func(member string, said *report) {
		if member == c {
			said.since = noon.Add(lookEvery)
		}
	}
	word := func(is fullness) func(m *mender) {
		return func(m *mender) { m.w.record.weighed(pair{"S", idOf(c)}, is, lack{}) }
	}
	// The look at c's copy, which held fewer, ends so long after noon: behind two entries it lacks something, or nobody could tell in time.
	ends := func(after time.Duration, shown bool) func(m *mender) {
		return func(m *mender) {
			r, p, now := m.w.record, pair{"S", idOf(c)}, noon.Add(after)
			if shown {
				r.parts(p, p.member, now)
				r.levels(p, false, place{1, 2000}, now)
				r.levels(p, false, place{1, 2001}, now)
			} else {
				r.parts(p, p.member, now.Add(-closeFor-2*closeGap))
				r.givesUp(now)
			}
			if _, strayed := r.strayed["S"]; !strayed || r.saysShort("S") {
				t.Errorf("premise: the look is over %t, and a count calls the copy short %t", strayed, r.saysShort("S"))
			}
		}
	}
	type step struct {
		after   time.Duration // Of noon, when the set was renewed last.
		says    func(member string, said *report)
		change  func(m *mender)
		renewed bool
	}
	for name, steps := range map[string][]step{
		"nobody started":        {{after: lookEvery, renewed: true}},
		"a minute isn't over":   {{after: lookEvery - relookEvery}},
		"one started since":     {{after: lookEvery, says: started}, {after: 2*lookEvery - relookEvery}, {after: 2 * lookEvery, renewed: true}},
		"one was cut off since": {{after: lookEvery, says: cutOff}, {after: 2*lookEvery - relookEvery}, {after: 2 * lookEvery, renewed: true}},
		"found short in between": {{after: lookEvery, says: started}, {after: lookEvery + relookEvery, change: word(copyLacking)},
			{after: 2 * lookEvery, change: word(copyWhole)}, {after: 3*lookEvery - relookEvery}, {after: 3 * lookEvery, renewed: true}},
		"nobody can tell in between": {{after: lookEvery, says: started}, {after: lookEvery + relookEvery, change: word(copyUnseen)},
			{after: 2 * lookEvery, change: word(copyWhole), renewed: true}},
		"a loss shown in between": {{after: lookEvery / 2, change: ends(lookEvery/2, true)}, {after: lookEvery},
			{after: 2*lookEvery - relookEvery}, {after: 2 * lookEvery, renewed: true}},
		"a loss shown after the first one's answers": {{after: relookEvery, change: ends(0, true)},
			{after: lookEvery + relookEvery}, {after: 2*lookEvery + relookEvery, renewed: true}},
		"a look in between given up": {{after: lookEvery / 2, change: ends(lookEvery/2, false)}, {after: lookEvery, renewed: true}},
	} {
		m, own, _, _ := wholeSince(t, func(c *streamCopy) { c.dropsOnAcks = true })
		for _, s := range steps {
			if s.change != nil {
				s.change(m)
			}
			at := noon.Add(s.after)
			looks(t, m, own, s.says, at)
			if of, _ := m.w.wholes.sets.Of("S"); of.At.Equal(at) != s.renewed {
				t.Errorf("%s: %s after the last renewal the set is of %s, want it renewed then: %v", name, s.after, of.At.Format(time.TimeOnly), s.renewed)
			}
		}
	}
}

// A WRONG LOOK LOSES NOTHING: c comes back without half of the letters and is called whole once, then has the others drop them by
// leading the reader, and by the next look all are alike.
//
// Mutation: renew at the first whole look.
func TestWhatAWrongLookLetPassIsSetAside(t *testing.T) {
	t.Parallel()
	for name, reader := range map[string]string{"c leads the reader all along": "c", "b leads it again at the end": "b"} {
		m, own, storeDir, msgs := wholeSince(t, func(c *streamCopy) { c.dropsOnAcks = true })
		holds := func(all, itsOwn uint64) func(string, *report) {
			own["S"] = with(own["S"], func(c *streamCopy) { c.msgs, c.first = all, 201-all })
			return func(member string, said *report) {
				said.copies = copies(with(said.copies["S"], func(c *streamCopy) {
					c.msgs, c.first = all, 201-all
					if member == "c" {
						c.server, c.msgs, c.first = "c2", itsOwn, 201-itsOwn
					}
				}), member == "b")
			}
		}
		m.w.ns = reads{leaders: map[string]string{"r": reader}}
		looks(t, m, own, holds(200, 200), noon.Add(lookEvery)) // The wrong one.
		m.w.ns = reads{leaders: map[string]string{"r": "c"}}
		looks(t, m, own, holds(200, 100), noon.Add(lookEvery+relookEvery))
		if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
			t.Fatal(err)
		}
		m.w.ns = reads{leaders: map[string]string{"r": reader}}
		looks(t, m, own, holds(100, 100), noon.Add(2*lookEvery), noon.Add(3*lookEvery), noon.Add(4*lookEvery))
		aside, err := setAsideIn(storeDir, nil, never, noon)
		if err != nil || len(aside) != 2 || aside[0].Gap || !aside[1].Gap {
			t.Fatalf("%s: set aside are %+v (%v), want the block with the letters that c lacked, and beside it what may have some", name, aside, err)
		}
		if got := inside(t, filepath.Join(aside[0].dir, blocksDir)); !slices.Equal(got, []string{"1.blk"}) {
			t.Errorf("%s: set aside are the blocks %q", name, got)
		}
	}
}

// BLOCKS THAT CAN'T BE SET ASIDE STAY IN THE SET, all of them where only some can't, and the look they are of stays its look: the next
// one tries again.
//
// Mutation: renew the set all the same; or leave behind what was set aside before one failed.
func TestBlocksThatCantBeSetAsideStay(t *testing.T) {
	t.Parallel()
	next := noon.Add(lookEvery)
	for name, inTheWay := range map[string]string{"none can": "", "the second part can't": filepath.Join("S", next.Add(time.Millisecond).Format("20060102T150405.000Z"), "file")} {
		m, own, storeDir, msgs := wholeSince(t, nil)
		inDoubt(t, m)
		at := filepath.Join(storeDir, AsideDir, inTheWay)
		if err := errors.Join(os.Remove(filepath.Join(msgs, "1.blk")), os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		fewer := func(member string, said *report) {
			ledBy("c", "", next.Add(-time.Second))(member, said)
			said.copies = copies(with(said.copies["S"], func(c *streamCopy) { c.msgs, c.first = 100, 101 }), member == "c")
		}
		own["S"] = with(own["S"], func(c *streamCopy) { c.msgs, c.first = 100, 101 })
		looks(t, m, own, fewer, next)
		if of, _ := m.w.wholes.sets.Of("S"); !of.At.Equal(noon) || !slices.Contains(inside(t, m.w.wholes.sets.Blocks("S")), "1.blk") {
			t.Errorf("%s: with nowhere to set it aside the set has %q as of %s, want the dropped block still, of noon", name, inside(t, m.w.wholes.sets.Blocks("S")), of.At)
		}
		if aside, _ := untoldIn(storeDir); len(aside) > 0 {
			t.Errorf("%s: a look that failed leaves %+v set aside", name, aside)
		}
		if err := os.RemoveAll(filepath.Join(storeDir, AsideDir)); err != nil {
			t.Fatal(err)
		}
		looks(t, m, own, nil, next.Add(relookEvery))
		if aside, err := untoldIn(storeDir); err != nil || len(aside) != 2 {
			t.Errorf("%s: once there is a place, set aside are %+v (%v), want the block, and what may have lost messages", name, aside, err)
		}
	}
}

// A STREAM OF ONE COPY GETS NO SET: nobody can cut it down to a shorter one, and the files would only take room.
//
// Mutation: make one of every whole copy.
func TestAStreamOfOneCopyGetsNoSet(t *testing.T) {
	t.Parallel()
	storeDir, _ := blocksOf(t, "S", map[string]string{"1.blk": "one"})
	r := recordOf("a")
	own := map[string]streamCopy{"S": with(leader(held("a", 200, 1, 200)), func(c *streamCopy) { c.members, c.copies = ids("a"), 1 })}
	r.look(own, nil, noon)
	m := menderOf(r, storeDir)
	m.ends = before(200)
	m.w.LeaveFree(func() (int64, error) { return 0, nil })
	looks(t, m, own, nil, noon, noon.Add(lookEvery), noon.Add(2*lookEvery))
	if m.w.wholes.at["S"].IsZero() {
		t.Fatal("premise: the stream's one copy isn't seen whole")
	}
	if got := m.w.wholes.sets.Streams(); len(got) > 0 {
		t.Errorf("there are sets of %q, want none", got)
	}
}

// A SET GOES ONCE ITS MAILBOX KEEPS ONE COPY ALONE, after a start of its member too: that copy has no other to meet, and nobody would
// ever drop what the set still holds of letters read long ago. One that is alone for now keeps it.
//
// Mutations: have the only copy meet the others as well; or take one of a group for it, whose others are refilled or not named now.
func TestAMailboxLeftWithOneCopyDropsItsSet(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		is   func(c *streamCopy)
		goes bool
	}{
		"it keeps one copy":           {func(c *streamCopy) { c.copies = 1 }, true},
		"the other one is refilled":   {func(c *streamCopy) { c.copies, c.lowered = 1, true }, false},
		"its server names nobody now": {func(c *streamCopy) { c.copies = 3 }, false},
	} {
		m, own, _, _ := wholeSince(t, func(c *streamCopy) { c.dropsOnAcks, c.place = true, place{1, 200} })
		delete(m.w.record.met, "S") // As after a start.
		own["S"] = with(leader(own["S"]), func(is *streamCopy) { is.members = ids("a"); c.is(is) })
		m.w.record.own = own
		if meets := m.w.record.meetsAll("S"); meets == c.goes {
			t.Errorf("%s: it is still to meet the others: %v, want %v", name, meets, !c.goes)
		}
		none := func(_ string, said *report) { said.copies = map[string]streamCopy{} }
		looks(t, m, own, none, noon.Add(lookEvery), noon.Add(2*lookEvery), noon.Add(3*lookEvery))
		if _, kept := m.w.wholes.sets.Of("S"); kept == c.goes {
			t.Errorf("%s: its set is kept: %v, want %v", name, kept, !c.goes)
		}
	}
}

// OF WHICH STREAMS SOMETHING IS KEPT BESIDE THE SERVER'S OWN FILES is known by the directories, also where nobody can read any more what was noted
// of them. And all of it goes from a store whose streams are gone.
//
// Mutations: take a file for a stream; name none that was set aside; leave what was kept of whole copies, what was set aside or what the last run said.
func TestWhatIsKeptBesideIsNamedByItsDirectoriesAndGoesWithTheStreams(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	if streams, err := StreamsBeside(storeDir); err != nil || len(streams) > 0 {
		t.Errorf("a store without any keeps something of %q beside it (%v)", streams, err)
	}
	for _, dir := range []string{filepath.Join(lastwhole.Dir, "B", blocksDir), filepath.Join(AsideDir, "A", "20261230T000000.000Z", blocksDir),
		filepath.Join(AsideDir, "B", "20261230T000000.000Z", blocksDir)} {
		if err := os.MkdirAll(filepath.Join(storeDir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(lastwhole.Dir, noteFile), filepath.Join(AsideDir, "A", "20261230T000000.000Z", noteFile), looksFile, listFile, thenFile, knownFile, aloneFile} {
		if err := os.WriteFile(filepath.Join(storeDir, file), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if streams, err := StreamsBeside(storeDir); err != nil || !slices.Equal(streams, []string{"A", "B"}) {
		t.Errorf("it keeps something of %q beside it (%v), want A and B", streams, err)
	}
	if err := Forget(storeDir); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(storeDir); err != nil || len(left) > 0 {
		t.Errorf("once its streams are gone it still keeps %v (%v)", left, err)
	}
}

// WHAT IS KEPT GOES BY THE FIGURES OF NOW, though both change while the engine runs: what the others need of the volume is asked for once a minute,
// and a stream takes what it holds, however much or little it may hold.
//
// Mutation: ask what the others need once; or count the most that a stream may hold.
func TestWhatIsKeptGoesByTheFiguresOfNow(t *testing.T) {
	t.Parallel()
	both := []string{"1.blk", "2.blk"}
	for name, c := range map[string]struct {
		needs   int64
		ceiling int64
		want    []string
	}{
		"nothing changed":                     {want: both},
		"the others need all of it now":       {needs: 1 << 62},
		"the stream may hold next to nothing": {ceiling: 1, want: both},
		"the stream may hold far more":        {ceiling: 1 << 62, want: both},
	} {
		m, own, storeDir, _ := wholeSince(t, nil)
		needs := int64(0)
		m.w.LeaveFree(func() (int64, error) { return needs, nil })
		limited := func(is *streamCopy) { is.ceiling = c.ceiling }
		change := func(_ string, said *report) { said.copies["S"] = with(said.copies["S"], limited) }
		looks(t, m, own, nil, noon.Add(lookEvery))
		if set, _ := keptBlocks(t, storeDir); !slices.Equal(set, both) {
			t.Fatalf("premise: the set has %q", set)
		}
		needs, own["S"] = c.needs, with(own["S"], limited)
		looks(t, m, own, change, noon.Add(2*lookEvery))
		if set, _ := keptBlocks(t, storeDir); !slices.Equal(set, c.want) {
			t.Errorf("%s: the set has %q, want %q", name, set, c.want)
		}
	}
}
