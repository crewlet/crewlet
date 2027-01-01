package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// rowsBucket is the positions register as the broker behind back holds it.
func rowsBucket(t *testing.T, back *Backends) natsjs.KeyValue {
	t.Helper()
	q := back.Queue.(interface{ JetStream() natsjs.JetStream })
	bucket, err := q.JetStream().KeyValue(t.Context(), "crewlet_statelog_positions")
	if err != nil {
		t.Fatalf("open the register's bucket: %v", err)
	}
	return bucket
}

// unreadRow is a row of node's that this build can't read: one that is damaged, or one as a newer build may write it, a field
// of every log being of another type.
func unreadRow(t *testing.T, back *Backends, node string, newer bool) {
	t.Helper()
	body := []byte(`{"domains": 7}`)
	if newer {
		domains := map[string]any{}
		for _, name := range registeredNames() {
			domains[name] = map[string]any{"seq": map[string]any{"at": 1}}
		}
		var err error
		if body, err = json.Marshal(map[string]any{"node_id": node, "engine_version": "v9.9.9", "domains": domains}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rowsBucket(t, back).Put(t.Context(), coord.PositionKey(node), body); err != nil {
		t.Fatalf("write %s's row: %v", node, err)
	}
	if _, _, err := back.Fleet.PositionsOf(t.Context(), node); !errors.Is(err, coord.ErrPositionsUnreadable) {
		t.Fatalf("the premise: %s's row reads (%v)", node, err)
	}
}

// readsOne has the node read a record of running's log, so that its rows hold a checkpoint there.
func readsOne(t *testing.T, running *runningLog) {
	t.Helper()
	seq := writesOne(t, running)
	waitUntil(t, 20*time.Second, "the node to read its own record", func() bool { return running.runner.Committed().Seq >= seq })
}

// writesOne puts a record on running's log that changes no row, and answers where it landed.
func writesOne(t *testing.T, running *runningLog) uint64 {
	t.Helper()
	body, err := worklet.EncodeBarrier(statelog.Envelope{Kind: statelog.BarrierKind, Gen: running.runner.Committed().Generation,
		Subject: statelog.Subject{Kind: statelog.BarrierKind}, Scope: statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}}})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+statelog.BarrierKind, "", nil, running.signer.Seal(body))
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// opensNext has node-x open the generation after the one running's rows are in, on the log alone.
func opensNext(t *testing.T, running *runningLog) {
	t.Helper()
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: running.runner.Committed().Generation + 1, Case: statelog.ReanchorRestored,
		Inputs: statelog.ReanchorInputs{Stream: running.spec.Name, StreamCreatedAt: stats.CreatedAt},
		By:     "ops-x", Writer: "node-x", At: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	zero := uint64(0)
	if _, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+rec.Subject.String(), rec.OpID, &zero,
		running.signer.Seal(rec.Payload)); err != nil {
		t.Fatal(err)
	}
}

// standsX writes a row of node-x's that reads: where node stands, in the next generation of the tracker's log where it opened one.
func standsX(t *testing.T, back *Backends, node string, opened bool) {
	t.Helper()
	row, held, err := back.Fleet.PositionsOf(t.Context(), node)
	if err != nil || !held {
		t.Fatalf("the premise: %s has a row: %v (%v)", node, held, err)
	}
	row.NodeID, row.At = "node-x", time.Now().UTC()
	if at := row.Domains[worklet.Domain{}.Name()]; opened {
		at.Generation++
		row.Domains[worklet.Domain{}.Name()] = at
	}
	if err := back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
}

// evictsX evicts node-x on every log.
func evictsX(t *testing.T, e *Engine) {
	t.Helper()
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction of node-x = %+v (%v), want every log to hold it", res, err)
	}
}

// readmitsX readmits node-x on every log, as its row stands.
func readmitsX(t *testing.T, e *Engine) {
	t.Helper()
	res, err := e.NodeGate().Readmit(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "readmit-x"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the readmission of node-x = %+v (%v), want every log to hold it", res, err)
	}
}

// A NODE STARTS BESIDE A PEER'S ROW IT CAN'T READ, damaged or a newer build's, and serves what it would serve had that peer no
// row: all of it, or nothing of a log on which the peer opened a generation, whether or not it is evicted since.
//
// Mutations: end the start over the row; never ask the log who opened a generation; let an eviction end over that row, or be taken
// back by it.
func TestANodeStartsBesideAPeersRowItCantRead(t *testing.T) {
	t.Parallel()
	const unreadSince = "a row damaged once an eviction named where it stood"
	for name, tc := range map[string]struct{ opened, evicted bool }{
		"the peer as it was":           {false, false},
		"it opened a generation":       {true, false},
		"it is evicted":                {false, true},
		"it opened one and is evicted": {true, true},
	} {
		for kind, plant := range map[string]func(*testing.T, *Backends){
			"no row":        func(*testing.T, *Backends) {},
			"a damaged row": func(t *testing.T, back *Backends) { t.Helper(); unreadRow(t, back, "node-x", false) },
			"a newer row":   func(t *testing.T, back *Backends) { t.Helper(); unreadRow(t, back, "node-x", true) },
			unreadSince:     func(t *testing.T, back *Backends) { t.Helper(); unreadRow(t, back, "node-x", false) },
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				n := openRejoinNode(t)
				e := n.start(t)
				waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
				s := e.core.Load().log
				readsOne(t, s.Domain(worklet.Domain{}.Name()))
				s.publishPositions(t.Context())
				if kind != unreadSince {
					plant(t, n.back)
				}
				if tc.opened {
					opensNext(t, s.Domain(worklet.Domain{}.Name()))
				}
				if kind == unreadSince {
					standsX(t, n.back, e.id, tc.opened)
				}
				if tc.evicted {
					evictsX(t, e)
				}
				if kind == unreadSince {
					plant(t, n.back)
				}
				e.Stop(context.Background())

				again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
				if err != nil {
					t.Fatalf("the start ends: %v", err)
				}
				t.Cleanup(func() { again.Stop(context.Background()) })
				s = again.core.Load().log
				running := s.Domain(worklet.Domain{}.Name())
				waitUntil(t, 20*time.Second, "the tracker's log to be judged", func() bool {
					s.publishPositions(t.Context())
					passed := running.runner.StreamIdentity()
					return errors.Is(passed, statelog.ErrGenerationPassed) == tc.opened && (tc.opened || passed == nil && hydrated(t, again)())
				})
				if refusal := running.runner.StreamIdentity(); tc.opened &&
					strings.Contains(refusal.Error(), "only nodes the fleet has evicted") != tc.evicted {
					t.Errorf("the refusal says %v, want it to name an evicted node's generation: %v", refusal, tc.evicted)
				}
				// The refusal comes off the log. ASKING FOR THE SNAPSHOT that ends it takes knowing that a node holds one.
				need, err := s.replayable(t.Context(), s.openLogs())
				if asks := slices.Contains(need.passed, running.domain.Name()); err != nil || asks != (tc.opened && !tc.evicted && kind != "no row") {
					t.Errorf("the node asks for a snapshot of that generation: %v (%v)", asks, err)
				}
				if tc.opened && tc.evicted && kind != "no row" { // the way on that the refusal names works beside that row
					goesPastX(t, "started beside it", again)
				}
			})
		}
	}
}

// WHAT A PEER'S ROW SHOWED ISN'T TAKEN BACK BY ITS BECOMING UNREADABLE: a log refused over that row stays refused until it reads
// again and says otherwise, or its node is evicted.
//
// Mutations: judge a beat by the rows that read alone; keep it once the row reads again.
func TestALogRefusedOverAPeersRowStaysSoWhileTheRowCantBeRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ahead   func(at *coord.DomainPosition)
		refuses error
		of      func(r *statelog.Runner) error
		evicted error // what an eviction leaves
	}{
		"it stands past the log's end": {func(at *coord.DomainPosition) { at.Seq += 10; at.AppliedThrough = at.Seq },
			statelog.ErrLogTruncated, (*statelog.Runner).Truncated, nil},
		"it stands in a later generation": {func(at *coord.DomainPosition) { at.Generation++ },
			statelog.ErrGenerationPassed, (*statelog.Runner).StreamIdentity, statelog.ErrGenerationPassed},
	} {
		for ends, evicts := range map[string]bool{"the row reads again": false, "the peer is evicted": true} {
			t.Run(name+"/"+ends, func(t *testing.T) {
				t.Parallel()
				n := openRejoinNode(t)
				e := n.start(t)
				waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
				s := e.core.Load().log
				quietHeartbeat(s)
				s.publishPositions(t.Context())
				running := s.Domain(worklet.Domain{}.Name())
				row, _, err := n.back.Fleet.PositionsOf(t.Context(), e.id)
				if err != nil {
					t.Fatal(err)
				}
				row.NodeID = "node-x"
				level := row.Domains[running.domain.Name()]
				ahead := level
				tc.ahead(&ahead)
				says := func(at coord.DomainPosition) {
					t.Helper()
					row.At, row.Domains = time.Now().UTC(), map[string]coord.DomainPosition{running.domain.Name(): at}
					if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
						t.Fatal(err)
					}
				}
				refuses := func(when string, want error) {
					t.Helper()
					s.publishPositions(t.Context())
					if got := tc.of(running.runner); !errors.Is(got, want) {
						t.Fatalf("%s the log's refusal is %v, want %v", when, got, want)
					}
				}
				says(ahead)
				refuses("beside the row", tc.refuses)
				unreadRow(t, n.back, "node-x", false)
				for range 3 {
					refuses("beside the same row, unreadable,", tc.refuses)
				}
				if evicts {
					evictsX(t, e)
					refuses("with its node evicted", tc.evicted)
					return
				}
				says(level)
				refuses("once the row says otherwise", nil)
			})
		}
	}
}

// WHAT AN EVICTION GIVES UP IS SAID BY THE EVICTED NODE'S OWN ROW: "couldn't be looked up" where that one can't be read, and not where
// another's can't.
//
// Mutation: read every row for it.
func TestAnEvictionSaysWhetherItsOwnNodesRowCantBeRead(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	s.publishPositions(t.Context())
	row, _, err := n.back.Fleet.PositionsOf(t.Context(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	row.NodeID = "node-y"
	if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, n.back, "node-x", false)
	for node, unread := range map[string]bool{"node-x": true, "node-y": false} {
		res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "evict-"+node), By: gateOperator})
		if err != nil || !res.Complete() || res.ReadKnown == nil || res.ReadKnown.Unread != unread {
			t.Errorf("the eviction of %s answers %+v (%v), want every log to hold it and its row unread: %v", node, res.ReadKnown, err, unread)
		}
	}
}

// AN EVICTION BESIDE A ROW THAT CAN'T BE READ NAMES WHERE THAT ROW LAST HAD ITS NODE, marked as its last word, and lets this node past
// nothing else once the row reads again: neither past a node that had gone further than that, nor past one that says less. Its answer
// says what of that the logs don't hold, and that the node may have read more. The same eviction asked again answers what it did.
//
// Mutations: name nothing; name it as a row that read; read the row to answer the repeat; say nothing of what the row last said.
func TestAnEvictionBesideAnUnreadableRowNamesWhatThatRowLastSaid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ said, turnsOut bool }{ // whether node-x opened the next generation
		"it had gone further than its row last said": {turnsOut: true},
		"its row says less once it reads again":      {said: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			quietHeartbeat(s)
			running := s.Domain(worklet.Domain{}.Name())
			readsOne(t, running)
			s.publishPositions(t.Context())
			standsX(t, n.back, e.id, tc.said)
			row, _, err := n.back.Fleet.PositionsOf(t.Context(), "node-x")
			if err != nil {
				t.Fatal(err)
			}
			// IT HAD READ A RECORD THAT THE LOG DOESN'T HOLD, by what its row last said.
			at := row.Domains[running.domain.Name()]
			at.Stood = coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq + 9, StoredAt: time.Now().UTC()}
			row.Domains[running.domain.Name()] = at
			if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			s.publishPositions(t.Context()) // reads that row
			unreadRow(t, n.back, "node-x", false)

			evict := GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x"), By: gateOperator}
			for _, when := range []string{"the eviction", "the same one again"} {
				res, err := e.NodeGate().Evict(t.Context(), evict)
				if err != nil || !res.Complete() {
					t.Fatalf("%s = %+v (%v), want every log to hold it", when, res, err)
				}
				if known := res.ReadKnown; known == nil || !known.Unread || !known.Report.Equal(row.At.UTC()) {
					t.Errorf("%s goes by %+v, want the row's last word of %s, and that it can't be read", when, known, row.At)
				}
				for _, d := range res.Domains {
					if want := d.Domain == running.domain.Name(); want != (d.GivesUp != nil) || want && d.GivesUp.Seq != at.Stood.Seq {
						t.Errorf("%s gives up %+v on %s, want record %d of the tracker's log alone", when, d.GivesUp, d.Domain, at.Stood.Seq)
					}
				}
			}
			named, err := s.lastStandsOn(running.domain)(t.Context(), "node-x")
			if err != nil || !named.SaidAt.Equal(row.At.UTC()) || named.Generation != at.Generation || named.Seq != at.Seq {
				t.Errorf("the record names %+v (%v), want generation %d at %d, as said at %s", named, err, at.Generation, at.Seq, row.At)
			}
			if own, err := s.lastStandsOn(running.domain)(t.Context(), e.id); err != nil || !own.SaidAt.IsZero() {
				t.Errorf("a row that reads is named as %+v (%v), want no last word", own, err)
			}
			gone := func(when string, want bool) {
				t.Helper()
				got, err := s.goneOn(t.Context(), running.domain, running.spec, running.standing(), []string{"node-x"}, false)
				if err != nil || got["node-x"] != want {
					t.Errorf("%s the eviction lets this node past node-x: %v (%v), want %v", when, got["node-x"], err, want)
				}
			}
			gone("while the row can't be read", true)
			standsX(t, n.back, e.id, tc.turnsOut)
			gone("once it reads again and says something else", false)
		})
	}
}

// A LAST WORD IS NAMED ONLY ON A LOG THAT IT NAMES, since a node may know no more of it after a restart: there an eviction says that it
// doesn't know, never that the node stood at no record. AND A READMISSION GOES BY NONE, though the row went bad as it was written.
//
// Mutations: name a place on every log; take the last word in a readmission's record for where the node stood.
func TestALastWordIsNamedWhereItSaysOneAndOutdatesNothing(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	known, unknown := s.Domain(worklet.Domain{}.Name()), s.Domain(doclet.Domain{}.Name())
	readsOne(t, known)
	s.publishPositions(t.Context())
	standsX(t, n.back, e.id, false)
	s.publishPositions(t.Context()) // reads that row
	unreadRow(t, n.back, "node-x", false)
	name := known.domain.Name()
	s.rowsRead.Lock()
	row := s.lastRows["node-x"]
	row.Domains = map[string]coord.DomainPosition{name: row.Domains[name]}
	s.lastRows["node-x"] = row
	s.rowsRead.Unlock()

	if at, err := s.lastStandsOn(known.domain)(t.Context(), "node-x"); err != nil || at.Seq == 0 || at.SaidAt.IsZero() {
		t.Fatalf("on the log that its last word names node-x is at %+v (%v), want that place", at, err)
	}
	if at, err := s.lastStandsOn(unknown.domain)(t.Context(), "node-x"); !errors.Is(err, coord.ErrPositionsUnreadable) || at != (statelog.PeerStands{}) {
		t.Errorf("on a log that its last word doesn't name node-x is at %+v (%v), want no place", at, err)
	}

	evictsX(t, e)
	// PAST THE GATE'S OWN LOOK AT THE ROW, as one that goes bad right after it.
	res := e.NodeGate().write(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "readmit-x"), By: gateOperator}, true)
	if !res.Complete() {
		t.Fatalf("node-x's readmission = %+v, want every log to hold it", res)
	}
	verifier, err := s.verifierFor(known.domain)
	if err != nil {
		t.Fatal(err)
	}
	back, err := statelog.ReadmittedOn(t.Context(), known.domain, known.domain.Stream(), statelog.StandingOf(known.log, verifier), "node-x")
	if err != nil || back == nil || back.At != nil {
		t.Errorf("the readmission reads as %+v (%v), want one that doesn't say where node-x stood", back, err)
	}
}

// A BACKUP IS HELD TO THE GENERATION THAT AN UNREADABLE ROW LAST SAID, by the trim's tick and by whoever judges a copy: one of an older
// generation stands for none of the log that the node went on with.
//
// Mutations: leave the unread nodes out of the tick's generations; or out of the ones that a copy is judged by.
func TestABackupIsHeldToTheGenerationThatAnUnreadableRowLastSaid(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	r := quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	own := running.runner.Committed().Generation
	holds := func(when string, want uint32) {
		t.Helper()
		shared, err := r.read(t.Context())
		if err != nil {
			t.Fatalf("%s the tick's inputs can't be read: %v", when, err)
		}
		if got := shared.upTo[running.domain.Name()]; got != want {
			t.Errorf("%s the tick takes a backup up to generation %d, want %d", when, got, want)
		}
		if got := e.LogGenerations(t.Context())[running.spec.Name]; got != want {
			t.Errorf("%s a copy is judged by generation %d, want %d", when, got, want)
		}
	}
	s.publishPositions(t.Context())
	holds("alone", own)
	standsX(t, n.back, e.id, true)
	s.publishPositions(t.Context()) // reads that row
	holds("beside a node in the next one", own+1)
	unreadRow(t, n.back, "node-x", false)
	holds("once its row can't be read", own+1)
}

// A REGISTER THAT DOESN'T ANSWER SAYS NOTHING OF A ROW, so what that row last said isn't taken for it: neither in what an eviction gives
// up nor in its record. Whether the row can be read nobody knows then.
//
// Mutation: go by the last word whatever the error.
func TestASilentRegisterIsNoRowThatCantBeRead(t *testing.T) {
	t.Parallel()
	silent := &awayRegister{}
	silent.away.Store(true)
	domain := worklet.Domain{}
	s := &stateLog{nodeID: "node-0", fleet: silent, lastRows: map[string]coord.NodePositions{"node-x": {NodeID: "node-x", At: time.Now(),
		Domains: map[string]coord.DomainPosition{domain.Name(): {Seq: 9}}}}}
	if past, report, err := s.readPast(t.Context(), "node-x"); err == nil || errors.Is(err, coord.ErrPositionsUnreadable) || past != nil || !report.IsZero() {
		t.Errorf("an eviction gives up %v by a report of %s (%v), want only that the register doesn't answer", past, report, err)
	}
	if at, err := s.lastStandsOn(domain)(t.Context(), "node-x"); err == nil || at != (statelog.PeerStands{}) {
		t.Errorf("its record has node-x at %+v (%v), want no place", at, err)
	}
}

// A LAST WORD PAST THE LOG'S END HOLDS NOTHING BACK: the log came back from an older copy, so the evicted node's row had it at a place that
// the log doesn't reach. The eviction names that place, says what is given up with it, and ends the trim's wait. It stands while the row
// can't be read, as the log grows past the place, and once the row reads again and says the same. Where the copy lacks a generation
// that the node had opened, it ends once the row says that the node went on.
//
// Mutations: name no place past the end; have an evicted node's place count for the trim; let the eviction end once the log holds
// another record at that place.
func TestAnEvictionStandsThoughTheRowsLastWordIsPastTheLogsEnd(t *testing.T) {
	t.Parallel()
	for name, opened := range map[string]bool{"in the log's generation": false, "in one that the copy lacks": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			evictsPastTheEnd(t, opened)
		})
	}
}

// evictsPastTheEnd is one case of [TestAnEvictionStandsThoughTheRowsLastWordIsPastTheLogsEnd]: whether node-x opened the generation it
// stands in. This node then waits for a reanchor of the log, so it applies no eviction there and trims nothing.
func evictsPastTheEnd(t *testing.T, opened bool) {
	t.Helper()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	ends := func() uint64 {
		t.Helper()
		stats, err := running.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return stats.LastSeq
	}
	readsOne(t, running)
	s.publishPositions(t.Context())
	standsX(t, n.back, e.id, opened)
	row, err := onceAnswered(func() (coord.NodePositions, error) {
		row, _, err := n.back.Fleet.PositionsOf(t.Context(), "node-x")
		return row, err
	})
	if err != nil {
		t.Fatal(err)
	}
	at := row.Domains[name]
	at.Seq, at.CheckpointStoredAt = ends()+40, time.Now().UTC()
	at.Stood = coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}
	row.Domains[name] = at
	putsRow := func() {
		t.Helper()
		if _, err := onceAnswered(func() (struct{}, error) { return struct{}{}, n.back.Fleet.PutPositions(t.Context(), row) }); err != nil {
			t.Fatal(err)
		}
	}
	putsRow()
	s.publishPositions(t.Context()) // reads that row
	unreadRow(t, n.back, "node-x", false)

	r := onDutysClock(&retention{fleet: n.back.Fleet, state: s, db: n.back.Store, nodeID: s.nodeID,
		estate: func() statelog.ReadEstate { return s.estate().Reader() }, cfg: config.TrackerRetention{MinAgeRaw: "1ns"}})
	past := time.Now().UTC().Add(statelog.EvictionFenceWindow + time.Minute)
	r.logClocks = func(*runningLog) logClock { return logClockAt(past) }
	trims := func(when string, want bool) {
		t.Helper()
		floor, err := onceAnswered(func() (coord.TrimFloor, error) {
			shared, err := r.read(t.Context())
			if err != nil {
				return coord.TrimFloor{}, fmt.Errorf("the tick's inputs can't be read: %w", err)
			}
			if err := trimLog(t.Context(), r, running, shared); err != nil {
				return coord.TrimFloor{}, fmt.Errorf("the tick: %w", err)
			}
			floor, published, err := readFloorsOf(t.Context(), n.back.Fleet, []string{name}).row(name)
			if err == nil && !published {
				err = errors.New("the log published no floor")
			}
			return floor, err
		})
		if err != nil {
			t.Fatalf("%s %v", when, err)
		}
		i := slices.IndexFunc(floor.Terms, func(term coord.TrimTerm) bool { return term.Name == string(statelog.TermApplied) })
		if i < 0 || floor.Terms[i].Known != want {
			t.Errorf("%s the trim goes by %+v, want its applied term known: %v", when, floor.Terms, want)
		}
	}
	gone := func(when string, want bool) {
		t.Helper()
		got, err := s.goneOn(t.Context(), running.domain, running.spec, running.standing(), []string{"node-x"}, false)
		if err != nil || got["node-x"] != want {
			t.Errorf("%s the eviction lets this node past node-x: %v (%v), want %v", when, got["node-x"], err, want)
		}
	}
	if !opened {
		trims("before the eviction", false)
	}
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("the eviction = %+v (%v), want every log to hold it", res, err)
	}
	for _, d := range res.Domains {
		if d.Domain == name && (d.GivesUp == nil || d.GivesUp.Seq != at.Seq) {
			t.Errorf("the eviction gives up %+v, want record %d, past the log's end", d.GivesUp, at.Seq)
		}
	}
	if last := ends(); last >= at.Seq {
		t.Fatalf("the premise: the log ends at %d, below node-x's last place at %d", last, at.Seq)
	}
	if named, err := s.lastStandsOn(running.domain)(t.Context(), "node-x"); err != nil || named.Seq != at.Seq || named.SaidAt.IsZero() {
		t.Errorf("the record names %+v (%v), want the row's last word at %d", named, err, at.Seq)
	}
	if !opened {
		waitApplied(t, running)
		trims("once it is evicted", true)
	}
	gone("while the log ends below that place", true)
	for ends() <= at.Seq {
		writesOne(t, running)
	}
	if !opened {
		waitApplied(t, running)
		trims("with the log past that place", true)
	}
	gone("with the log past that place", true)
	for _, reads := range []struct {
		when string
		more uint64
		want bool
	}{{"once the row reads again as it was", 0, true}, {"once the row says that the node went on", 1, !opened}} {
		now := row.Domains[name]
		now.Seq += reads.more
		row.Domains[name] = now
		putsRow()
		gone(reads.when, reads.want)
	}
}

// onceAnswered asks until the coordination store answers, for a minute at most, and hands on the last answer. One request is given a few
// seconds, which a machine that stands still can use up. The engine asks such a thing again by itself, at its next tick or beat.
func onceAnswered[T any](ask func() (T, error)) (got T, err error) {
	for deadline := time.Now().Add(time.Minute); ; {
		if got, err = ask(); !errors.Is(err, coord.ErrUnavailable) || time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			return got, err
		}
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
}

// ONLY A STORE THAT DOESN'T ANSWER IS ASKED AGAIN. Any other answer, and that one a minute later, is the test's to fail on.
//
// Mutations: take the first answer; ask again over any error; ask without end.
func TestAStoreThatDoesntAnswerIsAskedAgain(t *testing.T) {
	t.Parallel()
	silent, other := fmt.Errorf("publish the floor: %w: too late", coord.ErrUnavailable), errors.New("another")
	for name, c := range map[string]struct {
		first []error // what is answered before then, which stays
		then  error
		asked time.Duration
	}{
		"at once":                {},
		"at the third question":  {first: []error{silent, silent}, asked: 100 * time.Millisecond},
		"another error":          {then: other},
		"another error, by then": {first: []error{silent}, then: other, asked: 50 * time.Millisecond},
		"never":                  {then: silent, asked: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				began, asks := time.Now(), 0
				got, err := onceAnswered(func() (int, error) {
					if asks++; asks <= len(c.first) {
						return 0, c.first[asks-1]
					}
					return asks, c.then
				})
				if took := time.Since(began); got != asks || !errors.Is(err, c.then) || took != c.asked {
					t.Errorf("it's answered %d, %v after %s, want %d, %v after %s", got, err, took, asks, c.then, c.asked)
				}
			})
		})
	}
}

// ANOTHER NODE ANSWERS THE SAME EVICTION TOO, one that never read the row that can't be read: it names no place that it doesn't know, and
// says that it knows of none.
//
// Mutations: name the place of the node that evicts, or none as a place at zero.
func TestAnotherNodeAnswersAnEvictionBesideARowItNeverRead(t *testing.T) {
	t.Parallel()
	n := beforeACopy(t)
	n.together(t)
	other := n.twin(t)
	a, back := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, a)
	waitUntil(t, 20*time.Second, "the first node to admit seats", hydrated(t, a))
	publishAll(t, []*Engine{a})
	standsX(t, back, a.id, false)
	publishAll(t, []*Engine{a}) // reads that row, as the other node never does
	unreadRow(t, back, "node-x", false)
	b, _ := bootPresent(t, &other, n.cfg)
	quietRetention(t, b)
	waitUntil(t, 20*time.Second, "the other node to admit seats", hydrated(t, b))

	evict := GateRequest{Node: "node-x", OpID: statelog.NewOpID(time.Now(), "evict-x"), By: gateOperator}
	for _, asked := range []struct {
		of    *Engine
		knows bool
	}{{a, true}, {b, false}, {a, true}} {
		res, err := asked.of.NodeGate().Evict(t.Context(), evict)
		if err != nil || !res.Complete() || res.ReadKnown == nil || !res.ReadKnown.Unread || res.ReadKnown.Report.IsZero() == asked.knows {
			t.Fatalf("%s answers %+v (%v), want every log to hold it, by the row's last word: %v", asked.of.id, res, err, asked.knows)
		}
	}
	domain := worklet.Domain{}
	if at, err := b.core.Load().log.lastStandsOn(domain)(t.Context(), "node-x"); !errors.Is(err, coord.ErrPositionsUnreadable) ||
		at != (statelog.PeerStands{}) {
		t.Errorf("the node that never read that row has node-x at %+v (%v), want no place", at, err)
	}
}

// A READMISSION IS JUDGED BY ITS OWN NODE'S ROW: another's that can't be read stops none, and its own does, saying what writes that
// row again.
//
// Mutations: refuse every readmission beside such a row; judge the node by no row at all.
func TestAReadmissionWaitsForItsOwnNodesRowAlone(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	s.publishPositions(t.Context())
	row, _, err := n.back.Fleet.PositionsOf(t.Context(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	row.NodeID = "node-y"
	if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, n.back, "node-x", false)
	back := func(node string) (GateResult, error) {
		if _, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "evict-"+node),
			By: gateOperator}); err != nil {
			t.Fatal(err)
		}
		return e.NodeGate().Readmit(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "readmit-"+node), By: gateOperator})
	}
	if res, err := back("node-y"); err != nil || !res.Complete() {
		t.Errorf("node-y's readmission beside node-x's row = %+v (%v), want every log to hold it", res, err)
	}
	_, err = back("node-x")
	var unjudged *ReadmissionUnjudged
	if !errors.As(err, &unjudged) || !unjudged.RowUnread || !strings.Contains(unjudged.Tell(), "node-x's row in the positions register can't be read") ||
		!strings.Contains(unjudged.Remedy().Detail, "Start node-x") {
		t.Errorf("node-x's own readmission = %v, want it refused over that row, with what writes it again", err)
	}
}

// A LOG THAT DOESN'T ANSWER KEEPS NO OTHER WAITING where this node asks who was readmitted: every other is judged in the same beat, it
// ends in time for the row that the beat writes, and of the silent one the row's own word stays. A row that is read anew meanwhile
// is news to this node all the same.
//
// Mutations: ask log after log; give each the broker's own time; judge none where one is silent; write over the newer row.
func TestASilentLogHoldsUpNoOthersReadmission(t *testing.T) {
	t.Parallel()
	domains := registeredDomains()
	for silent, anew := range map[int]bool{0: false, len(domains) - 1: true} {
		synctest.Test(t, func(t *testing.T) {
			was, now, start := coord.DomainPosition{Seq: 9}, coord.DomainPosition{Seq: 3}, time.Now()
			row, logs := coord.NodePositions{NodeID: "node-x", At: start, Domains: map[string]coord.DomainPosition{}}, map[string]*jetstream.DomainLog{}
			for _, d := range domains {
				row.Domains[d.Name()], logs[d.Name()] = was, nil
			}
			s := &stateLog{nodeID: "node-0", lastRows: map[string]coord.NodePositions{"node-x": row}}
			newer := coord.NodePositions{NodeID: "node-x", At: start.Add(time.Second)}
			got := s.goByReadmissions(t.Context(), logs, registerRows{unread: []string{"node-x"}, last: []coord.NodePositions{row}},
				func(ctx context.Context, d statelog.Domain, _ *jetstream.DomainLog, _ string, at coord.DomainPosition) (coord.DomainPosition,
					*statelog.Readmission, error) {
					if d.Name() == domains[silent].Name() {
						if anew {
							s.rowsRead.Lock()
							s.lastRows["node-x"] = newer
							s.rowsRead.Unlock()
						}
						<-ctx.Done()
					}
					if ctx.Err() != nil {
						return at, nil, ctx.Err()
					}
					return now, &statelog.Readmission{When: start}, nil
				})
			if took := time.Since(start); took >= statelog.PositionHeartbeat {
				t.Errorf("with %s silent the beat waits %v, longer than until the next one", domains[silent].Name(), took)
			}
			for i, d := range domains {
				want := now
				if i == silent {
					want = was
				}
				at, known := got.last[0].Domains[d.Name()], s.lastRows["node-x"].Domains[d.Name()]
				if at != want || !anew && known != want {
					t.Errorf("with %s silent %s has node-x at %+v, and from then on at %+v, want %+v", domains[silent].Name(), d.Name(), at, known, want)
				}
			}
			if known := s.lastRows["node-x"]; anew && !known.At.Equal(newer.At) {
				t.Errorf("node-x's row was read anew while the logs were asked, and this node goes by the one of %v from then on, want of %v",
					known.At, newer.At)
			}
		})
	}
}

// WHAT A READMISSION SAYS OF A ROW AT ITS OWN PLACE IS TAKEN ONCE, and the word that comes of both outdated by nothing after that: a
// beat that found it so again would say it every ten seconds for as long as the row can't be read.
//
// Mutations: call the row outdated wherever both name one place; go on by the row's own word there.
func TestAReadmissionAtTheRowsOwnPlaceIsSaidOnce(t *testing.T) {
	logs, name := captureLogs(t), worklet.Domain{}.Name()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := coord.DomainPosition{Seq: 3, StreamCreatedAt: created, CheckpointStoredAt: created.Add(time.Hour)}
	diverged := at
	diverged.LogDiverged = true
	back := statelog.Readmission{Seq: 6, When: created.Add(2 * time.Hour), At: &diverged, Whole: true}
	s := &stateLog{nodeID: "node-0", lastRows: map[string]coord.NodePositions{
		"node-x": {NodeID: "node-x", At: created, Domains: map[string]coord.DomainPosition{name: at}}}}
	for beat := range 3 {
		s.goByReadmissions(t.Context(), map[string]*jetstream.DomainLog{name: nil},
			registerRows{unread: []string{"node-x"}, last: []coord.NodePositions{s.lastRows["node-x"]}},
			func(_ context.Context, _ statelog.Domain, _ *jetstream.DomainLog, _ string, at coord.DomainPosition) (coord.DomainPosition,
				*statelog.Readmission, error) {
				now, outdated := back.Outdates(at)
				if !outdated {
					return at, nil, nil
				}
				return now, &back, nil
			})
		if known := s.lastRows["node-x"].Domains[name]; known != diverged {
			t.Errorf("after beat %d the node goes by %+v, want %+v", beat, known, diverged)
		}
	}
	said := 0
	for _, record := range logs.records(t) {
		if record["msg"] == "statelog_peer_row_outdated" {
			said++
		}
	}
	if said != 1 {
		t.Errorf("three beats said %d times that the row is outdated, want once", said)
	}
}

// A SILENT LOG IS SAID AS IT FALLS SILENT, not with every beat for as long as it is, and once more as all answer again. An asking
// that was cut off says nothing of any, nor does a beat that asks about nobody.
//
// Mutations: say it with every beat; only the first time ever; not which logs or whose rows it is about; take an asking that was cut
// off for silence; count this node's own row as one that is asked about.
func TestALogThatSaysNoReadmissionIsSaidOnceUntilThatChanges(t *testing.T) {
	logs := captureLogs(t)
	s, all, at := &stateLog{nodeID: "node-0"}, map[string]*jetstream.DomainLog{}, coord.DomainPosition{Seq: 3}
	for _, d := range registeredDomains() {
		all[d.Name()] = nil
	}
	tracker, pages := worklet.Domain{}.Name(), doclet.Domain{}.Name()
	both := []string{tracker, pages}
	slices.Sort(both)
	cut, cancel := context.WithCancel(t.Context())
	cancel()
	const unread, reads = "statelog_readmission_unread", "statelog_readmission_readable"
	x, xy := []string{"node-x"}, []string{"node-x", "node-y"}
	for i, step := range []struct {
		ctx          context.Context
		rows, silent []string
		beats        int
		says         string
	}{
		{t.Context(), x, []string{tracker}, 3, fmt.Sprint(unread, []string{tracker}, x)},
		{t.Context(), xy, []string{tracker}, 2, fmt.Sprint(unread, []string{tracker}, xy)},
		{t.Context(), xy, both, 2, fmt.Sprint(unread, both, xy)},
		{cut, xy, []string{tracker}, 1, ""},
		{t.Context(), xy, both, 1, ""},
		{t.Context(), xy, nil, 2, fmt.Sprint(reads, both, nil)},
		{t.Context(), x, []string{tracker}, 2, fmt.Sprint(unread, []string{tracker}, x)},
		{t.Context(), []string{s.nodeID}, []string{tracker}, 2, ""},
		{t.Context(), x, []string{tracker}, 2, fmt.Sprint(unread, []string{tracker}, x)},
	} {
		before := len(logs.records(t))
		for range step.beats {
			s.goByReadmissions(step.ctx, all, registerRows{unread: step.rows}, func(_ context.Context, d statelog.Domain, _ *jetstream.DomainLog,
				_ string, _ coord.DomainPosition) (coord.DomainPosition, *statelog.Readmission, error) {
				if slices.Contains(step.silent, d.Name()) {
					return at, nil, errors.New("no answer")
				}
				return at, nil, nil
			})
		}
		var said []string
		for _, record := range logs.records(t)[before:] {
			if msg, _ := record["msg"].(string); msg == unread || msg == reads {
				said = append(said, fmt.Sprint(msg, record["domains"], record["peers"]))
			}
		}
		if got := strings.Join(said, ", "); got != step.says {
			t.Errorf("step %d, %d beats beside the rows of %v with %v silent, says %q, want %q", i, step.beats, step.rows, step.silent, got, step.says)
		}
	}
}

// A BEAT THAT CAN'T READ THE REGISTER FORGETS NO SILENT LOG: a broker in trouble brings both, and the warning would come again after
// each such beat.
//
// Mutation: ask the logs whatever became of the register.
func TestABeatWithoutTheRegisterForgetsNoSilentLog(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[0])
	unreadRow(t, p.back, "node-x", false)
	s := p.e.core.Load().log
	silent := func() int {
		s.rowsRead.Lock()
		defer s.rowsRead.Unlock()
		return len(s.silentOn)
	}
	s.publishing.Lock() // no beat of the node's own is under way, which had read the register before
	p.register.unlisted.Store(true)
	s.rowsRead.Lock()
	s.silentOn = map[string][]string{worklet.Domain{}.Name(): {"node-x"}}
	s.rowsRead.Unlock()
	s.publishing.Unlock()
	p.beats()
	if silent() != 1 {
		t.Error("a beat that couldn't read the register forgot that a log was silent")
	}
	p.register.unlisted.Store(false)
	p.beats()
	if silent() != 0 {
		t.Error("every log answers, and the node still takes one for silent")
	}
}

// countedRegister counts how often the register is listed and how often one row of it is read, for a caller whose context says so
// alone: the engine around a case reads it too.
type countedRegister struct {
	sharedFleet
	lists, rows atomic.Int64
}

type countedCall struct{}

func (c *countedRegister) count(ctx context.Context, of *atomic.Int64) {
	if ctx.Value(countedCall{}) != nil {
		of.Add(1)
	}
}

func (c *countedRegister) ReadablePositions(ctx context.Context) ([]coord.NodePositions, []string, error) {
	c.count(ctx, &c.lists)
	return c.sharedFleet.ReadablePositions(ctx)
}

func (c *countedRegister) PositionsOf(ctx context.Context, node string) (coord.NodePositions, bool, error) {
	c.count(ctx, &c.rows)
	return c.sharedFleet.PositionsOf(ctx, node)
}

// watchesOpeners answers which logs were asked who opened their generations since it was asked last, by their stream, with each of
// those requests: as the broker behind back got them, from whomever.
func watchesOpeners(t *testing.T, back *Backends) func() map[string][]string {
	t.Helper()
	const get = "$JS.API.STREAM.MSG.GET."
	conn := back.Queue.(interface{ Conn() *nats.Conn }).Conn()
	sub, err := conn.SubscribeSync(get + "*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	openers := map[string]string{}
	for _, domain := range identityDomains() {
		enc, err := generationEncoder(domain)
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := enc.GenerationSubject(1)
		openers[domain.Stream().Name] = domain.Stream().SubjectPrefix + "." + subject.Kind + ".>"
	}
	return func() map[string][]string {
		t.Helper()
		if err := conn.Flush(); err != nil { // what was sent before it has come back by its answer
			t.Fatal(err)
		}
		waiting, _, err := sub.Pending()
		if err != nil {
			t.Fatal(err)
		}
		asked := map[string][]string{}
		for range waiting {
			msg, err := sub.NextMsg(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			var next struct {
				On string `json:"next_by_subj"`
			}
			if err := json.Unmarshal(msg.Data, &next); err != nil {
				t.Fatalf("%s is asked %q: %v", msg.Subject, msg.Data, err)
			}
			if stream := strings.TrimPrefix(msg.Subject, get); next.On != "" && next.On == openers[stream] {
				asked[stream] = append(asked[stream], msg.Subject+" "+string(msg.Data))
			}
		}
		return asked
	}
}

// identityDomains is each domain whose log keeps evictions and generations.
func identityDomains() []statelog.Domain {
	return slices.DeleteFunc(registeredDomains(), func(d statelog.Domain) bool { return !d.ClaimsIdentity() })
}

// A START WHOSE REGISTER READS PAYS NOTHING FOR ROWS THAT MIGHT NOT: the register is listed once, no row is read by itself, and no
// log is asked who opened its generations.
//
// Mutations: ask each log who opened its generations though every row reads; list the register again.
func TestAStartWhoseRegisterReadsAsksNothingMore(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	register := &countedRegister{sharedFleet: n.back.Fleet}
	n.back.Fleet = register
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	s.publishPositions(t.Context())
	row, _, err := n.back.Fleet.PositionsOf(t.Context(), e.id)
	if err != nil {
		t.Fatal(err)
	}
	row.NodeID = "node-x"
	if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	asked := watchesOpeners(t, n.back)
	starts := func() (lists, rows int64) {
		t.Helper()
		register.lists.Store(0)
		register.rows.Store(0)
		s.rowsRead.Lock()
		s.openers = nil // a node that starts remembers none
		s.rowsRead.Unlock()
		if _, err := s.replayable(context.WithValue(t.Context(), countedCall{}, true), s.openLogs()); err != nil {
			t.Fatal(err)
		}
		return register.lists.Load(), register.rows.Load()
	}
	if lists, rows := starts(); lists != 1 || rows != 0 {
		t.Errorf("a start lists the register %d times and reads %d rows of it, want once and none", lists, rows)
	}
	if opened := asked(); len(opened) != 0 {
		t.Errorf("with every row read a start asks who opened the generations of %d logs, want of none: %v", len(opened), opened)
	}
	unreadRow(t, n.back, "node-x", false)
	lists, _ := starts()
	if opened := asked(); lists != 1 || len(opened) != len(identityDomains()) {
		t.Errorf("the premise: beside a row that can't be read a start lists the register %d times and asks who opened the generations of %d logs, "+
			"want once and of each: %v", lists, len(opened), opened)
	}
}

// openersAsked counts how often a log is asked for its next record of a kind, which is how its openers are read.
type openersAsked struct {
	statelog.StandingLog
	asked int
}

func (o *openersAsked) Next(ctx context.Context, filter string, from uint64) (uint64, bool, error) {
	o.asked++
	return o.StandingLog.Next(ctx, filter, from)
}

// WHO OPENED A LOG'S GENERATIONS IS READ AGAIN WHEN THE LOG CHANGED, AND ONLY THEN: a row can stay unreadable for good, and every
// heartbeat goes by it. The second beat beside such a row reads none again on a log that ends where it did, and what a peer opens
// between two beats counts at the second.
//
// Mutations: read it on every beat; never again; go by the log's end alone.
func TestAHeartbeatBesideAnUnreadRowReadsALogsOpenersOnceUntilItChanges(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	readsOne(t, running)
	asked := watchesOpeners(t, n.back)
	stand := func() map[string]logStood {
		t.Helper()
		all := map[string]logStood{}
		for _, domain := range identityDomains() {
			stats, err := s.Domain(domain.Name()).log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			all[domain.Stream().Name] = stoodAs(stats)
		}
		return all
	}
	unreadRow(t, n.back, "node-x", false)
	was := stand()
	s.publishPositions(t.Context())
	if first := asked(); len(first) != len(was) {
		t.Fatalf("the premise: the first heartbeat beside a row that can't be read asks who opened the generations of %d logs, want of all %d: %v",
			len(first), len(was), first)
	}
	s.publishPositions(t.Context())
	again, is := asked(), stand()
	maps.DeleteFunc(is, func(stream string, stood logStood) bool { return stood != was[stream] }) // the engine around it writes too
	if len(is) == 0 {
		t.Fatal("the premise: every log changed between two heartbeats")
	}
	for stream := range is {
		if len(again[stream]) > 0 {
			t.Errorf("%s stands where it stood, and the second heartbeat asks again who opened its generations: %v", stream, again[stream])
		}
	}

	log := &openersAsked{StandingLog: running.standing()}
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	asks := func(what string, want bool) {
		t.Helper()
		before := log.asked
		if _, err := s.openedBy(t.Context(), running.domain, log, stats, 0, []string{"node-x"}, false); err != nil {
			t.Fatal(err)
		}
		if again := log.asked > before; again != want {
			t.Errorf("%s the log's openers are read again: %v", what, again)
		}
	}
	asks("with the log as it was", false)
	for what, change := range map[string]func(){
		"once it is another stream,":               func() { stats.CreatedAt = stats.CreatedAt.Add(time.Second) },
		"once its first record is another,":        func() { stats.FirstSeq++ },
		"once it ends elsewhere,":                  func() { stats.LastSeq++ },
		"once it holds another number of records,": func() { stats.Messages++ },
		"once it holds other bytes,":               func() { stats.Bytes++ },
		"once its last record is another,":         func() { stats.LastStoredAt = stats.LastStoredAt.Add(time.Second) },
	} {
		change()
		asks(what, true)
	}

	s.publishPositions(t.Context())
	if err := running.runner.StreamIdentity(); err != nil {
		t.Fatalf("the premise: before node-x opened anything the log is refused: %v", err)
	}
	opensNext(t, running)
	s.publishPositions(t.Context())
	if err := running.runner.StreamIdentity(); !errors.Is(err, statelog.ErrGenerationPassed) {
		t.Errorf("node-x opened a generation between two heartbeats, and the log's refusal is %v, want one", err)
	}
}

// A NODE WHOSE ROW CAN'T BE READ COUNTS AS ONE A SNAPSHOT MAY BE FOR, on every log that hasn't evicted it past its window: the
// snapshot loop goes on beside it.
//
// Mutations: fail the count over that row; leave the node out; count it though every log let go of it.
func TestTheSnapshotLoopCountsANodeWhoseRowCantBeRead(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s, now := e.core.Load().log, time.Now()
	counts := func(at time.Time) []string {
		t.Helper()
		all, err := e.counted(t.Context(), s, func(context.Context, string) coord.LogReading { return coord.LogAt(at) })
		if err != nil {
			t.Fatalf("the count beside a row that can't be read: %v", err)
		}
		return slices.DeleteFunc(all, func(id string) bool { return id == e.id })
	}
	unreadRow(t, n.back, "node-x", false)
	if got := counts(now); !slices.Equal(got, []string{"node-x"}) {
		t.Errorf("beside this node the fleet counts %v, want node-x, whose row can't be read", got)
	}
	evictsX(t, e)
	waitUntil(t, 20*time.Second, "every log to have let go of node-x", func() bool {
		return len(counts(now.Add(statelog.EvictionFenceWindow+time.Minute))) == 0
	})
	if got := counts(now); !slices.Equal(got, []string{"node-x"}) {
		t.Errorf("inside the window of its eviction the fleet counts %v beside this node, want node-x still", got)
	}
}

// linksTo has the link at path lead to target, IN ONE STEP: a node that runs makes its snapshot directory at its next try, so with
// nothing at path for a moment it would put one there.
func linksTo(t *testing.T, path, target string) {
	t.Helper()
	next := path + ".next"
	if err := errors.Join(os.Symlink(target, next), os.Rename(next, path)); err != nil {
		t.Fatal(err)
	}
}

// A NODE THAT A PEER RE-ANCHORED PAST GOES ON BESIDE A ROW THAT CAN'T BE READ, by the snapshot the peer takes then: the one it
// had is from before the reanchor, and no other node is there to offer one. With every row readable it goes the same way, and either
// way the peer keeps as many snapshots as before and takes no further one.
//
// Mutation: fail the snapshot loop's count over that row, and the node waits for good.
func TestANodeAPeerReanchoredPastGetsANewSnapshotBesideAnUnreadRow(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]bool{"every row reads": false, "a third node's row can't be read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracker := worklet.Domain{}.Name()
			n := beforeACopy(t)
			late := *n
			late.node.Node.ID, late.node.Store.Path = "node-late", filepath.Join(t.TempDir(), "late", "crewlet.db")
			if err := os.CopyFS(filepath.Dir(late.node.Store.Path), os.DirFS(filepath.Dir(n.node.Store.Path))); err != nil {
				t.Fatal(err)
			}

			// THE PEER'S SNAPSHOTS ARE BEHIND A LINK, which a plain file can take the place of while it runs ([linksTo]).
			snapshots, file := n.aged.Store.SnapshotDirFor(), filepath.Join(t.TempDir(), "file")
			if err := errors.Join(os.MkdirAll(snapshots, 0o700), os.WriteFile(file, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
			n.aged.Store.SnapshotDir = filepath.Join(t.TempDir(), "snapshots")
			linksTo(t, n.aged.Store.SnapshotDir, snapshots)

			// THE PEER reads past the copy and takes a snapshot of that, before the broker is put back.
			a, back := bootNode(t, &n.aged, n.cfg)
			waitUntil(t, 20*time.Second, "the peer to admit seats", hydrated(t, a))
			retitle(t, a, "op-past", "t-1", "only the peer read this")
			offersItsRows(t, a)
			stopNode(a, back)
			n.brokerBack(t)
			n.together(t)
			late.node.Stream, late.node.Coordination = n.node.Stream, n.node.Coordination

			a, back = bootPresent(t, &n.aged, n.cfg)
			quietRetention(t, a)
			s := a.core.Load().log
			waitUntil(t, 20*time.Second, "the peer to find its tracker past the log", func() bool {
				s.publishPositions(t.Context())
				return s.Domain(tracker).runner.StreamIdentity() != nil
			})

			// ITS DIRECTORY CAN'T BE WRITTEN AS IT RE-ANCHORS, so the snapshot it takes right after is still to come.
			linksTo(t, s.snapshotDir, file)
			reanchorWhatItIsAheadOn(t, a)
			if unread {
				unreadRow(t, back, "node-a", false)
			}
			// THE SECOND FAILURE FROM HERE is of a try that began after that row went bad: each reanchor woke the loop, and one
			// under way has counted the fleet already.
			for range 2 {
				s.snapshot.Store(&snapshotHeld{})
				s.nudgeSnapshot()
				waitUntil(t, 60*time.Second, "the peer to fail to take one", func() bool {
					return s.snapshot.Load().Skip == statelog.SkipFailed
				})
			}
			if m, found := newestSnapshot(snapshots); !found || m.Domains[tracker].Generation != 0 {
				t.Fatalf("the premise: the peer holds a snapshot from before its reanchor alone: %v at generation %d",
					found, m.Domains[tracker].Generation)
			}
			linksTo(t, s.snapshotDir, snapshots)

			b, _ := bootPresent(t, &late.node, n.cfg)
			quietRetention(t, b)
			s.nudgeSnapshot() // as its reanchor did, rather than half a minute after it failed
			takesTheRowsOf(t, b, a)
			servesEveryLog(t, "the node the peer re-anchored past", b)

			again, err := a.snapshotterOf(s, s.snapshotDir, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			_, err = again.Take(t.Context())
			if reason, skipped := statelog.Skipped(err); !skipped || reason != statelog.SkipRecent {
				t.Errorf("asked again the peer takes a snapshot or fails to (%v), want %s", err, statelog.SkipRecent)
			}
			kept, err := filepath.Glob(filepath.Join(s.snapshotDir, "*.json"))
			if err != nil || len(kept) != statelog.SnapshotsKept {
				t.Errorf("the peer keeps %d snapshots (%v), want %d", len(kept), err, statelog.SnapshotsKept)
			}
		})
	}
}

// A ROW OF THIS NODE'S OWN THAT CAN'T BE READ ASKS NOTHING WHERE A DATABASE OF ITS REMEMBERS, not of a log either that it never read
// and that got its first records while it was down.
//
// Mutation: let that row ask whatever the databases say.
func TestANodesOwnUnreadRowAsksNothingBesideADatabaseThatRemembers(t *testing.T) {
	t.Parallel()
	p := startsOnARecord(t)
	never := p.e.core.Load().log.Domain(doclet.Domain{}.Name())
	if at := never.runner.Committed(); at.Seq != 0 {
		t.Fatalf("the premise: the node never read the pages' log: %+v", at)
	}
	p.e.Stop(context.Background())
	body, err := doclet.EncodeBarrier(statelog.Envelope{Kind: statelog.BarrierKind,
		Subject: statelog.Subject{Kind: statelog.BarrierKind}, Scope: statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := never.log.Append(t.Context(), never.spec.SubjectPrefix+"."+statelog.BarrierKind, "", nil, never.signer.Seal(body)); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, p.back, p.e.id, false)
	p.starts()
	asksNothing(t, p.e)
	waitApplied(t, p.e.core.Load().log.Domain(doclet.Domain{}.Name()))
	servesEveryLog(t, "the node", p.e)
}

// A REFUSAL GOES BY WHAT AN UNREADABLE ROW LAST SAID ONLY WHERE NOTHING THAT READS SAYS THE SAME, no other row and no record of who
// opened that generation.
//
// Mutation: go by the row that can't be read whatever else shows that generation.
func TestARefusalGoesByAnUnreadRowOnlyWhereNothingElseSaysSo(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[1])
	for _, node := range []string{"node-c", "node-x"} {
		p.says(node, true)
	}
	p.beats()
	unreadRow(t, p.back, "node-x", false)
	p.beats()
	if words := p.refuses("beside node-c's row that reads", true); strings.Contains(words, "can't be read now") {
		t.Errorf("beside node-c's row, which reads and says the same, the refusal says %q", words)
	}
	p.says("node-c", false)
	p.beats()
	if words := p.refuses("by node-x's row alone", true); !strings.Contains(words, "node-x's row in the positions register said at") {
		t.Errorf("by node-x's row alone the refusal says %q, want what it goes by", words)
	}
	opensNext(t, p.e.core.Load().log.Domain(worklet.Domain{}.Name()))
	p.beats()
	if words := p.refuses("once the log shows who opened it", true); strings.Contains(words, "can't be read now") {
		t.Errorf("beside the record that opened that generation the refusal says %q", words)
	}
}

// A CLOCK IS READ OFF ROWS THAT READ: an unreadable one's last word was written a while ago, and says nothing of its node's clock now.
//
// Mutation: measure by the last word of such a row too.
func TestTheFleetsClockLeavesOutARowThatCantBeRead(t *testing.T) {
	t.Parallel()
	p := startsBesideAPeer(t, rowRefusals[1])
	clock := p.e.core.Load().log.clock
	row := coord.NodePositions{NodeID: "node-x", At: time.Now().UTC().Add(3 * time.Hour), AckWithin: time.Millisecond,
		Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): p.level}}
	if err := p.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	p.beats()
	if off, _, ok := clock.Offset(); !ok || off.Abs() < time.Hour {
		t.Fatalf("the premise: beside a clock three hours ahead this node measures %v (%v)", off, ok)
	}
	unreadRow(t, p.back, "node-x", false)
	p.beats()
	if off, _, ok := clock.Offset(); ok && off.Abs() > time.Minute {
		t.Errorf("once that row can't be read this node still measures %v by it", off)
	}
}

// A ROW THAT CAN'T BE READ IS SAID ONCE, and once more when it reads again: every beat meets it, six times a minute, for as long as its
// node is away.
//
// Mutation: say it on every beat.
func TestARowThatCantBeReadIsSaidOnceUntilItReads(t *testing.T) {
	logs := captureLogs(t)
	p := startsBesideAPeer(t, rowRefusals[1])
	said := func(when string, unread, reads int) {
		t.Helper()
		got := map[any]int{}
		for _, record := range logs.records(t) {
			if record["peer"] == "node-x" {
				got[record["msg"]]++
				if detail, _ := record["detail"].(string); record["msg"] == "statelog_peer_row_unreadable" &&
					strings.Contains(detail, "it never read that row") != (got[record["msg"]] == 1) {
					t.Errorf("the node had read the row before every time but the first, and says the %d. time: %s", got[record["msg"]], detail)
				}
			}
		}
		if got["statelog_peer_row_unreadable"] != unread || got["statelog_peer_row_readable"] != reads {
			t.Errorf("%s the log holds %v of node-x, want it unreadable %d times and readable %d times", when, got, unread, reads)
		}
	}
	for round := 1; round <= 2; round++ {
		unreadRow(t, p.back, "node-x", false)
		for range 3 {
			p.beats()
		}
		said("three beats beside the row", round, round-1)
		p.says("node-x", false)
		for range 2 {
			p.beats()
		}
		said("once it reads", round, round)
	}
}

// EMAIL GOES ON BESIDE A ROW THAT CAN'T BE READ, and that row's last word still counts: a record that it alone named, and
// that the log lost, stops email as if the row read.
//
// Mutations: hand the look the row as an error; go by the rows that read alone.
func TestEmailGoesOnBesideARowThatCantBeRead(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)
	unreadRow(t, e.backends, "node-c", true)
	b.beat(false)
	if !b.takes(2) {
		t.Fatalf("beside a row that can't be read, no email is written: %v", b.refused)
	}
	b.leftAlone("beside a row that can't be read")

	// READ WITHOUT A LOOK, since a look that finds the loss remembers it whatever the row says later.
	b.loses()
	if _, err := b.s.readRegister(t.Context()); err != nil {
		t.Fatal(err)
	}
	unreadRow(t, e.backends, "node-b", true)
	b.beat(false)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("a record that the log lost, by the last word of a row that can't be read now, stops nothing: %+v", stop)
	}
	b.replaced() // or the log itself goes on refusing writes over that record
	b.goesOn(3)
}

// A START BESIDE SUCH A ROW KNOWS WHAT IT HAD SAID OF THE EMAIL LOG, though nothing was lost when it went bad: a node that was
// started again stops email for a loss that this row alone names. Also where that peer was readmitted since.
//
// Mutations: keep only what a refusal rests on; leave out the furthest that the peer ever read.
func TestAStartBesideARowThatCantBeReadStillStopsEmailForWhatItNamed(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"the peer as it was": false, "readmitted since": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stopsEmailStartedAgain(t, back)
		})
	}
}

func stopsEmailStartedAgain(t *testing.T, readmitted bool) {
	t.Helper()
	base, cfg := brokertest.TempDir(t), parseCompany(t, emailSettingsDoc(50))
	node := testBootstrap(t)
	node.Node.ID = "node-a"
	node.Store.Path = filepath.Join(base, "a", "crewlet.db")
	brokertest.StoreIn(&node.Stream, filepath.Join(base, "stream"))
	brokertest.GitletCacheIn(&node.Gitlet)
	SeedStore(t, &node)
	e, back := bootNode(t, &node, cfg)
	a := benchOf(t, e)
	a.goesOn(1)

	// A LOG THAT ENDS TOO EARLY is looked at twice, so the first look, which this process ends on, stops nothing.
	had := a.here()
	had.Stood = coord.StoodIn{StreamCreatedAt: had.StreamCreatedAt, Generation: had.Generation, Seq: had.Seq + 1000,
		StoredAt: time.Now().UTC().Add(-time.Hour)}
	a.reads("node-x", had)
	a.beat(false)
	if readmitted {
		evictsX(t, e)
		readmitsX(t, e)
	}
	unreadRow(t, back, "node-x", true)
	a.beat(false)
	if stop := a.stop(); stop.By != "" {
		t.Fatalf("the premise: email is stopped before the node starts again: %+v", stop)
	}
	a.s.lostEmail.looking.Lock()
	a.s.lostEmail.found = nil // so that no beat of the node's own, as it stops, is the second
	a.s.lostEmail.looking.Unlock()
	a.letGo()
	stopNode(e, back)

	e, _ = bootNode(t, &node, cfg)
	a = benchOf(t, e)
	a.beat(false)
	a.beat(true)
	if stop := a.stop(); stop.By != engineActor {
		t.Fatalf("started again beside a row that can't be read, the node stops nothing for a record that it had named: %+v", stop)
	}
}

// NOR DOES A NODE THAT NEVER READ SUCH A ROW MISS WHAT IT NAMED, once that peer was readmitted: the readmission says how far the peer had
// ever read, so email stops for a loss that this row alone named.
//
// Mutation: leave that out of the readmission's record.
func TestEmailStopsForALossThatAReadmissionNames(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)
	had := b.here()
	had.Stood = coord.StoodIn{StreamCreatedAt: had.StreamCreatedAt, Generation: had.Generation, Seq: had.Seq + 1000,
		StoredAt: time.Now().UTC().Add(-time.Hour)}
	b.reads("node-x", had) // and no beat reads it
	evictsX(t, e)
	readmitsX(t, e)
	unreadRow(t, e.backends, "node-x", true)
	if last := b.s.lastSaid([]string{"node-x"}); len(last) > 0 {
		t.Fatalf("the premise: this node knows what the row said: %+v", last)
	}
	b.beat(true)
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("two beats beside a row that it never read email is stopped by %+v, want the engine to stop it over what the readmission names", stop)
	}
}

// WHAT A NODE READ AFTER ITS ROW WENT BAD NOBODY ELSE KNOWS, so a loss of that alone stops no email until its row reads again, and
// then within two beats. Decided so: held until then, the whole company's email would wait on that one row, for good where its
// node is gone. A row that reads leaves the same open for a heartbeat.
//
// Mutation: hand the look the row as an error, which holds every email.
func TestEmailGoesOnOverALossThatNoRowNamesUntilOneDoes(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNodeOf(t, emailSettingsDoc(50))
	b := benchOf(t, e)
	b.goesOn(1)
	b.reads("node-b", b.here())
	b.beat(true)
	b.loses()
	unreadRow(t, e.backends, "node-b", true)
	for n := 2; n <= 4; n++ {
		b.beat(true)
		if !b.takes(n) || b.stop().By != "" {
			t.Fatalf("over a loss that no row names, email %d is refused over %v, stopped by %+v", n, b.refused, b.stop())
		}
	}
	b.reads("node-b", coord.DomainPosition{Seq: b.lost.Seq, Generation: b.lost.Generation, StreamCreatedAt: b.lost.StreamCreatedAt,
		CheckpointStoredAt: b.lost.StoredAt})
	b.beat(true)
	b.beat(true)
	if stop := b.stop(); stop.By != engineActor {
		t.Fatalf("two beats after the row that names the loss reads again email is stopped by %+v", stop)
	}
}

// A NODE THAT IS GONE FOR GOOD CAN BE REMOVED THOUGH ITS ROW CAN'T BE READ, by the request that every sentence about that row names, and with
// that all of it is over: the logs let go of the node, and no other keeps what its row last said, or goes by it, though the row stays.
// Had back, it is one whose row can't be read again.
//
// Mutations: judge no removal beside such a row; take its node for one that no log counts, or for one that surely has all of the data; say
// nothing of what it last said; keep that once the removal is over, for the node or for its reanchor.
func TestANodeWhoseRowCantBeReadIsRemoved(t *testing.T) {
	t.Parallel()
	for name, newer := range map[string]bool{"a damaged row": false, "a newer build's": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			readsOne(t, s.Domain(worklet.Domain{}.Name()))
			s.publishPositions(t.Context())
			standsX(t, n.back, e.id, false)
			// WHAT IT HAD READ IS ON THE LOG, up to the record that this node read last: nothing is lost with it.
			row, _, err := n.back.Fleet.PositionsOf(t.Context(), "node-x")
			if err != nil {
				t.Fatal(err)
			}
			at := row.Domains[worklet.Domain{}.Name()]
			at.Stood = coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}
			row.Domains[worklet.Domain{}.Name()] = at
			if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			s.publishPositions(t.Context())
			unreadRow(t, n.back, "node-x", newer)
			knows := func(when string, want bool) {
				t.Helper()
				s.publishPositions(t.Context())
				kept, err := statelog.PeersShown(t.Context(), s.db)
				if err != nil {
					t.Fatal(err)
				}
				s.rowsRead.Lock()
				unread, last := slices.Contains(s.unreadRows, "node-x"), len(s.lastRows["node-x"].Domains)
				s.rowsRead.Unlock()
				if unread != want || last > 0 != want || len(kept) > 0 != want {
					t.Errorf("%s the node goes by node-x's row: %v, knows %d places it said and keeps %d, want any of that: %v", when, unread, last,
						len(kept), want)
				}
			}
			knows("beside the row", true)

			fleet, err := e.fleetSight(t.Context())
			if err == nil {
				err = e.copiesOn(t.Context(), fleet, "node-x")
			}
			if err != nil || len(fleet.data) == 0 {
				t.Fatalf("beside the row the fleet can't be seen: %+v (%v)", fleet, err)
			}
			for _, on := range fleet.data {
				if on.unread != nil || !on.nodes[e.id] || on.nodes["node-x"] {
					t.Errorf("of the %s log %v are said to have all (%v), want %s alone", on.log, on.nodes, on.unread, e.id)
				}
			}

			said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-x", By: ada})
			if err != nil {
				t.Fatalf("the removal beside the row is refused: %v", err)
			}
			if !slices.ContainsFunc(said.Warnings, func(w string) bool {
				return strings.HasPrefix(w, "What it had read of the logs is known by its report of ")
			}) {
				t.Errorf("the answer says %q, want by which report what it had read is known", said.Warnings)
			}
			var is coord.NodeRemoval
			waitUntil(t, time.Minute, "the removal to be over", func() bool {
				var err error
				if is, _, err = n.back.Fleet.NodeRemoval(t.Context(), "node-x"); err != nil {
					t.Fatal(err)
				}
				return is.Step == coord.RemovalOut
			})
			if missing := unevictedOn(t, e, "node-x"); len(missing) > 0 {
				t.Errorf("the removal is over, and the logs of %v haven't let go of node-x", missing)
			}
			knows("once it is over", false)
			if in, _, err := e.reanchorInputsWithin(t.Context(), s.Domain(worklet.Domain{}.Name()), 0); err != nil || !in.RegisterReadable || len(in.UnreadRows) > 0 {
				t.Errorf("the removal is over, and a reanchor still asks about the rows of %v (%v)", in.UnreadRows, err)
			}

			if _, err := e.NodeRemovals().Readmit(t.Context(), "node-x", ada); err != nil {
				t.Fatal(err)
			}
			s.publishPositions(t.Context())
			s.rowsRead.Lock()
			defer s.rowsRead.Unlock()
			if !slices.Contains(s.unreadRows, "node-x") {
				t.Error("had back, node-x isn't one whose row can't be read")
			}
		})
	}
}

// unreadRecords is a fleet's store in which no positions row decodes.
type unreadRecords struct{ *removalStore }

func (r unreadRecords) NodeRecords(ctx context.Context, ask coord.NodeRecordsRead) (coord.NodeRecords, error) {
	if r.unread != nil {
		return coord.NodeRecords{}, r.unread
	}
	out, err := r.removalStore.NodeRecords(ctx, ask)
	for _, row := range out.Positions {
		out.Unread = append(out.Unread, coord.NodePositions{NodeID: row.NodeID, StoredAt: row.StoredAt})
	}
	out.Positions = nil
	return out, err
}

// A REMOVAL THAT ISN'T OVER, OR THAT NOBODY CAN READ, CHANGES NOTHING of what this node goes by beside a row that can't be read. Nor does
// one that the row was written after, and the node's own row is judged whatever somebody has done with it.
//
// Mutations: go by any removal there is; take one that can't be read for one that is over; leave out the node's own row; go by the step
// alone.
func TestOnlyARemovalThatIsOverEndsWhatARowSaid(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	s := &stateLog{fleet: unreadRecords{records}, nodeID: e.id}
	unread := func() []string { return []string{e.id, "node-b", "node-c", "node-d", "node-e", "node-f"} }
	writes := func(node string) {
		t.Helper()
		if err := records.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, node := range unread() {
		writes(node)
	}
	for node, step := range map[string]coord.RemovalStep{e.id: coord.RemovalOut, "node-b": coord.RemovalLeaves, "node-c": coord.RemovalOut,
		"node-d": coord.RemovalReturns, "node-f": coord.RemovalOut} {
		asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = step }, node)
	}
	records.JumpStoreClock(time.Second)
	writes("node-f")
	if got, want := s.stillCounted(t.Context(), unread()), []string{e.id, "node-b", "node-d", "node-e", "node-f"}; !slices.Equal(got, want) {
		t.Errorf("of %v it goes by %v, want %v", unread(), got, want)
	}
	records.unread = errors.New("no answer")
	if got := s.stillCounted(t.Context(), unread()); !slices.Equal(got, unread()) {
		t.Errorf("while no removal can be read it goes by %v, want all of %v", got, unread())
	}
}
