package shortcopy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/machine"
)

// groupAnswers is one look at stream S, whose copies b and c report, and the raft logs of its
// group.
func groupAnswers(b, c streamCopy, logB, logC raftLog) answers {
	out := answers{copies: map[string]map[string]streamCopy{}, logs: map[string]map[string]raftLog{}}
	for member, said := range map[string]struct {
		c streamCopy
		l raftLog
	}{"b": {b, logB}, "c": {c, logC}} {
		if said.c.group != "" {
			said.c.copies = 3
			out.copies[member] = map[string]streamCopy{"S": said.c}
		}
		if said.l.ID != "" {
			out.logs[member] = map[string]raftLog{"S-1": said.l}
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
	known1 := known{Stream: "S", Group: "S-1", Member: "b", Missing: 69}
	for name, c := range map[string]struct {
		k          known
		b, c       streamCopy
		logB, logC raftLog
		before     *answers
		off        string
		why        string
		gone       bool
	}{
		"both others whole":        {b: whole, c: third, logB: led, logC: follows},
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
		"nobody led at the look before": {b: whole, c: third, logB: led, logC: follows, why: "only just been elected",
			before: &answers{}},
		"the leader's server is another start's": {b: with(whole, func(c *streamCopy) { c.server = "new" }), c: third, logB: led, logC: follows,
			before: ptr(groupAnswers(whole, third, led, follows)), why: "only just been elected"},
		"a stream made anew": {k: known{Stream: "S", Group: "S-0"}, b: whole, c: third, logB: led, logC: follows, why: "made anew or moved"},
		"the count lowered":  {b: with(whole, func(c *streamCopy) { c.lowered = true }), c: third, logB: led, logC: follows, why: "leaving or joining"},
		"a member moving":    {b: with(whole, func(c *streamCopy) { c.moving = true }), c: third, logB: led, logC: follows, why: "leaving or joining"},
		"the group let this one go": {b: with(whole, func(c *streamCopy) { c.members = []string{"b", "c"} }), c: third, logB: led, logC: follows,
			gone: true},
		"this copy held more before it lost its files": {k: known{Stream: "S", Group: "S-1", Stopped: &counts{Messages: 280, First: 1, Last: 266}},
			b: whole, c: third, logB: led, logC: follows, why: "this node's copy held messages that the leader doesn't"},
		"this copy held as much before": {k: known{Stream: "S", Group: "S-1", Stopped: &counts{Messages: 260, First: 1, Last: 260}},
			b: whole, c: third, logB: led, logC: follows},
		"the third's streams are off": {b: whole, logB: led, off: "c", why: "member c's broker switched its streams off: restart that member, once its volume is well"},
		// It held the most, and nobody has shown that another holds as much.
		"the fullest away": {k: known{Stream: "S", Group: "S-1", Member: "c"}, b: whole, logB: led,
			why: "member c is stopped or can't be reached: copy its stream.store_dir, then start it"},
		"the fullest's streams are off": {k: known{Stream: "S", Group: "S-1", Member: "c"}, b: whole, logB: led, off: "c",
			why: "member c's broker switched its streams off: once its volume is well, stop that member, copy its stream.store_dir, then start it"},
	} {
		if c.k.Stream == "" {
			c.k = known1
		}
		now := groupAnswers(c.b, c.c, c.logB, c.logC)
		now.off = map[string]bool{c.off: true}
		before := now
		if c.before != nil {
			before = *c.before
		}
		got := c.k.judge("a", before, now)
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
	k := known{Stream: "S", Group: "S-1"}
	if got := k.judge("a", at(266, 260), at(280, 270)); !got.may {
		t.Errorf("the third passed where the leader was a look before, and still: %q", got.why)
	}
	if got := k.judge("a", at(280, 260), at(290, 270)); got.may {
		t.Error("the third isn't where the leader was a look before, and the copy may be emptied")
	}
}

// Who waits for a person is said before who catches up by itself, whoever comes first.
func TestAStoppedMemberIsNotHiddenByOneCatchingUp(t *testing.T) {
	t.Parallel()
	led := raftLog{ID: "B", State: "LEADER", Leader: "B", Term: 7, PTerm: 7, PIndex: 40}
	b := with(leader(held("b", 266, 1, 266)), func(c *streamCopy) { c.members = []string{"a", "b", "c", "d"} })
	now := groupAnswers(b, held("c", 260, 1, 260), led, raftLog{ID: "C", State: "FOLLOWER", Leader: "B", Term: 7, PTerm: 7, PIndex: 30})
	leader := now.copies["b"]["S"]
	if why := (known{Stream: "S", Group: "S-1"}).behind("a", leader, 266, led, now); why != "member d is stopped or can't be reached: start it" {
		t.Errorf("c catches up and d is stopped: %q", why)
	}
}

// Of the answers to one question that of a server that runs its streams counts its copies, and
// that of one that switched them off is told from none. One that can't be read is none.
func TestAnAnswerWithoutStreamsIsNotSilence(t *testing.T) {
	t.Parallel()
	got := answers{copies: map[string]map[string]streamCopy{}, logs: map[string]map[string]raftLog{}, off: map[string]bool{}}
	for _, body := range []string{`{"server":{"name":"b"},"data":{"disabled":true}}`, `{"server":{"name":"c"},"data":{}}`,
		`{"data":{"disabled":true}}`, `{"server":{"name":"d"},"data":{"disabled":"no"}}`, `{"server":{"name":"e"},"data":"x"}`, `?`} {
		got.take(&nats.Msg{Data: []byte(body)}, true)
	}
	_, b := got.copies["b"]
	_, c := got.copies["c"]
	if b || !c || len(got.copies) != 1 || !got.off["b"] || got.off["c"] || len(got.off) != 2 {
		t.Errorf("took %+v", got)
	}
}

// stoppedCopyOf is a stopped member's copy of S with its raft log.
func stoppedCopyOf(t *testing.T) (storeDir, msgs, log string) {
	t.Helper()
	storeDir, msgs = blocksOf(t, "S", map[string]string{"1.blk": "one", "2.blk": "two", "index.db": "i"})
	log = filepath.Join(groupDir(storeDir, "S-1"), "tav.idx")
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
	short := map[string]known{"S": {Stream: "S", Group: "S-1", Member: "b", Missing: 69, Since: noon.Add(-time.Hour)}}
	left := fill(storeDir, short, nil, map[string]found{"S": {may: true, leader: leader(held("b", 266, 1, 266))}}, noon)
	if len(left) > 0 || there(msgs) || there(filepath.Dir(log)) {
		t.Fatalf("left short: %+v; blocks still there: %t, log: %t", left, there(msgs), there(filepath.Dir(log)))
	}
	kept, err := setAsideIn(storeDir, never, noon)
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept %d copies (%v), want one", len(kept), err)
	}
	a := kept[0]
	if a.used || a.Bytes != 6 || len(a.Members) != 3 || !there(filepath.Join(a.dir, blocksDir, "1.blk")) || !there(filepath.Join(a.dir, logDir, "tav.idx")) {
		t.Errorf("kept %+v without its blocks or its log", a)
	}
	r := newRecord("a")
	r.recall(left, kept)
	got := r.short()
	if len(got) != 1 || got[0].Missing != 69 || got[0].Member != "b" || !got[0].Since.Equal(noon.Add(-time.Hour)) || !strings.HasPrefix(got[0].Refill, "being refilled since ") {
		t.Errorf("the alarm says %+v while the copy is filled", got)
	}
}

// A copy that lost files again while it was being filled says why it wasn't emptied once more.
func TestALossDuringTheFillIsSaidFirst(t *testing.T) {
	t.Parallel()
	r := newRecord("a")
	r.recall(map[string]known{"S": {Stream: "S", Why: "why"}}, []*aside{{Stream: "S", At: noon}, {Stream: "T", At: noon}, {Stream: "U", At: noon, used: true}})
	got := r.short()
	if len(got) != 2 || !strings.HasSuffix(got[0].Refill, ": why") || got[1].Stream != "T" || !strings.HasPrefix(got[1].Refill, "being refilled since ") {
		t.Errorf("the alarm says %+v", got)
	}
}

// A START CUT OFF WHILE IT EMPTIED A COPY LEAVES NEITHER HALF: blocks without their log are
// given it back, and one whose blocks went is empty. A log left without its blocks would make
// the new copy as short as the old one.
func TestAStartCutOffWhileEmptyingLeavesNoHalf(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		log, blocks bool // moved before the cut
	}{"after the note": {}, "after the log": {log: true}, "after the blocks": {log: true, blocks: true}} {
		storeDir, msgs, log := stoppedCopyOf(t)
		a := &aside{Stream: "S", Group: "S-1", At: noon, dir: asideName(storeDir, "S", noon)}
		err := errOf(os.MkdirAll(a.dir, 0o700), a.note())
		if c.log {
			err = errOf(err, os.Rename(filepath.Dir(log), filepath.Join(a.dir, logDir)))
		}
		if c.blocks {
			err = errOf(err, os.Rename(msgs, filepath.Join(a.dir, blocksDir)))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := undoHalves(storeDir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if there(msgs) != there(log) || there(msgs) == c.blocks || there(a.dir) != c.blocks {
			t.Errorf("%s: the server finds blocks: %t, log: %t; set aside: %t", name, there(msgs), there(log), there(a.dir))
		}
	}
	// A server that knew nothing of this has run since, on a log of its own.
	storeDir, _, log := stoppedCopyOf(t)
	a := &aside{Stream: "S", Group: "S-1", At: noon, dir: asideName(storeDir, "S", noon)}
	if err := errOf(os.MkdirAll(filepath.Join(a.dir, logDir), 0o700), a.note(), undoHalves(storeDir)); err != nil || there(a.dir) || !there(log) {
		t.Errorf("a log made since: %v; the old one still there: %t, the new one: %t", err, there(a.dir), there(log))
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
		short := map[string]known{"S": {Stream: "S", Group: "S-1", Member: "b", Missing: 69, Since: noon}}
		left := fill(storeDir, short, c.kept, map[string]found{"S": c.f}, noon)
		if !there(msgs) || !there(log) || !strings.Contains(left["S"].Why, c.why) {
			t.Errorf("%s: %+v; blocks there: %t, log: %t; want %q", name, left, there(msgs), there(log), c.why)
		}
		if err := writeKnown(storeDir, left); err != nil {
			t.Fatal(err)
		}
		again, err := readKnown(storeDir)
		r := newRecord("a")
		r.recall(again, nil)
		if got := r.short(); err != nil || len(got) != 1 || !strings.Contains(got[0].Refill, c.why) || got[0].Missing != 69 {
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
		return found{may: true, leader: streamCopy{member: "b", bytes: uint64(free-roomLeft) / 10 * tenths}}
	}
	left := fill(storeDir, map[string]known{"A": {Stream: "A", Group: "A-1"}, "S": {Stream: "S", Group: "S-1"}}, nil,
		map[string]found{"A": sized(7), "S": sized(6)}, noon)
	if _, stays := left["A"]; len(left) != 1 || !stays {
		t.Errorf("left short: %+v, want A alone, the larger one", left)
	}
}

// The log goes before the blocks: where it can't, the copy stays as it was. A log left
// behind by its blocks would make the new copy as short as the old one.
func TestACopyWhoseLogCannotGoKeepsItsBlocks(t *testing.T) {
	t.Parallel()
	storeDir, msgs, log := stoppedCopyOf(t)
	groups := filepath.Dir(filepath.Dir(log))
	if err := errOf(os.RemoveAll(groups), os.WriteFile(groups, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	left := fill(storeDir, map[string]known{"S": {Stream: "S", Group: "S-1"}}, nil,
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
	for name, gone := range map[string]bool{"let go": true, "still in the group": false} {
		storeDir, msgs, log := stoppedCopyOf(t)
		if _, err := setAside(storeDir, Short{Stream: "S", Since: noon}, "S-1", []string{"a", "b", "c"}, noon); err != nil {
			t.Fatal(err)
		}
		kept, err := setAsideIn(storeDir, never, noon)
		if err != nil || len(kept) != 1 || !kept[0].used {
			t.Fatalf("kept %+v (%v), want one still in use", kept, err)
		}
		left := fill(storeDir, map[string]known{"S": kept[0].known()}, kept, map[string]found{"S": {gone: gone, why: "why"}}, noon)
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
	begun, err := setAside(storeDir, Short{Stream: "S"}, "S-1", []string{"a", "b", "c"}, noon.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := setAsideIn(storeDir, never, noon)
	if err != nil {
		t.Fatal(err)
	}
	left := fill(storeDir, map[string]known{"S": kept[0].known()}, kept, map[string]found{"S": {may: true}}, noon)
	now, err := setAsideIn(storeDir, never, noon)
	if len(left) > 0 || err != nil || len(now) != 1 || now[0].dir == begun.dir || !there(filepath.Join(now[0].dir, blocksDir, "1.blk")) {
		t.Errorf("left short: %+v; set aside: %+v (%v)", left, now, err)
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
	if err := writeKnown(storeDir, map[string]known{"S": {Stream: "S", Group: "S-1", Member: "b", Missing: 69, Since: noon}}); err != nil {
		t.Fatal(err)
	}
	BeforeStart(t.Context(), storeDir, "a", refused)
	left, err := readKnown(storeDir)
	if err != nil || asked != 1 || !there(msgs) || left["S"].Why != "this node couldn't ask the other members: no route" {
		t.Errorf("asked %d times; blocks there: %t; known: %+v (%v)", asked, there(msgs), left, err)
	}
}
