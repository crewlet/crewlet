package engine

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A NODE GOES ON WHILE NONE OF ITS LOGS HAS A LEADER, as can be with two members of five down: its
// row in the positions register is written within a beat or two, or the fleet takes it for silent,
// and its alarms are judged as soon, by the report that a person's command waits for too. A log that
// has a leader is read beside those that have none. Whether the node may claim seats is a no in time,
// for its own pass over them and for a peer that asks, and nothing stops the appliers for a join that
// could not begin. An alarm on their figures stands. A start goes by what a member says of its own copy.
//
// Mutations: read one log after another in a beat, or each to a lookup's end; ask a log again for its
// gauge, its row in the alarms' report, the fleet's generation or who opened a later one; give what a node
// says of itself its whole budget to read them; wait for a leader to say whether seats may be claimed,
// or for all of the time that a peer has; begin a join with the logs unheard; have the report say nothing
// of the figures it couldn't read; have a start wait for a leader at any of the reads it makes of a log.
func TestANodeGoesOnWhileItsLogsHaveNoLeader(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	rec, err := metrics.New() // A beat reads a log's lag for its gauge too.
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	b.Stream.Type, b.Stream.URL, b.Stream.Token = config.StreamNATS, srv.URL(), externaltest.Token
	b.Coordination.Type = config.CoordinationEmbeddedKV
	SeedStore(t, &b)
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.WithoutCancel(t.Context())) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back, Metrics: rec})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	logs := s.running()
	last := len(logs) - 1
	var held []*jsapitest.Held
	unled := func(logs []*runningLog) {
		for _, running := range logs {
			held = append(held, jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(running.spec.Name),
				nats.Token(externaltest.Token)))
		}
	}
	unled(logs[:last])
	look, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
	defer cancel()
	if looks := looksAt(look, logs, nil); look.Err() != nil || looks[last].err != nil || looks[0].err == nil {
		t.Errorf("a look says %v of a log that has a leader, beside %d without one, the first of which says %v (%v); want the one with a leader read, within a beat",
			looks[last].err, last, looks[0].err, look.Err())
	}
	budget, cancel := context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid != nil || status.AppliersReady == 0 || status.AppliersReady >= status.AppliersTotal {
		t.Errorf("with %d of %d logs without a leader the node says of itself %+v, %v; want its other logs' state in time",
			last, len(logs), status, unsaid)
	}
	pass, cancel := context.WithTimeout(t.Context(), 2*servingRead)
	defer cancel()
	if may, _ := s.Established(pass, true); may || pass.Err() != nil {
		t.Errorf("with logs that have no leader, whether the node may claim seats is %v (%v), want a no within %v", may, pass.Err(), servingRead)
	}
	asker, cancel := context.WithTimeout(t.Context(), servingRead)
	defer cancel()
	if e.estateBackend(e.core.Load(), nil).Admits(asker) || asker.Err() != nil {
		t.Errorf("a peer that asks for seats got no refusal in the time it has (%v)", asker.Err())
	}
	unled(logs[last:])
	// ONE LOG THAT A PEER STANDS PAST THIS NODE ON, and the others held as passed by somebody who is gone:
	// a beat asks the log about both. BETWEEN TWO BEATS, or one that heard the last log asks it as well.
	peerAhead := func(by uint32) {
		t.Helper()
		at := logs[0].runner.Stance()
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: map[string]coord.DomainPosition{
			logs[0].domain.Name(): {Seq: at.At.Seq, Generation: at.At.Generation + by, StreamCreatedAt: at.KeyedTo}}}); err != nil {
			t.Errorf("write a peer's row: %v", err)
		}
	}
	func() {
		s.publishing.Lock()
		defer s.publishing.Unlock()
		peerAhead(1)
		for _, running := range logs[1:] {
			running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1)
		}
	}()
	// ONE AT A TIME IS WRITTEN, and the node's own may go first, twice where it is quick to ask again.
	beats, cancel := context.WithTimeout(t.Context(), 2*statelog.PositionHeartbeat)
	defer cancel()
	s.publishPositions(beats)
	if beats.Err() != nil {
		t.Errorf("a beat with %d logs that have no leader took two beats' time", len(logs))
	}
	// SEVEN SECONDS, a look and one read of the queued checks, and the rest for a loaded box.
	judged, cancel := context.WithTimeout(t.Context(), 2*statelog.PositionHeartbeat)
	defer cancel()
	rep := e.retention.Load().Report(judged)
	if judged.Err() != nil {
		t.Errorf("what the alarms are judged by took two beats' time with %d logs that have no leader", len(logs))
	}
	for _, kind := range []statelog.Kind{statelog.KindApplyLag, statelog.KindCodeChecksBacklog} {
		if !slices.Contains(rep.Unjudged, statelog.AlarmRef{Kind: kind}) {
			t.Errorf("%s is judged by logs that have no leader, want what stood to stand; left alone are %v", kind, rep.Unjudged)
		}
	}
	join, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
	defer cancel()
	if err := e.rejoin(join, s); err == nil || join.Err() != nil {
		t.Errorf("a join with %d logs that have no leader says %v (%v), want a refusal while the appliers run", len(logs), err, join.Err())
	}

	// THE SAME NODE STARTS, with nobody past it: what one that is behind needs, only a peer gives.
	peerAhead(0)
	e.Stop(context.WithoutCancel(t.Context()))
	back.Close(context.WithoutCancel(t.Context()))
	again, _ := bootNodeWith(t, &b, cfg, func(*Backends) {})
	for _, log := range held {
		log.Release()
	}
	waitUntil(t, 60*time.Second, "the node to admit seats once the logs have a leader", hydrated(t, again))
}
