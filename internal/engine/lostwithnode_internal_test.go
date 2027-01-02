package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE ANSWER OF AN EVICTION SAYS WHAT GOES WITH THE NODE ON EACH LOG, read before any of them takes the record: from then on the verb
// drops it without a question. A log where that couldn't be read in time says so, and is evicted from all the same. A readmission gives
// nothing up of the kind.
//
// Mutations: read it after the record; leave the unread log out; say it of another log; refuse the eviction for it.
func TestAnEvictionsAnswerSaysWhatTheLogsLostAndGoesWithTheNode(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	quietHeartbeat(e.core.Load().log)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	tracker, pages := running.domain.Name(), "pages"
	ends := func() uint64 {
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stats.LastSeq
	}
	gate, asked := e.NodeGate(), 0
	was, goes := ends(), []statelog.GoesToo{{LostRecord: statelog.LostRecord{Held: statelog.HeldRecord{Seq: 7}}}}
	gate.lostWith = func(_ context.Context, node string) (map[string][]statelog.GoesToo, map[string]error) {
		if asked++; node != "node-x" || ends() != was {
			t.Errorf("asked about %s with the log's end at %d, want node-x and %d, before its eviction", node, ends(), was)
		}
		return map[string][]statelog.GoesToo{tracker: goes}, map[string]error{pages: errors.New("out of time")}
	}
	res, err := gate.Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() || asked != 1 {
		t.Fatalf("the eviction = %+v (%v), asked %d times, want every log to hold it and one question", res, err, asked)
	}
	for _, d := range res.Domains {
		if (len(d.Lost) == 1 && d.Lost[0].Held.Seq == 7) != (d.Domain == tracker) || d.LostUnread != (d.Domain == pages) {
			t.Errorf("on %s it gives up %+v (unread: %v), want record 7 of %s alone and %s unread", d.Domain, d.Lost, d.LostUnread, tracker, pages)
		}
	}
	back, err := gate.Readmit(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator})
	if err != nil || !back.Complete() || asked != 1 {
		t.Fatalf("the readmission = %+v (%v), asked %d times, want every log to hold it and no question", back, err, asked)
	}
	for _, d := range back.Domains {
		if len(d.Lost) > 0 || d.LostUnread {
			t.Errorf("the readmission gives up %+v on %s (unread: %v), want nothing", d.Lost, d.Domain, d.LostUnread)
		}
	}
}

// WHAT A GENERATION WAS OPENED OVER AND THE LOG LOST GOES WITH WHO OPENED IT, on that log alone: its rows had read past the end of a
// restored log, and these never did. Nothing of it goes with another node.
//
// Mutations: build the gate without it; say it of every node; say it of every log.
func TestWhatOnlyItsOpenerHadReadGoesWithIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	mustEvict(t, e, "a tracker write", "op-1", "node-x")
	running := s.Domain(worklet.Domain{}.Name())
	waitApplied(t, running)
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	from := running.runner.Committed().Generation
	held := statelog.HeldRecord{StreamCreatedAt: stats.CreatedAt, Generation: from, Seq: stats.LastSeq + 3, StoredAt: time.Now().UTC().Add(-time.Hour)}
	record, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: from + 1, Case: statelog.ReanchorRestored, By: "ops-1", Writer: "node-b", At: time.Now().UTC(),
		Rows: []statelog.ReanchoredRows{{Opened: from + 1, From: from, Restored: true, Held: held, Lacked: stats.LastSeq + 1}},
		Inputs: statelog.ReanchorInputs{Stream: running.spec.Name, StreamCreatedAt: stats.CreatedAt, KeyedTo: stats.CreatedAt,
			Generation: from, Through: []uint32{from}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+record.Subject.String(), record.OpID, nil,
		running.signer.Seal(record.Payload)); err != nil {
		t.Fatal(err)
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {Generation: from + 1, Seq: stats.LastSeq + 1,
			AppliedThrough: stats.LastSeq + 1, StreamCreatedAt: stats.CreatedAt}}}); err != nil {
		t.Fatal(err)
	}
	for node, goes := range map[string]bool{"node-b": true, "node-c": false} {
		lost, unread := e.NodeGate().lostWith(t.Context(), node)
		if len(unread) > 0 {
			t.Errorf("what goes with %s couldn't be read: %v", node, unread)
		}
		on := lost[running.domain.Name()]
		if !goes && len(lost) > 0 || goes && (len(lost) != 1 || len(on) != 1 || on[0].Held.Seq != held.Seq) {
			t.Errorf("with %s goes %+v, want record %d of the tracker's log alone: %v", node, lost, held.Seq, goes)
		}
	}
}

// WHAT COULDN'T BE READ IN TIME IS SAID OF EACH LOG, and of none that it lost nothing.
//
// Mutation: take a log that can't be read for one that lost nothing.
func TestWhatGoesWithANodeIsUnreadWhereTheTimeIsUp(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	lost, unread := e.lostWithNode(over, "node-x")
	for _, running := range e.core.Load().log.running() {
		if name := running.domain.Name(); (unread[name] != nil) != running.domain.ClaimsIdentity() || len(lost[name]) > 0 {
			t.Errorf("of %s, with no time left, it says %+v (%v), want that it couldn't be read, on a log that takes evictions alone", name, lost[name], unread[name])
		}
	}
}
