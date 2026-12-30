package shortcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// nameOf is the name of one of the tests' members, none for no member.
func nameOf(member peerID) string { return recordOf("a").names[member] }

// ownCopy is the server of member a, as one that counts this copy of stream S, or none, or that
// has its streams [switchedOff].
type ownCopy struct{ *streamCopy }

var switchedOff = &streamCopy{}

func (ownCopy) Name() string { return "a" }

func (c ownCopy) Jsz(*server.JSzOptions) (*server.JSInfo, error) {
	info := &server.JSInfo{Now: time.Now(), Disabled: c.streamCopy == switchedOff}
	if c.streamCopy == nil || info.Disabled {
		return info, nil
	}
	s := server.StreamDetail{Name: "S", RaftGroup: c.group, Created: c.created, Cluster: &server.ClusterInfo{Leader: nameOf(c.leader)},
		Config: &server.StreamConfig{Name: "S", Replicas: c.copies, Storage: server.FileStorage, MaxAge: c.keepsFor, MaxBytes: c.ceiling},
		State:  server.StreamState{Msgs: c.msgs, Bytes: c.bytes, FirstSeq: c.first, LastSeq: c.last, FirstTime: c.firstAt}}
	if c.dropsOnAcks {
		s.Config.Retention = server.InterestPolicy
	}
	for _, member := range c.members {
		if member != idOf("a") && member != c.leader {
			s.Cluster.Replicas = append(s.Cluster.Replicas, &server.PeerInfo{Name: nameOf(member), Peer: string(member)})
		}
	}
	info.AccountDetails = []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{s}}}
	return info, nil
}

// Raftz has the copy's raft group run for as long as it is written. Asked for every group it says who leads it.
func (c ownCopy) Raftz(opts *server.RaftzOptions) *server.RaftzStatus {
	if opts.GroupFilter == "" && c.streamCopy != nil {
		return &server.RaftzStatus{server.DEFAULT_GLOBAL_ACCOUNT: {c.group: {State: server.Follower.String(), Term: c.term, Leader: string(c.ledBy)}}}
	}
	return groupsSaid(opts.GroupFilter, c.streamCopy != nil && opts.GroupFilter == c.group && c.writes != writingStopped)
}

// groupsSaid is a server's answer about group, which it runs or doesn't.
func groupsSaid(group string, runs bool) *server.RaftzStatus {
	if !runs {
		return &server.RaftzStatus{}
	}
	return &server.RaftzStatus{server.DEFAULT_GLOBAL_ACCOUNT: {group: {State: server.Follower.String()}}}
}

// Only another member's answer is taken, never this one's own. A member whose server switched
// its streams off is still one, by a group held here, by one that another reports, or by what
// it said before. A server that runs no JetStream answers the same and is none: it may be gone
// a moment later, and every look would wait for it. What runs a member is what its answer names.
func TestOnlyAnotherMembersAnswerCounts(t *testing.T) {
	t.Parallel()
	off := &server.JSInfo{Disabled: true}
	for name, c := range map[string]struct {
		from        *server.ServerInfo
		data        *server.JSInfo
		counts, off bool
	}{
		"another member":                     {&server.ServerInfo{Name: "b"}, &server.JSInfo{}, true, false},
		"this one":                           {&server.ServerInfo{Name: "a"}, &server.JSInfo{}, false, false},
		"one that says no counts":            {&server.ServerInfo{Name: "b"}, nil, false, false},
		"one that names no server":           {nil, &server.JSInfo{}, false, false},
		"one of a group here, switched off":  {&server.ServerInfo{Name: "c"}, off, true, true},
		"one of another group, switched off": {&server.ServerInfo{Name: "d"}, off, true, true},
		"one heard before, switched off":     {&server.ServerInfo{Name: "e"}, off, true, true},
		"one without JetStream":              {&server.ServerInfo{Name: "x"}, off, false, false},
	} {
		own := held("a", 266, 1, 266)
		w := &Watch{ns: ownCopy{&own}, stopped: writesAll, record: recordOf("a")}
		w.record.said[idOf("b")] = report{copies: copies(with(held("b", 9, 1, 9), func(c *streamCopy) { c.members = ids("b", "d") }), false)}
		w.record.said[idOf("e")] = report{}
		if c.from != nil {
			c.from.Metadata = RunBy(c.from.Name + ":1")
		}
		body, err := json.Marshal(server.ServerAPIJszResponse{Server: c.from, Data: c.data})
		if err != nil {
			t.Fatal(err)
		}
		w.answered(&nats.Msg{Data: body})
		if c.counts && w.record.runs[idOf(c.from.Name)].process != c.from.Name+":1" {
			t.Errorf("%s: it is run by %q", name, w.record.runs[idOf(c.from.Name)].process)
		}
		counts, off := false, false
		for member, said := range w.record.said {
			if !said.at.IsZero() {
				counts, off = c.from != nil && member == idOf(c.from.Name), said.off
			}
		}
		if counts != c.counts || off != c.off {
			t.Errorf("%s: counts %t, with its streams off %t; want %t, %t", name, counts, off, c.counts, c.off)
		}
	}
}

// A SERVER THAT HAS SWITCHED ITS STREAMS OFF SHOWS NO COPIES, and what its member's lacked they
// still lack: the alarm stands, and the note for the next start with it. What the others say
// counts on.
func TestAMemberWithItsOwnStreamsOffKeepsWhatItKnows(t *testing.T) {
	t.Parallel()
	w := &Watch{ns: brokenServer{}, stopped: writesAll, storeDir: t.TempDir(), record: newRecord("a")}
	w.record.differs[pair{"S", idOf("b")}] = difference{since: noon.Add(-lookEvery), last: noon, missing: 69}
	w.remember()
	body, err := json.Marshal(server.ServerAPIJszResponse{Server: &server.ServerInfo{Name: "c"}, Data: &server.JSInfo{}})
	if err != nil {
		t.Fatal(err)
	}
	w.answered(&nats.Msg{Data: body})
	w.remember()
	noted, err := readKnown(w.storeDir)
	if got := w.record.short(noon); len(got) != 1 || len(noted) != 1 || err != nil || w.record.said[idOf("c")].at.IsZero() || w.record.names.of(idOf("c")) != "c" {
		t.Errorf("reported %+v, noted %+v (%v), c's answer taken: %t", got, noted, err, !w.record.said[idOf("c")].at.IsZero())
	}
}

// A server that says it is there is asked at once when this member holds a stream whose copy
// there it hasn't compared since it last asked; the same words from any other server, every
// ten seconds from each, ask nobody.
func TestAServerThatJoinsIsAskedAtOnce(t *testing.T) {
	t.Parallel()
	w := &Watch{wake: make(chan struct{}, 1), record: recordOf("a")}
	w.record.look(copies(held("a", 266, 1, 266), true), copies(held("b", 266, 1, 266), false), noon)
	for name, c := range map[string]struct {
		says string
		want bool
	}{
		"a member not heard": {`{"server":{"name":"c","id":"C"},"statsz":{}}`, true},
		"a member heard":     {`{"server":{"name":"b","id":"B"},"statsz":{}}`, false},
		"this member":        {`{"server":{"name":"a","id":"A"},"statsz":{}}`, false},
		"no member":          {`{"server":{"name":"leaf","id":"L"},"statsz":{}}`, false},
		"no name":            {`{"server":{"id":"X"}}`, false},
		"not a report":       {`x`, false},
	} {
		w.announced(&nats.Msg{Data: []byte(c.says)})
		asked := false
		select {
		case <-w.wake:
			asked = true
		default:
		}
		if asked != c.want {
			t.Errorf("%s: asked at once %t, want %t", name, asked, c.want)
		}
	}
}

// THIS MEMBER'S COPIES ARE READ BEFORE THE OTHERS ARE ASKED, each time everyone is: what one of them
// answers then is held against a look that is older than its own ([compare], [record.madeUp]). Who lagged
// behind at the last question doesn't count at the next.
func TestTheOwnCopiesAreReadBeforeTheOthersAreAsked(t *testing.T) {
	t.Parallel()
	w := (&groupOfThree{}).watch(t)
	w.system, w.answers, w.wake = w.engine, w.engine.NewInbox(), make(chan struct{}, 1)
	questions, err := w.engine.SubscribeSync(fmt.Sprintf("$SYS.REQ.SERVER.%s.*", everyServer)) // Two at each look.
	if err != nil {
		t.Fatal(err)
	}
	type look struct{ asked, before, lagged int }
	reads, looks := 0, make(chan look, 3)
	w.ns = ownCopyNow(func() *streamCopy {
		reads++
		if err := w.engine.Flush(); err != nil { // What was asked by now has come back.
			t.Error(err)
		}
		asked, _, err := questions.Pending()
		if err != nil {
			t.Error(err)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		looks <- look{asked, int(w.record.before["S"].msgs), len(w.record.lagged)}
		w.record.lagged["S"] = true
		return new(held("a", uint64(reads), 1, uint64(reads)))
	})
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { defer close(ran); w.run(ctx) }()
	for n := range 3 {
		if got := <-looks; got != (look{2 * n, n, 0}) {
			t.Errorf("read %d of this member's copies comes after %d questions and finds read %d kept and %d streams that lagged, want %d, %d and none",
				n+1, got.asked, got.before, got.lagged, 2*n, n)
		}
		if n < 2 {
			w.askEveryone()
		}
	}
	stop()
	<-ran
}

// WHILE A COPY IS IN QUESTION ITS MEMBER IS ASKED AT EACH TICK, FOR THAT ALONE: a regular look gives the leads of consumers
// away by copies of its own that seem short for a moment, and comes no sooner for another's.
//
// Mutation: have the regular look come at that tick, or none at all; ask everyone, or for the streams' settings too.
func TestACopyInQuestionIsAskedForAlone(t *testing.T) {
	t.Parallel()
	w := (&groupOfThree{}).watch(t)
	w.system, w.answers, w.wake = w.engine, w.engine.NewInbox(), make(chan struct{}, 1)
	mine := mail("a", 990)
	w.ns, w.stopped, w.record = ownCopy{&mine}, writesAll, recordOf("a")
	w.record.groups["S"], w.record.own = ids("a", "b", "c"), copies(mine, false)
	w.record.weighed(pair{"S", idOf("c")}, copyLacking, lack{Missing: 1})
	for _, member := range []string{"b", "c"} {
		w.record.hears(idOf(member), strings.ToUpper(member)+"1", nil, time.Now())
	}
	questions, err := w.engine.SubscribeSync("$SYS.REQ.SERVER.*.*")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { defer close(ran); w.run(ctx) }()
	defer func() { stop(); <-ran }()
	for n, end := range []string{writesSaid, countsSaid, placeSaid + mine.group, closerSaid, placeSaid + mine.group, placeSaid + mine.group} { // The first two are the regular look.
		asked, err := questions.NextMsg(4 * relookEvery)
		if err != nil {
			t.Fatalf("question %d never comes: %v", n+1, err)
		}
		whom, settings := everyServer, n == 1 || n == 3 // The other time for who reads the streams, which is told with them.
		if n > 1 {
			whom = "C1"
		}
		var of server.JSzOptions
		if err := json.Unmarshal(asked.Data, &of); err != nil {
			t.Fatal(err)
		}
		if asked.Reply != w.answers+end || !strings.HasPrefix(asked.Subject, "$SYS.REQ.SERVER."+whom+".") || of.Config != settings {
			t.Errorf("question %d is put to %q and answered to %q, for the settings too: %t; want it put to %s, the end %q, and %t",
				n+1, asked.Subject, asked.Reply, of.Config, whom, end, settings)
		}
		w.mu.Lock()
		w.record.heard = map[pair]bool{{"S", idOf("b")}: true, {"S", idOf("c")}: true}
		w.mu.Unlock()
	}
}

// AND ITS ANSWERS PROVE A COPY as those of the regular looks do: of a member that came back from a crash, and of this one.
//
// Mutation: take them for a mailbox that is looked at closer alone.
func TestAnAnswerAskedForAloneProvesACopy(t *testing.T) {
	t.Parallel()
	in := func(c *streamCopy) { c.group, c.members = "S-1", ids("a", "c") }
	own, whole := copies(with(held("a", 266, 1, 266), in), false), copies(with(held("c", 266, 1, 266), in), false)
	w, now := &Watch{record: recordOf("a"), closer: make(chan struct{}, 1)}, time.Now()
	r, c := w.record, idOf("c")
	r.runs[c], r.runs[r.self] = run{crashed: true}, run{crashed: true, began: now}
	r.hears(c, "C1", whole, now)
	r.look(own, whole, now)
	for _, l := range []struct {
		after time.Duration
		want  bool
	}{{5 * time.Second, false}, {staysFor, true}} {
		r.closerAsked[c] = question{own: own}
		w.answeredCloser(c, own, whole, now.Add(l.after))
		if is, mine := r.told(pair{"S", c}) == copyWhole, r.proven("S", ids("a", "c")); is != l.want || mine != l.want {
			t.Errorf("after %v its copy is whole: %t, and this one's: %t, want %t", l.after, is, mine, l.want)
		}
	}
}

// Everyone is asked again once a minute, and at each tick while a copy this leader waits for
// hasn't been compared, or while this member no longer writes one that it holds: the mail whose
// reading it leads waits for the answer.
//
// Mutation: wait out the minute with a copy that stands still.
func TestALeaderAsksOnWhileAMemberIsAway(t *testing.T) {
	t.Parallel()
	w := &Watch{stopped: writesAll, record: recordOf("a")}
	now := time.Now()
	if w.due(now) || !w.due(now.Add(-lookEvery)) {
		t.Errorf("due right after an ask %t, a minute after %t; want false and true", w.due(now), w.due(now.Add(-lookEvery)))
	}
	r := w.record
	r.groups["S"], r.heard = ids("a", "b", "c"), map[pair]bool{{"S", idOf("b")}: true, {"S", idOf("c")}: true}
	if w.due(now) {
		t.Error("everyone was compared, and is asked again at the next tick")
	}
	for stream, want := range map[string]bool{"S": true, "GONE": false} {
		w.stopped = func() ([]stoppedwrites.Stop, error) {
			return []stoppedwrites.Stop{{Scope: stoppedwrites.Stream, Stream: stream}}, stoppedwrites.ErrUnread
		}
		if w.due(now) != want {
			t.Errorf("with its copy of %s no longer written: due %t, want %t", stream, !want, want)
		}
	}
	w.stopped = func() ([]stoppedwrites.Stop, error) {
		return []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}, stoppedwrites.ErrUnread
	}
	if !w.due(now) {
		t.Error("with its list of streams no longer written: not due, want it")
	}
	w.stopped, w.record = writesAll, recordOf("a")
	w.record.look(copies(held("a", 266, 1, 266), true), copies(held("b", 266, 1, 266), false), now)
	if !w.due(now) {
		t.Error("c's copy was not compared, and nobody is asked at the next tick")
	}
}
