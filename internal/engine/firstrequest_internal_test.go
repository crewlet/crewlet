package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/tools"
)

// THE PROBE JUDGES UNDER THE LEAST WINDOW THE CHAIN IS PINNED TO: the launch picks
// its member only as it launches, so a continuation's telling is judged under the
// least window the engine pins any of the chain's members to, Known only where
// every one's model is. A harness that keeps its model's own window is no part of
// it, and a chain of no other has none.
//
// Mutation: take the first member's window, or count a harness that keeps its
// own in, and a case goes red.
func TestTheProbeJudgesUnderTheLeastWindowTheChainIsPinnedTo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		members []chainMember
		want    sandbox.ExecutorWindow
	}{
		"gpt-6.2-sol, then gpt-6-sol": {members: []chainMember{
			{key: "a", agent: "codex", model: "gpt-6.2-sol"},
			{key: "b", agent: "codex", model: "gpt-6-sol"}},
			want: sandbox.ExecutorWindow{Tokens: 272_000, Known: true}},
		"harnesses that keep their own, then gpt-6.2-sol": {members: []chainMember{
			{key: "cc", agent: "claude-code", model: "claude-haiku-4-5"},
			{key: "oc", agent: "opencode", model: "anthropic/claude-sonnet-5"},
			{key: "a", agent: "codex", model: "gpt-6.2-sol"}},
			want: sandbox.ExecutorWindow{Tokens: 500_000, Known: true}},
		"a model this build does not know": {members: []chainMember{
			{key: "a", agent: "codex", model: "gpt-6.2-sol"},
			{key: "b", agent: "codex", model: "gpt-golden"}},
			want: sandbox.ExecutorWindow{Tokens: 500_000}},
		"none pinned": {members: []chainMember{{key: "a", agent: "claude-code", model: "opus"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := chainCompany(t, tc.members...)
			e, _ := launchRigRestoring(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
				Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
			}), &keptLog{rows: map[string]executordomain.Session{}, archives: map[string][]byte{}})
			if got := launcherOn(e, c, seat, "t1").continuationWindow(); !sameWindow(got, tc.want) {
				t.Errorf("the probe's window is %+v, want %+v", got, tc.want)
			}
		})
	}
}

// EVERY BASIS THE PROBE ANSWERS CARRIES THE WINDOW, whatever branch answered it:
// the in-place path is judged by it where no kept session is continued; and a
// node with no sandbox runtime answers an unknown window, never a panic on the
// manager it does not have.
//
// Mutation: set the window on the kept branch alone, or ask a chain with no
// manager, and a case goes red.
func TestEveryBasisTheProbeAnswersCarriesTheWindow(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t, chainMember{key: "api", agent: "claude-code", model: "claude-golden"},
		chainMember{key: "cx", agent: "codex", model: "gpt-6-sol"})
	pinned := sandbox.ExecutorWindow{Tokens: 272_000, Known: true}
	noRuntime := launcherOn(&Engine{}, c, seat, "t1").ProbeSession(t.Context())
	if noRuntime.Window != (sandbox.ExecutorWindow{}) || noRuntime.NotContinued != nil {
		t.Errorf("a node with no sandbox runtime answers %+v, want an unknown window and no verdict: "+
			"nothing there could be continued", noRuntime)
	}
	k := newKeptLaunchOn(t, c, seat, 40000, 0, 0, nil, keptCutOff)
	if got := k.l.ProbeSession(k.ctx); !got.Continues() || !sameWindow(got.Window, pinned) ||
		got.Traits[executor.ClaudeCodeName].FirstRequest != harnessprofile.FirstRequestBox {
		t.Errorf("the kept branch answers %+v, want the chain's window", got)
	}
	nothingKept := launcherOn(k.e, k.l.company, k.l.seat, "t-nothing-kept")
	if got := nothingKept.ProbeSession(k.ctx); got.Continues() || !sameWindow(got.Window, pinned) ||
		got.Traits[executor.CodexName].FirstRequest != harnessprofile.FirstRequestWindow {
		t.Errorf("a turn that kept nothing answers %+v, want the chain's window beside why", got)
	}
}

// A PROBE OF A CAPTURE PASSES ITS COUNT: what the capture's take counted its
// archive at is what the kept path's first request is judged by.
//
// Mutation: leave the count off the basis, and this goes red.
func TestAProbeOfACapturePassesItsCount(t *testing.T) {
	t.Parallel()
	count := &sandbox.ResumedCount{Tokens: 42_000, Window: 200_000, Restart: new("u-1")}
	k := newKeptLaunchCounted(t, 40000, 0, 0, count)
	got := k.l.ProbeSession(k.ctx).Count
	if got == nil || got.Tokens != count.Tokens || got.Window != count.Window || got.Restart == nil ||
		*got.Restart != "u-1" {
		t.Errorf("the probe passes the count %+v, want the capture's %+v", got, count)
	}
}

// A RESUME CARRIES THE JOB'S COUNT AND ITS RESTART BASIS off the job's own record:
// what its collection counted the copy in its box at, and the restart its launch
// handed it, a thread that restarts nowhere where its box said it started a
// session of its own.
//
// Mutation: drop either off the resume, and a case goes red.
func TestRunnerResumeCarriesTheJobsCount(t *testing.T) {
	t.Parallel()
	count := &sandbox.ResumedCount{Tokens: 42_000, Restart: new("u-9")}
	got := runnerResume(resumeInput{Run: sandbox.PendingRun{Launch: sandbox.LaunchRecord{ResumedCount: count,
		BasisRestart: new("u-1")}}}, nil, nil, nil)
	if got.Count != count || got.BasisRestart == nil || *got.BasisRestart != "u-1" {
		t.Errorf("the resume carries the count %+v and the basis %v, want the record's", got.Count, got.BasisRestart)
	}
	fresh := runnerResume(resumeInput{Run: sandbox.PendingRun{Launch: sandbox.LaunchRecord{
		BasisRestart: new("u-1"), SessionStart: sandbox.SessionStartFresh}}}, nil, nil, nil)
	if fresh.BasisRestart == nil || *fresh.BasisRestart != "" {
		t.Errorf("a job whose box started a session of its own carries the basis %v, want none restarted",
			fresh.BasisRestart)
	}
}

// probingRecorder is a [relaunchRecorder] that answers the probe with basis,
// carrying every harness's traits where basis names none, as the engine's
// launcher sets them on every basis it answers ([sessionTraits]).
type probingRecorder struct {
	relaunchRecorder
	basis runner.SessionBasis
}

func (p *probingRecorder) ProbeSession(context.Context) runner.SessionBasis {
	basis := p.basis
	if basis.Traits == nil {
		basis.Traits = sessionTraits()
	}
	return basis
}

// firstRequestCounts are the counts a job's end or a capture's take reads, and
// whether the session each was read of is told as one that may compact with no
// telling beside it: only one no box's point can prove whole, a count with no
// bound.
var firstRequestCounts = map[string]struct {
	count    *sandbox.ResumedCount
	compacts bool
}{
	"counted whole": {count: &sandbox.ResumedCount{Tokens: 160_000, Restart: new("")}},
	"no bound read": {count: &sandbox.ResumedCount{Mark: sandbox.CountMedia, Restart: new("")}, compacts: true},
}

// AN IN-BOX CONTINUATION IS JUDGED BY ITS COLLECTION'S COUNT, end to end from the
// job's record: a copy whose harness ended its own run, counted whole, is handed
// its launch with that count and the telling of a session that may be a summary
// beside the held one, for the launch's box to judge; its twin whose collection
// read no bound is told as one that may compact alone, which only the record's
// count reaching the runner tells apart.
//
// Mutation: drop the record's count on its way to the runner, and the copy
// counted whole is told as one that may compact.
func TestAnInBoxContinuationIsJudgedByItsCollectionsCount(t *testing.T) {
	t.Parallel()
	for name, tc := range firstRequestCounts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := executorCompany(t)
			recorder := &probingRecorder{}
			r, err := c.RunnerFor(t.Context(), seat.Handle(), tools.NewRegistry(), RunnerInput{Fleet: fleettime.New(nil, nil),
				Task: "fix the failing test", Reply: turn.ToolReply(""), Launcher: recorder,
				Sessions: testSessions(t),
				Resume: runnerResume(resumeInput{
					Run: sandbox.PendingRun{Harness: executor.ClaudeCodeName, Launch: sandbox.LaunchRecord{
						HarnessEnd: sandbox.HarnessEndOwnRun, BasisRestart: new(""), ResumedCount: tc.count}},
					State: execstate.State{Version: execstate.Version, Round: 1},
					Asked: &sandbox.AskedRun{Question: "which branch?", Answer: "use main", By: "founder",
						SessionID: "sess-ask", BoxKept: true}}, nil, nil, nil),
				Turn: runner.Turn{RunID: "t1", Context: &turnctx.Turn{RunID: "t1", Seat: seat, Org: c.Org}},
			})
			if err != nil {
				t.Fatalf("RunnerFor: %v", err)
			}
			_, _, _ = r.Resume(t.Context(), nil)
			handed := recorder.handed()
			if handed == nil || handed.Continue == nil {
				t.Fatalf("the relaunch continues no copy in its job's box: %+v", handed)
			}
			copied := handed.Continue
			if got := strings.Contains(copied.Brief, prompts.MayCompactSession); got != tc.compacts {
				t.Errorf("the copy is told it may compact %v, want %v:\n%s", got, tc.compacts, copied.Brief)
			}
			if !tc.compacts && (copied.Summarized == "" || copied.Count == nil || copied.Count.Tokens != tc.count.Tokens) {
				t.Errorf("the launch is handed the count %+v with %q beside, want the record's %+v and a telling of a "+
					"session that may be a summary", copied.Count, copied.Summarized, tc.count)
			}
		})
	}
}

// A CAPTURED SESSION IS JUDGED BY ITS CAPTURE'S COUNT, end to end from the
// capture's stamp through the probe: a kept capture its harness took whole and
// its take counted is handed its launch with that count and the telling of a
// session that may be a summary beside the held one, for the launch's box to
// judge; its twin whose take read no bound is told as one that may compact
// alone, which only the stamp's count reaching the runner through the probe
// tells apart. The copy in the job's box is counted far below in both, as the
// read that collected the job recorded it on the job's record, since a capture
// taken whole is judged by the worse of the two.
//
// Mutation: leave the stamp's count off the probe's basis, or hand the launch
// the copy's in place of the worse, and the capture counted whole goes red.
func TestACapturedSessionIsJudgedByItsCapturesCount(t *testing.T) {
	t.Parallel()
	for name, tc := range firstRequestCounts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, seat := executorCompany(t)
			k := newKeptLaunchOn(t, c, seat, 40000, 0, 0, tc.count, keptEnded)
			pending := k.e.sandbox.Load().pending
			row, _, err := pending.Get(k.ctx, "t1")
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if ok, err := pending.MarkHarnessEnd(k.ctx, "t1", row.LaunchID, sandbox.EndRead{
				End: sandbox.HarnessEndOwnRun, Count: &sandbox.ResumedCount{Tokens: 10_000, Restart: new("")},
			}); err != nil || !ok {
				t.Fatalf("recording the job's own copy's count: %v, %v", ok, err)
			}
			if row, _, err = pending.Get(k.ctx, "t1"); err != nil {
				t.Fatalf("Get: %v", err)
			}
			recorder := &probingRecorder{basis: k.l.ProbeSession(k.ctx)}
			r, err := c.RunnerFor(k.ctx, seat.Handle(), tools.NewRegistry(), RunnerInput{Fleet: fleettime.New(nil, nil),
				Task: "fix the failing test", Reply: turn.ToolReply(""), Launcher: recorder,
				Sessions: testSessions(t),
				Resume: runnerResume(resumeInput{Run: row, State: execstate.State{Version: execstate.Version, Round: 1},
					Asked: &sandbox.AskedRun{Question: "which branch?", Answer: "use main", By: "founder",
						SessionID: "s-1", BoxKept: true}}, nil, nil, nil),
				Turn: runner.Turn{RunID: "t1", Context: k.l.turn},
			})
			if err != nil {
				t.Fatalf("RunnerFor: %v", err)
			}
			_, _, _ = r.Resume(k.ctx, nil)
			handed := recorder.handed()
			if handed == nil || handed.Session == nil {
				t.Fatalf("the relaunch continues no kept session: %+v", handed)
			}
			kept := handed.Session
			if got := strings.Contains(kept.Replaced, prompts.MayCompactSession); got != tc.compacts {
				t.Errorf("the capture is told it may compact %v, want %v:\n%s", got, tc.compacts, kept.Replaced)
			}
			if !tc.compacts && (kept.Summarized == nil || kept.Count == nil || kept.Count.Tokens != tc.count.Tokens) {
				t.Errorf("the launch is handed the count %+v with %+v beside, want the capture's %+v and a telling of "+
					"a session that may be a summary", kept.Count, kept.Summarized, tc.count)
			}
		})
	}
}

// sameWindow reports whether a and b are the same window, equally known: what a
// case states of a window, not its runner's headroom.
func sameWindow(a, b sandbox.ExecutorWindow) bool { return a.Tokens == b.Tokens && a.Known == b.Known }
