package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// publishLoaded boots a node, waits for its tracker to stand at the checkpoint
// want — the position it publishes, its rows' own — publishes, and stops it.
func publishLoaded(t *testing.T, d divergedBroker, want statelog.Position) {
	t.Helper()
	e, back := bootNode(t, &d.a, d.cfg)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	waitUntil(t, 10*time.Second, "node A's tracker to load its checkpoint", func() bool {
		return running.runner.Committed() == want
	})
	e.core.Load().log.publishPositions(t.Context())
	stopNode(e, back)
}

// requireTruncatedRefusal asserts a write refused `log_truncated` over the
// truncation, naming the peer.
func requireTruncatedRefusal(t *testing.T, err error, peer string) {
	t.Helper()
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonLogTruncated ||
		!errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("the write returned %v, want log_truncated over the truncation", err)
	}
	if !strings.Contains(err.Error(), peer) {
		t.Fatalf("the refusal %q does not name the peer %s", err, peer)
	}
}

// A NODE WHOSE PEER STANDS PAST A RESTORED LOG'S END REFUSES ITS WRITES UNTIL
// THE OPERATOR DECIDES — AND THE PEER'S EVICTION IS ONE WAY TO DECIDE.
//
// Node B's rows are the restored copy's age, so its own log looks consistent,
// yet a reanchor of node A (whose rows hold the tail the copy lost) would
// discard every write B made. B reads A's position past the log's end off the
// register, confirms the log holds no record there, and refuses writes as
// `log_truncated` naming A; reads go on. Evicting A is the one write it still
// makes, and with A evicted its writes are served again.
func TestANodeWhosePeerStandsPastARestoredLogRefusesItsWrites(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	publishLoaded(t, d, d.checkpoint.at)

	eb, _ := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	running := eb.core.Load().log.Domain(worklet.Domain{}.Name())
	eb.core.Load().log.publishPositions(t.Context())
	if err := running.runner.Truncated(); !errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("node B's truncation is %v, want node A's position past the end", err)
	}
	if err := running.runner.StreamIdentity(); err != nil {
		t.Fatalf("node B's reads refuse over a peer's rows: %v", err)
	}
	title := "refused"
	_, err := eb.native.Load().writer.UpdateTask(t.Context(), "op-b-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	requireTruncatedRefusal(t, err, d.a.Node.ID)

	// THE OPERATOR EVICTS A, from B.
	res, err := eb.NodeGate().Evict(t.Context(), GateRequest{
		Node: d.a.Node.ID, OpID: statelog.NewOpID(time.Now(), "evict-a"), By: gateOperator,
	})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction of node A from node B = %+v, %v — it is one of the "+
			"operator's ways out, and a fence that refused it would take it away", res, err)
	}
	eb.core.Load().log.publishPositions(t.Context())
	if err := running.runner.Truncated(); err != nil {
		t.Fatalf("with node A evicted, node B's writes still refuse: %v", err)
	}
	mustApply(t, eb, "node B's write once node A is evicted", func() (worklet.WriteResult, error) {
		title := "after the eviction"
		return eb.native.Load().writer.UpdateTask(t.Context(), "op-b-after", "t-1", "ENG",
			worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	})
}

// A NODE WHOSE PEER SAYS THE LOG DIVERGED FROM ITS ROWS REFUSES ITS WRITES TOO.
//
// Once the restored log is written past A's checkpoint, A's position sits at
// or below the log's end like a lagging node's, so the flag A publishes is all
// that tells B a further write is one the operator's choice would discard.
func TestANodeWhosePeerSaysTheLogDivergedRefusesItsWrites(t *testing.T) {
	t.Parallel()
	d := stageDivergedBroker(t)
	publishLoaded(t, d, d.checkpoint.at)

	eb, _ := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	running := eb.core.Load().log.Domain(worklet.Domain{}.Name())
	eb.core.Load().log.publishPositions(t.Context())
	err := running.runner.Truncated()
	if !errors.Is(err, statelog.ErrLogTruncated) || !strings.Contains(err.Error(), "another record") {
		t.Fatalf("node B's truncation is %v, want node A's divergence", err)
	}
	title := "refused"
	_, err = eb.native.Load().writer.UpdateTask(t.Context(), "op-b-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	requireTruncatedRefusal(t, err, d.a.Node.ID)
}

// A NODE'S OWN READS DO NOT LIFT THE REFUSAL WHILE THE PEER IS DOWN.
//
// Reads go on, and their barriers carry the log's end over A's checkpoint. A is
// down and never says the log diverged, so only the record now held there tells B
// that nothing was decided. Let through, B's writes are what A's reanchor discards.
//
// ONE ALARM FOR THIS LOG ON EACH NODE meanwhile, since the restore cut others too:
// B's stays `log_truncated`, over its restart as well, and A's is `log_stopped`.
//
// Mutation: ask only whether a record is there, or only of the peer found before,
// and B's writes and alarm go, after enough reads or after its restart.
func TestReadsDoNotLiftTheRefusalOverAPeerThatIsDown(t *testing.T) {
	t.Parallel()
	d := stageRestoredBroker(t)
	publishLoaded(t, d, d.checkpoint.at)

	eb, backB := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats", hydrated(t, eb))
	raised := func(e *Engine, want, not statelog.Kind) {
		t.Helper()
		r := quietRetention(t, e)
		later := time.Now().Add(statelog.StallGrace + statelog.AlarmInterval)
		r.now = func() time.Time { return later }
		rep := r.Report(t.Context())
		if log := (worklet.Domain{}).Name(); !alarmedOver(rep, want, log) || alarmedOver(rep, not, log) {
			t.Errorf("%s raised %+v, want %s over %s and no %s", r.nodeID, rep.Alarms, want, log, not)
		}
	}
	s := eb.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	s.publishPositions(t.Context())
	if err := running.runner.Truncated(); !errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("the premise: node B's truncation is %v", err)
	}
	for range 50 {
		if endOf(t, running) > d.checkpoint.at.Seq {
			break
		}
		if _, err := running.reader.Read(t.Context(), statelog.Query{Level: statelog.ReadLinearizable},
			func(*sql.Tx) error { return nil }); err != nil {
			t.Fatalf("node B's read, which a peer's rows do not refuse: %v", err)
		}
	}
	if end := endOf(t, running); end <= d.checkpoint.at.Seq {
		t.Fatalf("the premise: node B's reads left the log ending at %d, at or below node A's checkpoint %d",
			end, d.checkpoint.at.Seq)
	}
	s.publishPositions(t.Context())
	if err := running.runner.Truncated(); err == nil || !strings.Contains(err.Error(), "another record") {
		t.Fatalf("node B's truncation is %v once its reads passed node A's checkpoint, want another record there", err)
	}
	title := "refused"
	_, err := eb.native.Load().writer.UpdateTask(t.Context(), "op-b-refused", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	requireTruncatedRefusal(t, err, d.a.Node.ID)
	raised(eb, statelog.KindLogTruncated, statelog.KindLogStopped)
	eb.Stop(context.Background())
	backB.Close(context.Background())

	// STARTED AGAIN, B remembers nothing, and by its sequence A is a node behind.
	again, backAgain := bootNode(t, &d.b, d.cfg)
	waitUntil(t, 20*time.Second, "node B to admit seats again", hydrated(t, again))
	again.core.Load().log.publishPositions(t.Context())
	_, err = again.native.Load().writer.UpdateTask(t.Context(), "op-b-restarted", "t-1", "ENG",
		worklet.NoIfMatch, worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil)
	requireTruncatedRefusal(t, err, d.a.Node.ID)
	raised(again, statelog.KindLogTruncated, statelog.KindLogStopped)
	again.Stop(context.Background())
	backAgain.Close(context.Background())

	ea, _ := bootNode(t, &d.a, d.cfg)
	diverged := ea.core.Load().log.Domain(worklet.Domain{}.Name()).runner
	waitUntil(t, 20*time.Second, "node A to find the log diverged", diverged.Diverged)
	raised(ea, statelog.KindLogStopped, statelog.KindLogTruncated)
}

// WHICH PEERS COUNT, ASKED OF THE REGISTER ROWS DIRECTLY.
//
// Only a peer on this node's keyed stream, in its generation, and past the log's
// end, flagging divergence, or at a checkpoint the log holds ANOTHER record for.
// A position in another space says nothing about this log, the peer's own record
// there means the end was a stale member's, and none there decides nothing: a peer
// down for longer than the log keeps its records would stop every write.
func TestWhichPeersHoldWhatTheLogLost(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	for i := range 3 {
		mustEvict(t, e, "a write", fmt.Sprintf("op-%d", i), fmt.Sprintf("gone-%d", i))
	}
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	at := running.runner.Committed()
	end := stats.LastSeq
	keyed := running.runner.KeyedTo()
	_, _, stored, held, err := running.log.At(t.Context(), end-1)
	if err != nil || !held {
		t.Fatalf("read the record at %d: held %v, %v", end-1, held, err)
	}
	named := func(at time.Time) func(*coord.DomainPosition) {
		return func(p *coord.DomainPosition) { p.CheckpointStoredAt = at }
	}
	found := func(seq uint64) *statelog.Truncation {
		return &statelog.Truncation{Peer: "node-peer", Seq: seq, Last: seq - 1}
	}
	peer := func(seq uint64, mutate func(*coord.DomainPosition)) []coord.NodePositions {
		pos := coord.DomainPosition{Seq: seq, Generation: at.Generation, StreamCreatedAt: keyed}
		if mutate != nil {
			mutate(&pos)
		}
		return []coord.NodePositions{{
			NodeID:  "node-peer",
			Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): pos},
		}}
	}
	// The same peer once its database can't say where its rows are: it still says what it had read.
	damaged := func(seq uint64, stored time.Time) []coord.NodePositions {
		return peer(0, func(p *coord.DomainPosition) {
			*p = coord.DomainPosition{Unplaced: true, Stood: coord.StoodIn{StreamCreatedAt: keyed, Generation: at.Generation, Seq: seq, StoredAt: stored}}
		})
	}
	for name, tc := range map[string]struct {
		rows     []coord.NodePositions
		first    uint64
		last     uint64
		standing *statelog.Truncation
		wants    bool
		diverged bool
	}{
		"a damaged peer that had read past the log's end":        {rows: damaged(end+5, stored), last: end, wants: true},
		"a damaged peer that had read a record the log holds":    {rows: damaged(end-1, stored), last: end},
		"a damaged peer that had read what a trim took":          {rows: damaged(end+5, stored), first: end + 6, last: end + 7},
		"a damaged peer that had read another record there":      {rows: damaged(end-1, stored.Add(time.Second)), last: end, wants: true, diverged: true},
		"a damaged peer found before, on a record trimmed since": {rows: damaged(end+5, stored), first: end + 6, last: end + 7, standing: found(end + 5), wants: true},
		"a peer past the log's end":                              {rows: peer(end+5, nil), last: end, wants: true},
		"a peer past a stale member's end, on a record the log holds": {
			rows: peer(end, nil), last: end - 1,
		},
		"a peer at the end": {rows: peer(end, nil), last: end},
		"a peer saying the log diverged from its rows": {
			rows: peer(end-1, func(p *coord.DomainPosition) { p.LogDiverged = true }),
			last: end, wants: true, diverged: true,
		},
		"a peer past a stale member's end, on another record": {
			rows: peer(end-1, named(stored.Add(time.Second))), last: end - 2, wants: true, diverged: true,
		},
		"the peer found before, on another record since written there": {
			rows: peer(end-1, named(stored.Add(time.Second))), last: end, standing: found(end - 1),
			wants: true, diverged: true,
		},
		"the peer found before, on the record the log holds": {
			rows: peer(end-1, named(stored)), last: end, standing: found(end - 1),
		},
		"the peer found before, naming no record": {
			rows: peer(end-1, nil), last: end, standing: found(end - 1),
		},
		"the peer found before, on a record the member asked does not hold": {
			rows: peer(end+5, named(stored)), last: end + 6, standing: found(end + 5), wants: true,
		},
		"the peer found before, replaced by rows the member asked does not reach": {
			rows: peer(end+5, named(stored)), last: end + 6, standing: found(end + 6),
		},
		"the peer found before, started again with no rows": {
			rows: peer(0, nil), last: end, standing: found(end + 5),
		},
		"the peer found before, on a record trimmed since": {
			rows: peer(end+5, named(stored)), first: end + 6, last: end + 7, standing: found(end + 5), wants: true,
		},
		"a peer not asked about, on another record": {
			rows: peer(end-1, named(stored.Add(time.Second))), last: end, wants: true, diverged: true,
		},
		"a peer not asked about, on the record the log holds": {
			rows: peer(end-1, named(stored)), last: end,
		},
		"a peer not asked about, on a record trimmed since": {
			rows: peer(end+5, named(stored)), first: end + 6, last: end + 7,
		},
		"a peer not asked about, naming no record": {rows: peer(end-1, nil), last: end},
		"a peer past the end in another generation": {
			rows: peer(end+5, func(p *coord.DomainPosition) { p.Generation++ }), last: end,
		},
		"a peer past the end on another stream": {
			rows: peer(end+5, func(p *coord.DomainPosition) {
				p.StreamCreatedAt = keyed.Add(time.Hour)
			}),
			last: end,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := s.truncation(t.Context(), running, truncationReading{
				register: registerRows{read: tc.rows}, at: at, first: tc.first, last: tc.last, standing: tc.standing, looks: &peerLooks{},
			})
			if err != nil {
				t.Fatalf("truncation: %v", err)
			}
			if (got != nil) != tc.wants {
				t.Fatalf("truncation = %+v, want a finding: %v", got, tc.wants)
			}
			unplaced := tc.rows[0].Domains[worklet.Domain{}.Name()].Unplaced
			if got != nil && (got.Peer != "node-peer" || got.Diverged != tc.diverged || got.Unplaced != unplaced) {
				t.Fatalf("the finding is %+v, want node-peer, diverged %v, without a place %v", got, tc.diverged, unplaced)
			}
		})
	}

	// WHEN A PEER AT OR BELOW THE END IS ASKED ABOUT: once after a start, and once
	// its row stands still. The other record stands for an answer nobody asked for.
	t.Run("asked once, and again once it stands still", func(t *testing.T) {
		looks, other := peerLooks{}, stored.Add(time.Second)
		beat := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
		for i, step := range []struct {
			says    string
			ctx     context.Context
			after   time.Duration
			record  time.Time
			finds   bool
			failing bool
		}{
			{"a first read that fails settles nothing", cancelled(t), 0, other, false, true},
			{"so the next beat asks", t.Context(), 0, other, true, false},
			{"a finding settles nothing either", t.Context(), 0, other, true, false},
			{"its own record settles it", t.Context(), 0, stored, false, false},
			{"the same row is not asked about again", t.Context(), 0, other, false, false},
			{"nor is a peer that goes on reporting", t.Context(), 10 * time.Second, other, false, false},
			{"until its row stands still", t.Context(), 10 * time.Second, other, true, false},
		} {
			rows := peer(end-1, named(step.record))
			rows[0].At = beat.Add(step.after)
			got, _, err := s.truncation(step.ctx, running, truncationReading{register: registerRows{read: rows}, at: at, last: end, looks: &looks})
			if (err != nil) != step.failing || (got != nil) != step.finds {
				t.Fatalf("beat %d, %s: truncation = %+v, %v", i, step.says, got, err)
			}
		}
	})

	// NO RECORD THERE SETTLES ONLY WHAT WAS TRIMMED: above the log's first, the member
	// asked has not caught up, and the next one may hold another record.
	t.Run("asked again where the member asked lacked the record", func(t *testing.T) {
		for _, tc := range []struct {
			says  string
			first uint64
			again bool
		}{{"above the log's first record", 1, true}, {"below it", end + 6, false}} {
			looks := peerLooks{}
			ask := func(rows []coord.NodePositions, last uint64) *statelog.Truncation {
				t.Helper()
				rows[0].At = time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
				got, _, err := s.truncation(t.Context(), running, truncationReading{
					register: registerRows{read: rows}, at: at, first: tc.first, last: last, looks: &looks})
				if err != nil {
					t.Fatalf("%s: %v", tc.says, err)
				}
				return got
			}
			if got := ask(peer(end+5, named(stored)), end+6); got != nil {
				t.Fatalf("%s: no record there = %+v, want no finding", tc.says, got)
			}
			if got := ask(peer(end-1, named(stored.Add(time.Second))), end); (got != nil) != tc.again {
				t.Errorf("%s: the next beat finds %+v, want it asked again: %v", tc.says, got, tc.again)
			}
		}
	})
}

// A PEER SETTLED BEFORE THE RESTORE IS STILL HELD TO ITS FINDING: down, its row is
// the one the log answered for, so only its being the peer found before asks again.
func TestAFindingIsAskedAboutPastAnAnswerFromBeforeIt(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	mustEvict(t, e, "a write", "op-1", "gone-1")
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	_, _, stored, held, err := running.log.At(t.Context(), stats.LastSeq)
	if err != nil || !held {
		t.Fatalf("read the record at %d: held %v, %v", stats.LastSeq, held, err)
	}
	at, looks := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC), peerLooks{}
	looks.settle("node-peer", at)
	got, _, err := s.truncation(t.Context(), running, truncationReading{
		register: registerRows{read: []coord.NodePositions{{NodeID: "node-peer", At: at, Domains: map[string]coord.DomainPosition{
			worklet.Domain{}.Name(): {Seq: stats.LastSeq, Generation: running.runner.Committed().Generation,
				StreamCreatedAt: running.runner.KeyedTo(), CheckpointStoredAt: stored.Add(time.Second)},
		}}}},
		at: running.runner.Committed(), last: stats.LastSeq + 1, looks: &looks,
		standing: &statelog.Truncation{Peer: "node-peer", Seq: stats.LastSeq, Last: stats.LastSeq - 1},
	})
	if err != nil || got == nil || !got.Diverged {
		t.Errorf("truncation = %+v, %v, want the divergence", got, err)
	}
}

// cancelled is a context whose every read fails.
func cancelled(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// wrappedFleet is the coordination store a test wraps, under a name of its own:
// embedded as coord.Fleet, the field would take the name of a method the
// interface declares.
type wrappedFleet = coord.Fleet

// heldFleet is a coordination store whose NEXT write of one node's row at one
// tracker generation is held until released — a heartbeat that read the
// runners and has not yet written — and which records the tracker generation
// of every row that node's writes carried, in order.
type heldFleet struct {
	wrappedFleet

	mu      sync.Mutex
	node    string
	hold    uint32
	armed   bool
	blocked chan struct{}
	release chan struct{}
	written []uint32
}

func (f *heldFleet) arm(node string, gen uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.node, f.hold, f.armed = node, gen, true
	f.blocked, f.release = make(chan struct{}), make(chan struct{})
}

func (f *heldFleet) PutPositions(ctx context.Context, row coord.NodePositions) error {
	gen := row.Domains[worklet.Domain{}.Name()].Generation
	f.mu.Lock()
	if f.node == "" || row.NodeID != f.node {
		f.mu.Unlock()
		return f.wrappedFleet.PutPositions(ctx, row)
	}
	hold := f.armed && gen == f.hold
	release := f.release
	if hold {
		f.armed = false
		close(f.blocked)
	}
	f.mu.Unlock()
	if hold {
		<-release
	}
	err := f.wrappedFleet.PutPositions(ctx, row)
	f.mu.Lock()
	f.written = append(f.written, gen)
	f.mu.Unlock()
	return err
}

func (f *heldFleet) last() (uint32, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.written) == 0 {
		return 0, 0
	}
	return f.written[len(f.written)-1], len(f.written)
}

// heldBeat is a node whose tracker log was built again, with a heartbeat that has read the old generation and is held at
// the coordination store's write of its row, until fleet's release.
type heldBeat struct {
	e       *Engine
	fleet   *heldFleet
	running *runningLog
	view    ReanchorView
	gen     uint32
	beat    chan struct{}
}

func holdsABeat(t *testing.T) heldBeat {
	t.Helper()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	fleet := &heldFleet{wrappedFleet: back.Fleet}
	back.Fleet = fleet
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	js := jetStreamOn(t, back)

	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	spec := running.spec
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")
	gen := running.runner.Committed().Generation
	rebuildLog(t, js, spec)
	view, err := e.ReanchorStatus(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}

	// A BEAT IN FLIGHT: it has read the tracker at the old generation and is
	// held at its write.
	fleet.arm(e.core.Load().nodeID, gen)
	beat := make(chan struct{})
	go func() { defer close(beat); s.publishPositions(context.WithoutCancel(t.Context())) }()
	select {
	case <-fleet.blocked:
	case <-beat:
		t.Fatal("the beat ended and never reached its write")
	}
	return heldBeat{e: e, fleet: fleet, running: running, view: view, gen: gen, beat: beat}
}

// WHAT A NODE HAD READ IS KNOWN WITHOUT THE HEARTBEAT, which waits for as long as the store takes over its row: the
// status, the report and the reanchor's own reading are answered meanwhile. Each asks for it, and an operator runs them
// when the store is the thing that is slow.
//
// Mutation: read it under the lock that a beat holds.
func TestAReanchorAndItsStatusDontWaitForAHeartbeatsWrite(t *testing.T) {
	t.Parallel()
	h := holdsABeat(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	answers := func(what string, ask func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- ask() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		case <-ctx.Done():
			close(h.fleet.release)
			t.Fatalf("%s waited for the heartbeat's write", what)
		}
	}
	answers("the reanchor's status", func() error {
		_, err := h.e.ReanchorStatus(ctx, h.running.spec.Name)
		return err
	})
	answers("the retention report", func() error {
		if _, runs := h.e.RetentionReport(ctx); !runs {
			return errors.New("the node has no report on its logs")
		}
		return nil
	})
	answers("what the reanchor is decided from", func() error {
		_, err := h.e.reanchorInputs(ctx, h.running)
		return err
	})
	close(h.fleet.release)
	<-h.beat
}

// A HEARTBEAT IN FLIGHT CANNOT PUT A REANCHORED NODE'S OLD GENERATION BACK.
//
// A beat reads the runners then writes this node's row, a reanchor publishes
// the row once its transition commits, and the register keeps the LAST write.
// A beat that read before the re-key and wrote after the reanchor's publish
// would restore the old generation, which re-anchored peers would serve until
// the next beat; so the publishes are serialized, and the last row written is
// read after the reanchor.
func TestAHeartbeatInFlightCannotPutAReanchoredNodesOldGenerationBack(t *testing.T) {
	t.Parallel()
	h := holdsABeat(t)
	e, fleet, running, view, gen, beat := h.e, h.fleet, h.running, h.view, h.gen, h.beat
	spec := running.spec

	// THE REANCHOR, beside it.
	done := make(chan error, 1)
	go func() {
		_, err := e.Reanchor(context.WithoutCancel(t.Context()), ReanchorRequest{
			Stream: spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator,
		})
		done <- err
	}()
	waitUntil(t, 20*time.Second, "the reanchor to re-key the tracker", func() bool {
		return running.runner.Committed().Generation > gen
	})
	// WHATEVER THE REANCHOR WOULD PUBLISH ON ITS OWN, it has had the time to.
	time.Sleep(300 * time.Millisecond)
	close(fleet.release)
	if err := <-done; err != nil {
		t.Fatalf("Reanchor: %v", err)
	}
	<-beat
	if last, n := fleet.last(); last <= gen {
		t.Fatalf("after %d writes this node's row names generation %d, want the "+
			"reanchored %d — the beat that read the tracker before the reanchor "+
			"wrote after it", n, last, running.runner.Committed().Generation)
	}
}

// floorlessFleet is a coordination store whose trim floors cannot be read
// while failing is set — the half of a beat's reading that establishes which
// generation the fleet is on, failing while the register itself answers.
type floorlessFleet struct {
	wrappedFleet
	failing atomic.Bool
}

func (f *floorlessFleet) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if f.failing.Load() {
		return coord.TrimFloor{}, false, errors.New("the trim floors are unreadable")
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// THE TRUNCATION FENCE DOES NOT LIFT BEFORE THE PASSED VERDICT REPLACES IT.
//
// The peer holding what the log lost often re-anchors past it, and its row
// moving to the next generation takes it out of the truncation's comparison.
// Judging the truncation on a beat that could not read the fleet's
// generations would lift the fence with no passed verdict set, serving writes
// at a generation the fleet left; both are judged from one successful reading
// or not at all.
func TestTheTruncationFenceStaysUntilThePassedVerdictReplacesIt(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	register := back.Fleet
	fleet := &floorlessFleet{wrappedFleet: register}
	back.Fleet = fleet
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))

	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	mustEvict(t, e, "a write", "op-before", "node-x")
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the log: %v", err)
	}
	at := running.runner.Committed()
	peerAt := func(gen uint32) {
		t.Helper()
		if err := register.PutPositions(t.Context(), coord.NodePositions{
			NodeID: "node-peer",
			Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {
				Seq: stats.LastSeq + 5, Generation: gen,
				StreamCreatedAt: running.runner.KeyedTo(),
			}},
		}); err != nil {
			t.Fatalf("publish the peer's row: %v", err)
		}
	}

	// A PEER'S ROWS HOLD WHAT THE LOG LOST: the fence goes up.
	peerAt(at.Generation)
	s.publishPositions(t.Context())
	if err := running.runner.Truncated(); !errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("the truncation is %v, want the peer's position past the end", err)
	}

	// THE PEER RE-ANCHORS PAST THIS NODE, on a beat whose generations cannot
	// be read.
	fleet.failing.Store(true)
	peerAt(at.Generation + 1)
	s.publishPositions(t.Context())
	if err := running.runner.Truncated(); !errors.Is(err, statelog.ErrLogTruncated) {
		t.Fatalf("on a beat whose generations were unread the truncation is %v — "+
			"the fence lifted with nothing to replace it", err)
	}
	if err := running.runner.StreamIdentity(); err != nil {
		t.Fatalf("the passed verdict was set on a beat that could not read the "+
			"fleet's generations: %v", err)
	}

	// ONE READING, BOTH VERDICTS: the passed verdict goes up as the fence
	// comes down.
	fleet.failing.Store(false)
	s.publishPositions(t.Context())
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Fatalf("the reads refuse with %v, want the peer's reanchor past this node", err)
	}
	if err := running.runner.Truncated(); err != nil {
		t.Fatalf("with the peer judged in its own generation the truncation still "+
			"refuses: %v", err)
	}
}
