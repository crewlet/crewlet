package engine

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// engineWithRecords is a node that is ready, on an external broker, with A RECORD ON EVERY LOG THAT CAN EVICT: without
// one it has read nothing there that a beat could verify, or that a peer could have gone past. again ends it and starts
// it anew, with between run while it is stopped.
func engineWithRecords(t *testing.T) (e *Engine, srv *externaltest.Server, again func(between ...func(*config.Bootstrap)) *Engine) {
	t.Helper()
	srv = externaltest.Start(t, queue.MaxPayloadBytes)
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
	e, err = New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back, Metrics: rec})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.WithoutCancel(t.Context())) })
	if res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: "gone", OpID: statelog.NewOpID(time.Now(), "evict-gone"),
		By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("evict a node from every log: %+v, %v", res, err)
	}
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	return e, srv, func(between ...func(*config.Bootstrap)) *Engine {
		e.Stop(context.WithoutCancel(t.Context()))
		back.Close(context.WithoutCancel(t.Context()))
		for _, change := range between {
			change(&b)
		}
		next, _ := bootNodeWith(t, &b, cfg, func(*Backends) {})
		return next
	}
}

// A NODE STARTS WHILE NONE OF ITS LOGS HAS A LEADER, by what a member says of its own copy, waiting out a lookup's half
// minute at none of them. IT SERVES NOTHING OF A LOG until its rows were held against it: with a leader that says where
// the log ends, and answers no read of a record yet, a read is refused as with no leader. Then it admits seats.
//
// Mutations: have a start wait for a leader at any of the reads it makes of a log; verify its rows of each with nobody
// who leads it; serve them by the log's ends alone, as asked or as a look left them.
func TestANodeStartsWhileItsLogsHaveNoLeader(t *testing.T) {
	t.Parallel()
	e, srv, again := engineWithRecords(t)
	var held []*jsapitest.Held
	for _, running := range e.core.Load().log.running() {
		held = append(held, jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(running.spec.Name), nats.Token(externaltest.Token)))
	}
	began := time.Now()
	next := again()
	if took := time.Since(began); took > time.Minute { //fixedwait:measure thirteen lookups' half minutes are six and a half, and a start is seconds
		t.Errorf("a node whose logs have no leader started after %s, want it to wait for none", took)
	}
	logs := next.core.Load().log.running()
	silent := jsapitest.Hold(t, srv.NATS(), jsapitest.MsgGet(logs[0].spec.Name), nats.Token(externaltest.Token))
	for _, log := range held {
		log.Release()
	}
	waitUntil(t, 60*time.Second, "a log whose leader answers to be served", func() bool { return readOfLog(t, logs[1]) == nil })
	if looks := looksAt(t.Context(), logs[:1], nil); looks[0].err != nil {
		t.Fatalf("premise: %s's leader says where it ends: %v", logs[0].domain.Name(), looks[0].err)
	}
	var refused *statelog.Refused
	if err := readOfLog(t, logs[0]); !errors.As(err, &refused) || refused.Code != statelog.RefuseBrokerUnreachable {
		t.Errorf("a read of %s, which nobody could hold its rows against, ends with %v, want it refused %s",
			logs[0].domain.Name(), err, statelog.RefuseBrokerUnreachable)
	}
	writes := func(log *runningLog) error {
		return next.core.Load().log.identityFor(log.domain, log.runner).Truncated()
	}
	if err := writes(logs[0]); !errors.Is(err, errUnverified) || statelog.TruncatedReason(err) != statelog.ReasonFloorUnknown {
		t.Errorf("a write of %s is refused over %v, want it to wait as its reads do", logs[0].domain.Name(), err)
	}
	if err := writes(logs[1]); err != nil {
		t.Errorf("a write of %s, whose rows were held against it, is refused over %v", logs[1].domain.Name(), err)
	}
	silent.Release()
	waitUntil(t, 60*time.Second, "the node to admit seats once the logs have a leader", hydrated(t, next))
}

// readOfLog is how a read of log ends.
func readOfLog(t *testing.T, log *runningLog) error {
	_, err := log.reader.Read(t.Context(), statelog.Query{Level: statelog.ReadConsistentPrefix}, func(*sql.Tx) error { return nil })
	return err
}

// WHAT A NODE HAD READ IS HELD TO THE LOG TOO, once one that had no leader as the node started has one: with more of it
// read than its rows and the log hold, not one read is served in between, AND NO WRITE GETS ON THE LOG: the rows it
// would be decided from lack what was lost.
//
// Mutation: ask that at a start alone, or serve the rows once their checkpoint was verified; let a write go by them.
func TestAStartWithoutALeaderStillFindsWhatWasLost(t *testing.T) {
	t.Parallel()
	e, srv, again := engineWithRecords(t)
	tracker := worklet.Domain{}.Name()
	stream := e.core.Load().log.Domain(tracker).spec.Name
	if res, err := writesProject(t, e, "before", "ENG"); err != nil || res.Outcome != statelog.OutcomeApplied {
		t.Fatalf("write a project: %+v, %v", res, err)
	}
	var unled *jsapitest.Held
	next := again(func(b *config.Bootstrap) {
		db, err := store.OpenNode(t.Context(), b.Store.Path, storeOptions(b, 0))
		if err != nil {
			t.Fatal(err)
		}
		known, err := statelog.ReadTo(t.Context(), db)
		own := known[stream]
		if err != nil || own.Stood.Seq == 0 {
			t.Fatalf("premise: its own database says %+v of %s, %v", own, stream, err)
		}
		own.Stood.Seq += 5
		own.Stood.StoredAt = own.Stood.StoredAt.Add(time.Second)
		if err := errors.Join(statelog.WriteReadTo(t.Context(), db, map[string]statelog.KnownRead{stream: own}), db.Close()); err != nil {
			t.Fatal(err)
		}
		unled = jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(stream), nats.Token(externaltest.Token))
	})
	s := next.core.Load().log
	log := s.Domain(tracker)
	if log.runner.LostRead() != nil {
		t.Fatalf("premise: %s asks %+v with nobody who could say what the log holds", log.spec.Name, log.runner.LostRead())
	}
	s.recovering.Lock() // As while a recovery may replace the rows, so that no beat judges what the node had read.
	judges := sync.OnceFunc(s.recovering.Unlock)
	defer judges()
	func() {
		s.publishing.Lock() // Between two beats: the next one holds the rows against the log.
		defer s.publishing.Unlock()
		unled.Release()
		_, ends, err := log.log.Bounds(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		res, err := writesProject(t, next, "meanwhile", "ENG")
		var unavailable *statelog.Unavailable
		if !errors.As(err, &unavailable) || unavailable.Reason != statelog.ReasonFloorUnknown {
			t.Errorf("a write by rows that were held against nothing ends with %+v, %v, want it refused %s", res, err, statelog.ReasonFloorUnknown)
		}
		if _, now, err := log.log.Bounds(t.Context()); err != nil || now != ends {
			t.Errorf("the log ended at %d before that write and ends at %d (%v), want nothing of it stored", ends, now, err)
		}
	}()
	s.publishPositions(t.Context())
	if err := readOfLog(t, log); err == nil || !log.unverified.Load() {
		t.Errorf("a read of %s after a beat that couldn't judge what the node had read ends with %v, want it refused", stream, err)
	}
	judges()
	waitUntil(t, 60*time.Second, "the node to ask about what it had read", func() bool {
		if err := readOfLog(t, log); err == nil {
			t.Fatalf("a read of %s was served before that", stream)
		}
		return log.runner.LostRead() != nil
	})
	var refused *statelog.Refused
	if err := readOfLog(t, log); !errors.As(err, &refused) || refused.Code != statelog.RefuseWrongStream {
		t.Errorf("a read of %s then ends with %v, want it refused %s", stream, err, statelog.RefuseWrongStream)
	}
}

// A NODE GOES ON WHILE NONE OF ITS LOGS HAS A LEADER, as can be with two members of five down: its row in the
// positions register is written within a beat or two, or the fleet takes it for silent, and its alarms are judged as
// soon, by the report that a person's command waits for too. A log that has a leader is read beside those without. What
// the node says of itself goes out in time, and so does a no to whoever asks whether it may claim seats, whom its logs
// evicted, or for a join that could not begin. What only an unheard log can tell is left as it stands, or unread.
//
// Mutations: read one log after another in a beat, or each to a lookup's end; ask a log again for its gauge, whom it
// evicted, the fleet's generation or who opened a later one; ask one after another whom they evicted; have the node say
// nothing of itself where none is ready, or 0 where none was read, or give it the whole budget; wait for a leader to
// answer about seats or evictions, or for all of a peer's time; begin a join with the logs unheard, or tell nobody that
// it didn't; take the emails' log for one that lost records; have the report take a figure it couldn't read for read, or say nothing of it.
func TestANodeGoesOnWhileItsLogsHaveNoLeader(t *testing.T) {
	t.Parallel()
	e, srv, _ := engineWithRecords(t)
	s := e.core.Load().log
	logs := s.running()
	last := len(logs) - 1
	var held []*jsapitest.Held
	unled := func(logs []*runningLog) {
		for _, running := range logs {
			held = append(held, jsapitest.UnledAll(t, srv.NATS(), jsapitest.StreamInfo(running.spec.Name), nats.Token(externaltest.Token)))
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
	budget, cancel = context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid == nil {
		t.Errorf("with no log that says how it stands the node says of itself %+v, want nothing: that none is ready would be made up", status)
	}
	// ONE LOG THAT A PEER STANDS PAST THIS NODE ON, and the others held as passed by somebody who is gone:
	// a beat asks the log about both. BETWEEN TWO BEATS, or one that heard the last log asks it as well.
	func() {
		s.publishing.Lock()
		defer s.publishing.Unlock()
		at := logs[0].runner.Stance()
		if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: map[string]coord.DomainPosition{
			logs[0].domain.Name(): {Seq: at.At.Seq, Generation: at.At.Generation + 1, StreamCreatedAt: at.KeyedTo}}}); err != nil {
			t.Errorf("write a peer's row: %v", err)
		}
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
	s.publishing.Lock()
	unanswered := s.unanswered
	s.publishing.Unlock()
	if got := strings.Split(unanswered, ", "); len(got) != len(logs) {
		t.Errorf("a beat with no log that says how it stands names %q as unanswered, want all %d", unanswered, len(logs))
	}
	// NOR IS THE EMAILS' LOG ONE THAT LOST RECORDS, which would stop the company's email.
	s.lostEmail.looking.Lock()
	lost, unread := len(s.lostEmail.found), s.lostEmail.unread
	s.lostEmail.looking.Unlock()
	if lost > 0 || !unread {
		t.Errorf("of a log without a leader the node says that it lost %d records of emails, and that it couldn't ask: %v", lost, unread)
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
	for _, running := range logs {
		if ref := (statelog.AlarmRef{Kind: statelog.KindLogHeadroom, Domain: running.domain.Name()}); !slices.Contains(rep.Unjudged, ref) {
			t.Errorf("%s is judged for how full it is with nobody who leads it, want what stood to stand", running.domain.Name())
		}
	}
	passed := map[string]bool{} // Of those that can evict.
	for _, running := range logs[1:] {
		passed[running.domain.Name()] = running.domain.ClaimsIdentity()
	}
	for _, d := range rep.Domains {
		if d.EvictionsUnreadable != passed[d.Domain] {
			t.Errorf("whom %s evicted is unread in the report: %v, want %v", d.Domain, d.EvictionsUnreadable, passed[d.Domain])
		}
	}
	asks, cancel := context.WithTimeout(t.Context(), 2*lookTerm)
	defer cancel()
	evicted := e.readEvictions(asks)
	for _, running := range logs {
		name := running.domain.Name()
		if _, read := evicted[name]; asks.Err() != nil || read == passed[name] {
			t.Errorf("asked of all the logs, whom %s evicted is read: %v (%v), want %v within a look", name, read, asks.Err(), !passed[name])
		}
	}
	peer, cancel := context.WithTimeout(t.Context(), estate.EvictedAttempt)
	defer cancel()
	if nodes, err := e.answersEvicted(peer); err == nil || peer.Err() != nil {
		t.Errorf("a peer that asks whom the executor log evicted is told %v, %v (%v); want a refusal in the time it has", nodes, err, peer.Err())
	}
	// NO BEAT FROM HERE ON, and the first log is held as passed too: what it says is what the joins below leave.
	s.publishing.Lock()
	defer s.publishing.Unlock()
	logs[0].runner.ObserveFleetGeneration(logs[0].runner.Committed().Generation + 1)
	for range 2 { // One that failed says nothing of the next.
		join, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
		if err := e.rejoin(join, s); !errors.As(err, new(*fleetUnasked)) || join.Err() != nil {
			t.Errorf("a join with %d logs that have no leader says %v (%v), want a refusal while the appliers run", len(logs), err, join.Err())
		}
		cancel()
	}
	if halt, stands := logs[0].runner.Halted(time.Now().Add(2 * statelog.StallGrace)); !stands || halt.Cause != statelog.StopNotAsked {
		t.Errorf("a log that a peer went past, and for which nobody could be asked twice, stands still over %q (%v) a minute later, want %q",
			halt.Cause, stands, statelog.StopNotAsked)
	}
	// ALL ANSWER AGAIN BUT THE ONE THAT NOBODY CAN BE PASSED ON, and none is ready: the others are held as passed until a
	// beat asks them about that.
	unnamed := 0
	for i, running := range logs {
		if !running.domain.ClaimsIdentity() {
			unnamed++
			continue
		}
		running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1)
		held[i].Release()
	}
	if unnamed != 1 {
		t.Fatalf("premise: %d logs claim no identity, want one", unnamed)
	}
	budget, cancel = context.WithTimeout(t.Context(), seat.HeartbeatInterval/seat.StatusBudgetRatio)
	defer cancel()
	if status, unsaid := e.nodeStatus(budget); unsaid != nil || status.AppliersReady != 0 || status.AppliersTotal != len(logs) {
		t.Errorf("with no log ready and one of %d without a leader the node says of itself %+v, %v; want none ready, in time",
			len(logs), status, unsaid)
	}
}
