package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/machine"
)

// groupAnswers is one look at stream S, whose copies b and c report, and the raft logs of its
// group.
func groupAnswers(b, c streamCopy, logB, logC raftLog) answers {
	out := noAnswers(recordOf("a").names)
	for member, said := range map[string]struct {
		c streamCopy
		l raftLog
	}{"b": {b, logB}, "c": {c, logC}} {
		if said.c.group != "" {
			said.c.copies = 3
			out.copies[idOf(member)] = map[string]streamCopy{"S": said.c}
		}
		if said.l.ID != "" {
			out.logs[idOf(member)] = map[string]raftLog{"S-1": said.l}
		}
	}
	return out
}

// A copy is emptied only while every other member holds whatever this one ever acknowledged,
// which their raft logs tell and their streams don't: each case but the first two is a reason
// not to.
func TestWhenACopyMayBeEmptied(t *testing.T) {
	t.Parallel()
	whole := leader(held("b", 266, 1, 266))
	third, short := held("c", 266, 1, 266), held("c", 197, 70, 266)
	led := raftLog{ID: "B", State: "LEADER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	follows := raftLog{ID: "C", State: "FOLLOWER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	log := func(l raftLog, change func(*raftLog)) raftLog { change(&l); return l }
	had := &counts{Messages: 197, First: 70, Last: 266}
	known1 := known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Held: had, Members: groupIs(map[string]fullness{"b": copyWhole, "c": copyWhole})}
	mailbox := func(c *streamCopy) { c.dropsOnAcks = true }
	had990 := func(b fullness) known {
		return known{Stream: "S", Group: "S-1", Held: &counts{Messages: 990, First: 11, Last: 1000}, Members: groupIs(map[string]fullness{"b": b, "c": copyLacking})}
	}
	// c was called short, and is the one that this copy is short beside, or held more since than the one it was short beside.
	beside, unlikely := known1, known1
	beside.Member, beside.Members = idOf("c"), groupIs(map[string]fullness{"c": copyLacking})
	unlikely.Members = groupIs(map[string]fullness{"c": copyLacking})
	unlikely.Members[idOf("c")] = noted{Name: "c", Copy: copyLacking, Lack: lack{Missing: 8, Beside: idOf("a"), Unlikely: true}}
	noting := func(b, c fullness) known {
		k := known1
		k.Members = groupIs(map[string]fullness{"b": b, "c": c})
		return k
	}
	for name, c := range map[string]struct {
		k          known
		b, c       streamCopy
		logB, logC raftLog
		before     *answers
		off        string
		// settling is who started a moment ago after a crash.
		settling string
		why      string
		gone     bool
	}{
		"both others whole": {b: whole, c: third, logB: led, logC: follows},
		"a member away that this copy was short beside, itself called short": {k: beside, b: whole, logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"a member away whose find is unlikely": {k: unlikely, b: whole, logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"a member whose find is unlikely lacks more than this one, and its log isn't told": {k: unlikely, b: whole, c: held("c", 150, 117, 266), logB: led,
			why: "member c is stopped or can't be reached: start it"},
		"the third as short":       {b: whole, c: short, logB: led, logC: follows},
		"the third further by now": {b: whole, c: held("c", 270, 1, 270), logB: led, logC: log(follows, func(l *raftLog) { l.PIndex = 44 }), why: "can't be told"},
		// Its stream ends where the leader's does: the write is in the leader's log alone.
		"a write the third hasn't got": {b: whole, c: third, logB: led, logC: log(follows, func(l *raftLog) { l.PIndex = 39 }), why: "member c is still catching up"},
		"the third's stream not there": {b: whole, c: held("c", 265, 1, 265), logB: led, logC: follows, why: "member c is still catching up"},
		"the third being caught up":    {b: whole, c: third, logB: led, logC: log(follows, func(l *raftLog) { l.CatchingUp = true }), why: "member c is still catching up"},
		"the third's end is of another term": {b: whole, c: third, logB: led, logC: log(follows, func(l *raftLog) { l.PTerm = 6 }),
			why: "member c is still catching up"},
		"the third in another term":         {b: whole, c: third, logB: led, logC: log(follows, func(l *raftLog) { l.Term = 8 }), why: "member c is still catching up"},
		"the third follows another":         {b: whole, c: third, logB: led, logC: log(follows, func(l *raftLog) { l.Leader = "C" }), why: "member c is still catching up"},
		"the third away":                    {b: whole, logB: led, why: "member c is stopped or can't be reached: start it"},
		"the third's log not told":          {b: whole, c: third, logB: led, why: "member c is stopped or can't be reached: start it"},
		"the third holds more":              {b: leader(held("b", 197, 70, 266)), c: third, logB: led, logC: follows, why: "member c holds messages the leader doesn't"},
		"the leader away":                   {c: third, logC: follows, why: "no member that answers leads the stream"},
		"nobody leads":                      {b: held("b", 266, 1, 266), c: third, logB: led, logC: follows, why: "no member that answers leads the stream"},
		"the leader has nothing of its own": {b: whole, c: third, logB: log(led, func(l *raftLog) { l.PTerm = 6 }), logC: follows, why: "only just been elected"},
		"the leader's log is a follower's":  {b: whole, c: third, logB: log(led, func(l *raftLog) { l.State = "FOLLOWER" }), logC: follows, why: "only just been elected"},
		// It may still be cut, and this copy then filled from what is left. While it runs, a refill waits as long.
		"the leader just back after a crash": {b: whole, c: third, logB: led, logC: follows, settling: "b",
			why: "member b, which leads the stream, has been up for less than two minutes after a stop that wasn't clean"},
		"the third just back after a crash": {b: whole, c: third, logB: led, logC: follows, settling: "c"},
		"nobody led at the look before": {b: whole, c: third, logB: led, logC: follows, why: "only just been elected",
			before: &answers{}},
		"the leader's server is another start's": {b: with(whole, func(c *streamCopy) { c.server = "new" }), c: third, logB: led, logC: follows,
			before: ptr(groupAnswers(whole, third, led, follows)), why: "only just been elected"},
		"a stream made anew": {k: known{Stream: "S", Group: "S-0", Held: had}, b: whole, c: third, logB: led, logC: follows, why: "made anew or moved"},
		"the count lowered":  {b: with(whole, func(c *streamCopy) { c.lowered = true }), c: third, logB: led, logC: follows, why: "leaving or joining"},
		"the third no longer written": {b: whole, c: stopped(third), logB: led, logC: follows,
			why: "member c's broker no longer writes its copy: restart that member, once its volume is well"},
		// Its log goes on, and its copy may be the last that holds what the leader lost.
		"the third no longer written, taken for the only whole one": {k: noting(copyLacking, copyWhole), b: whole, c: stopped(third), logB: led, logC: follows,
			why: "member c's broker no longer writes its copy: copy its stream.store_dir while it runs, then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"},
		"the third no longer written, taken for short": {k: noting(copyLacking, copyLacking), b: whole, c: stopped(short), logB: led, logC: follows,
			why: "member c's broker no longer writes its copy: copy its stream.store_dir while it runs, then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"},
		"the third no longer written, and its group closed": {b: whole, c: stopped(third), logB: led,
			why: "member c's broker no longer writes its copy: restart that member, once its volume is well"},
		"the third can't say whether it is written": {b: whole, c: untold(third), logB: led, logC: follows},
		"the leader stands still":                   {b: stopped(whole), c: third, logB: led, logC: follows, why: "no member that answers leads the stream"},
		"a member moving":                           {b: with(whole, func(c *streamCopy) { c.moving = true }), c: third, logB: led, logC: follows, why: "leaving or joining"},
		"the group let this one go": {b: with(whole, func(c *streamCopy) { c.members = ids("b", "c") }), c: third, logB: led, logC: follows,
			gone: true},
		"this copy held more before it lost its files": {k: known{Stream: "S", Group: "S-1", Held: &counts{Messages: 280, First: 1, Last: 266}},
			b: whole, c: third, logB: led, logC: follows, why: "this node's copy held messages that the leader doesn't"},
		// 990 here, 800 at the leader, 500 at the third: the only whole one, which held more, is gone.
		"this short copy is the fullest there is": {k: known{Stream: "S", Group: "S-1", Member: idOf("d"), Missing: 10, Held: &counts{Messages: 990, First: 11, Last: 1000}},
			b: leader(held("b", 800, 201, 1000)), c: held("c", 500, 501, 1000), logB: led, logC: follows, why: "this node's copy held messages that the leader doesn't"},
		// Then the leader took on a hundred more than it had, and 110 of this copy's are still missing there.
		"this copy may have held more, and the leader took on some since": {k: known{Stream: "S", Group: "S-1", Held: &counts{Messages: 990, First: 11, Last: 1000}},
			b: leader(held("b", 900, 201, 1100)), c: held("c", 800, 301, 1100), logB: led, logC: follows,
			why: "it can't be told whether this node's copy held messages that the leader doesn't"},
		"the same of a mailbox, whose letters were read": {k: known{Stream: "S", Group: "S-1", Held: &counts{Messages: 990, First: 11, Last: 1000}},
			b: with(leader(held("b", 900, 201, 1100)), mailbox), c: with(held("c", 900, 201, 1100), mailbox), logB: led, logC: follows},
		// As many new ones hide what the leader lacks, and this member saw it before it stopped.
		"the leader lacked some when it was last compared": {k: had990(copyLacking),
			b: leader(held("b", 1000, 201, 1200)), c: held("c", 900, 301, 1200), logB: led, logC: follows,
			why: "the leader's copy lacked messages when it was last compared with this node's"},
		"the leader was whole when it was last compared": {k: had990(copyWhole),
			b: leader(held("b", 1000, 201, 1200)), c: held("c", 900, 301, 1200), logB: led, logC: follows},
		"nobody noted what this copy held": {k: known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69},
			b: whole, c: third, logB: led, logC: follows, why: "this node has no note of how many messages its copy held"},
		"this copy held as much before": {k: known{Stream: "S", Group: "S-1", Held: &counts{Messages: 260, First: 1, Last: 260}},
			b: whole, c: third, logB: led, logC: follows},
		"the third's streams are off": {b: whole, logB: led, off: "c", why: "member c's broker switched its streams off: restart that member, once its volume is well"},
		// It held the most, and nobody has shown that another holds as much.
		"the only whole one away": {k: noting(copyLacking, copyWhole), b: whole, logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"the only whole one's streams are off": {k: noting(copyLacking, copyWhole), b: whole, logB: led, off: "c",
			why: "member c's broker switched its streams off: copy its stream.store_dir while it runs, then, once its volume is well, restart that member with crewlet fleet restart, which says when to force it"},
		"one never seen away": {k: noting(copyWhole, copyUnseen), b: whole, logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"a short one away": {k: noting(copyWhole, copyLacking), b: whole, logB: led, why: "member c is stopped or can't be reached: start it"},
		// It was whole beside c when this member stopped, and has lost some since.
		"one away that was whole beside the leader": {k: noting(copyWhole, copyWhole), b: leader(held("b", 100, 167, 266)), logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
	} {
		if c.k.Stream == "" {
			c.k = known1
		}
		now := groupAnswers(c.b, c.c, c.logB, c.logC)
		now.off, now.settling = map[peerID]bool{idOf(c.off): true}, map[peerID]bool{idOf(c.settling): true}
		before := now
		if c.before != nil {
			before = *c.before
		}
		got := c.k.judge(idOf("a"), before, now)
		if got.may != (c.why == "" && !c.gone) || got.gone != c.gone || (got.why == "") != (c.why == "") || !strings.Contains(got.why, c.why) {
			t.Errorf("%s: may be emptied: %t, let go: %t, %q; want %q, let go: %t", name, got.may, got.gone, got.why, c.why, c.gone)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// A log is held against the leader's of the look BEFORE: what the leader took on since, this
// member, which was stopped by then, never acknowledged.
func TestTheOthersAreHeldAgainstTheLookBefore(t *testing.T) {
	t.Parallel()
	log := func(id string, end uint64) raftLog {
		state := "FOLLOWER"
		if id == "B" {
			state = "LEADER"
		}
		return raftLog{ID: id, State: state, Leader: "B", Term: 7, PTerm: 7, PIndex: end}
	}
	at := func(b, c uint64) answers {
		return groupAnswers(leader(held("b", b, 1, b)), held("c", c, 1, c), log("B", b), log("C", c))
	}
	k := known{Stream: "S", Group: "S-1", Held: &counts{Messages: 100, First: 1, Last: 100}}
	if got := k.judge(idOf("a"), at(266, 260), at(280, 270)); !got.may {
		t.Errorf("the third passed where the leader was a look before, and still: %q", got.why)
	}
	if got := k.judge(idOf("a"), at(280, 260), at(290, 270)); got.may {
		t.Error("the third isn't where the leader was a look before, and the copy may be emptied")
	}
}

// Who waits for a person is said before who catches up by itself, whoever comes first.
func TestAStoppedMemberIsNotHiddenByOneCatchingUp(t *testing.T) {
	t.Parallel()
	led := raftLog{ID: "B", State: "LEADER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	b := with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.members = ids("a", "b", "c", "d") })
	now := groupAnswers(b, held("c", 260, 1, 260), led, raftLog{ID: "C", State: "FOLLOWER", Leader: "B", Term: 7, PTerm: 7, PIndex: 30})
	leader := now.copies[idOf("b")]["S"]
	k := known{Stream: "S", Group: "S-1", Members: roster{idOf("d"): {Name: "d", Copy: copyLacking}}}
	if why := k.behind(idOf("a"), leader, 266, led, now); why != "member d is stopped or can't be reached: start it" {
		t.Errorf("c catches up and d is stopped: %q", why)
	}
}

// A MEMBER THAT NOBODY CAN NAME IS STILL ONE. A server that started while another was down lists
// that one under a placeholder: the member that starts now is counted by its peer id, the one
// that is away is told of by its own, and since nobody ever saw its copy, it may be the only
// whole one.
func TestAMemberWithoutANameIsStillCountedAtTheStart(t *testing.T) {
	t.Parallel()
	unnamed := func(member string) *server.PeerInfo {
		id := string(idOf(member))
		return &server.PeerInfo{Name: "Server name unknown at this time (peerID: " + id + ")", Peer: id}
	}
	report := func(members ...*server.PeerInfo) *server.JSInfo {
		return &server.JSInfo{Now: noon, AccountDetails: []*server.AccountDetail{{Id: server.DEFAULT_GLOBAL_ACCOUNT, Streams: []server.StreamDetail{{
			Name: "S", RaftGroup: "S-1", Config: &server.StreamConfig{Replicas: 3},
			Cluster: &server.ClusterInfo{RaftGroup: "S-1", Leader: "b", LeaderSince: &noon, Replicas: members},
			State:   server.StreamState{Msgs: 197, FirstSeq: 70, LastSeq: 266, FirstTime: noon}}}}}}
	}
	led := raftLog{ID: "B", State: "LEADER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	k := known{Stream: "S", Group: "S-1", Held: &counts{Messages: 197, First: 70, Last: 266}}
	for name, c := range map[string]struct {
		members []*server.PeerInfo
		gone    bool
		why     string
	}{
		"both down when the leader started": {[]*server.PeerInfo{unnamed("a"), unnamed("c")}, false,
			"one of the stream's members (only its peer id is known: " + string(idOf("c")) + ") is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"this one alone, and the other away since": {[]*server.PeerInfo{unnamed("a"), {Name: "c", Peer: string(idOf("c"))}}, false,
			"member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"let go": {[]*server.PeerInfo{unnamed("c"), unnamed("d")}, true, ""},
	} {
		now := noAnswers(names{})
		held, told := copiesIn(report(c.members...), "b")
		now.copies[idOf("b")], now.logs[idOf("b")] = held, map[string]raftLog{"S-1": led}
		for id, called := range told {
			now.names[id] = called
		}
		if got := k.judge(idOf("a"), now, now); got.may || got.gone != c.gone || got.why != c.why {
			t.Errorf("%s: let go %t, %q; want %t, %q", name, got.gone, got.why, c.gone, c.why)
		}
	}
}

// Of the answers to one question that of a server that runs its streams counts its copies, and
// that of one that switched them off is told from none. One that can't be read is none.
func TestAnAnswerWithoutStreamsIsNotSilence(t *testing.T) {
	t.Parallel()
	got := noAnswers(names{})
	for _, body := range []string{`{"server":{"name":"b"},"data":{"disabled":true}}`, `{"server":{"name":"c"},"data":{}}`,
		`{"data":{"disabled":true}}`, `{"server":{"name":"d"},"data":{"disabled":"no"}}`, `{"server":{"name":"e"},"data":"x"}`, `?`} {
		got.take(&nats.Msg{Subject: "in" + countsSaid, Data: []byte(body)})
	}
	_, b := got.copies[idOf("b")]
	_, c := got.copies[idOf("c")]
	if b || !c || len(got.copies) != 1 || !got.off[idOf("b")] || got.off[idOf("c")] || len(got.off) != 2 || got.names.member(idOf("b")) != "member b" {
		t.Errorf("took %+v", got)
	}
}

// THE ANSWER ON A LOG REACHES THE LOOK THAT ASKED FOR IT, or no copy is ever filled at a start: without it every leader
// seems just elected.
//
// Mutation: ask for the answer under a subject that the look doesn't listen for.
func TestAStartHearsWhereTheLogsStand(t *testing.T) {
	t.Parallel()
	system, _ := systemOf(t)
	from := &server.ServerInfo{Name: "b", ID: "B"}
	sub, err := system.Subscribe(fmt.Sprintf(logsAsked, "*"), func(m *nats.Msg) {
		body, _ := json.Marshal(groupSays(from, "S-1", server.Leader.String()))
		_ = m.Respond(body)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	got, err := look(t.Context(), system, idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}, names{})
	if err != nil {
		t.Fatal(err)
	}
	if log := got.logs[idOf("b")]["S-1"]; log.State != server.Leader.String() {
		t.Errorf("the look heard %+v of the logs, want b leading", got.logs)
	}
}

// stoppedCopyOf is a stopped member's copy of S with its raft log.
func stoppedCopyOf(t *testing.T) (storeDir, msgs, log string) {
	t.Helper()
	storeDir, msgs = blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two", "index.db": "i"})
	log = filepath.Join(GroupDir(storeDir, "S-1"), "tav.idx")
	if err := os.WriteFile(log, []byte("term"), 0o600); err != nil {
		t.Fatal(err)
	}
	return storeDir, msgs, log
}

func there(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// An emptied copy leaves the server neither blocks nor log, both are kept, and the note says
// what the alarm goes on saying.
func TestAnEmptiedCopyIsKeptWithItsLog(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	short := map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon.Add(-time.Hour), Held: &counts{Messages: 197}}}
	left := fill(storeDir, idOf("a"), short, nil, map[string]found{"S": {may: true, leader: leader(held("b", 266, 1, 266)),
		members: groupIs(map[string]fullness{"b": copyWhole})}}, noon)
	if len(left) > 0 || there(msgs) || there(filepath.Dir(log)) {
		t.Fatalf("left short: %+v; blocks still there: %t, log: %t", left, there(msgs), there(filepath.Dir(log)))
	}
	kept, err := setAsideIn(storeDir, nil, never, noon)
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept %d copies (%v), want one", len(kept), err)
	}
	a := kept[0]
	if a.used || a.Bytes != 6 || len(a.Members) != 3 || a.Held == nil || a.Held.Messages != 197 || !there(filepath.Join(a.dir, blocksDir, "1.blk")) || !there(filepath.Join(a.dir, logDir, "tav.idx")) {
		t.Errorf("kept %+v without its blocks or its log", a)
	}
	r := newRecord("a") // Whose names are the note's.
	r.recall(left, kept)
	got := r.short(noon)
	if len(got) != 1 || got[0].Missing != 69 || got[0].Member != "b" || !slices.Equal(got[0].Whole, []string{"b"}) || !got[0].Since.Equal(noon.Add(-time.Hour)) || !strings.HasPrefix(got[0].Refill, "being refilled since ") {
		t.Errorf("the alarm says %+v while the copy is filled", got)
	}
}

// A copy that lost files again while it was being filled says why it wasn't emptied once more.
func TestALossDuringTheFillIsSaidFirst(t *testing.T) {
	t.Parallel()
	r := recordOf("a")
	r.recall(map[string]known{"S": {Stream: "S", Why: "why"}}, []*aside{{Stream: "S", At: noon}, {Stream: "T", At: noon}, {Stream: "U", At: noon, used: true}})
	got := r.short(noon)
	if len(got) != 2 || !strings.HasSuffix(got[0].Refill, ": why") || got[1].Stream != "T" || !strings.HasPrefix(got[1].Refill, "being refilled since ") {
		t.Errorf("the alarm says %+v", got)
	}
}

// A START CUT OFF WHILE IT EMPTIED A COPY IS FINISHED BY THE NEXT ONE: a copy whose blocks
// never went is as it was, and the log follows those that did, or the new copy would be made on
// it as short as the old one. A log that a server has run on since says what that one
// acknowledged, and stays.
func TestAStartCutOffWhileEmptyingIsFinished(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		marked, blocks, log, ran bool // done before the cut, and since
		emptied                  bool
	}{
		"after the note":     {},
		"after the mark":     {marked: true},
		"after the blocks":   {marked: true, blocks: true, emptied: true},
		"after the log":      {marked: true, blocks: true, log: true, emptied: true},
		"a server ran since": {marked: true, blocks: true, ran: true},
	} {
		storeDir, msgs, log := stoppedCopyOf(t)
		group := filepath.Dir(log)
		a := known{Stream: "S", Group: "S-1"}.aside(storeDir, noon)
		a.Emptying = true
		err := errOf(os.MkdirAll(a.dir, 0o700), a.note())
		if c.marked {
			err = errOf(err, a.mark(group))
		}
		if c.blocks {
			err = errOf(err, os.Rename(msgs, filepath.Join(a.dir, blocksDir)))
		}
		if c.log {
			err = errOf(err, os.Rename(group, filepath.Join(a.dir, logDir)))
		}
		if c.ran {
			err = errOf(err, os.MkdirAll(msgs, 0o700))
		}
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // Which is all: a start after that one finds nothing to do.
			if err := finishHalves(storeDir); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if there(msgs) == c.emptied || there(log) == c.emptied || there(a.dir) != c.blocks || there(filepath.Join(a.dir, logDir)) != c.emptied {
				t.Errorf("%s: the server finds blocks: %t, log: %t; set aside: %t, with the log: %t", name, there(msgs), there(log),
					there(a.dir), there(filepath.Join(a.dir, logDir)))
			}
			if !c.blocks && there(filepath.Join(group, markFile)) {
				t.Errorf("%s: the log of a copy that is as it was is still marked", name)
			}
		}
	}
}

// The start finishes first, and asks nobody about a copy that is on its way then.
func TestAStartFinishesBeforeItAsks(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	k := known{Stream: "S", Group: "S-1", Since: noon}
	a := k.aside(storeDir, time.Now())
	a.Emptying = true
	if err := errOf(os.MkdirAll(a.dir, 0o700), a.note(), a.mark(filepath.Dir(log)), os.Rename(msgs, filepath.Join(a.dir, blocksDir)),
		writeKnown(storeDir, map[string]known{"S": k})); err != nil {
		t.Fatal(err)
	}
	BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) {
		t.Error("the others were asked about a copy that is on its way")
		return nil, nil, errors.New("nobody is there")
	})
	if there(log) || !there(filepath.Join(a.dir, logDir)) {
		t.Errorf("the server finds the old copy's log: %t; it is set aside: %t", there(log), there(filepath.Join(a.dir, logDir)))
	}
}

// Nor is a log that a server has made since, where the copy set aside had none: only the one
// that was there then is marked.
func TestALogMadeSinceIsNotTakenForAHalf(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	a := known{Stream: "S", Group: "S-1"}.aside(storeDir, noon)
	a.Emptying = true
	if err := errOf(os.MkdirAll(a.dir, 0o700), a.note(), os.Rename(msgs, filepath.Join(a.dir, blocksDir)), finishHalves(storeDir)); err != nil || !there(log) {
		t.Errorf("the new copy's log is there: %t (%v)", there(log), err)
	}
}

// A refill set aside while the server ran has its blocks a second name each and marks the log
// too: a start never takes that log for one it was to move.
func TestTheLogOfARefillIsNotTakenForAHalf(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	if _, err := setAside(storeDir, known{Stream: "S", Group: "S-1"}, noon); err != nil {
		t.Fatal(err)
	}
	if err := errOf(os.RemoveAll(msgs), finishHalves(storeDir)); err != nil || !there(log) {
		t.Errorf("the copy's log is there: %t (%v), and only the group's leader may let it go", there(log), err)
	}
}

// asideWithin has what storeDir sets aside land in dir, which can't be moved below itself then.
func asideWithin(t *testing.T, storeDir, dir string) {
	t.Helper()
	within := filepath.Join(dir, "within")
	if err := errOf(os.MkdirAll(within, 0o700), os.Symlink(within, filepath.Join(storeDir, AsideDir))); err != nil {
		t.Fatal(err)
	}
}

// WHERE THE BLOCKS CAN'T GO NOTHING HAS, and the member starts with the copy as it was.
func TestACopyWhoseBlocksCannotGoStaysAsItWas(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	asideWithin(t, storeDir, msgs)
	left := fill(storeDir, idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}, nil,
		map[string]found{"S": {may: true, leader: leader(held("b", 266, 1, 266))}}, noon)
	aside, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*"))
	if !strings.HasPrefix(left["S"].Why, "its blocks couldn't be set aside: ") || !there(filepath.Join(msgs, "1.blk")) || !there(log) ||
		there(filepath.Join(filepath.Dir(log), markFile)) || len(aside) > 0 || err != nil {
		t.Errorf("left short: %+v; blocks there: %t, log: %t, marked: %t; set aside %q (%v)", left, there(filepath.Join(msgs, "1.blk")), there(log),
			there(filepath.Join(filepath.Dir(log), markFile)), aside, err)
	}
}

// WHERE THE LOG CAN'T FOLLOW THE BLOCKS THE MEMBER GOES ON WITH IT: its server fills the copy on
// it. The log is the new copy's from then on, so no later start takes it, and a copy that comes
// out short on it doesn't count as a try.
func TestALogThatCannotFollowItsBlocksStaysForGood(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	asideWithin(t, storeDir, filepath.Dir(log))
	left := fill(storeDir, idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}, nil,
		map[string]found{"S": {may: true, leader: leader(held("b", 266, 1, 266))}}, noon)
	kept, err := setAsideIn(storeDir, nil, never, noon)
	if len(left) > 0 || err != nil || len(kept) != 1 || there(msgs) || !there(log) || !there(filepath.Join(kept[0].dir, blocksDir, "1.blk")) {
		t.Fatalf("left short: %+v; set aside: %+v (%v); blocks there: %t, log: %t", left, kept, err, there(msgs), there(log))
	}
	if !kept[0].onOldLog(storeDir) {
		t.Error("a copy that comes out short would count as a try, though it was made on the old one's log")
	}
	// Its server ran, and the blocks of the new copy are lost as a whole.
	if err := finishHalves(storeDir); err != nil || !there(log) || kept[0].Emptying {
		t.Errorf("the next start (%v) leaves the new copy its log: %t; still to be moved: %t", err, there(log), kept[0].Emptying)
	}
}

// NOTHING HAS THE NAME OF A COPY SET ASIDE BEFORE ITS NOTE IS IN IT: a start killed in between
// left a directory that nobody could tell was the engine's, and that nobody removed.
func TestACopyIsSetAsideUnderItsNameOnlyWithItsNote(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	a := known{Stream: "S", Group: "S-1"}.aside(storeDir, noon)
	if err := os.MkdirAll(filepath.Join(a.dir+unfinished, noteFile), 0o700); err != nil { // In the note's way.
		t.Fatal(err)
	}
	if err := a.moveIn(storeDir); err == nil {
		t.Error("the note couldn't be written beside the name, and the copy was set aside")
	}
	if left, _ := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*")); len(left) > 0 || !there(msgs) || !there(log) {
		t.Errorf("left %q; blocks still there: %t, log: %t", left, there(msgs), there(log))
	}
}

// What keeps a copy from being emptied leaves it as it is, and is said until it was compared.
func TestACopyThatStaysSaysWhy(t *testing.T) {
	t.Parallel()
	whole := leader(held("b", 266, 1, 266))
	for name, c := range map[string]struct {
		f    found
		kept []*aside
		why  string
	}{
		"the others can't do without it": {f: found{leader: whole, why: "member c is still catching up"}, why: "member c is still catching up"},
		"no room":                        {f: found{may: true, leader: with(whole, func(c *streamCopy) { c.bytes = 1 << 60 })}, why: "a second copy beside the old one needs"},
		"short again after it was whole": {f: found{may: true, leader: whole}, kept: []*aside{{Stream: "S", Outcome: outcomeWhole, dir: "d"}}, why: "keeps losing files"},
		"short each time": {f: found{may: true, leader: whole}, kept: []*aside{{Stream: "S", Outcome: outcomeShort, dir: "x/d"}, {Stream: "S", Outcome: outcomeShort, dir: "x/e"}},
			why: "came out short each time"},
	} {
		storeDir, msgs, log := stoppedCopyOf(t)
		short := map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon}}
		left := fill(storeDir, idOf("a"), short, c.kept, map[string]found{"S": c.f}, noon)
		if !there(msgs) || !there(log) || !strings.Contains(left["S"].Why, c.why) {
			t.Errorf("%s: %+v; blocks there: %t, log: %t; want %q", name, left, there(msgs), there(log), c.why)
		}
		if err := writeKnown(storeDir, left); err != nil {
			t.Fatal(err)
		}
		again, err := readKnown(storeDir)
		r := recordOf("a")
		r.recall(again, nil)
		if got := r.short(noon); err != nil || len(got) != 1 || !strings.Contains(got[0].Refill, c.why) || got[0].Missing != 69 {
			t.Errorf("%s: the alarm says %+v (%v)", name, got, err)
		}
	}
}

// The smallest copy is emptied first, and its room is taken from what the next one finds:
// each is filled beside its old blocks.
func TestTheSmallestCopyIsEmptiedFirst(t *testing.T) {
	t.Parallel()
	storeDir, _, _ := stoppedCopyOf(t)
	if err := os.MkdirAll(filepath.Join(streamDir(storeDir, "A"), blocksDir), 0o700); err != nil {
		t.Fatal(err)
	}
	free, err := machine.FreeBytes(storeDir)
	if err != nil || free < 2*roomLeft {
		t.Fatalf("the test's volume has %d bytes free (%v), want %d", free, err, 2*roomLeft)
	}
	sized := func(tenths uint64) found {
		return found{may: true, leader: streamCopy{member: idOf("b"), bytes: uint64(free-roomLeft) / 10 * tenths}}
	}
	left := fill(storeDir, idOf("a"), map[string]known{"A": {Stream: "A", Group: "A-1"}, "S": {Stream: "S", Group: "S-1"}}, nil,
		map[string]found{"A": sized(7), "S": sized(6)}, noon)
	if _, stays := left["A"]; len(left) != 1 || !stays {
		t.Errorf("left short: %+v, want A alone, the larger one", left)
	}
}

// Blocks go only once their log says where to: a start cut off after that couldn't tell the
// next one that the log has yet to follow.
func TestACopyWhoseLogCannotBeMarkedKeepsItsBlocks(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	groups := filepath.Dir(filepath.Dir(log))
	if err := errOf(os.RemoveAll(groups), os.WriteFile(groups, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	left := fill(storeDir, idOf("a"), map[string]known{"S": {Stream: "S", Group: "S-1"}}, nil,
		map[string]found{"S": {may: true, leader: leader(held("b", 266, 1, 266))}}, noon)
	if !strings.HasPrefix(left["S"].Why, "its blocks couldn't be set aside: ") || !there(filepath.Join(msgs, "1.blk")) {
		t.Errorf("left short: %+v; its blocks are still there: %t", left, there(filepath.Join(msgs, "1.blk")))
	}
}

// A copy that the group let go, and that its member was stopped with, loses its log: its
// server drops the copy at the start and would make the new one on that log, as short. Its
// blocks are the server's to drop.
func TestTheLogOfACopyLetGoIsTakenAway(t *testing.T) {
	t.Parallel()
	counted := leader(held("b", 266, 1, 266))
	without := with(counted, func(c *streamCopy) { c.members = ids("b", "c", "d") })
	for name, c := range map[string]struct {
		f    found
		gone bool
	}{
		"let go":             {found{gone: true, leader: without}, true},
		"still in the group": {found{why: "why", leader: counted}, false},
		// Whoever says so, the log goes on the leader's own word alone.
		"said to be let go, and counted by the leader": {found{gone: true, leader: counted}, false},
		"said to be let go by no leader":               {found{gone: true, leader: with(without, func(c *streamCopy) { c.leads = false })}, false},
		"let go by another group's leader":             {found{gone: true, leader: with(without, func(c *streamCopy) { c.group = "S-2" })}, false},
	} {
		gone := c.gone
		storeDir, msgs, log := stoppedCopyOf(t)
		if _, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Since: noon, Members: groupIs(nil)}, noon); err != nil {
			t.Fatal(err)
		}
		kept, err := setAsideIn(storeDir, nil, never, noon)
		if err != nil || len(kept) != 1 || !kept[0].used {
			t.Fatalf("kept %+v (%v), want one still in use", kept, err)
		}
		left := fill(storeDir, idOf("a"), map[string]known{"S": kept[0].known()}, kept, map[string]found{"S": c.f}, noon)
		if there(log) == gone || !there(msgs) || len(left) != 1 {
			t.Errorf("%s: log there: %t, blocks: %t; left short: %+v", name, there(log), there(msgs), left)
		}
	}
}

// A refill that had only begun is given up for the emptying: its second names are of the very
// blocks that go aside.
func TestARefillOnlyBegunGivesWay(t *testing.T) {
	t.Parallel()
	storeDir, _, _ := stoppedCopyOf(t)
	begun, err := setAside(storeDir, known{Stream: "S", Group: "S-1", Members: groupIs(nil), Held: &counts{Messages: 197}}, noon.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := setAsideIn(storeDir, nil, never, noon)
	if err != nil {
		t.Fatal(err)
	}
	k := kept[0].known()
	if k.Held == nil || k.Held.Messages != 197 {
		t.Errorf("the start is told %+v of a copy of 197 messages", k)
	}
	left := fill(storeDir, idOf("a"), map[string]known{"S": k}, kept, map[string]found{"S": {may: true}}, noon)
	now, err := setAsideIn(storeDir, nil, never, noon)
	if len(left) > 0 || err != nil || len(now) != 1 || now[0].dir == begun.dir || !there(filepath.Join(now[0].dir, blocksDir, "1.blk")) {
		t.Errorf("left short: %+v; set aside: %+v (%v)", left, now, err)
	}
}

// A COPY ON ITS WAY IS NO LONGER NOTED AS SHORT once a start has seen that it is: the alarm says
// that it is being refilled, and since when.
//
// Mutation: leave the note as it is where no other copy is short.
func TestAStartTakesACopyOnItsWayOffTheNote(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	k := known{Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon, Members: groupIs(nil)}
	_, err := setAside(storeDir, k, noon)
	if err := errOf(err, os.RemoveAll(filepath.Dir(msgs)), os.RemoveAll(log), writeKnown(storeDir, map[string]known{"S": k})); err != nil {
		t.Fatal(err)
	}
	BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) {
		t.Error("the others are asked about a copy that is on its way")
		return nil, nil, errors.New("no route")
	})
	w := &Watch{storeDir: storeDir, record: newRecord("a")}
	if err := w.recall(); err != nil {
		t.Fatal(err)
	}
	if got := w.Short(); len(got) != 1 || !strings.HasPrefix(got[0].Refill, "being refilled since ") {
		t.Errorf("reported as %+v", got)
	}
}

// WHAT A KNOWN SHORT COPY HELD GOES TO THE START THAT MAY EMPTY IT: by the list of the last clean
// stop, whether a file is gone since or not, and after a crash, which leaves none, by the last look.
func TestAStartKnowsWhatEachShortCopyHeld(t *testing.T) {
	t.Parallel()
	refused := func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("no route") }
	for name, c := range map[string]struct {
		clean, lost bool
		want        uint64
	}{"after a clean stop": {clean: true, want: 200}, "with a file gone since": {clean: true, lost: true, want: 200}, "after a crash": {want: 197}} {
		storeDir, msgs, _ := stoppedCopyOf(t)
		err := writeKnown(storeDir, map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon, Held: &counts{Messages: 197, Last: 266}}})
		if c.clean {
			err = errOf(err, writeList(storeDir, listOf(map[string]stoppedCopy{"S": listed(held("a", 200, 70, 269))})))
		}
		if c.lost {
			err = errOf(err, os.Remove(filepath.Join(msgs, "1.blk")))
		}
		if err != nil {
			t.Fatal(err)
		}
		BeforeStart(t.Context(), storeDir, "a", refused)
		left, err := readKnown(storeDir)
		if s := left["S"]; err != nil || s.Held == nil || s.Held.Messages != c.want || s.Member != idOf("b") || !s.Since.Equal(noon) {
			t.Errorf("%s: known as %+v, which held %+v (%v); want %d messages", name, s, s.Held, err, c.want)
		}
	}
}

// THE SERVER ALWAYS STARTS. A member that can't ask keeps its copy, and says so; one with no
// short copy asks nobody.
func TestAMemberThatCannotAskKeepsItsCopy(t *testing.T) {
	t.Parallel()
	storeDir, msgs, _ := stoppedCopyOf(t)
	asked := 0
	refused := func(context.Context) (*nats.Conn, func(), error) { asked++; return nil, nil, errors.New("no route") }
	BeforeStart(t.Context(), storeDir, "a", refused)
	if asked != 0 {
		t.Error("a member with no short copy asked the others")
	}
	if err := writeKnown(storeDir, map[string]known{"S": {Stream: "S", Group: "S-1", Member: idOf("b"), Missing: 69, Since: noon}}); err != nil {
		t.Fatal(err)
	}
	BeforeStart(t.Context(), storeDir, "a", refused)
	left, err := readKnown(storeDir)
	if err != nil || asked != 1 || !there(msgs) || left["S"].Why != "this node couldn't ask the other members: no route" {
		t.Errorf("asked %d times; blocks there: %t; known: %+v (%v)", asked, there(msgs), left, err)
	}
}
