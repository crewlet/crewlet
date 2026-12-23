package shortcopy

import (
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

var noon = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// held is member's copy of a stream of three, msgs messages up to last.
func held(member string, msgs, first, last uint64) streamCopy {
	return streamCopy{member: member, group: "S-1", members: []string{"a", "b", "c"},
		msgs: msgs, first: first, last: last, firstAt: noon.Add(-time.Hour)}
}

func with(c streamCopy, change func(*streamCopy)) streamCopy {
	change(&c)
	return c
}

// What two counts say: a difference larger than the distance between the two last
// sequences is a loss, a smaller one is open, and what a member drops in its own time is
// not a loss, or one only once it stands.
func TestWhatTwoCountsProve(t *testing.T) {
	t.Parallel()
	day := func(c streamCopy, first time.Time) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor, c.firstAt = 24*time.Hour, first })
	}
	lease := func(c streamCopy, age time.Duration) streamCopy {
		return with(c, func(c *streamCopy) { c.keepsFor, c.firstAt = 45*time.Second, noon.Add(-age) })
	}
	old := noon.Add(-24*time.Hour + time.Second)
	for name, c := range map[string]struct {
		own, other streamCopy
		want       verdict
	}{
		"as many":                  {held("a", 266, 1, 266), held("b", 266, 1, 266), verdict{compared: true}},
		"more":                     {held("a", 266, 1, 266), held("b", 197, 70, 266), verdict{compared: true}},
		"a block lost":             {held("a", 197, 70, 266), held("b", 266, 1, 266), verdict{compared: true, missing: 69}},
		"behind by as many":        {held("a", 200, 1, 200), held("b", 266, 1, 266), verdict{compared: true, open: true}},
		"behind, and a block lost": {held("a", 131, 70, 200), held("b", 266, 1, 266), verdict{compared: true, missing: 69}},
		"ahead, and a block lost":  {held("a", 201, 70, 270), held("b", 266, 1, 266), verdict{compared: true, missing: 61}},
		"a loss the distance hides": {held("a", 265, 1, 270), held("b", 266, 1, 266),
			verdict{compared: true, open: true}},
		"another stream of the name": {held("a", 197, 70, 266),
			with(held("b", 266, 1, 266), func(c *streamCopy) { c.group = "S-2" }), verdict{}},
		"a server outside the group": {held("a", 197, 70, 266), held("d", 266, 1, 266), verdict{}},
		"no copy there":              {held("a", 197, 70, 266), streamCopy{}, verdict{}},
		"a mailbox": {with(held("a", 9, 1, 266), func(c *streamCopy) { c.dropsOnAcks = true }), held("b", 12, 1, 266),
			verdict{compared: true, missing: 3, settles: true}},

		"expiring, its start gone seconds earlier": {day(held("a", 197, 70, 266), old.Add(5*time.Second)),
			day(held("b", 266, 1, 266), old), verdict{compared: true}},
		"expiring, hours gone from its start": {day(held("a", 197, 70, 266), old.Add(5*time.Hour)),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 69, settles: true}},
		"expiring, everything gone": {day(held("a", 0, 267, 266), time.Time{}),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 266, settles: true}},
		"expiring, more gone than its start": {day(held("a", 150, 70, 266), old.Add(5*time.Second)),
			day(held("b", 266, 1, 266), old), verdict{compared: true, missing: 116}},
		"expiring, nothing near its age": {day(held("a", 197, 70, 266), noon.Add(-time.Hour)),
			day(held("b", 266, 1, 266), noon.Add(-2*time.Hour)), verdict{compared: true, missing: 69}},
		"a lease renewed late, far from its end": {lease(held("a", 197, 70, 266), 2*time.Second),
			lease(held("b", 266, 1, 266), 20*time.Second), verdict{compared: true, missing: 69}},
		"a lease about to expire": {lease(held("a", 197, 70, 266), 41*time.Second),
			lease(held("b", 266, 1, 266), 44*time.Second), verdict{compared: true}},
	} {
		if got := judge(c.own, c.other, noon); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func copies(c streamCopy, leads bool) map[string]streamCopy {
	c.leads = leads
	return map[string]streamCopy{"S": c}
}

// A short leader hands over at the first look, to the member that holds more, once a
// minute at most; a short copy that doesn't lead hands over nothing.
func TestAShortLeaderHandsOverAtOnceAndNotAgainWithinAMinute(t *testing.T) {
	t.Parallel()
	r := newRecord()
	short, whole := held("a", 197, 70, 266), copies(held("b", 266, 1, 266), false)
	if hand, _ := r.look(copies(short, false), whole, noon); len(hand) != 0 {
		t.Fatalf("a copy that doesn't lead handed over %+v", hand)
	}
	hand, _ := r.look(copies(short, true), whole, noon)
	if len(hand) != 1 || hand[0].stream != "S" || hand[0].member != "b" || hand[0].missing != 69 {
		t.Fatalf("the short leader hands over %+v, want S to b for 69", hand)
	}
	if hand, _ = r.look(copies(short, true), whole, noon.Add(handOverEvery-time.Second)); len(hand) != 0 {
		t.Errorf("handed over again within a minute: %+v", hand)
	}
	if late := noon.Add(10 * lookEvery); !r.unsettled(late) {
		t.Error("a short leader held to one hand-over a minute isn't looked at again soon")
	}
	if hand, _ = r.look(copies(short, true), whole, noon.Add(handOverEvery)); len(hand) != 1 {
		t.Errorf("a minute later the short leader hands over %+v, want S again", hand)
	}
	r.look(copies(short, false), whole, noon.Add(handOverEvery))
	if late := noon.Add(10 * lookEvery); r.unsettled(late) {
		t.Error("a short copy that gave up the lead long ago is still looked at every few seconds")
	}
}

// A mailbox's counts differ for a moment with every acknowledgement, so its lead moves
// only once a difference has stood for a minute, and one look without it starts anew.
func TestAMailboxesLeadMovesOnceTheDifferenceStands(t *testing.T) {
	t.Parallel()
	r := newRecord()
	mailbox := func(msgs uint64) map[string]streamCopy {
		return copies(with(held("a", msgs, 1, 266), func(c *streamCopy) { c.dropsOnAcks = true }), true)
	}
	other := copies(held("b", 12, 1, 266), false)
	for _, step := range []struct {
		at   time.Duration
		msgs uint64
		hand int
	}{
		{0, 9, 0}, {lookEvery - time.Second, 9, 0}, {lookEvery, 12, 0},
		{lookEvery + time.Second, 9, 0}, {2 * lookEvery, 9, 0}, {2*lookEvery + time.Second, 9, 1},
	} {
		if hand, _ := r.look(mailbox(step.msgs), other, noon.Add(step.at)); len(hand) != step.hand {
			t.Fatalf("after %s with %d of 12 it hands over %+v, want %d", step.at, step.msgs, hand, step.hand)
		}
	}
}

// An election asks again while the counts are open, a bounded number of times, and only
// for a stream it won.
func TestAnElectionAsksAgainABoundedNumberOfTimes(t *testing.T) {
	t.Parallel()
	r := newRecord()
	behind, ahead := held("a", 200, 1, 200), copies(held("b", 266, 1, 266), false)
	if _, again := r.look(copies(behind, true), ahead, noon); again {
		t.Fatal("asked again with no election")
	}
	r.asks["S"] = electionAsks
	if _, again := r.look(copies(behind, false), ahead, noon); again {
		t.Fatal("asked again for a stream this member doesn't lead")
	}
	asked := 0
	for range 2 * electionAsks {
		if _, again := r.look(copies(behind, true), ahead, noon); again {
			asked++
		}
	}
	if asked != electionAsks {
		t.Errorf("one election asked again %d times, want %d", asked, electionAsks)
	}
}

// A short copy is reported once it has stood for a minute, until it holds as much again. A
// member that stops answering, or whose counts are open, says nothing of it: not known is
// not whole. A member the group no longer counts takes its word with it.
func TestAShortCopyIsReportedUntilItIsWhole(t *testing.T) {
	t.Parallel()
	short, whole := held("a", 197, 70, 266), held("b", 266, 1, 266)
	start := func() *record {
		r := newRecord()
		r.look(copies(short, false), copies(whole, false), noon)
		return r
	}
	r, later := start(), noon.Add(lookEvery)
	if got := r.short(later.Add(-time.Second)); len(got) != 0 || !r.unsettled(later.Add(-time.Second)) {
		t.Errorf("before a minute %+v is reported, unsettled %t; want nothing and true",
			got, r.unsettled(later.Add(-time.Second)))
	}
	if got := r.short(later); len(got) != 1 || got[0] != (Short{Stream: "S", Member: "b", Missing: 69, Since: noon}) {
		t.Fatalf("after a minute %+v is reported, want S, 69 that b holds", got)
	}
	if r.unsettled(later) {
		t.Error("a difference that stood for a minute is still looked at every few seconds")
	}
	for name, c := range map[string]struct {
		own, others map[string]streamCopy
		want        int
	}{
		"the member answers without the stream": {copies(short, false), map[string]streamCopy{}, 1},
		"the counts are open": {copies(short, false),
			copies(with(whole, func(c *streamCopy) { c.last, c.msgs = 400, 300 }), false), 1},
		"it holds as much again":         {copies(with(whole, func(c *streamCopy) { c.member = "a" }), false), copies(whole, false), 0},
		"the stream is gone from here":   {map[string]streamCopy{}, copies(whole, false), 0},
		"the member is out of the group": {copies(with(short, func(c *streamCopy) { c.members = []string{"a", "c"} }), false), copies(whole, false), 0},
	} {
		r := start()
		r.look(c.own, c.others, later)
		if got := r.short(later); len(got) != c.want {
			t.Errorf("%s: %+v is reported, want %d", name, got, c.want)
		}
	}
}

// The member that holds the most more is the one named, a stream at a time.
func TestAShortCopyNamesTheMemberThatHoldsTheMost(t *testing.T) {
	t.Parallel()
	r := newRecord()
	own := copies(held("a", 100, 1, 266), false)
	r.look(own, copies(held("b", 197, 70, 266), false), noon)
	r.look(own, copies(held("c", 266, 1, 266), false), noon)
	if got := r.short(noon.Add(lookEvery)); len(got) != 1 || got[0].Member != "c" || got[0].Missing != 166 {
		t.Errorf("%+v is reported, want S once, 166 that c holds", got)
	}
}

// A server's report is read into copies of the engine's own account alone, and a stream
// with no raft group is no copy of anything.
func TestCopiesInReadsTheEnginesReplicatedStreams(t *testing.T) {
	t.Parallel()
	stream := func(name, group string) server.StreamDetail {
		return server.StreamDetail{Name: name, RaftGroup: group,
			Cluster: &server.ClusterInfo{Leader: "a", Replicas: []*server.PeerInfo{{Name: "b"}, {Name: "c"}}},
			Config:  &server.StreamConfig{MaxAge: time.Minute, Retention: server.InterestPolicy},
			State:   server.StreamState{Msgs: 5, FirstSeq: 2, LastSeq: 9, FirstTime: noon}}
	}
	info := &server.JSInfo{AccountDetails: []*server.AccountDetail{
		{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{stream("S", "S-1"), stream("ONE", "")}},
		{Id: "OTHER", Streams: []server.StreamDetail{stream("T", "S-2")}},
	}}
	got := copiesIn(info, "a")
	if len(got) != 1 {
		t.Fatalf("read %d copies, want S alone: %+v", len(got), got)
	}
	s := got["S"]
	if !s.leads || s.group != "S-1" || len(s.members) != 3 || s.msgs != 5 || s.first != 2 || s.last != 9 ||
		!s.firstAt.Equal(noon) || s.keepsFor != time.Minute || !s.dropsOnAcks {
		t.Errorf("S reads as %+v", s)
	}
	if len(copiesIn(nil, "a")) != 0 {
		t.Error("no report read as copies")
	}
}
