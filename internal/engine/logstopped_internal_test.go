package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A LOG THIS NODE STOPPED APPLYING RAISES `log_stopped`, NAMING IT, AND NOTHING
// ELSE: at once, while the lag its frozen rows run up and the reads refused over
// them are that alarm's to say. The record is a purge from a build one ahead,
// which its applier may not defer.
//
// Mutation: leave the halt out of the report's inputs and nothing is raised;
// count the stopped log in the lag, or its refusals, and a second alarm is.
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
			V: worklet.RecordVersion + 1, OpID: "op-purge", Subject: subject, Op: worklet.OpPurge,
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
	refused := func(code statelog.ReadRefusal) {
		e.metrics.Add(metrics.StatelogReadRefusals, 1, metrics.Attrs{
			"domain": name, "level": string(statelog.ReadLinearizable), "code": string(code)})
	}
	refused(statelog.RefuseStalled)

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
	// ANOTHER REFUSAL OF THE SAME LOG IS STILL SAID: the stop does not explain it.
	refused(statelog.RefuseBelowFloor)
	if !alarmed(r.Report(ctx), statelog.KindReadRefusals) {
		t.Error("reads refused below the floor on a stopped log raised no read_refusals")
	}
}

// `apply_lag` JUDGES BY THE FIGURE A REQUEST IS REFUSED ON, so a log whose
// applier is stuck without having stopped is raised after the grace, however
// small its backlog reads at the last rate it drained at. A log frozen with
// nothing to apply is a quiet company's, and never is.
//
// Mutation: judge the backlog over the drain rate alone, and the stuck log
// raises nothing; drop the gate on owed work, and the idle one is raised.
func TestApplyLagJudgesAStuckLogAsTheRequestPathDoes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		owes  bool
		after time.Duration
		fires bool
	}{
		{"stuck past the grace", true, statelog.StallGrace + time.Second, true},
		{"stuck inside it", true, statelog.StallGrace - time.Second, false},
		{"nothing to apply for a day", false, 24 * time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			judged, idle := &runningLog{domain: worklet.Domain{}}, &runningLog{domain: chatlet.Domain{}}
			judged.progress.observe(at, seen(100, false), tc.owes)
			idle.progress.observe(at, seen(7, false), false)
			if tc.owes {
				judged.lagNanos.Store(int64(lagDurationOf(105, 100, 20)))
			}
			r := onDutysClock(&retention{state: &stateLog{logs: newLogSet([]*runningLog{judged, idle})}})
			now := at.Add(tc.after)
			reading := r.reading(t.Context(), now, nil, nil)
			if want := judged.lagAt(now); reading.ApplyLag != want {
				t.Errorf("the reading says %s behind and a request is judged on %s", reading.ApplyLag, want)
			}
			fired := false
			for _, a := range statelog.Evaluate(reading) {
				fired = fired || a.Kind == statelog.KindApplyLag
			}
			if fired != tc.fires {
				t.Errorf("apply_lag fired = %v at %s behind, want %v", fired, reading.ApplyLag, tc.fires)
			}
		})
	}
}
