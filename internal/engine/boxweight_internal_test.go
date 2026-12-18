package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A LAUNCH IS WEIGHED AT THE SESSION IT RESUMES, against the node's box
// line: its harness's curve at the session's counted plaintext, else its
// one-turn base. A counted session heavier than the line is not continued
// (node_memory); an uncounted one weighs the most its harness resumes, held
// to the line, never dropped. A cell holding none of the node's memory, or a
// node keeping no line, weighs nothing. Claude Code's curve (MiB): 216 at
// none, 514 at 16 MiB, 2,737 at 256, with a direct job's supervisor beside it;
// the line is 2 GiB.
//
// Mutations, each red: weigh at the base alone, drop an uncounted session,
// keep a session heavier than the line, hold no weight to the line, weigh
// a kubernetes box, or weigh a direct run without its supervisor.
func TestALaunchIsWeighedAtTheSessionItResumes(t *testing.T) {
	t.Parallel()
	const line = 2 << 30
	bare, _ := executor.ResidentPeakOf(executor.ClaudeCodeName)
	base, resumed := bare.Base()+sandbox.JobMemory(sandbox.Direct), 514<<20+sandbox.JobMemory(sandbox.Direct)
	member := harnessProvider(t, chainMember{key: "head", agent: executor.ClaudeCodeName,
		model: "claude-opus-5-5", fleet: true})
	kept := func(plain int64) *runner.SessionContinuation {
		return &runner.SessionContinuation{Brief: "carry on", Basis: runner.SessionBasis{
			LaunchSeq: 1, CaptureSeq: 1, SessionID: "s-kept", Harness: member.Harness(), PlainBytes: plain}}
	}
	inPlace := func(plain int64) *runner.Continuation {
		return &runner.Continuation{SessionID: "s-copy", Brief: "carry on", PlainBytes: plain}
	}
	for name, tc := range map[string]struct {
		noLine   bool
		cell     sandbox.Placement
		session  *runner.SessionContinuation
		copy     *runner.Continuation
		weight   int64
		keptKept bool
		copyKept bool
		lost     executorkeep.Loss
	}{
		"no session":                   {cell: sandbox.Direct, weight: base},
		"a container sharing the host": {cell: sandbox.Container, weight: bare.Base()},
		"a small kept session": {cell: sandbox.Direct, session: kept(16 << 20), weight: resumed,
			keptKept: true},
		"an uncounted kept session": {cell: sandbox.Direct, session: kept(0), weight: line, keptKept: true},
		"a kept session heavier than the line": {cell: sandbox.Direct, session: kept(200 << 20),
			weight: base, lost: executorkeep.LossNodeMemory},
		"a heavy copy beside a small kept session": {cell: sandbox.Direct, session: kept(16 << 20),
			copy: inPlace(200 << 20), weight: resumed, keptKept: true},
		"a small copy": {cell: sandbox.Direct, copy: inPlace(16 << 20), weight: resumed, copyKept: true},
		"a heavy copy alone": {cell: sandbox.Direct, copy: inPlace(200 << 20), weight: base,
			lost: executorkeep.LossNodeMemory},
		"a kubernetes box": {cell: sandbox.Kubernetes, session: kept(200 << 20), keptKept: true},
		"a node keeping no line": {noLine: true, cell: sandbox.Direct, session: kept(200 << 20),
			keptKept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{}
			if !tc.noLine {
				e.boxMemory.Store(&boxMemory{line: line})
			}
			seat := &org.Role{Name: "Engineer", DeclaredHandle: "swe"}
			l := &agentLauncher{engine: e, seat: seat, turn: &turnctx.Turn{RunID: "run-1", Seat: seat}}
			company := &config.Company{Providers: config.Providers{
				Sandbox: &config.SandboxProvider{Local: &config.LocalSandbox{}}}}
			req := runner.AgentRunRequest{Session: tc.session, Continue: tc.copy}
			req = l.tooHeavy(t.Context(), req, company, member, tc.cell, true)
			if got := l.boxWeight(req, company, member, tc.cell, true); got != tc.weight {
				t.Errorf("weighed %d MiB, want %d MiB", got>>20, tc.weight>>20)
			}
			if (req.Session != nil) != tc.keptKept {
				t.Errorf("the kept session is offered: %v, want %v", req.Session != nil, tc.keptKept)
			}
			if copyKept := req.Continue != nil && req.Continue.SessionID != ""; copyKept != tc.copyKept {
				t.Errorf("the copy is offered: %v, want %v", copyKept, tc.copyKept)
			}
			var lost executorkeep.Loss
			if req.NotContinued != nil {
				lost = req.NotContinued.Loss
			}
			if lost != tc.lost {
				t.Errorf("the launch says %q, want %q", lost, tc.lost)
			}
		})
	}
}
