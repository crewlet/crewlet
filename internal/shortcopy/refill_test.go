package shortcopy

import (
	"context"
	"errors"
	"maps"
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

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// threeCopies is a's own copy and what b and c report of theirs, all of a stream of three. Both
// were whole when they were last weighed.
func threeCopies(a, b, c streamCopy, now time.Time) (*record, map[string]streamCopy) {
	r := recordOf("a")
	r.full["S"] = map[peerID]fullness{idOf("b"): copyWhole, idOf("c"): copyWhole}
	for _, m := range []*streamCopy{&a, &b, &c} {
		m.copies = 3
	}
	for _, m := range []streamCopy{b, c} {
		if m.group != "" {
			r.said[m.member] = report{at: now, copies: map[string]streamCopy{"S": m}, server: m.server,
				since: now.Add(-settledFor), stood: map[string]time.Time{"S": now}}
		}
	}
	return r, map[string]streamCopy{"S": a}
}

// before is a look at which the stream's copies went as far as last.
func before(last uint64) ends {
	return ends{map[string]uint64{"S": last}, map[string]uint64{}}
}

// weighAll has every copy that the others reported weighed at now.
func weighAll(r *record, own map[string]streamCopy, now time.Time) {
	r.own = own
	for _, said := range r.said {
		r.weigh(said.copies, r.before, now)
	}
}

func leader(c streamCopy) streamCopy {
	return with(c, func(c *streamCopy) { c.leads = true })
}

// A member lets its short copy go only while the other two are up, at the log's end and
// complete between them: they alone confirm every write until it is back.
func TestWhenAGroupCanDoWithoutAShortCopy(t *testing.T) {
	t.Parallel()
	short, whole := held("a", 197, 70, 266), leader(held("b", 266, 1, 266))
	for name, c := range map[string]struct {
		a, b, c streamCopy
		later   time.Duration
		why     string
	}{
		"both others whole":         {short, whole, held("c", 266, 1, 266), 0, ""},
		"the third a moment behind": {short, whole, held("c", 260, 1, 260), 0, ""},
		"the third still filling":   {short, whole, held("c", 249, 1, 249), 0, "member c is still catching up"},
		"the third away":            {short, whole, streamCopy{}, 0, "member c is stopped or can't be reached: start it"},
		"an answer of long ago":     {short, whole, held("c", 266, 1, 266), time.Minute, "member b is stopped or can't be reached: start it"},
		"the third of another group": {short, whole, with(held("c", 266, 1, 266), func(c *streamCopy) { c.group = "S-2" }), 0,
			"member c doesn't show its copy yet"},
		"the third short too":  {short, whole, held("c", 197, 70, 266), 0, `members "a" and "c" have short copies: restart member a`},
		"the third shorter":    {short, whole, held("c", 100, 167, 266), 0, `members "a" and "c" have short copies: restart member c`},
		"the third less short": {short, whole, held("c", 240, 27, 266), 0, `members "a" and "c" have short copies: restart member a`},
		"this one leads":       {leader(short), held("b", 266, 1, 266), held("c", 266, 1, 266), 0, "no member that holds more"},
		"nobody leads":         {short, held("b", 266, 1, 266), held("c", 266, 1, 266), 0, "no member that holds more"},
		"the third no longer written": {short, whole, stopped(held("c", 249, 1, 249)), 0,
			"member c's broker no longer writes its copy: restart that member, once its volume is well"},
		"the third no longer written, as far as the others": {short, whole, stopped(held("c", 266, 1, 266)), 0, "member c's broker no longer writes its copy"},
		"the third can't say whether it is written": {short, whole, untold(held("c", 266, 1, 266)), 0,
			"member c's broker can't say yet whether it writes its copy"},
		"as short a one leads": {short, leader(held("b", 197, 70, 266)), held("c", 266, 1, 266), 0, "no member that holds more"},
		"the third holds more than the leader": {short, leader(held("b", 240, 1, 266)), held("c", 266, 1, 266), 0,
			"member c holds messages the leader doesn't"},
		"this one whole, and taken for short": {held("a", 266, 1, 266), leader(held("b", 197, 70, 266)), held("c", 197, 70, 266), 0,
			"no member that holds more"},
		"another refill on": {with(short, func(c *streamCopy) { c.lowered = true }), whole, held("c", 266, 1, 266), 0,
			"leaving or joining"},
		"a member on its way in": {with(short, func(c *streamCopy) { c.moving = true }), whole, held("c", 266, 1, 266), 0,
			"leaving or joining"},
		"a group one member short": {with(short, func(c *streamCopy) { c.members = ids("a", "b") }), whole, held("c", 266, 1, 266), 0,
			"leaving or joining"},
	} {
		r, own := threeCopies(c.a, c.b, c.c, noon)
		_, why := r.spare("S", own, before(250), noon.Add(c.later))
		if (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: %q, want %q", name, why, c.why)
		}
	}
	// A stream of one copy has nobody to get it back from.
	r, own := threeCopies(short, whole, held("c", 266, 1, 266), noon)
	own["S"] = with(own["S"], func(c *streamCopy) { c.copies, c.members = 1, ids("a") })
	if _, why := r.spare("S", own, before(250), noon); why == "" {
		t.Error("the only copy goes")
	}
	// WHOEVER'S LIST OF STREAMS STOPPED REFUSES THE CHANGE, one that holds no copy of the stream too,
	// and can't be restarted first where it holds what this copy lacks. A start changes no group.
	for _, member := range []string{"b", "c", "d"} {
		r, own = threeCopies(short, whole, held("c", 266, 1, 266), noon)
		said := r.said[idOf(member)]
		said.at, said.server = noon, "1"
		r.said[idOf(member)], r.healths[idOf(member)] = said, health{server: "1", list: true}
		if _, why := r.spare("S", own, before(250), noon); why != "member "+member+"'s broker no longer writes its list of streams, so the cluster can't change who holds a copy: "+
			"restart this member, which is then filled at its start" {
			t.Errorf("beside member %s, whose list of streams stopped: %q", member, why)
		}
		said.server = "2"
		r.said[idOf(member)] = said
		if _, why := r.spare("S", own, before(250), noon); why != "" {
			t.Errorf("beside member %s, which has started since its list stopped: %q", member, why)
		}
	}
	// One that was taken out of the fleet refuses nothing.
	r, own = threeCopies(short, whole, held("c", 266, 1, 266), noon)
	r.said[idOf("d")], r.healths[idOf("d")] = report{at: noon.Add(-time.Hour), server: "1"}, health{server: "1", list: true}
	if _, why := r.spare("S", own, before(250), noon); why != "" {
		t.Errorf("an hour after a member went whose list of streams had stopped: %q", why)
	}
	// Of two short ones the restart of the right one is what helps then too.
	r, own = threeCopies(short, whole, held("c", 197, 70, 266), noon)
	r.healths[idOf("b")] = health{server: r.said[idOf("b")].server, list: true}
	if _, why := r.spare("S", own, before(250), noon); !strings.HasPrefix(why, `members "a" and "c" have short copies: restart member a`) {
		t.Errorf("two short, beside one whose list of streams stopped: %q", why)
	}
	// One that has just started may be the first of a rolling restart.
	r, own = threeCopies(short, whole, held("c", 266, 1, 266), noon)
	just := r.said[idOf("c")]
	just.since = noon.Add(time.Second - settledFor)
	r.said[idOf("c")] = just
	if _, why := r.spare("S", own, before(250), noon); why != "member c has been up for less than two minutes" {
		t.Errorf("a member just started: %q", why)
	}
	// What waits for a person is said before what passes by itself, whoever comes first.
	r, own = threeCopies(short, whole, held("c", 266, 1, 266), noon)
	just = r.said[idOf("b")]
	just.since = noon
	r.said[idOf("b")] = just
	r.hearsOff(idOf("c"), "", own, noon)
	if _, why := r.spare("S", own, before(250), noon); !strings.HasPrefix(why, "member c's broker switched its streams off: ") {
		t.Errorf("one just started, the other with its streams off: %q", why)
	}
	delete(r.said, idOf("c"))
	if _, why := r.spare("S", own, before(250), noon); why != "member c is stopped or can't be reached: start it" {
		t.Errorf("one just started, the other away: %q", why)
	}
	// One that is behind and has stood still for a minute doesn't catch up any more. One that
	// goes as far as the stream does stands still with it.
	for last, want := range map[uint64]string{
		249: "member c's copy has stood still since 2026-12-23T11:59:00Z: restart that member, once its volume is well", 250: ""} {
		r, own = threeCopies(short, whole, held("c", last, 1, last), noon)
		r.said[idOf("c")].stood["S"] = noon.Add(-lookEvery)
		if _, why := r.spare("S", own, before(250), noon); why != want {
			t.Errorf("stood still at %d: %q, want %q", last, why, want)
		}
	}
	// The first look says nothing of where the others stand.
	r, own = threeCopies(short, whole, held("c", 266, 1, 266), noon)
	first := ends{map[string]uint64{}, map[string]uint64{}}
	if _, why := r.spare("S", own, first, noon); why != "the copies are compared once more first" {
		t.Errorf("at the first look: %q", why)
	}
	first.next()
	if _, why := r.spare("S", own, first, noon); why != "" {
		t.Errorf("at the second look: %q", why)
	}
}

// THAT A STREAM TAKES NO WRITES IS SAID AT ONCE WHERE A MEMBER IS AWAY, and with all there only
// once nobody has led it for longer than elections take, counted from when the last one is
// back: the members elect a leader just then.
func TestAHaltedStreamIsSaidWhenItIsNoElection(t *testing.T) {
	t.Parallel()
	r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), held("c", 266, 1, 266), noon)
	m := menderOf(r, t.TempDir())
	for _, c := range []struct {
		at      time.Duration
		leader  string
		cAway   bool
		halted  bool
		because string
	}{
		{0, "", false, false, "nobody leads"},
		{unledFor - time.Second, "", false, false, "nobody has for a while"},
		{unledFor, "", false, true, "nobody has for longer than elections take"},
		{unledFor + time.Second, "b", false, false, "one leads again"},
		{unledFor + 2*time.Second, "", false, false, "nobody leads again"},
		{2 * unledFor, "", true, true, "one is away"},
		{3 * unledFor, "", true, true, "one is away still"},
		{3*unledFor + time.Second, "", false, false, "it is back"},
		{4 * unledFor, "", false, false, "it is back, and nobody has led for a while"},
		{4*unledFor + time.Second, "", false, true, "it has long been back"},
	} {
		now := noon.Add(c.at)
		r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: now, missing: 69}
		for _, member := range []string{"b", "c"} {
			if member == "c" && c.cAway {
				continue
			}
			copy := held(member, 266, 1, 266)
			if copy.leads = c.leader == member; c.leader != "" {
				copy.leader = idOf(c.leader)
			}
			r.said[idOf(member)] = report{at: now, copies: map[string]streamCopy{"S": copy}, since: noon}
		}
		m.halts(own, now)
		want := ""
		if c.halted {
			want = ": restart the member that raises stream_writes_stopped"
		}
		if c.cAway {
			want = ` while "c" can't be reached`
		}
		if got := r.short(noon); len(got) != 1 || (got[0].Halt != "") != c.halted || !strings.HasPrefix(got[0].Halt, want) {
			t.Errorf("after %s, %s: reported %+v, want it halted %t, %q", c.at, c.because, got, c.halted, want)
		}
	}
}

// THE ONLY WHOLE MEMBER MAY BE ONE THAT NOBODY CAN NAME: both others started while it was down,
// so they list it by its peer id alone, and never saw its copy. The alarm tells of it by that id,
// and has its store copied. One that a single server can name is one member, not two.
func TestAHaltedStreamNamesAMemberByItsIdWhereNobodyKnowsItsName(t *testing.T) {
	t.Parallel()
	id := string(idOf("b"))
	unnamed := &server.PeerInfo{Name: "Server name unknown at this time (peerID: " + id + ")", Peer: id}
	report := func(from string, others ...*server.PeerInfo) (map[string]streamCopy, names) {
		return copiesIn(&server.JSInfo{Now: noon, AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{{
			Name: "S", RaftGroup: "S-1", Config: &server.StreamConfig{Replicas: 3}, Cluster: &server.ClusterInfo{RaftGroup: "S-1", Replicas: others},
			State: server.StreamState{Msgs: 197, FirstSeq: 70, LastSeq: 266, FirstTime: noon}}}}}}, from)
	}
	for name, c := range map[string]struct {
		here *server.PeerInfo // what this member's own server calls b
		want string
	}{
		"nobody can name it": {unnamed, " while one of the stream's members (only its peer id is known: " + id +
			") can't be reached: copy its stream.store_dir, then start it"},
		"one can": {peers("b")[0], ` while "b" can't be reached: copy its stream.store_dir, then start it`},
	} {
		w := &Watch{ns: ownCopy{}, stopped: writesAll, record: newRecord("a")}
		r := w.record
		own, told := report("a", c.here, peers("c")[0])
		theirs, alsoTold := report("c", unnamed, peers("a")[0])
		maps.Copy(r.names, alsoTold)
		maps.Copy(r.names, told)
		r.known["S"] = known{Stream: "S", Group: "S-1", Since: noon}
		r.hears(idOf("c"), "", theirs, noon)
		r.look(own, theirs, noon)
		newMender(w).halts(own, noon)
		if got := r.short(noon); len(got) != 1 || got[0].Halt != c.want {
			t.Errorf("%s: reported %+v, want it halted%s", name, got, c.want)
		}
	}
}

// A MEMBER WITH ITS STREAMS OFF HALTS A STREAM ONLY WHERE NO ELECTION HELPS: the others elect
// a leader within seconds where most of them are left. Then it is said, and which member it is.
func TestAStreamHaltedByAMemberWithItsStreamsOffNamesIt(t *testing.T) {
	t.Parallel()
	r, own := threeCopies(held("a", 197, 70, 266), held("b", 266, 1, 266), held("c", 266, 1, 266), noon)
	m := menderOf(r, t.TempDir())
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	for _, c := range []struct {
		at     time.Duration
		halted bool
	}{{0, false}, {unledFor - time.Second, false}, {unledFor, true}} {
		now := noon.Add(c.at)
		r.hears(idOf("b"), "", r.said[idOf("b")].copies, now)
		r.hearsOff(idOf("c"), "", own, now)
		m.halts(own, now)
		if got := r.short(noon); len(got) != 1 || strings.HasPrefix(got[0].Halt, `: the broker of "c" switched its streams off`) != c.halted || (got[0].Halt != "") != c.halted {
			t.Errorf("after %s: reported %+v, want it halted %t, by c's streams alone", c.at, got, c.halted)
		}
	}
}

// So does one that no longer writes its copy, which counts in no election but is there: the alarm
// says which, not only that there is one, and to copy its store where it may be the only whole
// one.
//
// Mutation: leave it to the general words.
func TestAStreamHaltedByACopyThatStandsStillNamesIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		b    streamCopy
		want string
	}{
		"another holds all that it does": {held("b", 266, 1, 266), `: the broker of "c" no longer writes its copy: restart that member, once its volume is well`},
		"nobody else is whole": {held("b", 197, 70, 266), `: the broker of "c" no longer writes its copy: copy its stream.store_dir while it runs, ` +
			"then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"},
	} {
		r, own := threeCopies(held("a", 197, 70, 266), c.b, stopped(held("c", 266, 1, 266)), noon)
		m := menderOf(r, t.TempDir())
		r.differs[pair{"S", idOf("c")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
		for _, now := range []time.Time{noon, noon.Add(unledFor)} {
			for member, said := range r.said {
				said.at = now
				r.said[member] = said
			}
			weighAll(r, own, now)
			m.halts(own, now)
		}
		if got := r.short(noon); len(got) != 1 || got[0].Halt != c.want {
			t.Errorf("%s: reported %+v, want it halted%s", name, got, c.want)
		}
	}
}

// The member that leaves a group looks whether another's copy went with it. A copy ends where
// it did or later, whatever is acknowledged or deleted meanwhile, unless it is a new one. A
// member that doesn't answer says nothing, nor does one that was started in between: its
// server answers before it has opened its copies.
func TestAWholeCopyLetGoTooIsSeen(t *testing.T) {
	t.Parallel()
	on := func(server string) func(*streamCopy) { return func(c *streamCopy) { c.server = server } }
	b, c := with(held("b", 266, 1, 266), on("B1")), with(held("c", 266, 1, 266), on("C1"))
	was := map[peerID]streamCopy{idOf("b"): b, idOf("c"): c}
	for name, x := range map[string]struct {
		after map[peerID]streamCopy
		want  []string
	}{
		"nobody":              {map[peerID]streamCopy{idOf("b"): b, idOf("c"): c}, nil},
		"written to and read": {map[peerID]streamCopy{idOf("b"): with(held("b", 3, 280, 282), on("B1")), idOf("c"): with(held("c", 1, 281, 281), on("C1"))}, nil},
		"no copy any more":    {map[peerID]streamCopy{idOf("b"): b, idOf("c"): {server: "C1"}}, []string{"c"}},
		"filled again":        {map[peerID]streamCopy{idOf("b"): with(held("b", 40, 1, 40), on("B1")), idOf("c"): c}, []string{"b"}},
		"just started":        {map[peerID]streamCopy{idOf("b"): b, idOf("c"): {server: "C2"}}, nil},
		"no answer":           {map[peerID]streamCopy{idOf("b"): b}, nil},
	} {
		if got := letGo(was, x.after); !slices.Equal(got, ids(x.want...)) {
			t.Errorf("%s: %q were let go, want %q", name, got, x.want)
		}
	}
	// One whose server switched its streams off meanwhile was let go by nobody.
	r, later, mine := recordOf("a"), time.Now().Add(time.Minute), held("a", 266, 1, 266)
	r.hears(idOf("b"), "B1", map[string]streamCopy{"S": b}, later)
	r.hearsOff(idOf("c"), "C1", map[string]streamCopy{"S": mine}, later)
	if got := letGo(was, (&Watch{ns: ownCopy{&mine}, stopped: writesAll, record: r}).others(t.Context(), "S")); r.said[idOf("c")].at != later || len(got) > 0 {
		t.Errorf("%q were let go as c's streams went off, want nobody", got)
	}
}

// A group is whole while every copy is seen and holds as much as the leader's. What isn't
// seen is not known, never whole.
func TestAGroupIsWholeWhileEveryCopyIsSeenWhole(t *testing.T) {
	t.Parallel()
	whole := leader(held("b", 266, 1, 266))
	for name, c := range map[string]struct {
		a, b, c streamCopy
		later   time.Duration
		want    groupState
	}{
		"whole":                     {held("a", 266, 1, 266), whole, held("c", 266, 1, 266), 0, groupWhole},
		"a moment behind":           {held("a", 266, 1, 266), whole, held("c", 260, 1, 260), 0, groupWhole},
		"still filling":             {held("a", 249, 1, 249), whole, held("c", 266, 1, 266), 0, groupUnknown},
		"nothing filled yet":        {held("a", 0, 0, 0), whole, held("c", 266, 1, 266), 0, groupUnknown},
		"one short":                 {held("a", 197, 70, 266), whole, held("c", 266, 1, 266), 0, groupShort},
		"the leader short":          {held("a", 266, 1, 266), leader(held("b", 197, 70, 266)), held("c", 197, 70, 266), 0, groupShort},
		"one away":                  {held("a", 266, 1, 266), whole, streamCopy{}, 0, groupUnknown},
		"answers of long ago":       {held("a", 266, 1, 266), whole, held("c", 266, 1, 266), time.Minute, groupUnknown},
		"no leader":                 {held("a", 266, 1, 266), held("b", 266, 1, 266), held("c", 266, 1, 266), 0, groupUnknown},
		"lowered for a refill":      {held("a", 266, 1, 266), with(whole, func(c *streamCopy) { c.lowered = true }), held("c", 266, 1, 266), 0, groupUnknown},
		"a member coming in":        {held("a", 266, 1, 266), with(whole, func(c *streamCopy) { c.moving = true }), held("c", 266, 1, 266), 0, groupUnknown},
		"one member too few":        {held("a", 266, 1, 266), with(whole, func(c *streamCopy) { c.members = ids("b", "c") }), held("c", 266, 1, 266), 0, groupUnknown},
		"one no longer written":     {held("a", 266, 1, 266), whole, stopped(held("c", 266, 1, 266)), 0, groupUnknown},
		"one that can't say":        {held("a", 266, 1, 266), whole, untold(held("c", 266, 1, 266)), 0, groupUnknown},
		"one that can't say, short": {held("a", 266, 1, 266), whole, untold(held("c", 197, 70, 266)), 0, groupShort},
		"the leader stands still":   {held("a", 266, 1, 266), stopped(whole), held("c", 266, 1, 266), 0, groupUnknown},
		"another's made anew":       {held("a", 266, 1, 266), whole, with(held("c", 266, 1, 266), func(c *streamCopy) { c.group = "S-2" }), 0, groupUnknown},
	} {
		r, own := threeCopies(c.a, c.b, c.c, noon)
		if got := r.group("S", own, before(250), noon.Add(c.later)); got != c.want {
			t.Errorf("%s: state %d, want %d", name, got, c.want)
		}
	}
}

// This member's new copy is whole once every other one showed nothing that it lacks. What another member's copy lacks is no reason to
// wait, and that one is away or can't be compared is for two minutes: then one that is like it is enough.
//
// Mutation: take one that is like it for enough at once, or never; or wait for a copy that is short.
func TestAMembersOwnNewCopyIsJudgedAlone(t *testing.T) {
	t.Parallel()
	mine, whole, short := held("a", 266, 1, 266), leader(held("b", 266, 1, 266)), held("c", 197, 70, 266)
	for name, c := range map[string]struct {
		a, b, c streamCopy
		later   time.Duration
		want    groupState
		then    groupState // Two minutes later.
	}{
		"all whole":                              {mine, whole, held("c", 266, 1, 266), 0, groupWhole, groupWhole},
		"the third short":                        {mine, whole, short, 0, groupWhole, groupWhole},
		"the third stuck":                        {mine, whole, held("c", 40, 1, 40), 0, groupWhole, groupWhole},
		"the third away":                         {mine, whole, streamCopy{}, 0, groupUnknown, groupAlike},
		"the third on its way in":                {mine, whole, with(held("c", 266, 1, 266), func(c *streamCopy) { c.moving = true }), 0, groupUnknown, groupAlike},
		"the leader short":                       {mine, leader(held("b", 197, 70, 266)), held("c", 266, 1, 266), 0, groupWhole, groupWhole},
		"it leads itself":                        {leader(mine), held("b", 266, 1, 266), short, 0, groupWhole, groupWhole},
		"short of the leader's":                  {held("a", 197, 70, 266), whole, short, 0, groupShort, groupShort},
		"short of the third's":                   {held("a", 197, 70, 266), leader(held("b", 197, 70, 266)), held("c", 266, 1, 266), 0, groupShort, groupShort},
		"the third holds more, and stands still": {leader(mine), held("b", 266, 1, 266), stopped(held("c", 400, 1, 400)), 0, groupUnknown, groupAlike},
		"nobody else is known to be written":     {leader(mine), stopped(held("b", 266, 1, 266)), untold(held("c", 266, 1, 266)), 0, groupUnknown, groupUnknown},
		"still filling":                          {held("a", 249, 1, 249), whole, held("c", 266, 1, 266), 0, groupUnknown, groupUnknown},
		"nobody answers":                         {leader(mine), whole, held("c", 266, 1, 266), time.Minute, groupUnknown, groupUnknown},
		"no leader":                              {mine, held("b", 266, 1, 266), held("c", 266, 1, 266), 0, groupUnknown, groupUnknown},
		"another group's":                        {mine, with(whole, func(c *streamCopy) { c.group = "S-2" }), streamCopy{}, 0, groupUnknown, groupUnknown},
		"the count lowered":                      {with(mine, func(c *streamCopy) { c.lowered = true }), whole, held("c", 266, 1, 266), 0, groupUnknown, groupUnknown},
	} {
		for at, want := range map[time.Time]groupState{noon: c.want, noon.Add(2 * lookEvery): c.then} {
			r, own := threeCopies(c.a, c.b, c.c, at)
			if at.After(noon) { //fixedwait:stated the two instants this test looks at
				r.likened["S"] = &likened{held: map[peerID]bool{}, since: noon}
			}
			if got := r.filled("S", own, before(250), at.Add(c.later)); got != want {
				t.Errorf("%s: %s on the state is %d, want %d", name, at.Sub(noon), got, want) //fixedwait:stated the same
			}
		}
	}
}

// menderOf is what mends the copies member a keeps under storeDir, on a broker that writes.
func menderOf(r *record, storeDir string) *mender {
	return newMender(&Watch{record: r, storeDir: storeDir, stopped: writesAll})
}

// writesAll is a broker that writes everything it holds.
func writesAll() ([]stoppedwrites.Stop, error) { return nil, nil }

// noStreams is a broker that answers every read of a stream with err.
type noStreams struct {
	jetstream.JetStream
	err error
}

func (noStreams) API() (jsapi.API, error) { return jsapi.Embedded(), nil }

func (noStreams) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: jsapi.RequestTerm}
}

func (n noStreams) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return nil, n.err
}

// THE MEMBER THAT BOTH ALARMS NAME IS ONE THE OTHERS CAN DO WITHOUT, by the very comparison that
// a stop of it asks for: named otherwise, the restart is refused, and nothing heals the stream.
//
// Mutation: go by name alone, or name the one that holds more.
func TestTheMemberToRestartIsOneThatMayStop(t *testing.T) {
	t.Parallel()
	at := func(msgs, last uint64) streamCopy { return held("", msgs, last-msgs+1, last) }
	for name, c := range map[string]struct {
		copies map[string]streamCopy
		want   string
	}{
		"as short":                     {map[string]streamCopy{"a": at(554, 800), "b": at(554, 800)}, "a"},
		"the first holds more":         {map[string]streamCopy{"a": at(554, 800), "b": at(308, 800)}, "b"},
		"the second holds more":        {map[string]streamCopy{"a": at(308, 800), "b": at(554, 800)}, "a"},
		"counted a moment apart":       {map[string]streamCopy{"a": at(556, 802), "b": at(554, 800)}, "a"},
		"more, counted a moment apart": {map[string]streamCopy{"a": at(554, 800), "b": at(310, 802)}, "b"},
		"the last of three":            {map[string]streamCopy{"a": at(554, 800), "b": at(400, 800), "c": at(308, 800)}, "c"},
	} {
		short, all := []peerID{}, map[peerID]streamCopy{}
		for _, member := range slices.Sorted(maps.Keys(c.copies)) {
			short = append(short, idOf(member))
			all[idOf(member)] = with(c.copies[member], func(c *streamCopy) { c.member = idOf(member) })
		}
		got := recordOf("d").poorest("S", short, all)
		if nameOf(got) != c.want {
			t.Errorf("%s: %s is restarted first, want %s", name, nameOf(got), c.want)
		}
		for other, theirs := range all {
			if v := judge(theirs, all[got]); v.missing > 0 {
				t.Errorf("%s: %s is to be restarted, and %s lacks %d messages of its copy", name, nameOf(got), nameOf(other), v.missing)
			}
		}
	}
}

// loweredCopy is an [ownCopy] of a stream that a member lowered to take its copy anew.
type loweredCopy struct{ ownCopyNow }

func (c loweredCopy) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) {
	info, err := c.ownCopyNow.Jsz(opts)
	if err == nil {
		info.AccountDetails[0].Streams[0].Config.Metadata = map[string]string{jsprovision.RefillCopies: "3"}
	}
	return info, err
}

// shortSince is member a's watch, under storeDir, over a copy that b and c showed to lack 69 messages for as long as it takes to refill it,
// of a stream that somebody lowered.
//
//fixedwait:bubble
func shortSince(t *testing.T, storeDir string) *Watch {
	t.Helper()
	three := func(c *streamCopy) { c.copies, c.leader = 3, idOf("a") }
	mine := with(leader(held("a", 197, 70, 266)), three)
	whole := func(name string) map[string]streamCopy { return copies(with(held(name, 266, 1, 266), three), false) }
	w := answering(t, func(time.Duration) streamCopy { return mine }, func(time.Duration) map[string]report {
		return map[string]report{"b": {copies: whole("b")}, "c": {copies: whole("c")}}
	})
	w.storeDir, w.ns = storeDir, loweredCopy{w.ns.(ownCopyNow)}
	w.record.differs[pair{"S", idOf("b")}] = difference{since: time.Now().Add(-lookEvery), last: time.Now(), missing: 69}
	return w
}

// NO COPY IS TAKEN ANEW, AND NO STREAM'S COUNT RAISED, BEFORE THE ENGINE HAS IT REFILL, though the loop that would do so runs from the
// watch's start on: both change a stream's settings. The alarm stands from the first look on. ONCE THE ENGINE HAS IT, IT DOES.
//
// Mutation: do either from the start on; or have the loop that takes the first one's place refill nothing either.
func TestNothingIsRefilledBeforeTheEngineHasIt(t *testing.T) {
	t.Parallel()
	for _, refills := range []bool{false, true} {
		storeDir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			m := newMender(shortSince(t, storeDir))
			m.refills = refills
			m.mend(t.Context(), time.Now())
			if got := m.w.Short(); len(got) != 1 || (got[0].Refill != "") != refills || (len(m.lowered) == 1) != refills {
				t.Errorf("a member that may refill %t reports %+v, and has seen %d streams to raise", refills, got, len(m.lowered))
			}
		})
	}
	storeDir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		w := shortSince(t, storeDir)
		w.mends(t.Context(), false)
		defer func() { w.stopMending(); w.mending.Wait() }()
		for _, refills := range []bool{false, true} {
			if refills {
				w.Refill(t.Context(), 0)
			}
			time.Sleep(relookEvery + relookEvery/2)
			synctest.Wait()
			if got := w.Short(); len(got) != 1 || (got[0].Refill != "") != refills {
				t.Errorf("the engine has it refill %t, and it reports %+v", refills, got)
			}
		}
	})
}

// A stream deleted while its copy was taken anew, or while old blocks of it are kept, has no
// copy left to become whole: it counts as whole, or no other stream would be refilled again.
// Nobody holding it says so only where others answered and the broker confirms it.
func TestADeletedStreamLacksNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err      error
		answered time.Duration
		want     groupState
	}{
		"deleted":              {jetstream.ErrStreamNotFound, 0, groupWhole},
		"the broker is silent": {errors.New("no answer"), 0, groupUnknown},
		"nobody answered":      {jetstream.ErrStreamNotFound, time.Hour, groupUnknown},
	} {
		r, _ := threeCopies(held("a", 1, 1, 1), held("b", 1, 1, 1), held("c", 1, 1, 1), noon.Add(-c.answered))
		for member, said := range r.said {
			said.copies = map[string]streamCopy{}
			r.said[member] = said
		}
		m := menderOf(r, t.TempDir())
		m.w.streams = noStreams{err: c.err}
		if got := m.groupOf(t.Context(), "S", map[string]streamCopy{}, noon); got != c.want {
			t.Errorf("%s: the group is %d, want %d", name, got, c.want)
		}
	}
}

// Everyone is asked anew for what a judgement needs: at each look while a copy is short or
// filling, and once a minute for what is kept of whole copies.
func TestAMenderAsksForWhatItJudgesBy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		short bool
		after time.Duration
		want  bool
	}{
		"short":        {short: true, want: true},
		"just asked":   {after: lookEvery - time.Second},
		"a minute ago": {after: lookEvery, want: true},
	} {
		m := newMender(nil)
		m.heard = noon
		if got := m.asks(c.short, noon.Add(c.after)); got != c.want {
			t.Errorf("%s: asks %t, want %t", name, got, c.want)
		}
	}
}

// What a member set aside is judged by each look at the whole group, its restarts included,
// and gone after three days. A difference that didn't stand for a minute doesn't count.
func TestAMemberKeepsWhatItSetAsideForThreeWholeDays(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	a, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Dir(msgs)); err != nil {
		t.Fatal(err)
	}
	whole, short := held("b", 266, 1, 266), held("b", 197, 70, 266)
	m := (*mender)(nil)
	const (
		shortUntil = 25*time.Hour + 2*time.Minute
		// blinks is when two looks half a minute apart see a difference that is gone after.
		blinks = shortUntil + 24*time.Hour
	)
	look := func(at time.Duration, b streamCopy) {
		r, own := threeCopies(leader(held("a", 266, 1, 266)), b, held("c", 266, 1, 266), noon.Add(at))
		if m == nil {
			m = menderOf(r, storeDir)
		}
		m.w.record = r
		m.ends.next()
		kept, _ := m.keep(t.Context(), own, noon.Add(at))
		_, err := os.Stat(a.dir)
		if want := at <= shortUntil+72*time.Hour; (err == nil) != want || (kept["S"] != nil) != want {
			t.Fatalf("after %s: there %t, reported %t; want %t", at, err == nil, kept["S"] != nil, want)
		}
		if said := m.w.SetAside(); (len(said) == 1 && said[0].Dir == a.dir) != (kept["S"] != nil) {
			t.Fatalf("after %s: %+v is said to be kept, and %t is", at, said, kept["S"] != nil)
		}
	}
	for at := time.Duration(0); at <= shortUntil+73*time.Hour; at += time.Minute {
		if at%(5*time.Hour) == 0 {
			m = nil // The member started anew.
		}
		switch {
		case at == blinks:
			look(at, short)
			look(at+30*time.Second, short)
		case at > 25*time.Hour && at <= shortUntil:
			look(at, short)
		default:
			look(at, whole)
		}
	}
}

// THE ALARM STANDS UNTIL THE NEW COPY HAS BEEN SEEN WHOLE, however long it is filled and
// through a restart of this member: the short copy is gone, and what it lacked still lacks
// here. One that comes out short itself is an ordinary short copy again, which the next try
// may take. A difference found of the old copy says nothing about the new one.
func TestAShortCopyStaysReportedUntilTheNewOneIsWhole(t *testing.T) {
	t.Parallel()
	at := func(d time.Duration) time.Time { return noon.Add(d) }
	whole, stuck, short := held("a", 266, 1, 266), held("a", 40, 1, 40), held("a", 197, 70, 266)
	for name, c := range map[string]struct {
		later streamCopy
		// found is since when the new copy has been found short, if it was.
		found time.Duration
		// late is a copy that is seen gone only now, onLog one whose server left its raft log.
		late  bool
		onLog bool
		want  outcome
		still bool
	}{
		"filled whole":                          {later: whole, want: outcomeWhole},
		"stuck":                                 {later: stuck, want: outcomeOpen, still: true},
		"short for a look":                      {later: short, found: 2 * time.Hour, want: outcomeOpen, still: true},
		"short again":                           {later: short, found: 2*time.Hour - lookEvery, want: outcomeShort, still: true},
		"short again on the old one's log":      {later: short, found: 2*time.Hour - lookEvery, onLog: true, want: outcomeCut, still: true},
		"found of the old one, which went late": {later: stuck, found: time.Minute, late: true, want: outcomeOpen, still: true},
	} {
		storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
		a, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: at(-time.Hour), Members: groupIs(nil)}, noon)
		if err == nil {
			err = os.RemoveAll(filepath.Dir(msgs))
		}
		if err == nil && !c.onLog {
			err = os.RemoveAll(GroupDir(storeDir, "S-1"))
		}
		if err != nil {
			t.Fatal(err)
		}
		look := func(m *mender, copy streamCopy, d time.Duration) (*aside, []Short) {
			r, own := threeCopies(copy, leader(held("b", 266, 1, 266)), held("c", 266, 1, 266), at(d))
			m.w.record.said = r.said
			weighAll(m.w.record, own, at(d))
			m.ends.next()
			kept, err := m.keep(t.Context(), own, at(d))
			if err != nil || len(kept["S"]) != 1 {
				t.Fatalf("%s: %d kept (%v), want 1", name, len(kept["S"]), err)
			}
			return kept["S"][0], m.w.Short()
		}
		reported := []Short{{Stream: "S", Member: "b", Missing: 69, Since: at(-time.Hour), Whole: []string{"b", "c"},
			Refill: "being refilled since 2026-12-23T12:00:00Z; its old blocks are in " + a.dir, member: idOf("b")}}
		m := menderOf(recordOf("a"), storeDir)
		for _, d := range []time.Duration{time.Minute, time.Hour} {
			if got, says := look(m, stuck, d); got.Outcome != outcomeOpen || !reflect.DeepEqual(says, reported) {
				t.Errorf("%s: %s into the refill it is %q and reported as %+v, want %+v", name, d, got.Outcome, says, reported)
			}
		}
		m = menderOf(recordOf("a"), storeDir) // The member started anew.
		if !c.late {
			look(m, stuck, 2*time.Hour-time.Minute)
		}
		if c.found > 0 {
			m.w.record.differs[pair{"S", idOf("b")}] = difference{since: at(c.found), last: at(2 * time.Hour), missing: 69}
		}
		got, says := look(m, c.later, 2*time.Hour)
		if got.Outcome != c.want || (len(says) > 0) != c.still {
			t.Errorf("%s: %q, reported as %+v; want %q, reported %t", name, got.Outcome, says, c.want, c.still)
		}
		if c.want == outcomeOpen {
			// A second look, and one at a note that can't be read: not known is not whole.
			if got, _ := look(m, stuck, 2*time.Hour+relookEvery); got.Outcome != outcomeOpen {
				t.Errorf("%s: %q a look later", name, got.Outcome)
			}
			note := filepath.Join(a.dir, noteFile)
			if err := errOf(os.Remove(note), os.Mkdir(note, 0o700)); err != nil {
				t.Fatal(err)
			}
			if _, err := m.keep(t.Context(), map[string]streamCopy{}, at(3*time.Hour)); err == nil {
				t.Errorf("%s: a note that can't be read is no error", name)
			}
			if says := m.w.Short(); !reflect.DeepEqual(says, reported) {
				t.Errorf("%s: with its note unreadable it is reported as %+v, want %+v", name, says, reported)
			}
			continue
		}
		if filling := m.filling(); filling != "" {
			t.Errorf("%s: %s still holds up the next refill", name, filling)
		}
		if again, err := setAsideIn(storeDir, nil, never, at(2*time.Hour)); err != nil || len(again) != 1 || again[0].Outcome != c.want {
			t.Errorf("%s: the note in %s says %+v (%v), want %q", name, a.dir, again, err, c.want)
		}
	}
}

// One stream is refilled at a time, since each leaves another stream two copies for a while.
// The alarm of the next says what it waits for.
func TestTheNextStreamWaitsForTheOneBeingRefilled(t *testing.T) {
	t.Parallel()
	r, own := threeCopies(held("a", 197, 70, 266), leader(held("b", 266, 1, 266)), held("c", 266, 1, 266), noon)
	m := menderOf(r, t.TempDir())
	r.filling["R"] = Short{Stream: "R", Refill: "being refilled"}
	r.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	m.takeNext(t.Context(), own, nil, nil, noon)
	got := m.w.Short()
	if len(got) != 2 || got[0].Refill != "being refilled" || got[1].Refill != "not refilled: stream R is refilled first" {
		t.Errorf("reported %+v", got)
	}
	// Nor is one taken anew while it can't be read whether it was before.
	delete(r.filling, "R")
	m.takeNext(t.Context(), own, nil, errors.New("no such luck"), noon)
	if got := m.w.Short(); len(got) != 1 || !strings.HasSuffix(got[0].Refill, "can't be read or cleaned up: no such luck") {
		t.Errorf("with what was set aside unread: reported %+v", got)
	}
}

// ANOTHER MEMBER'S SHORT COPY HOLDS NOTHING UP HERE: once this member's own new copy is whole
// its alarm ends and its next short stream has its turn, though the third's copy of the first
// one stays short for days. Two members waiting for each other would wait for ever. The old
// blocks stay until every copy has been whole for three days.
func TestAnothersShortCopyHoldsUpNoRefillHere(t *testing.T) {
	t.Parallel()
	storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
	_, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour)}, noon)
	if err := errOf(err, os.RemoveAll(filepath.Dir(msgs)), os.RemoveAll(GroupDir(storeDir, "S-1"))); err != nil {
		t.Fatal(err)
	}
	m := menderOf(recordOf("a"), storeDir)
	const every = 10 * time.Minute
	for d := every; d <= 96*time.Hour; d += every {
		now := noon.Add(d)
		r, own := threeCopies(held("a", 266, 1, 266), leader(held("b", 266, 1, 266)), held("c", 197, 70, 266), now)
		m.w.record.said = r.said
		m.w.record.differs[pair{"T", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: now, missing: 69}
		m.ends.next()
		kept, err := m.keep(t.Context(), own, now)
		m.takeNext(t.Context(), own, kept, err, now)
		if err != nil || len(kept["S"]) != 1 {
			t.Fatalf("after %s: %d of S kept (%v), want its old blocks", d, len(kept["S"]), err)
		}
		// The second look on has an end to hold the new copy against. T has no copy here at
		// all, which is its own reason, not S.
		if says := m.w.Short(); d > every && (len(says) != 1 || says[0].Stream != "T" || strings.Contains(says[0].Refill, "first")) {
			t.Fatalf("after %s: reported %+v, want T alone, and not waiting for S", d, says)
		}
	}
}

// WHERE ANOTHER MEMBER GOT THE NEW COPY, since the cluster had one to spare, this one's is short no more: the alarm ends and the next stream
// has its turn, whatever that copy is like, for only who holds it can tell. The next start knows it too. The old blocks stay, and count for
// no try.
//
// Mutation: wait until it is seen whole; or end it before the group is complete, or before the new one is there.
func TestACopyThatWentToAnotherMemberIsNoneOfThisOnes(t *testing.T) {
	t.Parallel()
	in := func(members ...string) func(c *streamCopy) {
		return func(c *streamCopy) { c.copies, c.members = 3, ids(members...) }
	}
	bcd := in("b", "c", "d")
	for name, tc := range map[string]struct {
		group func(c *streamCopy) // What the leader says of it.
		own   bool
		d     uint64 // How many messages d's holds, 0 for no copy yet.
		want  outcome
	}{
		"whole":                     {bcd, false, 266, outcomeMoved},
		"still filling":             {bcd, false, 249, outcomeMoved},
		"short":                     {bcd, false, 197, outcomeMoved},
		"not made yet":              {bcd, false, 0, outcomeOpen},
		"nobody has its place yet":  {in("b", "c"), false, 0, outcomeOpen},
		"the count is lowered":      {func(c *streamCopy) { c.copies, c.members, c.lowered = 2, ids("b", "c"), true }, false, 0, outcomeOpen},
		"one on its way":            {func(c *streamCopy) { bcd(c); c.moving = true }, false, 266, outcomeOpen},
		"this member is counted":    {in("a", "b", "c"), false, 0, outcomeOpen},
		"this member has it itself": {in("a", "b", "c"), true, 0, outcomeWhole},
		"one copy fewer for good":   {func(c *streamCopy) { c.copies, c.members = 2, ids("b", "c") }, false, 0, outcomeMoved},
	} {
		for _, mailbox := range []bool{false, true} {
			is := func(m string, msgs uint64) streamCopy {
				if mailbox {
					return with(with(mail(m, msgs), tc.group), func(c *streamCopy) { c.last, c.least, c.most, c.place.index = 1000, 1000, 1000, 1000 })
				}
				return with(held(m, msgs, 1, 1000), tc.group)
			}
			storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two"})
			_, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour), Members: groupIs(nil)}, noon)
			if err := errOf(err, os.RemoveAll(filepath.Dir(msgs)), os.RemoveAll(GroupDir(storeDir, "S-1"))); err != nil {
				t.Fatal(err)
			}
			own := map[string]streamCopy{}
			if tc.own {
				own = copies(is("a", 266), false)
			}
			r := recordOf("a")
			for m, msgs := range map[string]uint64{"b": 266, "c": 266, "d": tc.d} {
				if msgs > 0 {
					r.said[idOf(m)] = report{at: noon, copies: copies(is(m, msgs), m == "b"), since: noon.Add(-settledFor)}
				}
			}
			m := menderOf(r, storeDir)
			m.ends = before(250)
			if tc.own { // Its own is judged by what the looks found, which takes more than one of a mailbox's.
				r.likened["S"] = &likened{held: map[peerID]bool{idOf("b"): true, idOf("c"): true}, since: noon}
			}
			kept, err := m.keep(t.Context(), own, noon)
			if err != nil || len(kept["S"]) != 1 || kept["S"][0].Outcome != tc.want {
				t.Errorf("%s, a mailbox %t: kept %+v (%v), want its old blocks, and %q", name, mailbox, kept["S"], err, tc.want)
				continue
			}
			if held, short := m.filling() != "", len(m.w.Short()) > 0; held != (tc.want == outcomeOpen) || short != held {
				t.Errorf("%s, a mailbox %t: it holds up the next refill: %t, and the alarm stands: %t", name, mailbox, held, short)
			}
			again := startedRecord("a")
			if notes, err := setAsideIn(storeDir, nil, never, noon); err != nil || len(notes) != 1 {
				t.Fatalf("%s: %d notes are read at the next start (%v)", name, len(notes), err)
			} else if again.recall(nil, notes); (len(again.filling) > 0) != (tc.want == outcomeOpen) {
				t.Errorf("%s, a mailbox %t: the next start takes the refill up again: %t", name, mailbox, len(again.filling) > 0)
			}
			if why := refusal(append(kept["S"], kept["S"]...), is("a", 266)); tc.want == outcomeMoved && why != "" {
				t.Errorf("%s, a mailbox %t: a copy that comes back later isn't made anew: %s", name, mailbox, why)
			}
		}
	}
}

// How long a member has been up is counted from the first answer of its server's start, and
// anew where it missed a regular question.
func TestAMemberIsUpSinceItsServerFirstAnswered(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	for _, c := range []struct {
		server      string
		after, want time.Duration
	}{
		{"1", 0, 0},
		{"1", time.Minute, 0},
		{"1", 2 * time.Minute, 0},
		{"2", 2*time.Minute + time.Second, 2*time.Minute + time.Second},
		{"2", 3 * time.Minute, 2*time.Minute + time.Second},
		{"2", 5 * time.Minute, 5 * time.Minute},
	} {
		r.hears(idOf("b"), c.server, nil, noon.Add(c.after))
		if got, want := r.said[idOf("b")].since, noon.Add(c.want); !got.Equal(want) {
			t.Errorf("server %s heard %s in: up since %s, want %s", c.server, c.after, got, want)
		}
	}
}

// Since when a copy stands still is counted from the first answer that showed it where it is,
// anew at each start of its server and after a regular question it missed.
func TestACopyStandsStillSinceItLastMoved(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	for _, c := range []struct {
		server      string
		last        uint64
		after, want time.Duration
	}{
		{"1", 40, 0, 0},
		{"1", 40, time.Minute, 0},
		{"1", 41, 2 * time.Minute, 2 * time.Minute},
		{"1", 41, 3 * time.Minute, 2 * time.Minute},
		{"2", 41, 4 * time.Minute, 4 * time.Minute},
		{"2", 41, 7 * time.Minute, 7 * time.Minute},
	} {
		r.hears(idOf("b"), c.server, map[string]streamCopy{"S": held("b", c.last, 1, c.last)}, noon.Add(c.after))
		if got, want := r.said[idOf("b")].stood["S"], noon.Add(c.want); !got.Equal(want) {
			t.Errorf("at %d on server %s, %s in: still since %s, want %s", c.last, c.server, c.after, got, want)
		}
	}
}

// A copy is not taken anew twice while its old blocks are there, nor onto a volume without
// the room for both, nor again right after a try that failed; the alarm is told why.
func TestWhyAShortCopyIsNotRefilled(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r, own := threeCopies(held("a", 197, 70, 266), with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.bytes = 1 << 61 }),
		held("c", 266, 1, 266), now)
	m, s := menderOf(r, t.TempDir()), Short{Stream: "S"}
	m.ends = before(250)
	r.known["S"] = known{Stream: "S", Since: now.Add(-time.Hour)}
	r.differs[pair{"S", idOf("b")}] = difference{known: now.Add(-time.Hour), since: now.Add(relookEvery - lookEvery), last: now, missing: 69}
	if why := m.takeAnew(t.Context(), s, own, nil, now); why != "the copies are compared for a minute first" {
		t.Errorf("known from the last run, and found by this one for less than a minute: %q", why)
	}
	r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-lookEvery), last: now, missing: 69}
	if why := m.takeAnew(t.Context(), s, own, []*aside{{Outcome: outcomeWhole, dir: "/kept/here"}}, now); !strings.Contains(why, "/kept/here") {
		t.Errorf("refilled days ago: %q", why)
	}
	if why := m.takeAnew(t.Context(), s, own, nil, now); !strings.Contains(why, "MiB free") {
		t.Errorf("no room: %q", why)
	}
	m.tried["S"], r.held["S"] = try{at: now.Add(-time.Minute), group: "S-1"}, "the last try failed: x"
	if why := m.takeAnew(t.Context(), s, own, nil, now); why != "the last try failed: x" {
		t.Errorf("a minute after a try that failed: %q", why)
	}
	delete(r.said, idOf("c"))
	m.tried["S"] = try{at: now.Add(-againAfter), group: "S-1"}
	r.full["S"] = map[peerID]fullness{idOf("c"): copyLacking}
	if why := m.takeAnew(t.Context(), s, own, nil, now); why != "member c is stopped or can't be reached: start it" {
		t.Errorf("a member away: %q", why)
	}
}

// acts is what happens to a member's copy or to the member while it looks: its server drops
// the copy, the member stops, the copy's mark can't be read any more, or the leader's copy outgrows
// the volume.
type acts struct{ drop, stop, unreadable, grow func() }

// WHAT THE LAST TWO LOOKS FIND DECIDES, once the old blocks have their second names. Where the
// group can't do without the copy any more nobody is asked for anything, the alarm says why,
// those names go, and it is no failed try: the next look tries again. Nor does it say before that the copy is being refilled. Each look needs every
// other member's own answer: one from before doesn't count, nor does what this node finds as it
// stops itself. Where the server has let the copy go by then, on somebody else's word, the
// names are all that is left of it, and stay. They stay too where it can't be told whether it
// has, and that is a failed try.
func TestTheLastLooksDecideWhetherACopyGoes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// atLook is called in each of the last two looks, once the answers are in, and says
		// what c does when it is asked next: answer, be silent, or answer without its streams.
		atLook func(look int, own *ownCopy, does acts)
		c      func(question int) (answers, off bool)
		// want is how the alarm's words on the refill begin.
		want               string
		asked, kept, tried bool
	}{
		"the group can do without it": {want: "being refilled since", asked: true, kept: true},
		"a member joins the group": {want: "not refilled: a member is leaving or joining the stream's group",
			atLook: func(_ int, own *ownCopy, _ acts) { own.members = ids("a", "b") }},
		"a member just stopped": {want: "not refilled: member c gave no answer within 1s, and is asked again",
			c: func(question int) (bool, bool) { return question < 2, false }},
		"a member missed the first of them": {want: "not refilled: member c gave no answer within 1s, and is asked again",
			c: func(question int) (bool, bool) { return question > 1, false }},
		"a member's streams were just switched off": {want: "not refilled: member c's broker switched its streams off: restart that member",
			c: func(question int) (bool, bool) { return true, question == 2 }},
		"this node's own streams were just switched off": {want: "not refilled: this node's own copy can't be read",
			atLook: func(_ int, own *ownCopy, _ acts) { own.streamCopy = switchedOff }},
		"this node is stopping": {want: "not refilled: this node is stopping",
			atLook: func(look int, _ *ownCopy, does acts) {
				if look == 2 {
					does.stop()
				}
			}},
		"the volume has no room for it any more": {want: "not refilled: the volume has ",
			atLook: func(look int, _ *ownCopy, does acts) {
				if look == 2 {
					does.grow()
				}
			}},
		"it can't be told whether the copy went": {want: "not refilled: the last try failed: ", kept: true, tried: true,
			atLook: func(look int, own *ownCopy, does acts) {
				if own.members = ids("a", "b"); look == 1 {
					does.unreadable()
				}
			}},
		"somebody else had it let go": {want: "being refilled since", kept: true,
			atLook: func(_ int, own *ownCopy, does acts) {
				does.drop()
				own.streamCopy = nil
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			r, own := threeCopies(with(held("a", 197, 70, 266), func(c *streamCopy) { c.leader = idOf("b") }), leader(held("b", 266, 1, 266)), held("c", 266, 1, 266), now)
			storeDir, msgs := blocksOf(t, "S", map[string]string{"1.blk": "one"})
			drop := func() {
				if err := errors.Join(os.RemoveAll(filepath.Dir(msgs)), os.RemoveAll(GroupDir(storeDir, "S-1"))); err != nil {
					t.Error(err)
				}
			}
			unreadable := func() { // A link to itself: no user can read it.
				mark := filepath.Join(streamDir(storeDir, "S"), markFile)
				if err := errors.Join(os.Remove(mark), os.Symlink(markFile, mark)); err != nil {
					t.Error(err)
				}
			}
			var asked atomic.Bool
			var watched atomic.Pointer[Watch]
			w := (&groupOfThree{asked: func(_ int, _ bool, m *nats.Msg) {
				if says := watched.Load().Short(); !asked.Swap(true) && (len(says) != 1 || !strings.Contains(says[0].Refill, "is asked to let this node's copy go")) {
					t.Errorf("while the group is asked the alarm says %+v", says)
				}
				drop()
				answer(t, m, server.JSApiStreamRemovePeerResponse{Success: true})
			}}).watch(t)
			mine := with(own["S"], func(c *streamCopy) { c.created = now.Add(-time.Hour) })
			counts := &ownCopy{&mine}
			own["S"] = mine
			grow := func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				copies := r.said[idOf("b")].copies
				copies["S"] = with(copies["S"], func(c *streamCopy) { c.bytes = 1 << 60 })
			}
			w.ns, w.record, w.storeDir, w.wake = counts, r, storeDir, make(chan struct{}, 1)
			watched.Store(w)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			call := -1 // The one that let the copy be set aside is before the last two looks, of two each.
			w.stopped = func() ([]stoppedwrites.Stop, error) {
				if says := w.Short(); !asked.Load() && (len(says) != 1 || strings.Contains(says[0].Refill, "being refilled")) {
					t.Errorf("before the group is asked for anything the alarm says %+v", says)
				}
				if call++; call > 0 && call%2 == 0 && c.atLook != nil {
					c.atLook(call/2, counts, acts{drop, stop, unreadable, grow})
				}
				return nil, nil
			}
			go func() {
				for question := 1; ; question++ {
					select {
					case <-t.Context().Done():
						return
					case <-w.wake:
					}
					w.mu.Lock()
					r.hears(idOf("b"), "", r.said[idOf("b")].copies, time.Now())
					answers, off := true, false
					if c.c != nil {
						answers, off = c.c(question)
					}
					switch {
					case off:
						r.hearsOff(idOf("c"), "", nil, time.Now())
					case answers:
						r.hears(idOf("c"), "", r.said[idOf("c")].copies, time.Now())
					}
					w.mu.Unlock()
				}
			}()
			m := newMender(w)
			m.ends = before(250)
			r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-lookEvery), last: now, missing: 69}
			r.known["S"], r.met["S"] = known{Stream: "S", Since: now.Add(-time.Hour)}, true
			m.takeNext(ctx, own, nil, nil, now)
			if _, knows := r.known["S"]; !c.kept && (!knows || !r.met["S"] || r.mustMeet["S"]) {
				t.Errorf("a try that was given up took what was known of the copy: from the last run %t, that it met the others %t", knows, r.met["S"])
			}
			if got := w.Short(); len(got) != 1 || !strings.HasPrefix(got[0].Refill, c.want) {
				t.Errorf("reported %+v, want the refill %q", got, c.want)
			}
			if asked.Load() != c.asked {
				t.Errorf("the group is asked to let the copy go: %t, want %t", asked.Load(), c.asked)
			}
			if last, tried := m.tried["S"]; tried != c.tried || tried && (last.group != "S-1" || !last.created.Equal(mine.created)) {
				t.Errorf("it counts as a failed try of that stream, after which the next one waits for ten minutes: %t (%+v), want %t", tried, last, c.tried)
			}
			if kept, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*", noteFile)); err != nil || len(kept) > 0 != c.kept {
				t.Errorf("%q kept (%v), want them kept %t", kept, err, c.kept)
			}
		})
	}
}

// A copy is not given away where this member's broker couldn't fill the new one: it stopped
// writing, whichever stream it was, or can't tell. Nothing is set aside, nobody is asked for
// the copy, and the alarm says which.
func TestNoCopyIsGivenAwayByABrokerThatStoppedWriting(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, c := range map[string]struct {
		stops []stoppedwrites.Stop
		err   error
		want  string
	}{
		"another stream stopped":   {stops: []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: "T"}}, want: "stream_writes_stopped"},
		"stopped, the rest unread": {[]stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}, stoppedwrites.ErrUnread, "stream_writes_stopped"},
		"unread":                   {err: stoppedwrites.ErrUnread, want: "can't say"},
	} {
		r, own := threeCopies(held("a", 197, 70, 266), leader(held("b", 266, 1, 266)), held("c", 266, 1, 266), now)
		storeDir := t.TempDir()
		m := menderOf(r, storeDir)
		m.ends = before(250)
		m.w.stopped = func() ([]stoppedwrites.Stop, error) { return c.stops, c.err }
		r.differs[pair{"S", idOf("b")}] = difference{since: now.Add(-lookEvery), last: now, missing: 69}
		m.takeNext(t.Context(), own, nil, nil, now)
		if got := m.w.Short(); len(got) != 1 || !strings.Contains(got[0].Refill, c.want) {
			t.Errorf("%s: reported %+v, want the copy still short, and %q", name, got, c.want)
		}
		if _, err := os.Stat(filepath.Join(storeDir, AsideDir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: something was set aside (%v)", name, err)
		}
	}
}
