package engine

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// loseRecords leaves a running node waiting for records its tracker log lost: lost of them
// land past its checkpoint, then one it is handed and cannot apply, and a purge by subject
// takes the first ones from inside the log. It returns the position the node applied and
// the log's last sequence, with the node's appliers running again.
func loseRecords(t *testing.T, e *Engine, q *jetstream.Queue, lost int) (
	running *runningLog, at statelog.Position, last uint64) {

	t.Helper()
	const gone = "lost"
	var subjects []string
	for range lost {
		subjects = append(subjects, gone)
	}
	running, at, log, last := appendSubjectsPastTheNode(t, e, q, append(subjects, statelog.BarrierKind)...)
	stream, err := q.JetStream().Stream(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.Purge(t.Context(), natsjs.WithPurgeSubject(running.spec.SubjectPrefix+"."+gone)); err != nil {
		t.Fatalf("purge the records: %v", err)
	}
	if first, held, err := log.FirstFrom(t.Context(), at.Seq+1); err != nil || !held || first != last {
		t.Fatalf("the log holds %d first past %d (held %v, %v), want %d alone", first, at.Seq, held, err, last)
	}
	s := e.core.Load().log
	s.launchAppliers(s.run)
	return running, at, last
}

// A NODE WHOSE LOG LOST THE RECORD IT APPLIES NEXT TAKES A PEER'S SNAPSHOT, while running
// and on a log too quiet to stop its applier, and from a peer whose newest snapshot was
// taken before the record: the ask has it take another.
//
// Mutations, each red: drop the gap from the heartbeat's reasons, or from the join's; ask
// for less than the whole gap; or tell the donor nothing of an ask it is short for.
func TestANodeWhoseLogLostARecordAdoptsAPeersSnapshot(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	running, at, last := loseRecords(t, e, q, 2)
	s := e.core.Load().log

	offered := &staleOffer{seq: last - 2} // One of the two lost records short.
	serveAdvancedDonor(t, e, back, q, running, at, last, offered)
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{
		NodeID: "donor", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {
			Seq: last, Generation: at.Generation, StreamCreatedAt: running.runner.KeyedTo()}},
	}); err != nil {
		t.Fatalf("publish the peer's position: %v", err)
	}

	waitUntil(t, 90*time.Second, "the node to adopt the peer's snapshot", func() bool {
		// AS THE HEARTBEAT DOES, with no pause between two asks of the fleet.
		s.rejoinMu.Lock()
		s.rejoinAfter = time.Time{}
		s.rejoinMu.Unlock()
		s.publishPositions(t.Context())
		return running.runner.Committed().Seq >= last
	})
	if !offered.retaken.Load() {
		t.Error("the node adopted a snapshot that stops inside the gap")
	}
	// AND ITS APPLIER READS ON from there.
	mustEvict(t, e, "a write after the adoption", "op-after", "node-y")
	s.publishPositions(t.Context())
	if through := running.gapThrough.Load(); through > running.runner.Committed().Seq {
		t.Errorf("the log still reads as having lost records through %d", through)
	}
}

// WHICH PEER'S SNAPSHOT BRINGS WHAT THE LOG LOST: one that applied all of it, on this
// node's stream and generation, and that nobody evicted. With none the node asks for
// nothing, since asking stops every applier while it waits.
//
// Mutations, each red: take a peer short of the gap's end, of another generation or stream,
// one whose log diverged, one evicted, or this node's own row; or ask on the first look.
func TestWhosePeerSnapshotBringsWhatTheLogLost(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	quietHeartbeat(e.core.Load().log)
	mustEvict(t, e, "the eviction of a peer", "op-gone", "node-gone")
	running, at, last := loseRecords(t, e, q, 2)
	s := e.core.Load().log
	keyed := running.runner.KeyedTo()

	for name, tc := range map[string]struct {
		node  string
		pos   coord.DomainPosition
		found bool
	}{
		"applied it all": {"node-peer", coord.DomainPosition{Seq: last - 1, Generation: at.Generation,
			StreamCreatedAt: keyed}, true},
		"stopped at the gap too": {"node-peer", coord.DomainPosition{Seq: at.Seq, Generation: at.Generation,
			StreamCreatedAt: keyed}, false},
		"stops inside the gap": {"node-peer", coord.DomainPosition{Seq: last - 2, Generation: at.Generation,
			StreamCreatedAt: keyed}, false},
		"at another generation": {"node-peer", coord.DomainPosition{Seq: last, Generation: at.Generation + 1,
			StreamCreatedAt: keyed}, false},
		"on another stream": {"node-peer", coord.DomainPosition{Seq: last, Generation: at.Generation,
			StreamCreatedAt: keyed.Add(-time.Hour)}, false},
		"its log diverged": {"node-peer", coord.DomainPosition{Seq: last, Generation: at.Generation,
			StreamCreatedAt: keyed, LogDiverged: true}, false},
		"evicted": {"node-gone", coord.DomainPosition{Seq: last, Generation: at.Generation,
			StreamCreatedAt: keyed}, false},
		"this node's own row": {s.nodeID, coord.DomainPosition{Seq: last, Generation: at.Generation,
			StreamCreatedAt: keyed}, false},
	} {
		rows := []coord.NodePositions{{NodeID: tc.node,
			Domains: map[string]coord.DomainPosition{running.domain.Name(): tc.pos}}}
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatalf("read the log: %v", err)
		}
		look := func() bool {
			s.publishing.Lock()
			defer s.publishing.Unlock()
			lost, err := s.observeGap(t.Context(), running, running.runner.Stance(), stats, rows)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return lost
		}
		// THE FIRST LOOK AT A CHECKPOINT SAYS NOTHING: a busy log moves it by the next.
		running.progress.observe(time.Now(), coord.DomainPosition{Seq: at.Seq - 1}, true)
		if look() {
			t.Errorf("%s: a gap was found before the checkpoint had stood for a beat", name)
		}
		running.progress.observe(time.Now(), coord.DomainPosition{Seq: at.Seq}, true)
		if got := look(); got != tc.found {
			t.Errorf("%s: a snapshot is asked for = %v, want %v", name, got, tc.found)
		}
		want := uint64(0)
		if tc.found {
			want = last - 1
		}
		if got := running.gapThrough.Load(); got != want {
			t.Errorf("%s: the gap a peer applied ends at %d, want %d", name, got, want)
		}
	}
}

// THE GAP IS MEASURED AS THE ASK IS SENT, AND EVERY SNAPSHOT HELD AGAINST THE LOG AGAIN,
// before its transfer and after it: the log may lose more meanwhile, and one that stops
// inside the gap leaves the node where it was. Only for a node a gap stopped: another is
// better off at the gap than with no rows.
//
// Mutations, each red: ask for what the beat measured; hold no snapshot against the gap,
// before the transfer or after; or hold every joiner's.
func TestTheGapIsMeasuredAgainAsASnapshotIsAskedForAndInstalled(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	quietHeartbeat(e.core.Load().log)
	running, at, last := loseRecords(t, e, q, 3)
	s := e.core.Load().log
	name, logs := running.domain.Name(), s.openLogs()
	artefactAt := func(seq uint64) statelog.Manifest {
		m := statelog.Manifest{Domains: map[string]statelog.DomainPosition{}}
		for _, domain := range registeredDomains() {
			m.Domains[domain.Name()] = statelog.DomainPosition{Stream: domain.Stream().Name}
		}
		m.Domains[name] = statelog.DomainPosition{Stream: running.spec.Name,
			Generation: at.Generation, Seq: seq}
		return m
	}
	refused := func(seq uint64) (before, after bool) {
		_, beforeErr := s.weighOffer(t.Context(), logs, artefactAt(seq))
		_, afterErr := s.stillUsable(t.Context(), logs, artefactAt(seq))
		return beforeErr != nil, afterErr != nil
	}

	if before, after := refused(at.Seq + 1); before || after {
		t.Errorf("a node no gap stopped refuses a snapshot that stops at one (before %v, after %v)", before, after)
	}
	// THE BEAT SAW ONE RECORD GONE, and the log has lost two more since.
	running.gapThrough.Store(at.Seq + 1)
	need, err := s.replayable(t.Context(), logs)
	if err != nil {
		t.Fatalf("what the node needs: %v", err)
	}
	if !slices.Equal(need.behind, []string{name}) || need.want.Need[name] != last-1 {
		t.Errorf("the ask is for %v through %d, want %s through %d", need.behind, need.want.Need[name], name, last-1)
	}
	for seq, want := range map[uint64]bool{at.Seq + 1: true, last - 2: true, last - 1: false, last: false} {
		if before, after := refused(seq); before != want || after != want {
			t.Errorf("a snapshot at %d of a gap through %d is refused before the transfer = %v, after = %v; want %v",
				seq, last-1, before, after, want)
		}
	}
}

// WITH NO PEER THAT APPLIED THEM THE NODE SAYS SO ONCE, naming the records, and asks for
// nothing: its rows stand where they are.
//
// Mutations, each red: say it on every beat, or ask the fleet anyway.
func TestARecordNoPeerAppliedIsSaidOnceAndAskedForNever(t *testing.T) {
	logs := captureLogs(t)
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	var asked atomic.Int32
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error { asked.Add(1); return nil }
	s.rejoinMu.Unlock()
	running, at, last := loseRecords(t, e, q, 2)
	for range 5 {
		s.publishPositions(t.Context())
	}
	var said []map[string]any
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_records_lost" {
			said = append(said, line)
		}
	}
	if len(said) != 1 {
		t.Fatalf("the lost records were said %d times in 5 beats, want once: %v", len(said), said)
	}
	for key, want := range map[string]any{"domain": running.domain.Name(), "applied_by": "",
		"from": float64(at.Seq + 1), "through": float64(last - 1)} {
		if said[0][key] != want {
			t.Errorf("the line's %s is %v, want %v", key, said[0][key], want)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the node asked the fleet for a snapshot %d time(s), want none", n)
	}
	if now := running.runner.Committed().Seq; now != at.Seq {
		t.Errorf("the node's checkpoint is %d, want it standing at %d", now, at.Seq)
	}
}

// A RUNNING NODE'S OWN SNAPSHOT LOOP ANSWERS A PEER'S ASK, inside the interval: one ask over
// the broker for more than its newest snapshot covers, and it holds one that does.
//
// Mutations, each red: tell the engine nothing of the ask, or its snapshotter; or leave
// the loop asleep.
func TestOneAskIsEnoughForARunningNodeToTakeANewerSnapshot(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	name := worklet.Domain{}.Name()
	presentAsDataNode(t, e, "node-peer") // Alone, a node takes none.
	offered := func(req statelog.OfferRequest) (statelog.DomainPosition, bool) {
		offers, err := statelog.CollectOffers(t.Context(), q.Conn(), req, statelog.OfferWindow, s.nodeID)
		if err != nil {
			t.Fatalf("ask for a snapshot: %v", err)
		}
		if len(offers) == 0 {
			return statelog.DomainPosition{}, false
		}
		return offers[0].Manifest.Domains[name], true
	}
	var first statelog.DomainPosition
	waitUntil(t, 60*time.Second, "the node's first snapshot", func() (held bool) {
		first, held = offered(statelog.OfferRequest{})
		return held
	})
	mustEvict(t, e, "a write after the snapshot", "op-later", "node-x")
	at := s.Domain(name).runner.Committed()
	if at.Seq <= first.Seq {
		t.Fatalf("the node stands at %d, want past its snapshot's %d", at.Seq, first.Seq)
	}
	offered(statelog.OfferRequest{Need: map[string]uint64{name: at.Seq},
		Generations: map[string]uint32{name: at.Generation}})
	waitUntil(t, 60*time.Second, "the snapshot the ask needs", func() bool {
		now, _ := offered(statelog.OfferRequest{})
		return now.Seq >= at.Seq
	})
}

// A NODE TAKES ANOTHER SNAPSHOT FOR A PEER ONLY WHERE IT WOULD COVER THE WHOLE ASK, since
// one is adopted whole.
//
// Mutations, each red: take an ask past these rows on one log, or of another generation.
func TestASnapshotIsTakenForAPeerOnlyWhereItCoversTheAsk(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	mustEvict(t, e, "a write", "op-1", "node-x")
	name := worklet.Domain{}.Name()
	at := s.Domain(name).runner.Committed()
	older := statelog.Manifest{Domains: map[string]statelog.DomainPosition{
		name: {Seq: at.Seq - 1, Generation: at.Generation}}}
	covers := statelog.Manifest{Domains: map[string]statelog.DomainPosition{
		name: {Seq: at.Seq, Generation: at.Generation}}}

	for what, tc := range map[string]struct {
		need  map[string]uint64
		gen   uint32
		wants bool
	}{
		"these rows cover it":       {map[string]uint64{name: at.Seq}, at.Generation, true},
		"past these rows":           {map[string]uint64{name: at.Seq + 1}, at.Generation, false},
		"at another generation":     {map[string]uint64{name: at.Seq}, at.Generation + 1, false},
		"a log this node lacks":     {map[string]uint64{name: at.Seq, "none": 1}, at.Generation, false},
		"one log past, one covered": {map[string]uint64{name: at.Seq, "usage": 1 << 40}, at.Generation, false},
	} {
		s.wants.Store(nil)
		s.snapshotAskedFor(statelog.OfferRequest{Need: tc.need, Generations: map[string]uint32{name: tc.gen}})
		if got := s.wantsNewer(older); got != tc.wants {
			t.Errorf("%s: another snapshot is wanted = %v, want %v", what, got, tc.wants)
		}
		if s.wantsNewer(covers) {
			t.Errorf("%s: a snapshot that covers the ask is still too old", what)
		}
	}
}
