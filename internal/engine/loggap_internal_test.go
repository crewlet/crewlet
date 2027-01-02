package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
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
		return running.runner.Committed().Seq >= last && joinIsOver(s)
	})
	if !offered.retaken.Load() {
		t.Error("the node adopted a snapshot that stops inside the gap")
	}
	// AND ITS APPLIER READS ON from there.
	mustEvict(t, e, "a write after the adoption", "op-after", "node-y")
	s.publishPositions(t.Context())
	if through := running.gapNow().through; through > running.runner.Committed().Seq {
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
	holdHeartbeat(t, s)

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
		if got := running.gapNow().through; got != want {
			t.Errorf("%s: the gap a peer applied ends at %d, want %d", name, got, want)
		}
		if bad, stands := running.runner.StandsAt(); stands == tc.found || stands && (bad.At.Seq != at.Seq+1 || bad.Through != last-1) {
			t.Errorf("%s: the node stands at %+v for good = %v, want %v", name, bad, stands, !tc.found)
		}
	}
}

// A REJOIN THAT ADOPTED NOTHING IS NOT SAID AS ONE: a beat may withdraw what it asked for,
// the peer's row gone, and the log still lacks the records. The line an operator goes by
// after a loss comes with the peer's rows.
//
// Mutations, each red: say every rejoin as one, or none.
func TestARejoinIsSaidOnlyOnceAPeersRowsAreIn(t *testing.T) {
	logs := captureLogs(t)
	e, back, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := loseRecords(t, e, q, 2)
	said := func() (rejoined int) {
		t.Helper()
		for _, line := range logs.records(t) {
			if line["msg"] == "statelog_rejoined" {
				rejoined++
			}
		}
		return rejoined
	}

	if err := e.rejoin(t.Context(), s); !errors.Is(err, errNothingTaken) {
		t.Fatalf("a rejoin with no gap a peer could fill ends with %v, want %v", err, errNothingTaken)
	}
	if now := running.runner.Committed(); now != at {
		t.Fatalf("the node stands at %+v, want the premise, its own rows at %+v", now, at)
	}
	if rejoined := said(); rejoined != 0 {
		t.Errorf("a rejoin that adopted nothing was said as one %d time(s), want none", rejoined)
	}

	serveAdvancedDonor(t, e, back, q, running, at, last, nil)
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{
		NodeID: "donor", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {
			Seq: last, Generation: at.Generation, StreamCreatedAt: running.runner.KeyedTo()}},
	}); err != nil {
		t.Fatalf("publish the peer's position: %v", err)
	}
	for range 2 {
		s.publishPositions(t.Context())
	}
	if err := e.rejoin(t.Context(), s); err != nil {
		t.Fatalf("a rejoin with a peer that applied the records: %v", err)
	}
	if now := running.runner.Committed().Seq; now < last {
		t.Fatalf("the node stands at %d, want the peer's snapshot adopted at %d", now, last)
	}
	if rejoined := said(); rejoined != 1 {
		t.Errorf("after the adoption the log says a rejoin %d time(s), want once", rejoined)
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
	holdHeartbeat(t, s)
	running.brought.Store(&logGap{from: at.Seq + 1, through: at.Seq + 1, peer: "node-y"})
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

// A NODE THAT STANDS AT RECORDS ITS LOG LOST STILL EVICTS FROM EVERY LOG: one gesture writes the healthy logs at once and asks on that
// one, whose register says nothing of how far the node had read. Sent again with the record named, it ends on every log.
//
// THE TRIM LEAVES THE EVICTED NODE OUT FROM THEN ON, though this node's rows never come to the eviction, and still waits for this node.
//
// A GATE ABOUT ANOTHER NODE THAT NOBODY CAN READ changes nothing for it, and is what the log then says keeps that one counted.
//
// Mutations, each red: tell the runner nothing of the gap, don't pass on what was named, have the trim go by the rows, or don't say
// what it couldn't read.
func TestANodeWhoseLogLostRecordsEvictsOnEveryLog(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := loseRecords(t, e, q, 2)
	for range 2 {
		s.publishPositions(t.Context())
	}
	gate, req := e.NodeGate(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator}
	on := func(res GateResult) DomainGate {
		t.Helper()
		i := slices.IndexFunc(res.Domains, func(d DomainGate) bool { return d.Stream == running.spec.Name })
		if i < 0 {
			t.Fatalf("the gesture answers nothing for %s: %+v", running.spec.Name, res.Domains)
		}
		return res.Domains[i]
	}
	res, err := gate.Evict(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range res.Domains {
		if d.Stream != running.spec.Name && !d.done() {
			t.Errorf("%s: %q, %v, want it evicted there whatever the other log lost", d.Domain, d.Outcome, d.Err)
		}
	}
	lost := at
	lost.Seq++
	var refused *statelog.Unavailable
	if asked := on(res); !errors.As(asked.Err, &refused) || refused.Reason != statelog.ReasonNameRecord ||
		len(refused.Name) != 1 || refused.Name[0].Seq != lost.Seq || !asked.Remedy().Offers(statelog.GateNameRecord) {
		t.Fatalf("%s: %q, %v, want it to ask for the record at %d", running.domain.Name(), asked.Outcome, asked.Err, lost.Seq)
	}
	req.Past = refused.Name
	if res, err = gate.Evict(t.Context(), req); err != nil || !res.Complete() {
		t.Fatalf("with the record named the gesture ends as %+v, %v, want it on every log", res.Domains, err)
	}
	if d := on(res); d.Outcome != statelog.OutcomePending || d.StandsAt == nil || d.StandsAt.Kind != statelog.BadMissing ||
		d.StandsAt.Through != last-1 {
		t.Errorf("%s: %q at %+v, want it pending above the records %d through %d", d.Domain, d.Outcome, d.StandsAt, lost.Seq, last-1)
	}
	counts := func() {
		t.Helper()
		on := logTombstones(t.Context(), e.backends.Store, running.domain, running, at.Generation, nil)
		clock := coord.LogAt(time.Now().Add(2 * statelog.EvictionFenceWindow))
		counted := statelog.CountedSet(clock, []statelog.NodePosition{{NodeID: s.nodeID, Seq: at.Seq}, {NodeID: "node-x", Seq: 1}}, nil, on.Tombstones)
		if !on.Read || len(counted) != 1 || counted[0].NodeID != s.nodeID || counted[0].Seq != at.Seq {
			t.Errorf("the trim of %s counts %+v (the evictions read: %v), want this node alone, at %d", running.domain.Name(), counted, on.Read, at.Seq)
		}
	}
	counts()
	unread, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+worklet.EvictionSubject("node-w").String(), "", nil,
		[]byte("nobody signed this"))
	if err != nil {
		t.Fatal(err)
	}
	counts()
	running.evictionsSaid.mu.Lock()
	said := slices.Clone(running.evictionsSaid.unread)
	running.evictionsSaid.mu.Unlock()
	if !slices.Equal(said, []uint64{unread}) {
		t.Errorf("the log says that %v can't be read, want the one about node-w, at %d", said, unread)
	}
	req.Past = []statelog.Position{{Stream: "CREWLET_NO_SUCH_LOG", Seq: 1}}
	if _, err := gate.Evict(t.Context(), req); !errors.Is(err, ErrInvalidGate) {
		t.Errorf("a record of a log there isn't was taken: %v", err)
	}
}

// haveWhatIsLost has nodes be the ones that applied what running's log lost past at, by their rows at the log's end, last, and holds the
// heartbeat. comes is the beat's own look whether a snapshot of any of them is to bring that, which they stay known by until the next.
func haveWhatIsLost(t *testing.T, s *stateLog, running *runningLog, at statelog.Position, last uint64, nodes ...string) (comes func() bool) {
	t.Helper()
	holdHeartbeat(t, s)
	rows := make([]coord.NodePositions, len(nodes))
	for i, node := range nodes {
		rows[i] = coord.NodePositions{NodeID: node, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{running.domain.Name(): {
			Seq: last, Generation: at.Generation, StreamCreatedAt: running.runner.KeyedTo()}}}
		if err := s.fleet.PutPositions(t.Context(), rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	return func() bool {
		t.Helper()
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, seq := range []uint64{at.Seq - 1, at.Seq} {
			running.progress.observe(time.Now(), coord.DomainPosition{Seq: seq}, true)
		}
		brings, err := s.observeGap(t.Context(), running, running.runner.Stance(), stats, rows)
		if err != nil {
			t.Fatal(err)
		}
		return brings
	}
}

// THE ONE NODE THAT APPLIED WHAT THE LOG LOST ISN'T EVICTED UNASKED, its row in the register at the log's end: a snapshot of it would
// have brought that, and nobody takes one after.
//
// Mutation: say only that a peer has the records, and not which.
func TestTheOnlyNodeThatHasWhatTheLogLostIsNotEvictedUnasked(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, last := loseRecords(t, e, q, 2)
	comes := haveWhatIsLost(t, s, running, at, last, "node-x")
	if !comes() {
		t.Fatalf("no snapshot is to bring the records %d through %d, which node-x has applied", at.Seq+1, last-1)
	}
	req := GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "gone"), By: gateOperator}
	evict := func() DomainGate {
		t.Helper()
		res, err := e.NodeGate().Evict(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Domains[slices.IndexFunc(res.Domains, func(d DomainGate) bool { return d.Stream == running.spec.Name })]
	}
	var refused *statelog.Unavailable
	if d := evict(); !errors.As(d.Err, &refused) || refused.Reason != statelog.ReasonNameRecord || len(refused.Name) != 1 ||
		refused.Name[0].Seq != at.Seq+1 || !comes() {
		t.Fatalf("evicting the only node that has the records ended as %q, %v, want it to ask for %d, with a snapshot still to come",
			d.Outcome, d.Err, at.Seq+1)
	}
	req.Past = refused.Name
	if d := evict(); d.Outcome != statelog.OutcomePending || d.StandsAt == nil || comes() {
		t.Errorf("with the record named it ended as %q at %+v, %v, want it pending there, with no snapshot to come", d.Outcome, d.StandsAt, d.Err)
	}
}

// OF TWO NODES THAT APPLIED WHAT THE LOG LOST THE SECOND ISN'T EVICTED UNASKED EITHER, with no beat since the first one went: whom the log
// has evicted by then brings nothing. One that was taken back counts again, so the other one goes without a question.
//
// Mutations, each red: go by whom the last beat named, before the eviction is written or in what it answers; leave out one that is back.
func TestTheLastOfTwoThatHaveWhatTheLogLostIsNotEvictedUnasked(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"one right after the other": false, "the first one is taken back in between": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _, q := bootRejoinNode(t)
			s := e.core.Load().log
			quietHeartbeat(s)
			running, at, last := loseRecords(t, e, q, 2)
			if comes := haveWhatIsLost(t, s, running, at, last, "node-x", "node-y"); !comes() {
				t.Fatalf("no snapshot is to bring the records %d through %d, which both have applied", at.Seq+1, last-1)
			}
			gate := e.NodeGate()
			on := func(does func(context.Context, GateRequest) (GateResult, error), node string, past ...statelog.Position) DomainGate {
				t.Helper()
				res, err := does(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "gate"), By: gateOperator, Past: past})
				if err != nil {
					t.Fatal(err)
				}
				return res.Domains[slices.IndexFunc(res.Domains, func(d DomainGate) bool { return d.Stream == running.spec.Name })]
			}
			if d := on(gate.Evict, "node-x"); d.Outcome != statelog.OutcomePending || d.StandsAt != nil {
				t.Fatalf("evicting the first of the two ended as %q at %+v, %v, want it without a question", d.Outcome, d.StandsAt, d.Err)
			}
			if back {
				if d := on(gate.Readmit, "node-x"); d.Outcome != statelog.OutcomePending {
					t.Fatalf("taking it back ended as %q, %v", d.Outcome, d.Err)
				}
				if d := on(gate.Evict, "node-y"); d.Outcome != statelog.OutcomePending || d.StandsAt != nil {
					t.Errorf("beside the one that is back the other's eviction ended as %q at %+v, %v, want it without a question", d.Outcome,
						d.StandsAt, d.Err)
				}
				return
			}
			var refused *statelog.Unavailable
			d := on(gate.Evict, "node-y")
			if !errors.As(d.Err, &refused) || refused.Reason != statelog.ReasonNameRecord || len(refused.Name) != 1 ||
				refused.Name[0].Seq != at.Seq+1 || !strings.Contains(refused.Detail, "node-y") || !strings.Contains(refused.Detail, "may be the only one") {
				t.Fatalf("evicting the last one that has the records ended as %q, %v, want it to ask for %d and say so", d.Outcome, d.Err, at.Seq+1)
			}
			if d = on(gate.Evict, "node-y", refused.Name...); d.Outcome != statelog.OutcomePending || d.StandsAt == nil || d.StandsAt.At.Seq != at.Seq+1 {
				t.Errorf("with the record named it ended as %q at %+v, %v, want it to say that this node never gets there", d.Outcome, d.StandsAt, d.Err)
			}
		})
	}
}

// A NODE THAT IS STUCK ON THE USAGE LOG ALONE SEES TO REMOVALS, which that log has no say in, so whoever asks for one is told nothing of it.
// Stuck on one that counts nodes it leaves them to another, and says so.
//
// Mutation: go by every log that runs here.
func TestOnlyALogThatCountsKeepsANodeFromARemoval(t *testing.T) {
	t.Parallel()
	for name, counts := range map[string]bool{usage.Domain{}.Name(): false, worklet.Domain{}.Name(): true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const goes = "node-x"
			e, _, q := bootRejoinNode(t)
			s := e.core.Load().log
			running := s.Domain(name)
			if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: goes, At: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if _, err := q.JetStream().Publish(t.Context(), running.spec.SubjectPrefix+".forged", []byte("nobody signed this")); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, time.Minute, "the node to stand at the record nobody signed", func() bool {
				_, stands := running.runner.StandsAt()
				return stands && (e.declinesRemovals(t.Context()).key != "") == counts
			})
			n, err := e.NodeRemovals().sees(t.Context(), goes)
			if err != nil {
				t.Fatal(err)
			}
			warns := n.foreseen(map[string]bool{goes: true}, nil, time.Now()).Warnings
			if says := slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "can't get past") }); says != counts {
				t.Errorf("whoever asks for a removal is told %q, want a word of the record there: %t", warns, counts)
			}
			n.self.Roles = placement.Roles(placement.RoleData) // and never sees to any
			warns = n.foreseen(map[string]bool{goes: true}, nil, time.Now()).Warnings
			if slices.ContainsFunc(warns, func(w string) bool { return strings.Contains(w, "can't get past") }) {
				t.Errorf("asked of a node that sees to no removals the warnings are %q, want none that it does", warns)
			}
		})
	}
}

// A REMOVAL WRITES ITS EVICTION ONCE ON A LOG THAT ITS NODE IS STUCK ON, also once the broker no longer knows the operation, and is over
// once that is on the log: the log says so, this node's rows never do. What it waits for until then is the whole command. HERE THE STUCK
// NODE SEES TO IT, which it otherwise leaves to another, so that each look meets the record.
//
// Mutations: count whom the log has evicted by the rows; write over the operation's own record; say what it waits for without the record.
func TestARemovalWritesItsEvictionOnceWhereItsNodeIsStuck(t *testing.T) {
	t.Parallel()
	const goes = "node-x"
	e, _, q := bootRejoinNode(t)
	e.stopNodeRemovals()
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, _ := loseRecords(t, e, q, 2)
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: goes, At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {Seq: at.Seq, Generation: at.Generation,
			StreamCreatedAt: running.runner.KeyedTo()}}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.publishPositions(t.Context())
	}
	forgets := shortDuplicateWindow(t, q, running)
	records := e.backends.Fleet
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalLeaves }, goes)
	d := e.nodeRemovalsHere()
	d.declines, d.claim = nil, func(context.Context) (bool, error) { return true, nil }
	looks := func() coord.NodeRemoval {
		t.Helper()
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		return removalOf(t, records, goes)
	}
	is, lost := looks(), at
	lost.Seq++
	command := "`crewlet retention evict node-x -confirm node-x -op-id " + is.OpID + " -past " + lost.String() + "`"
	if is.Step != coord.RemovalLeaves || !strings.Contains(is.Waits, command) {
		t.Fatalf("at the record the removal stands as %q and waits for %q, want it to give %s", is.Step, is.Waits, command)
	}
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: goes, OpID: is.OpID, By: gateOperator, Past: []statelog.Position{lost}})
	if err != nil || !res.Complete() {
		t.Fatalf("the command ended as %+v, %v, want the eviction on every log", res.Domains, err)
	}
	for range 3 {
		last := forgets()
		if _, err := d.hands.gate(t.Context(), is, true); err != nil {
			t.Fatal(err)
		}
		if _, end, err := running.log.Bounds(t.Context()); err != nil || end != last {
			t.Fatalf("sent again for the same operation the log ends at %d (%v), want nothing after %d", end, err, last)
		}
	}
	if is = looks(); is.Step != coord.RemovalOut || is.Waits != "" {
		t.Errorf("with the eviction on the log the removal stands as %q and waits for %q, want it over", is.Step, is.Waits)
	}
}

// asOutForAnEvictionThatIsOver has l judge its copy of domain as out of service for an eviction while does runs, whatever its rows say of
// one, and the rest of the copy as it last did.
func asOutForAnEvictionThatIsOver(l *localEstate, domain string, does func()) {
	set := func(change func(*verdictSlot)) {
		for {
			landed(l)
			l.mu.Lock()
			if l.slot.reading == nil {
				change(&l.slot)
				l.mu.Unlock()
				return
			}
			l.mu.Unlock()
		}
	}
	set(func(slot *verdictSlot) {
		slot.held.at, slot.held.domains = l.now().Add(time.Hour), maps.Clone(slot.held.domains) // no other reading comes in between
		is := slot.held.domains[domain]
		is.wrong, is.why = true, statelog.RefuseEvicted
		slot.held.domains[domain] = is
	})
	does()
	set(func(slot *verdictSlot) { *slot = verdictSlot{} })
}

// WHERE EVERY DATA NODE STANDS AT A BAD RECORD A REMOVAL STILL ENDS, here on the only one: it takes it on once nobody has, says what somebody
// has to run, and ends it by itself once that is done. A readmission that can't be judged, beside a record nobody can read that opened a
// generation, stays one. ANYTHING ELSE THAT IS WRONG WITH ITS COPIES has it leave them to another for good, as before.
//
// Mutations, each red: leave them to another at a bad record too; ask for the record before the other copies; see to them
// with a copy out for an eviction that is over; judge the readmission by these rows.
func TestARemovalEndsWhereEveryDataNodeIsStuck(t *testing.T) {
	t.Parallel()
	const goes = "node-x"
	e, _, q := bootRejoinNode(t)
	e.stopNodeRemovals()
	s := e.core.Load().log
	quietHeartbeat(s)
	running, at, _ := loseRecords(t, e, q, 2)
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: goes, At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {Seq: at.Seq, Generation: at.Generation,
			StreamCreatedAt: running.runner.KeyedTo()}}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, time.Minute, "the node to leave the removals to another only while one takes them", func() bool {
		s.publishPositions(t.Context())
		return e.declinesRemovals(t.Context()).lastResort
	})
	executors := executordomain.Domain{}.Name()
	asOutForAnEvictionThatIsOver(e.local, executors, func() {
		if why := e.declinesRemovals(t.Context()); why.lastResort || why.since != "its copy of the "+executors+" log is out of service" {
			t.Errorf("with its copy of another log out for an eviction that is over it leaves the removals, as the last resort: %t, since %q, want "+
				"for good, and for that copy", why.lastResort, why.since)
		}
	})
	records := e.backends.Fleet
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalLeaves }, goes)
	d := e.nodeRemovalsHere()
	looks := func() coord.NodeRemoval {
		t.Helper()
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		return removalOf(t, records, goes)
	}
	if is := looks(); is.Waits != "" || !d.alone.since.IsZero() {
		t.Fatalf("it took the removal on at once, and waits for %q", is.Waits)
	}
	d.free.span = nodeRemovalsDutyTTL
	is, lost := looks(), at
	lost.Seq++
	if is.Step != coord.RemovalLeaves || !strings.HasPrefix(is.Waits, "its database may be the only one that gets the "+running.domain.Name()+" log past") ||
		!strings.Contains(is.Waits, " -op-id "+is.OpID+" -past "+lost.String()+"`") {
		t.Fatalf("once nobody took it the removal stands as %q and waits for %q, want the command on it", is.Step, is.Waits)
	}
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: goes, OpID: is.OpID, By: gateOperator, Past: []statelog.Position{lost}})
	if err != nil || !res.Complete() {
		t.Fatalf("the command ended as %+v, %v, want the eviction on every log", res.Domains, err)
	}
	if is = looks(); is.Step != coord.RemovalOut || is.Waits != "" {
		t.Fatalf("with the eviction on the log the removal stands as %q and waits for %q, want it over", is.Step, is.Waits)
	}

	enc, err := generationEncoder(running.domain)
	if err != nil {
		t.Fatal(err)
	}
	opener, _ := enc.GenerationSubject(at.Generation + 1)
	end, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+opener.String(), "", nil, []byte("nobody signed this"))
	if err != nil {
		t.Fatal(err)
	}
	if res, err = d.hands.gate(t.Context(), is, false); err == nil && res.Complete() {
		t.Errorf("beside an opener that nobody can read the readmission ended as %+v", res.Domains)
	}
	if _, last, err := running.log.Bounds(t.Context()); err != nil || last != end {
		t.Errorf("the log ends at %d (%v), want nothing after the opener at %d", last, err, end)
	}

	other := s.Domain(doclet.Domain{}.Name())
	stance := other.runner.Stance()
	if _, _, err := other.runner.ObserveRead(stance, &statelog.LostRead{By: statelog.WitnessNode, Read: statelog.HeldRecord{
		Generation: stance.At.Generation, Seq: stance.At.Seq + 1000, StoredAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, time.Minute, "the node to leave the removals to another for good", func() bool {
		why := e.declinesRemovals(t.Context())
		return why.key != "" && !why.lastResort
	})
	if _, err := d.look(t.Context()); err != nil || d.alone != (lastResort{}) {
		t.Errorf("with another copy out of service it has the duty still: %+v (%v)", d.alone, err)
	}
}

// shortDuplicateWindow has the broker forget an operation on running's log at once. What it returns waits until every one sent by then is
// forgotten, and says where the log ends: by one of its own, which the broker takes a second time.
func shortDuplicateWindow(t *testing.T, q *jetstream.Queue, running *runningLog) (forgets func() (end uint64)) {
	t.Helper()
	stream, err := q.JetStream().Stream(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	cfg := stream.CachedInfo().Config
	cfg.Duplicates = 100 * time.Millisecond
	if _, err := q.JetStream().UpdateStream(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	return func() (end uint64) {
		t.Helper()
		id := statelog.NewOpID(time.Now(), "probe")
		sends := func() bool {
			ack, err := q.JetStream().Publish(t.Context(), running.spec.SubjectPrefix+".probe", []byte("probe"), natsjs.WithMsgID(id))
			if err != nil {
				t.Fatal(err)
			}
			end = max(end, ack.Sequence)
			return !ack.Duplicate
		}
		sends()
		waitUntil(t, 20*time.Second, "the broker to forget an operation", sends)
		return end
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

// loseApplied has a running node apply a record of domain's log that the log then loses
// from between two it keeps, and returns its log and the record's sequence.
func loseApplied(t *testing.T, e *Engine, q *jetstream.Queue, domain string) (*runningLog, uint64) {
	t.Helper()
	running, w := e.core.Load().log.Domain(domain), evictedWriters[domain]
	evict := func(node string) uint64 {
		return appendRecord(t, running, w.evictionSubject(node), w.eviction(t, node))
	}
	evict("node-before")
	lost := evict("node-lost")
	evict("node-after")
	waitApplied(t, running)
	stream, err := q.JetStream().Stream(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatalf("open the stream: %v", err)
	}
	if err := stream.Purge(t.Context(), natsjs.WithPurgeSubject(
		running.spec.SubjectPrefix+"."+w.evictionSubject("node-lost"))); err != nil {
		t.Fatalf("purge the record: %v", err)
	}
	return running, lost
}

// AN EVICTION THAT ONLY THESE ROWS HOLD STILL LEAVES ITS NODE OUT OF THE TRIM where this node asks what it had read: the log is asked
// who is evicted then, and it lost the record that says so of this one.
//
// Mutation: take none of what the rows hold beside the log's word.
func TestAnEvictionTheLogLostStandsWhileItsNodeAsks(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	running, lost := loseApplied(t, e, q, doclet.Domain{}.Name())
	holdHeartbeat(t, s)
	out := func(when string) {
		t.Helper()
		on := logTombstones(t.Context(), e.backends.Store, running.domain, running, running.runner.Committed().Generation, nil)
		var nodes []string
		for _, tomb := range on.Tombstones {
			nodes = append(nodes, tomb.NodeID)
		}
		slices.Sort(nodes)
		if want := []string{"node-after", "node-before", "node-lost"}; !on.Read || !slices.Equal(nodes, want) {
			t.Errorf("%s the trim leaves %v out (the evictions read: %v), want %v", when, nodes, on.Read, want)
		}
	}
	out("before it asks")
	at := running.runner.Stance()
	if _, _, err := running.runner.ObserveRead(at, &statelog.LostRead{By: statelog.WitnessNode, Read: statelog.HeldRecord{
		Generation: at.At.Generation, Seq: lost + 1000, StoredAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrReadBefore) || !statelog.RowsFallShort(running.runner) {
		t.Fatalf("the premise: the node asks what it had read, and has %v", err)
	}
	out("while it asks")
}

// A COPY COVERS WHAT ONLY THESE ROWS MAY HOLD, on every log and whatever the node adopts
// for: a record they applied and the log lost since. It is asked for, and every snapshot is
// held to it before the transfer and before the install, until an eviction gives this
// node's rows up.
//
// Mutations, each red: ask for the floor alone; hold no snapshot to it, before the transfer
// or after; look only where a gap stopped this node; keep an evicted node's; or judge a
// copy of a later generation, rows of another stream, or a log that keeps one record a key.
func TestACopyCoversWhatALogLostSinceTheseRowsAppliedIt(t *testing.T) {
	t.Parallel()
	e, _, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	pages, logs := doclet.Domain{}.Name(), s.openLogs()
	other, lost := loseApplied(t, e, q, pages)
	tracker := s.Domain(worklet.Domain{}.Name())
	refused := func(seq uint64, later uint32) (before, after bool) {
		t.Helper()
		m := statelog.Manifest{Domains: map[string]statelog.DomainPosition{}}
		for _, running := range s.running() {
			at := running.runner.Committed()
			m.Domains[running.domain.Name()] = statelog.DomainPosition{Stream: at.Stream,
				Generation: at.Generation, Seq: at.Seq}
		}
		pos := m.Domains[pages]
		pos.Seq, pos.Generation = seq, pos.Generation+later
		m.Domains[pages] = pos
		_, beforeErr := s.weighOffer(t.Context(), logs, m)
		_, afterErr := s.stillUsable(t.Context(), logs, m)
		return beforeErr != nil, afterErr != nil
	}
	needs := func() joinNeed {
		t.Helper()
		need, err := s.replayable(t.Context(), logs)
		if err != nil {
			t.Fatalf("what the node needs: %v", err)
		}
		return need
	}

	if need := needs(); len(need.behind) != 0 || len(need.lost) != 0 {
		t.Errorf("a node that can read on asks for a copy: %+v", need)
	}
	// BELOW THE TRACKER'S FLOOR, as the heartbeat finds it: no gap stopped this node.
	holdHeartbeat(t, s)
	tracker.lacksSince.Store(true)
	need := needs()
	want := statelog.LostRows{Stream: other.spec.Name, From: lost, To: lost, Count: 1}
	if need.lost[pages] != want || need.want.Lost[pages] != lost || need.want.Need[pages] != lost || len(need.lost) != 1 {
		t.Errorf("the ask is for %+v past %+v, want the pages' log through %d", need.want, need.lost, lost)
	}
	for seq, want := range map[uint64]bool{lost - 1: true, lost: false} {
		if before, after := refused(seq, 0); before != want || after != want {
			t.Errorf("a snapshot at %d is refused before the transfer = %v, after = %v; want %v", seq, before, after, want)
		}
	}
	if before, after := refused(lost-1, 1); before || after {
		t.Errorf("a snapshot past a reanchor is judged by position (before %v, after %v)", before, after)
	}
	keyed := other.runner.KeyedTo()
	holed := jetstream.LogStats{FirstSeq: 1, LastSeq: 1 << 40, Messages: 1, CreatedAt: keyed}
	for name, tc := range map[string]struct {
		domain  statelog.Domain
		created time.Time
		keeps   bool
	}{
		"rows of this stream":               {doclet.Domain{}, keyed, true},
		"rows of another":                   {doclet.Domain{}, keyed.Add(-time.Hour), false},
		"a log that keeps one record a key": {usage.Domain{}, keyed, false},
	} {
		at := statelog.Position{Stream: tc.domain.Stream().Name, Seq: 5}
		got, err := s.lostInside(t.Context(), tc.domain, logs[tc.domain.Name()], at, tc.created, holed, 0)
		if err != nil || (got != nil) != tc.keeps {
			t.Errorf("%s: only these rows may hold %v (%v), want some %v", name, got, err, tc.keeps)
		}
	}

	w := evictedWriters[pages]
	appendRecord(t, other, w.evictionSubject(s.nodeID), w.eviction(t, s.nodeID))
	waitApplied(t, other)
	if need := needs(); len(need.lost) != 0 {
		t.Errorf("evicted, the node still keeps %+v", need.lost)
	}
	if before, after := refused(lost-1, 0); before || after {
		t.Errorf("evicted, the node refuses a snapshot over its rows (before %v, after %v)", before, after)
	}
}

// TWO LOGS LOST A RECORD EACH, AND EACH NODE HOLDS THE OTHER'S. No copy may replace this
// node's rows then: it stays, and says which records keep it. Once the peer's rows hold
// both, its snapshot from before is no reason to ask an operator, and the next is adopted.
//
// Mutations, each red: ask only for what this node lacks; name no record; or call a donor
// that will take another one that has none.
func TestCrossedLossesKeepTheRowsUntilAPeerHoldsBoth(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	pages := doclet.Domain{}.Name()
	other, lost := loseApplied(t, e, q, pages)
	running, at, last := loseRecords(t, e, q, 2)

	offered := &staleOffer{on: pages, seq: lost - 1}
	offered.stuck.Store(true)
	serveAdvancedDonor(t, e, back, q, running, at, last, offered)
	stands := func(onPages uint64) {
		t.Helper()
		row := coord.NodePositions{NodeID: "donor", At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
		for _, r := range s.running() {
			pos := r.runner.Committed()
			row.Domains[r.domain.Name()] = coord.DomainPosition{Seq: pos.Seq, Generation: pos.Generation,
				StreamCreatedAt: r.runner.KeyedTo()}
		}
		for name, seq := range map[string]uint64{running.domain.Name(): last, pages: onPages} {
			pos := row.Domains[name]
			pos.Seq = seq
			row.Domains[name] = pos
		}
		if err := s.fleet.PutPositions(t.Context(), row); err != nil {
			t.Fatalf("publish the peer's position: %v", err)
		}
	}
	joins := func() (joinOutcome, joinNeed) {
		t.Helper()
		s.recovering.Lock()
		defer s.recovering.Unlock()
		s.haltAppliers()
		defer s.launchAppliers(s.run)
		outcome, need, err := e.join(t.Context(), s, s.openLogs(), nil)
		if err != nil {
			t.Fatalf("join: %v", err)
		}
		return outcome, need
	}

	stands(lost - 1)
	// FOUND BY THE HEARTBEAT, which runs on through the case: a gap written by hand is
	// taken back by the first beat to meet this checkpoint, and nothing is asked then.
	for range 2 {
		s.publishPositions(t.Context())
	}
	if through := running.gapNow().through; through != last-1 {
		t.Fatalf("two beats found the records lost through %d, want %d", through, last-1)
	}
	outcome, need := joins()
	if want := (statelog.LostRows{Stream: other.spec.Name, From: lost, To: lost, Count: 1}); outcome != joinKeptOut ||
		!slices.Equal(need.kept, []statelog.LostRows{want}) {
		t.Errorf("the join ended %q over %+v, want %q over %+v", outcome, need.kept, joinKeptOut, want)
	}
	if now := running.runner.Committed(); now != at {
		t.Errorf("the node stands at %+v, want its rows kept at %+v", now, at)
	}

	stands(other.runner.Committed().Seq)
	offered.stuck.Store(false)
	if outcome, _ := joins(); outcome != joinDonorUnready {
		t.Errorf("with a peer that holds both and an older snapshot the join ended %q, want %q", outcome, joinDonorUnready)
	}
	if err := e.rejoin(t.Context(), s); err != nil {
		t.Fatalf("rejoin: %v", err)
	}
	if now := running.runner.Committed().Seq; now < last {
		t.Errorf("the node stands at %d, want the peer's snapshot adopted at %d", now, last)
	}
}
