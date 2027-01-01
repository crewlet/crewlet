package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A LOG THIS NODE STOPPED APPLYING RAISES `log_stopped`, NAMING IT, AND NOTHING
// ELSE: at once, while the lag its frozen rows run up and the reads refused over
// them are that alarm's to say. The record is a purge from a build one ahead,
// which its applier may not defer.
//
// AND ITS REPAIR RAISES NOTHING EITHER: the reads refused meanwhile stay in the
// recorder's window for a day after the stop ends.
//
// Mutation: leave the halt out of the report's inputs and nothing is raised;
// count the stopped log in the lag, or its refusals, and a second alarm is; judge
// the refusals by the log's state when they are read, and the reanchor raises one.
func TestAStoppedLogRaisesOneAlarmNamingIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	name := worklet.Domain{}.Name()
	running := r.state.Domain(name)
	if rep := r.Report(ctx); alarmed(rep, statelog.KindLogStopped) {
		t.Fatalf("a node applying every log raised log_stopped: %+v", rep.Alarms)
	}

	subject := worklet.TaskSubject("t-purged-by-a-newer-build")
	payload, err := worklet.MutationRecord{
		RecordEnvelope: worklet.RecordEnvelope{
			Needs: []string{"Task.FromANewerBuild"}, OpID: "op-purge", Subject: subject, Op: worklet.OpPurge,
			Gen: running.runner.Committed().Generation, CreatedAt: time.Now().UTC(), Writer: "node-b",
			Scope: worklet.ScopeSet{Subject: true, Container: "ENG"},
		},
		Mutation: []byte(`{}`), Actor: "ana", ActorKind: worklet.AuthorHuman,
	}.Encode()
	if err != nil {
		t.Fatalf("encode the purge: %v", err)
	}
	signer, err := r.state.signerFor(running.domain)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	r.state.applyMu.Lock()
	loop := r.state.applying[name]
	r.state.applyMu.Unlock()
	address := running.domain.Stream().SubjectPrefix + "." +
		statelog.Subject{Kind: string(subject.Kind), ID: subject.ID}.String()
	if _, _, err := running.log.Append(ctx, address, "op-purge", nil, signer.Seal(payload)); err != nil {
		t.Fatalf("append: %v", err)
	}
	select {
	case <-loop.done:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the applier never stopped at a purge from a newer build")
	}

	// THE STATE THE OTHER TWO ALARMS JUDGE: the heartbeat found the record owed,
	// a minute passes, and reads of the log are refused as stalled.
	r.state.publishPositions(ctx)
	later := time.Now().Add(statelog.StallGrace + statelog.AlarmInterval)
	if lag := running.lagAt(later); lag <= statelog.StallGrace {
		t.Fatalf("the stopped log reads %s behind, so nothing here holds apply_lag back", lag)
	}
	r.now = func() time.Time { return later }
	var refusal *statelog.Refused
	if _, err := running.reader.Read(ctx, statelog.Query{Level: statelog.ReadLinearizable},
		func(*sql.Tx) error { return nil }); !errors.As(err, &refusal) || refusal.Code != statelog.RefuseStalled {
		t.Fatalf("a read of the stopped log = %v, want it refused %s", err, statelog.RefuseStalled)
	}

	rep := r.Report(ctx)
	var stopped []statelog.AlarmDomain
	for _, a := range rep.Alarms {
		switch a.Kind {
		case statelog.KindLogStopped:
			stopped = append(stopped, a.Domains...)
		case statelog.KindApplyLag, statelog.KindReadRefusals:
			t.Errorf("one stop raised %s beside log_stopped: %s", a.Kind, a.Detail)
		}
	}
	if len(stopped) != 1 || len(stopped[0].Domains) != 1 || stopped[0].Domains[0] != name {
		t.Fatalf("log_stopped stands on %+v, want the %s log alone", stopped, name)
	}
	// THE STOP ENDS, as a reanchor ends it, with the refused read still counted.
	at := running.runner.Committed()
	at.Generation++
	if err := running.runner.Reanchored(statelog.Checkpoint{At: at, KeyedTo: running.runner.StreamCreatedAt()}); err != nil {
		t.Fatalf("Reanchored: %v", err)
	}
	if rep := r.Report(ctx); alarmed(rep, statelog.KindLogStopped) || alarmed(rep, statelog.KindReadRefusals) {
		t.Errorf("once the stop ended the node raises %+v, want neither the stop nor the reads it refused", rep.Alarms)
	}
	// NOT EVEN AS ONE OF A RUN, which a later refusal would add itself to.
	if run := running.reader.RefusedRun(time.Now()); run.Code == statelog.RefuseStalled {
		t.Errorf("the read the stop refused is in a run read_refusals judges: %+v", run)
	}
}

// A NODE WHOSE DATABASE A JOIN COULD NOT OPEN AGAIN SAYS SO, on every log and by one
// alarm with the store's error: nothing else names it, and a company with one server has
// no other copy. Every log reads as unreadable from this node's own database, never as
// the broker's fault, and none as ready. The heartbeat that opens the file ends it.
//
// A run that can't be closed waits for that log, so its own alarm stands only without it.
//
// Mutations: raise both; tell no runner; say it of a file an adoption closed for a moment; describe
// a log's rows with none open; count its logs in the lag too; keep it past the reopen.
func TestADatabaseThatWouldNotOpenAgainIsSaidOnEveryLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	s := r.state
	r.executors = func(_ context.Context, _ time.Time, out *statelog.Reading) { out.ExecutorEndingsStuck = 1 }
	holdHeartbeat(t, s)
	request := func(rejoin func(context.Context) error) {
		t.Helper()
		s.rejoinMu.Lock()
		s.rejoin, s.rejoinAfter = rejoin, time.Time{}
		s.rejoinMu.Unlock()
		s.requestRejoin(time.Now())
		waitUntil(t, 20*time.Second, "the heartbeat's request to finish", func() bool {
			s.rejoinMu.Lock()
			defer s.rejoinMu.Unlock()
			return !s.rejoining
		})
	}
	var closed statelog.Report
	request(func(context.Context) error {
		s.recovering.Lock()
		defer s.recovering.Unlock()
		s.haltAppliers()
		if err := s.db.CloseReplicated(); err != nil {
			t.Errorf("close the replicated database: %v", err)
		}
		closed = r.Report(ctx)
		return fmt.Errorf("%w: permission denied", statelog.ErrEstateNotRestored)
	})
	if alarmed(closed, statelog.KindLogStopped) {
		t.Errorf("a join under way, with the file closed for the swap, raised %+v", closed.Alarms)
	}
	// ONE LOG WAS BEHIND AS THE FILE CLOSED, and its checkpoint cannot move since.
	behind := &s.Domain(chatlet.Domain{}.Name()).progress
	behind.mu.Lock()
	behind.movedAt, behind.behind = time.Now().Add(-2*statelog.StallGrace), true
	behind.mu.Unlock()
	rep := r.Report(ctx)
	stopped, _ := alarmOf(rep, statelog.KindLogStopped)
	if !strings.Contains(stopped.Detail, "permission denied") {
		t.Errorf("log_stopped says %q, want the store's own error", stopped.Detail)
	}
	for _, d := range rep.Domains {
		if !alarmedOver(rep, statelog.KindLogStopped, d.Domain) {
			t.Errorf("log_stopped does not stand on the %s log", d.Domain)
		}
		if d.NotReady == nil || d.NotReady.Code != string(statelog.RefuseStoreUnreadable) {
			t.Errorf("the %s log is not ready over %+v, want %s", d.Domain, d.NotReady, statelog.RefuseStoreUnreadable)
		}
	}
	for _, row := range s.Status(ctx) {
		if row.Ready {
			t.Errorf("the fleet view counts the %s log as caught up with no database open", row.Name)
		}
	}
	if alarmed(rep, statelog.KindApplyLag) || alarmed(rep, statelog.KindExecutorEndingWaits) {
		t.Errorf("one closed file raised another alarm beside log_stopped: %+v", rep.Alarms)
	}

	request(func(context.Context) error { return errNoDonor })
	if rep := r.Report(ctx); alarmed(rep, statelog.KindLogStopped) || !alarmed(rep, statelog.KindExecutorEndingWaits) {
		t.Errorf("with the file open again the node raises %+v", rep.Alarms)
	}
}

// A CLOSED DATABASE IS OPENED AGAIN BY THE NEXT HEARTBEAT, WHATEVER THE LOGS SAY: this
// node lacks nothing on any log, as one does whose join ran on a verdict lifted since.
// While the file will not open, the heartbeat's own try is what `log_stopped` stands on.
//
// Mutation: ask for the reopen only of a node its logs put below them.
func TestAClosedDatabaseIsOpenedAgainOnALevelNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	s := r.state
	stopped := func(want bool) func() bool {
		return func() bool {
			s.publishPositions(ctx)
			return alarmed(r.Report(ctx), statelog.KindLogStopped) == want
		}
	}
	path := s.db.ReplicatedFile()
	if err := s.db.CloseReplicated(); err != nil {
		t.Fatalf("close the replicated database: %v", err)
	}
	if err := os.Rename(path, path+".aside"); err != nil {
		t.Fatalf("move the file aside: %v", err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("put a directory in its place: %v", err)
	}
	waitUntil(t, 20*time.Second, "the heartbeat's failed reopen to raise log_stopped", stopped(true))
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the directory: %v", err)
	}
	if err := os.Rename(path+".aside", path); err != nil {
		t.Fatalf("put the file back: %v", err)
	}
	waitUntil(t, 20*time.Second, "the heartbeat to open the file again", stopped(false))
	if !replicatedOpen(s.db) {
		t.Error("log_stopped ended with the database still closed")
	}
}

// AN APPLIER THAT KEEPS FAILING IS ONE ALARM, WHICH SAYS THE ERROR: its copy left service
// when its budget ran out, and `apply_lag` calls it behind at best, and says nothing over
// a log that owes no record. The record is one this node cannot apply.
//
// Mutation: leave the failure out of the report, or count its log in the lag too.
func TestAnApplierThatKeepsFailingRaisesOneAlarmWithItsError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	name := chatlet.Domain{}.Name()
	running := r.state.Domain(name)
	archived := true
	raw := rawChat{t: t, running: running}
	raw.append(raw.peer(chatlet.ChannelSubject("9e1f0c3a-0000-4000-8000-0000000000ff"), chatlet.OpPatch,
		"op-archive-ghost", chatlet.ChannelPatch{V: chatlet.DocumentVersion, Archived: &archived}))
	later := time.Now().Add(statelog.StallGrace + statelog.ApplyRetryBudget)
	waitUntil(t, 20*time.Second, "the applier to fail on the record", func() bool {
		_, failing := running.runner.Retrying(later)
		return failing
	})
	if rep := r.Report(ctx); alarmed(rep, statelog.KindLogStopped) {
		t.Fatalf("a failure seconds old raised %+v", rep.Alarms)
	}
	r.state.publishPositions(ctx)
	r.now = func() time.Time { return later }
	rep := r.Report(ctx)
	if a, up := alarmOf(rep, statelog.KindLogStopped); !up || !standsOn(a, name) || !strings.Contains(a.Detail, "no row for") {
		t.Errorf("log_stopped stands on %+v, want the %s log alone with the applier's own error", a, name)
	}
	if alarmed(rep, statelog.KindApplyLag) {
		t.Errorf("one failure raised apply_lag beside log_stopped: %+v", rep.Alarms)
	}
}

// THE FIRST EVALUATION OF A BOOT JUDGES THE LOG AS IT IS, not as the heartbeat
// found it: that sample came before the first batch committed, so it divides the
// backlog by a rate nobody had measured. The request path keeps the sample until
// the next heartbeat, and so does the gauge.
//
// Mutation: judge the alarm by the sample, and a busy node's restart raises
// `apply_lag` over a log it drained seconds before.
func TestApplyLagReadsTheBacklogItself(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	running := r.state.Domain(worklet.Domain{}.Name())
	waitUntil(t, 20*time.Second, "the log to drain", func() bool {
		h, err := r.state.observe(t.Context(), running)
		return err == nil && h.Lag != nil && *h.Lag == 0
	})
	// NO HEARTBEAT TAKES ANOTHER SAMPLE while this one is judged.
	r.state.publishing.Lock()
	defer r.state.publishing.Unlock()
	running.lagNanos.Store(int64(lagDurationOf(300, 100, 0)))
	if lag := running.Lag(); lag <= statelog.StallGrace {
		t.Fatalf("the sample reads %s behind, so nothing here is held", lag)
	}
	if rep := r.Report(t.Context()); alarmed(rep, statelog.KindApplyLag) {
		t.Errorf("a drained log raised apply_lag by a sample taken before it drained: %+v", rep.Alarms)
	}
}

// A LOG THAT IS STUCK WITHOUT HAVING STOPPED IS SAID BY THE REPORT, whatever its
// backlog reads: the row's own health and the alarm are one reading.
//
// Mutation: leave the lag out of the report, or its frozen time, and nothing is.
func TestTheReportRaisesApplyLagOverAStuckLog(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	running := r.state.Domain(worklet.Domain{}.Name())
	// NO HEARTBEAT LOOKS AGAIN while the last look is judged.
	r.state.publishing.Lock()
	defer r.state.publishing.Unlock()
	running.progress.mu.Lock()
	running.progress.movedAt, running.progress.behind = time.Now().Add(-2*statelog.StallGrace), true
	running.progress.mu.Unlock()
	rep := r.Report(t.Context())
	if !alarmed(rep, statelog.KindApplyLag) || alarmed(rep, statelog.KindLogStopped) {
		t.Errorf("a log stuck for %s raised %+v, want apply_lag and no log_stopped",
			2*statelog.StallGrace, rep.Alarms)
	}
	// A PEER'S ROWS PAST THE LOG'S END EXPLAIN NOTHING HERE: they refuse this node's
	// writes, never its applier.
	at := running.runner.Committed()
	running.runner.ObserveTruncation(running.runner.Stance(),
		&statelog.Truncation{Peer: "node-newer", Seq: at.Seq + 9, Last: at.Seq})
	if rep = r.Report(t.Context()); !alarmed(rep, statelog.KindApplyLag) {
		t.Errorf("a stuck log beside a peer whose rows it lacks raised %+v, want apply_lag", rep.Alarms)
	}
	running.runner.ObserveTruncation(running.runner.Stance(), nil)
	// ITS CHECKPOINT STANDS STILL FOR AS LONG AS A PEER'S SNAPSHOT TAKES once that
	// peer re-anchored it, and neither alarm asks anybody to look at the applier.
	if !running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1) {
		t.Fatal("a peer's reanchor past these rows established nothing")
	}
	if rep = r.Report(t.Context()); alarmed(rep, statelog.KindApplyLag) || alarmed(rep, statelog.KindLogStopped) {
		t.Errorf("a log waiting for a peer's snapshot raised %+v", rep.Alarms)
	}
}

// THE FLOOR A PEER'S REANCHOR PUBLISHED IS `log_stopped`'S TO JUDGE, raised or held
// off: the fleet's trim publishes it at the new generation, which this node cannot use
// until the peer's snapshot lands, and that needs nobody. A KEY THAT CANNOT BE READ is
// another fault, and `floor_unknown` says it of that log too.
//
// Mutations, each red: raise `floor_unknown` over a passed log's later floor; leave every
// floor of a passed log out; believe for good that a snapshot is coming; leave a passed
// log's health unread over that floor.
func TestTheFloorOfALogAPeerReanchoredIsLogStoppedsToJudge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	running := r.state.Domain(worklet.Domain{}.Name())
	name, at := running.domain.Name(), running.runner.Committed()
	// NO HEARTBEAT JUDGES THE VERDICT, which no register row stands behind.
	r.state.publishing.Lock()
	defer r.state.publishing.Unlock()
	if err := coordtest.SetFloor(ctx, r.fleet, coord.TrimFloor{Domain: name, Generation: at.Generation + 1,
		RemovedFrom: running.runner.StreamCreatedAt(), At: time.Now().UTC(), By: "node-b"}); err != nil {
		t.Fatalf("publish a floor at the peer's generation: %v", err)
	}
	now := time.Now().UTC()
	r.now = func() time.Time { return now }
	raised := func() (floor, stopped bool) {
		t.Helper()
		now = now.Add(statelog.FloorCacheStale + statelog.AlarmInterval)
		r.beat(ctx)
		rep := r.Report(ctx)
		return alarmed(rep, statelog.KindFloorUnknown), alarmed(rep, statelog.KindLogStopped)
	}
	r.beat(ctx)
	if floor, stopped := raised(); !floor || stopped {
		t.Fatalf("before the node knows of the reanchor: floor_unknown %v, log_stopped %v; want the first alone",
			floor, stopped)
	}
	if !running.runner.ObserveFleetGeneration(at.Generation + 1) {
		t.Fatal("a peer's reanchor past these rows established nothing")
	}
	if floor, stopped := raised(); floor || stopped {
		t.Errorf("while the peer's snapshot comes: floor_unknown %v, log_stopped %v; want neither", floor, stopped)
	}
	// ONLY THE ALARM GOES: the log's reads are still refused, by the code the alarm that
	// holds off judges, or `read_refusals` is raised over the reanchor. And this
	// node's trim still publishes nothing over the peer's floor.
	health, err := r.state.health(ctx, running, r.state.readFloors(ctx))
	if err != nil {
		t.Fatalf("the log's health under the peer's floor: %v", err)
	}
	said := health.NotReady(time.Now(), running.spec.Name, false)
	if said == nil || said.Code != string(statelog.RefuseWrongStream) {
		t.Fatalf("the log is refused as %+v, want %s", said, statelog.RefuseWrongStream)
	}
	if kind, named := running.runner.NamedBy(health, statelog.ReadRefusal(said.Code)); !named || kind != statelog.KindLogStopped {
		t.Errorf("that refusal is named by %q (%v), want %s", kind, named, statelog.KindLogStopped)
	}
	ahead, _, err := r.fleet.Floor(ctx, name)
	if err != nil {
		t.Fatalf("read the floor back: %v", err)
	}
	if err := r.publish(ctx, running.domain, at.Generation, statelog.TrimDecision{}, statelog.LogEnds{},
		running.runner.StreamCreatedAt(), trimEdge{},
		fleetInputs{at: now, previous: map[string]coord.TrimFloor{name: ahead}}); err == nil {
		t.Error("the trim published over the floor of a generation this node has not reached")
	}
	running.runner.SnapshotAsked(statelog.StopNoDonor)
	if floor, stopped := raised(); floor || !stopped {
		t.Errorf("once no donor is left: floor_unknown %v, log_stopped %v; want the second alone", floor, stopped)
	}
	// NOR IS IT SILENT FOR GOOD where a peer goes on saying that one is coming.
	running.runner.SnapshotComing()
	if floor, stopped := raised(); floor || stopped {
		t.Errorf("once a peer says one is coming: floor_unknown %v, log_stopped %v; want neither", floor, stopped)
	}
	now = now.Add(statelog.SnapshotAwaited)
	if floor, stopped := raised(); floor || !stopped {
		t.Errorf("once none came for an hour: floor_unknown %v, log_stopped %v; want the second alone", floor, stopped)
	}
	r.floors.floors = func(ctx context.Context, domains []string) publishedFloors {
		read := readFloorsOf(ctx, r.fleet, domains)
		read.domains[name] = domainFloor{err: errors.New("its row is no floor")}
		return read
	}
	if floor, stopped := raised(); !floor || !stopped {
		t.Errorf("with its floor's key unreadable too: floor_unknown %v, log_stopped %v; want both", floor, stopped)
	}
}

// LOGS ARE RE-ANCHORED ONE BY ONE after a restore, while the asks of a node left
// behind on the first grow minutes apart. The next log waits for its first ask as
// long, which is no fault of its applier; and a log that ENDS AT THE CHECKPOINT owes
// nothing by its sequence, so only `log_stopped` can say that its asks fail.
//
// Mutation: judge a log by its lag until an ask is answered and the first half
// fails; leave a failed ask untold and the second does.
func TestALogAPeerReanchoredIsJudgedByItsAsksAlone(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	first, second := r.state.Domain(worklet.Domain{}.Name()), r.state.Domain(doclet.Domain{}.Name())
	for _, running := range []*runningLog{first, second} {
		waitUntil(t, 20*time.Second, "the log to drain", func() bool {
			h, err := r.state.observe(t.Context(), running)
			return err == nil && h.Lag != nil && *h.Lag == 0
		})
	}
	// NO HEARTBEAT JUDGES THE VERDICTS, which no register row stands behind.
	r.state.publishing.Lock()
	defer r.state.publishing.Unlock()
	pass := func(running *runningLog) {
		t.Helper()
		if !running.runner.ObserveFleetGeneration(running.runner.Committed().Generation + 1) {
			t.Fatal("a peer's reanchor past these rows established nothing")
		}
	}
	pass(first)
	first.runner.SnapshotAsked(statelog.StopNoDonor)
	pass(second)
	second.progress.mu.Lock()
	second.progress.movedAt, second.progress.behind = time.Now().Add(-2*statelog.StallGrace), true
	second.progress.mu.Unlock()
	stopped := func() []string {
		t.Helper()
		rep := r.Report(t.Context())
		if alarmed(rep, statelog.KindApplyLag) {
			t.Errorf("a log a peer re-anchored raised apply_lag: %+v", rep.Alarms)
		}
		var logs []string
		for _, a := range rep.Alarms {
			if a.Kind == statelog.KindLogStopped {
				for _, d := range a.Domains {
					logs = append(logs, d.Domains...)
				}
			}
		}
		return logs
	}
	if logs := stopped(); !slices.Equal(logs, []string{first.domain.Name()}) {
		t.Errorf("log_stopped names %v, want the log that was asked for alone", logs)
	}
	second.progress.mu.Lock()
	second.progress.behind = false
	second.progress.mu.Unlock()
	second.runner.SnapshotUnasked()
	second.runner.SnapshotUnasked()
	r.now = func() time.Time { return time.Now().Add(2 * statelog.StallGrace) }
	if logs := stopped(); !slices.Contains(logs, second.domain.Name()) {
		t.Errorf("log_stopped names %v once the asks for a drained log fail, want that log too", logs)
	}
}

// THE LAG GAUGE SAYS WHAT A REQUEST IS JUDGED BY, the frozen time included: over
// the backlog alone, a stuck log would read a fraction of a second behind.
//
// Mutation: publish the backlog's term alone and the gauge reads zero.
func TestTheLagGaugeCarriesTheFrozenTime(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatalf("recorder: %v", err)
	}
	stuck := &runningLog{domain: worklet.Domain{}}
	frozen := 2 * statelog.StallGrace
	stuck.progress.observe(time.Now().Add(-frozen), seen(100, false), true)
	s := &stateLog{logs: newLogSet([]*runningLog{stuck}), metrics: rec}
	s.lagGauge(worklet.Domain{}.Name(), stuck)
	for _, snapshot := range rec.Read() {
		if snapshot.Name == metrics.StatelogApplyLagSeconds {
			if got := snapshot.Value; got < frozen.Seconds() {
				t.Errorf("the gauge reads %vs, want at least the %s the log has been stuck", got, frozen)
			}
			return
		}
	}
	t.Error("no lag was published")
}

// `apply_lag` JUDGES BY THE RULE A REQUEST IS REFUSED ON, so a log whose applier
// is stuck without having stopped is raised after the grace, however small its
// backlog reads at the last rate it drained at, or unread altogether. A log
// frozen with nothing to apply is a quiet company's, and never is.
//
// Mutation: judge the backlog over the drain rate alone, and the stuck log
// raises nothing; drop the gate on owed work, and the idle one is raised.
func TestApplyLagJudgesAStuckLogAsTheRequestPathDoes(t *testing.T) {
	t.Parallel()
	const drain = 20
	backlog, none := uint64(5), uint64(0)
	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		lag   *uint64
		owes  bool
		after time.Duration
		fires bool
	}{
		{"stuck past the grace", &backlog, true, statelog.StallGrace + time.Second, true},
		{"stuck past it, its log unread", nil, true, statelog.StallGrace + time.Second, true},
		{"stuck inside it", &backlog, true, statelog.StallGrace - time.Second, false},
		{"nothing to apply for a day", &none, false, 24 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			judged := &runningLog{domain: worklet.Domain{}}
			judged.progress.observe(at, seen(100, false), tc.owes)
			if tc.lag != nil {
				judged.lagNanos.Store(int64(lagDurationOf(*tc.lag, 0, drain)))
			}
			now := at.Add(tc.after)
			lag := applyLagOf(statelog.Health{Lag: tc.lag}, drain, judged.progress.frozenFor(now))
			if want := judged.lagAt(now); lag != want {
				t.Errorf("the alarm judges %s behind and a request %s", lag, want)
			}
			fired := false
			for _, a := range statelog.Evaluate(statelog.Reading{ApplyLag: lag}) {
				fired = fired || a.Kind == statelog.KindApplyLag
			}
			if fired != tc.fires {
				t.Errorf("apply_lag fired = %v at %s behind, want %v", fired, lag, tc.fires)
			}
		})
	}
}
