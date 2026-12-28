package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// keptSession and copiedSession are the sessions a launch may offer its run, each of
// plain bytes of text: the one kept from the turn's last run, and the one still in
// its box.
func keptSession(harness string, plain int64) *runner.SessionContinuation {
	return &runner.SessionContinuation{Brief: "carry on", Basis: runner.SessionBasis{
		LaunchSeq: 1, CaptureSeq: 1, SessionID: "s-kept", Harness: harness, PlainBytes: plain}}
}

func copiedSession(plain int64) *runner.Continuation {
	return &runner.Continuation{SessionID: "s-copy", Brief: "carry on", PlainBytes: plain}
}

// A RUN IS GIVEN THE MEMORY OF THE SESSION IT RESUMES, within the node's room and its
// container's own limit: its harness's curve at the session's counted plaintext, else
// its one-turn base. A counted session whose run would need more than it may ever have
// here is not continued (node_memory); an uncounted one is given the most its harness
// resumes, held to that, never dropped. A box off the node's machine, or a node
// keeping no room, is given none. The memory is the measured curve's own, at no session
// and at its point of 16 MiB, with a direct job's supervisor beside it; the room is
// 2 GiB, which a session of 200 MiB is past, and nothing is known of the agent's last runs.
//
// Mutations, each red: give the base alone; drop an uncounted session; keep a session
// past the room, or past its container's limit; give a run more than either; give a
// kubernetes box any; or leave a direct run's supervisor out.
func TestARunIsGivenTheMemoryOfTheSessionItResumes(t *testing.T) {
	t.Parallel()
	const has, mib = 2 << 30, int64(1) << 20
	bare, _ := executor.ResidentPeakOf(executor.ClaudeCodeName)
	at16 := bare.Points[1]
	if at16.Session != 16*mib {
		t.Fatalf("the curve's second point is of %d bytes, want 16 MiB", at16.Session)
	}
	base, resumed := bare.Base()+sandbox.JobMemory(sandbox.Direct), at16.Resident+sandbox.JobMemory(sandbox.Direct)
	limit := func(bytes int64) string { return fmt.Sprintf("%dm", bytes/mib) }
	member := harnessProvider(t, chainMember{key: "head", agent: executor.ClaudeCodeName,
		model: "claude-opus-5-5", fleet: true})
	kept := func(plain int64) *runner.SessionContinuation { return keptSession(member.Harness(), plain) }
	for name, tc := range map[string]struct {
		noRoom   bool
		cell     sandbox.Placement
		runArgs  []string
		session  *runner.SessionContinuation
		copy     *runner.Continuation
		memory   int64
		keptKept bool
		copyKept bool
		lost     executorkeep.Loss
	}{
		"no session":           {cell: sandbox.Direct, memory: base},
		"a container":          {cell: sandbox.Container, memory: bare.Base()},
		"a small kept session": {cell: sandbox.Direct, session: kept(16 * mib), memory: resumed, keptKept: true},
		"an uncounted kept session": {cell: sandbox.Direct, session: kept(0), memory: has,
			keptKept: true},
		"a kept session past the room": {cell: sandbox.Direct, session: kept(200 * mib),
			memory: base, lost: executorkeep.LossNodeMemory},
		"a heavy copy beside a small kept session": {cell: sandbox.Direct, session: kept(16 * mib),
			copy: copiedSession(200 * mib), memory: resumed, keptKept: true},
		"a small copy": {cell: sandbox.Direct, copy: copiedSession(16 * mib), memory: resumed, copyKept: true},
		"a heavy copy alone": {cell: sandbox.Direct, copy: copiedSession(200 * mib), memory: base,
			lost: executorkeep.LossNodeMemory},
		"a container that holds its session": {cell: sandbox.Container, runArgs: []string{"--memory", limit(at16.Resident)},
			session: kept(16 * mib), memory: at16.Resident, keptKept: true},
		"a kept session past its container's limit": {cell: sandbox.Container,
			runArgs: []string{"--memory", limit(at16.Resident - mib)},
			session: kept(16 * mib), memory: bare.Base(), lost: executorkeep.LossNodeMemory},
		"a container held to less than one turn": {cell: sandbox.Container,
			runArgs: []string{"-m", limit(bare.Base() - mib)}, memory: bare.Base() - mib},
		"an uncounted session in a container": {cell: sandbox.Container, runArgs: []string{"--memory=1g"},
			session: kept(0), memory: 1 << 30, keptKept: true},
		"a direct run beside a container's limit": {cell: sandbox.Direct,
			runArgs: []string{"--memory", limit(at16.Resident - mib)},
			session: kept(16 * mib), memory: resumed, keptKept: true},
		"a kubernetes box":       {cell: sandbox.Kubernetes, session: kept(200 * mib), keptKept: true},
		"a node keeping no room": {noRoom: true, cell: sandbox.Direct, session: kept(200 * mib), keptKept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{}
			if !tc.noRoom {
				e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: has, CPU: 4000}})
			}
			seat := &org.Role{Name: "Engineer", DeclaredHandle: "swe"}
			l := &agentLauncher{engine: e, seat: seat, turn: &turnctx.Turn{RunID: "run-1", Seat: seat}}
			company := &Company{Config: &config.Company{Providers: config.Providers{
				Sandbox: &config.SandboxProvider{Local: &config.LocalSandbox{RunArgs: tc.runArgs}}}}}
			req := runner.AgentRunRequest{Session: tc.session, Continue: tc.copy}
			req = l.tooHeavy(t.Context(), req, company.Config, member, tc.cell, true)
			want := sandbox.BoxRoom{Memory: tc.memory}
			if tc.memory > 0 {
				want.CPU = firstRunCPU
			}
			if got := l.needs(t.Context(), req, company, member, tc.cell, true); got != want {
				t.Errorf("given %d MiB and %d millicores, want %d MiB and %d", got.Memory>>20, got.CPU,
					want.Memory>>20, want.CPU)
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

// unreadUses is a coordination store that answers for no seat's last runs.
type unreadUses struct{ wrappedFleet }

func (unreadUses) SeatBoxUse(context.Context, uuid.UUID) (coord.SeatBoxUse, bool, error) {
	return coord.SeatBoxUse{}, false, errors.New("no answer")
}

// A RUN IS GIVEN WHAT ITS AGENT'S LAST RUNS USED: the most memory any of them held,
// with everything they started, where that is more than its harness takes for the
// session it resumes, and the processors they used on average. Both within the node's
// room, so an agent whose runs outgrew it still starts, alone. An agent nothing is
// known of, whose runs are too long ago, or whose record the store does not answer
// for is given its harness's own figures.
//
// Mutations, each red: give the harness's figure alone; the last runs' alone; the most
// processors any of them used; past the room; read another seat's runs; or refuse the
// launch where the store does not answer.
func TestARunIsGivenWhatItsAgentsLastRunsUsed(t *testing.T) {
	t.Parallel()
	const mib = int64(1) << 20
	base, _ := executor.ResidentPeakOn(executor.ClaudeCodeName, sandbox.Direct)
	member := harnessProvider(t, chainMember{key: "head", agent: executor.ClaudeCodeName,
		model: "claude-opus-5-5", fleet: true})
	now := time.Now()
	runs := []coord.BoxUse{
		{MemoryMiB: 1500, CPUMillicores: 3900, CPUAverageMillicores: 1500, At: now.Add(-time.Hour)},
		{MemoryMiB: 900, CPUMillicores: 2000, CPUAverageMillicores: 700, At: now},
	}
	for name, tc := range map[string]struct {
		of      string
		used    []coord.BoxUse
		session *runner.SessionContinuation
		unread  bool
		want    sandbox.BoxRoom
	}{
		"its last runs":     {of: "ceo", used: runs, want: sandbox.BoxRoom{Memory: 1500 * mib, CPU: 1100}},
		"nothing known":     {want: sandbox.BoxRoom{Memory: base.Base(), CPU: firstRunCPU}},
		"another agent's":   {of: "swe", used: runs, want: sandbox.BoxRoom{Memory: base.Base(), CPU: firstRunCPU}},
		"the store is away": {of: "ceo", used: runs, unread: true, want: sandbox.BoxRoom{Memory: base.Base(), CPU: firstRunCPU}},
		"runs of last month": {of: "ceo", used: []coord.BoxUse{{MemoryMiB: 1500, CPUAverageMillicores: 1500,
			At: now.Add(-30 * 24 * time.Hour)}}, want: sandbox.BoxRoom{Memory: base.Base(), CPU: firstRunCPU}},
		"a session heavier than they were": {of: "ceo", used: []coord.BoxUse{{MemoryMiB: 300, CPUAverageMillicores: 90,
			At: now}}, session: keptSession(member.Harness(), 16*mib),
			want: sandbox.BoxRoom{Memory: base.Resuming(16 * mib), CPU: 90}},
		"runs that outgrew the node": {of: "ceo", used: []coord.BoxUse{{MemoryMiB: 9000, CPUAverageMillicores: 9000,
			At: now}}, want: sandbox.BoxRoom{Memory: 4096 * mib, CPU: 4000}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmem.NewFleet()
			company := companyFor(t, "name: Acme\nroles:\n  - name: CEO\n    handle: ceo\n  - name: SWE\n    handle: swe\n")
			if tc.of != "" {
				seat, is := company.Org.AgentIDFor(company.Org.AgentSeatByHandle(tc.of))
				if !is {
					t.Fatalf("the premise: the company has no agent %q", tc.of)
				}
				if err := fleet.PutSeatBoxUse(t.Context(), coord.SeatBoxUse{Seat: seat, Boxes: tc.used}); err != nil {
					t.Fatal(err)
				}
			}
			e := &Engine{backends: &Backends{Fleet: fleet}}
			if tc.unread {
				e.backends.Fleet = unreadUses{fleet}
			}
			e.boxMemory.Store(&boxMemory{room: sandbox.BoxRoom{Memory: 4096 * mib, CPU: 4000}})
			seat := company.Org.AgentSeatByHandle("ceo")
			l := &agentLauncher{engine: e, seat: seat, turn: &turnctx.Turn{RunID: "run-1", Seat: seat}}
			req := runner.AgentRunRequest{Session: tc.session}
			if got := l.needs(t.Context(), req, company, member, sandbox.Direct, true); got != tc.want {
				t.Errorf("given %+v, want %+v", got, tc.want)
			}
		})
	}
}
