package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// NO LOG COSTS ANOTHER ITS TURN, in a beat or in the report. A log that says how it stands and answers no read of a
// record, the first of all or one that a peer's row stands past this node on, leaves time for every other: whether each
// still holds what this node applied, whether a peer went past it, how far behind it is. So does a broker that takes a
// second for every answer. And the row goes out, with the beat over in its own time. That one beat judges THE ROWS OF A
// SWAP on every log too, and asks what the emails' log lost beside all else that it asks of it.
//
// What each beat has to find: every log holds ANOTHER RECORD at this node's checkpoint than the one it applied there,
// as after a broker's restore from an older copy, with nothing for an applier to apply.
//
// Mutations: ask one log after another, about all of it, the fleet's generations or whom it evicted; give what a beat or
// a report asks no end, or its gauges none of the time that is left; name no log that didn't answer; have one log's
// judgement of replaced rows shut out the others'; look for lost emails before the rest of that log's questions.
func TestNoLogCostsAnotherItsTurnInABeat(t *testing.T) {
	t.Parallel()
	e, srv := engineWithRecords(t)
	s := e.core.Load().log
	holdHeartbeat(t, s) // The beats below are the only ones.
	quietHeartbeat(s)   // And ask for no join of what they find.
	s.haltAppliers()    // Nor does a record that comes meanwhile move a checkpoint.
	var logs []*runningLog
	for _, running := range s.running() {
		if running.domain.ClaimsIdentity() {
			logs = append(logs, running)
		}
	}
	first, silent, passed := logs[0], logs[len(logs)-2], logs[len(logs)-1]
	lag := func(running *runningLog) metrics.Attrs { return metrics.Attrs{"domain": running.domain.Name()} }

	// beat has the node beat once with every log parted from its rows, and wants all found but those of unread.
	beat := func(when string, unread ...*runningLog) {
		t.Helper()
		for _, running := range logs {
			s.metrics.Unset(metrics.StatelogApplyLagSeq, lag(running))
			at := running.runner.Stance()
			at.At.Generation++
			if err := running.runner.Reanchored(statelog.Checkpoint{At: at.At, KeyedTo: at.KeyedTo,
				StoredAt: at.StoredAt.Add(-time.Minute)}); err != nil {
				t.Fatalf("part %s from its rows: %v", running.domain.Name(), err)
			}
		}
		if len(unread) > 0 {
			peer := map[string]coord.DomainPosition{}
			for _, running := range []*runningLog{passed, silent} {
				at := running.runner.Stance()
				peer[running.domain.Name()] = coord.DomainPosition{Seq: at.At.Seq, Generation: at.At.Generation + 1, StreamCreatedAt: at.KeyedTo}
			}
			if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: peer}); err != nil {
				t.Fatalf("write a peer's row: %v", err)
			}
		}
		// THE BEAT'S OWN TWO BEATS, and one for its row and a loaded box.
		term, cancel := context.WithTimeout(t.Context(), beatTerm+statelog.PositionHeartbeat)
		defer cancel()
		s.publish(term)
		if term.Err() != nil {
			t.Errorf("%s: the beat goes on past the %s it has", when, beatTerm)
		}
		var names string
		for i, running := range unread {
			if names += running.domain.Name(); i < len(unread)-1 {
				names += ", "
			}
		}
		if s.unanswered != names {
			t.Errorf("%s: the beat says it got no full answer of %q, want %q", when, s.unanswered, names)
		}
		gauges := 0
		for _, g := range s.metrics.Read() {
			if g.Name == metrics.StatelogApplyLagSeq && slices.ContainsFunc(logs, func(l *runningLog) bool { return l.domain.Name() == g.Attrs["domain"] }) {
				gauges++
			}
		}
		if gauges < len(logs) {
			t.Errorf("%s: %d logs' lag is gauged, want all %d: each said how far it goes", when, gauges, len(logs))
		}
		row, _, err := s.fleet.PositionsOf(t.Context(), s.nodeID)
		if err != nil {
			t.Fatalf("%s: read this node's row: %v", when, err)
		}
		for _, running := range logs {
			name, answers := running.domain.Name(), !slices.Contains(unread, running)
			if running.runner.Diverged() != answers {
				t.Errorf("%s: that %s holds another record is found: %v, want %v", when, name, !answers, answers)
			}
			if at := row.Domains[name]; at.Generation != running.runner.Committed().Generation || at.LogDiverged != answers {
				t.Errorf("%s: this node's row says of %s %+v, want where this beat found it, diverged %v", when, name, at, answers)
			}
		}
		if err := passed.runner.StreamIdentity(); len(unread) > 0 && !errors.Is(err, statelog.ErrGenerationPassed) {
			t.Errorf("%s: %s, which a peer went past, is said to be %v", when, passed.domain.Name(), err)
		}
	}
	beat("a healthy broker")

	// late has reads on subject answered after wait, or never, and never the ones for the record that the peer had read of
	// the emails' log and that isn't on it.
	emails := s.Domain(emaildomain.Domain{}.Name())
	lost := emails.runner.Stance().At.Seq + 1000
	late := func(subject string, wait time.Duration) *jsapitest.Held {
		held := jsapitest.Hold(t, srv.NATS(), subject, nats.Token(externaltest.Token))
		go func() {
			for {
				read, err := held.Next(t.Context())
				if err != nil {
					return
				}
				if wait > 0 && !bytes.Contains(read.Request(), fmt.Appendf(nil, `"seq":%d`, lost)) {
					time.AfterFunc(wait, func() { _ = read.Pass() }) //fixedwait:simulated a broker that takes this long for an answer
				}
			}
		}()
		return held
	}
	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "peer", At: time.Now(), Domains: map[string]coord.DomainPosition{
		emails.domain.Name(): {Stood: coord.StoodIn{StreamCreatedAt: emails.runner.KeyedTo(), Seq: lost, StoredAt: time.Now()}}}}); err != nil {
		t.Fatalf("write a peer's row: %v", err)
	}
	var slow []*jsapitest.Held
	for _, running := range s.running() {
		slow = append(slow, late(jsapitest.StreamInfo(running.spec.Name), time.Second), late(jsapitest.MsgGet(running.spec.Name), time.Second))
	}
	s.replacesRows()
	beat("every answer a second late")
	for _, held := range slow {
		held.Release()
	}
	own, _, err := s.fleet.PositionsOf(t.Context(), s.nodeID)
	if err != nil {
		t.Fatalf("read this node's row: %v", err)
	}
	for _, running := range s.running() {
		if name := running.domain.Name(); running.unjudged.Load() || own.Domains[name].Asks == nil {
			t.Errorf("the beat after a swap leaves %s's rows to another to judge, or this node's row doesn't say that it asks nothing", name)
		}
	}
	for _, running := range []*runningLog{first, silent} {
		late(jsapitest.MsgGet(running.spec.Name), 0)
	}
	beat("two logs that answer no read of a record, a peer past this node on one", first, silent)

	// THE REPORT, WITH BOTH HELD AS PASSED, so that it asks each whom it evicted: within the ten seconds of a beat, for
	// which the alarms wait, and a person's command.
	for _, running := range []*runningLog{first, silent} {
		running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1)
	}
	said, cancel := context.WithTimeout(t.Context(), statelog.PositionHeartbeat)
	defer cancel()
	rep := e.retention.Load().Report(said)
	if said.Err() != nil {
		t.Errorf("a report with two logs that answer no read of a record takes all of a beat's %s", statelog.PositionHeartbeat)
	}
	for _, d := range rep.Domains {
		if want := d.Domain == first.domain.Name() || d.Domain == silent.domain.Name(); d.EvictionsUnreadable != want {
			t.Errorf("whom %s evicted is unread in the report: %v, want %v", d.Domain, d.EvictionsUnreadable, want)
		}
	}
	rows, err := s.fleet.Positions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	above := passed.runner.Committed().Generation
	fleet := s.fleetGenerations(said, registerRows{read: rows}, s.readFloors(t.Context()), s.openLogs(), s.statsNow(),
		map[string]uint32{passed.domain.Name(): above, silent.domain.Name(): silent.runner.Committed().Generation})
	if of := fleet[passed.domain.Name()]; of.newest != above+1 || fleet[silent.domain.Name()].err == nil {
		t.Errorf("the fleet is said to be on %+v of %s, and on %+v of the one before it that doesn't answer; want %d, and an error",
			of, passed.domain.Name(), fleet[silent.domain.Name()], above+1)
	}
}

// EVERY LOG CAN START TO ASK IN ONE BEAT, as after a swap whose donor stands behind this node on all of them: each keeps its
// question, in this node's own database and in its row, since a beat judges them at once.
//
// Mutation: judge a log only while no other is judged.
func TestEveryLogCanStartToAskInOneBeat(t *testing.T) {
	t.Parallel()
	e, _ := engineWithRecords(t)
	s := e.core.Load().log
	holdHeartbeat(t, s) // The beat below is the only one.
	quietHeartbeat(s)
	had := map[*runningLog]coord.StoodIn{}
	for _, running := range s.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		at := running.runner.Stance()
		read := coord.StoodIn{StreamCreatedAt: at.KeyedTo, Generation: at.At.Generation, Seq: at.At.Seq + 1000, StoredAt: at.KeyedTo.Add(time.Hour)}
		s.setStoodIn(running.domain.Name(), read)
		s.setOwnRead(running.spec.Name, statelog.KnownRead{By: statelog.WitnessNode, Stood: read})
		had[running] = read
	}
	s.replacesRows()
	s.publish(t.Context())

	row, _, err := s.fleet.PositionsOf(t.Context(), s.nodeID)
	if err != nil {
		t.Fatalf("read this node's row: %v", err)
	}
	kept, err := statelog.ReadTo(t.Context(), s.db)
	if err != nil {
		t.Fatalf("read what this node's database says: %v", err)
	}
	for running, read := range had {
		name, own := running.domain.Name(), kept[running.spec.Name]
		if lost := running.runner.LostRead(); lost == nil || lost.Read.Seq != read.Seq {
			t.Errorf("%s asks about %+v, want the record at %d", name, lost, read.Seq)
		}
		if !own.Asked || own.Stood.Seq != read.Seq {
			t.Errorf("this node's database says of %s %+v, want that it asks about the record at %d", name, own, read.Seq)
		}
		if at := row.Domains[name]; at.Asks == nil || !*at.Asks || at.Stood.Seq != read.Seq {
			t.Errorf("this node's row says of %s %+v, want that it asks, and had read up to %d", name, at, read.Seq)
		}
	}
}

// WHAT IS WRITTEN DOWN OF SEVERAL LOGS AT ONCE IS ALL KEPT: how far this node read each, and where it stood, as the judgements
// of one beat write them. APART FROM A BEAT, where what the judgements do before and after mostly puts these writes in an order:
// the race detector sees one that nothing guards only where nothing else does that.
//
// Mutations: write where the node stood without a lock, or how far it read.
func TestWhatIsWrittenOfSeveralLogsAtOnceIsAllKept(t *testing.T) {
	t.Parallel()
	s, want := &stateLog{stood: map[string]coord.StoodIn{}}, map[string]coord.StoodIn{}
	for _, name := range registeredNames() {
		want[name] = coord.StoodIn{Seq: uint64(len(want)) + 1}
	}
	var all sync.WaitGroup
	for name, at := range want {
		all.Go(func() { s.setStoodIn(name, at) })
		all.Go(func() { s.setOwnRead(name, statelog.KnownRead{Stood: at}) })
	}
	all.Wait()
	for name, at := range want {
		if stood, _ := s.stoodIn(name); stood != at || s.ownRead(name).Stood != at {
			t.Errorf("of %s it keeps that it stood at %+v and read up to %+v, want %+v of both", name, stood, s.ownRead(name).Stood, at)
		}
	}
}

// WHICH LOGS DIDN'T ANSWER IS SAID AS THE LIST CHANGES, not in every beat: a log is on it for as long as it has no leader,
// and whoever reads this node's log needs one line as that begins, one for each change, and one once all answer again.
//
// Mutations: say it in every beat; only as the first log comes; not that all answer.
func TestLogsThatDontAnswerAreSaidAsTheListChanges(t *testing.T) {
	logs := captureLogs(t)
	s := &stateLog{nodeID: "node-0"}
	const unanswered, answered = "statelog_heartbeat_unanswered", "statelog_heartbeat_answered"
	var want []string
	for i, beat := range []struct{ domains, says string }{
		{"", ""}, {"tracker", unanswered}, {"tracker", ""}, {"tracker, pages", unanswered}, {"tracker, pages", ""},
		{"pages", unanswered}, {"", answered}, {"", ""}, {"pages", unanswered}, {"pages", ""},
	} {
		s.sayUnanswered(t.Context(), beat.domains)
		if beat.says != "" {
			want = append(want, beat.says+" "+beat.domains)
		}
		var got []string
		for _, record := range logs.records(t) {
			if msg := record["msg"]; msg == unanswered || msg == answered {
				domains, _ := record["domains"].(string)
				got = append(got, fmt.Sprintf("%s %s", msg, domains))
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("after beat %d, which got no full answer of %q, the log says %q, want %q", i+1, beat.domains, got, want)
		}
	}
}
