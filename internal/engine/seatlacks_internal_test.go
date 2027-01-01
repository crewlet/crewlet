package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// lacksNode is a node with a company in force whose one agent runs in a container, on a model whose
// program and sign-in are files of it.
type lacksNode struct {
	*Engine
	company *Company

	// state is where the model's harness keeps what is its own, its login among it.
	state, program, login string

	// daemon is whether a container starts on it, and failed how many probes in a row have found
	// that none does.
	daemon atomic.Bool
	failed atomic.Int64
}

// newLacksNode is one that has all its company's agent needs. Its loop is started by [lacksNode.starts].
func newLacksNode(t *testing.T) *lacksNode {
	t.Helper()
	dir := t.TempDir()
	m := &lacksNode{Engine: &Engine{}, state: filepath.Join(dir, "state"), program: filepath.Join(dir, "bin", "claude")}
	m.login = filepath.Join(m.state, "claude-code", "credentials", ".credentials.json")
	m.daemon.Store(true)
	m.company = m.companyOn(t, m.program)
	m.installs(t)
	m.signsIn(t)
	m.runners.probe = func(context.Context) *coord.RunnerStatus {
		if m.daemon.Load() {
			m.failed.Store(0)
			return &coord.RunnerStatus{Container: coord.RunnerCell{State: coord.RunnerReady}}
		}
		m.failed.Add(1)
		return &coord.RunnerStatus{Container: coord.RunnerCell{State: coord.RunnerNotReady}}
	}
	m.epoch.current.Store(m.company)
	return m
}

// companyOn is a company whose agent runs its model with program, as the company in force has it.
func (m *lacksNode) companyOn(t *testing.T, program string) *Company {
	t.Helper()
	c := companyFor(t, fmt.Sprintf(`
name: Acme
providers:
  sandbox: {local: {image: registry.example.com/coding:1}, default_run_in: container}
  llm:
    plan: {harness: claude-code, model: claude-sonnet-5, state_dir: %s, overrides: {binary: %s}}
roles:
  - {name: Dev, handle: dev, llm: plan}
`, m.state, program))
	return atWorkOn(m.Engine, c)
}

func (m *lacksNode) starts(t *testing.T) {
	t.Helper()
	m.startRunnerProbe(t.Context())
	t.Cleanup(m.stopRunnerProbe)
	synctest.Wait()
}

func (m *lacksNode) installs(t *testing.T) { putFile(t, m.program, "#!/bin/sh\n", 0o700) }

func (m *lacksNode) signsIn(t *testing.T) {
	putFile(t, m.login, `{"claudeAiOauth":{"accessToken":"a","refreshToken":"b"}}`, 0o600)
}

func putFile(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func dropFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// says fails the case unless the node says it lacks exactly those, in order.
func (m *lacksNode) says(t *testing.T, when string, want ...placement.Thing) {
	t.Helper()
	synctest.Wait()
	if got := m.seatLacks(); !slices.Equal(got, want) {
		t.Errorf("%s the node says it lacks %v, want %v", when, got, want)
	}
}

// A NODE SAYS WHAT ITS MACHINE IS WITHOUT OF WHAT THE AGENTS NEED, from its first reading on, and no more
// once it is there: soon, whatever it is, as a person who puts it right waits for it.
//
// Mutations, each red: say nothing at the first reading, as if all had been there; look only where the
// cells are probed; go by the probe before; probe a cell that an agent waits for no sooner than another.
func TestANodeSaysWhatItsMachineIsWithout(t *testing.T) {
	t.Parallel()
	all := newLacksNode(t)
	none := newLacksNode(t)
	none.daemon.Store(false)
	dropFile(t, none.program)
	dropFile(t, none.login)
	program := placement.ProgramThing.Named(none.program)
	synctest.Test(t, func(t *testing.T) {
		all.starts(t)
		all.says(t, "with all of it")
	})
	synctest.Test(t, func(t *testing.T) {
		none.starts(t)
		none.says(t, "with none of it", "cell:container", program, "sign-in:plan")
		none.daemon.Store(true)
		time.Sleep(lacksInterval)
		none.says(t, "once a container starts", program, "sign-in:plan")
		none.installs(t)
		time.Sleep(lacksInterval)
		none.says(t, "once the program is there", "sign-in:plan")
		none.signsIn(t)
		time.Sleep(lacksInterval)
		none.says(t, "once somebody has signed it in")
	})
}

// WHAT IS MISSED FOR A MOMENT MOVES NO AGENT: a harness that replaces itself, a daemon that restarts. The
// node says it lacks a thing once that has been missing for [goneAfter], a cell once two probes in a row
// have found no box to start in it, and that it has it again at the next reading that finds it.
//
// Mutations, each red: say it at the first reading that misses it; keep saying so once it is back; count
// from when it was first asked for; give a cell as long as one probe takes to come; probe at every reading,
// whether or not an agent waits.
func TestWhatIsMissedForAMomentMovesNoAgent(t *testing.T) {
	t.Parallel()
	m := newLacksNode(t)
	program := placement.ProgramThing.Named(m.program)
	synctest.Test(t, func(t *testing.T) {
		m.starts(t)
		for range 2 {
			time.Sleep(time.Hour)
			m.says(t, "with all of it")
			dropFile(t, m.program)
			time.Sleep(goneAfter - lacksInterval)
			m.says(t, "just before the program counts as gone")
			time.Sleep(lacksInterval)
			m.says(t, "once it is gone", program)
			m.installs(t)
			time.Sleep(lacksInterval)
			m.says(t, "with the program back")

			m.daemon.Store(false)
			for m.failed.Load() < 2 {
				m.says(t, "before a second probe has found no container")
				time.Sleep(lacksInterval)
				synctest.Wait()
			}
			time.Sleep(runnerProbeInterval)
			m.says(t, "once it has", "cell:container")
			m.daemon.Store(true)
			time.Sleep(lacksInterval)
			m.says(t, "with the daemon back")
		}
	})
}

// NO AGENT IS TAKEN ON A COMPANY WHOSE NEEDS WERE NOT LOOKED UP HERE: none before the first reading, and
// none of a company that has just come into force, of which every claim that waited is asked for as soon
// as they were.
//
// Mutations, each red: admit before a reading; admit on the reading of the company before; leave out the
// nudge, and the claims wait for the host's next pass.
func TestNoAgentIsTakenBeforeTheMachineIsRead(t *testing.T) {
	t.Parallel()
	m := newLacksNode(t)
	elsewhere := filepath.Join(t.TempDir(), "claude")
	next := m.companyOn(t, elsewhere)
	synctest.Test(t, func(t *testing.T) {
		m.claims = newGateWatch(m.admitsSeats)
		host := &countingHost{}
		watch, stop := context.WithCancel(t.Context())
		defer stop()
		go m.claims.run(watch, host, nil)
		admits := func(when string, want bool, asks int64) {
			t.Helper()
			if got := m.claims.gate(t.Context()); got != want {
				t.Errorf("%s a claim is admitted %v, want %v", when, got, want)
			}
			synctest.Wait()
			if got := host.asks.Load(); got != asks {
				t.Errorf("%s the host was asked for %d pass(es), want %d", when, got, asks)
			}
		}
		admits("before any reading", false, 0)
		m.starts(t)
		admits("once the machine is read", true, 1)

		m.epoch.current.Store(next)
		admits("with another company in force", false, 1)
		m.kickRunnerProbe()
		synctest.Wait()
		admits("once the machine is read for it", true, 2)
		m.says(t, "with that company in force", placement.ProgramThing.Named(elsewhere))
	})
}

// A NODE THAT RUNS NO SEATS LACKS NOTHING: what it is without is nobody's loss, and no gate of it waits for
// a reading that it has no use for.
//
// Mutations, each red: have it say what is missing; take no reading of it at all.
func TestANodeWithoutSeatsLacksNothing(t *testing.T) {
	t.Parallel()
	m := newLacksNode(t)
	m.profile.Roles = placement.Roles(placement.RoleIngress)
	dropFile(t, m.program)
	synctest.Test(t, func(t *testing.T) {
		m.starts(t)
		m.says(t, "with the program missing")
		if !m.admitsSeats(t.Context()) {
			t.Error("its claim gate waits for a reading of its machine")
		}
	})
}

// AN AGENT WAITS FOR A NODE THAT HAS ITS HARNESS, and is taken once it is there. Meanwhile the node says in
// its row what it is without and runs the agents that have all they need.
//
// Mutations, each red: give the node nothing to say of what it lacks; leave the needs out of the seats that
// placement reads, or out of the company that comes into force.
func TestAnAgentWaitsForANodeWithItsHarness(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "claude")
	e := sandboxNode(t, parseCompany(t, fmt.Sprintf(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    here: {harness: claude-code, model: claude-sonnet-5, auth: {mode: api-key, api_key: a-key}}
    gone: {harness: claude-code, model: claude-sonnet-5, auth: {mode: api-key, api_key: a-key}, overrides: {binary: %s}}
roles:
  - {name: Dev, handle: dev, llm: here}
  - {name: Ops, handle: ops, llm: gone}
`, program)))
	stands := func(when string, unplaceable []string, lacks []placement.Thing) {
		t.Helper()
		var last seat.SweepResult
		var row placement.NodeProfile
		defer func() {
			if t.Failed() {
				t.Logf("%s its last pass was %+v, and its row lacks %v", when, last, row.Lacks)
			}
		}()
		waitFor(t, when+" every agent that the node can run, and its row", func() bool {
			last, _ = e.node.Host().LastSweep()
			lease := held(t, e.backends.Coord, coord.NodeResource(e.profile.ID))
			if lease == nil {
				return false
			}
			row = placement.FromMeta(e.profile.ID, lease.Meta)
			return last.Held == 2-len(unplaceable) && slices.Equal(last.Unplaceable, unplaceable) &&
				slices.Equal(row.Lacks, lacks)
		})
	}
	stands("without the program", []string{"ops"}, []placement.Thing{placement.ProgramThing.Named(program)})
	putFile(t, program, "#!/bin/sh\n", 0o700)
	e.kickRunnerProbe()
	stands("with the program there", nil, nil)
}

// NO AGENT WAITS FOR A NODE THAT SOMEBODY REMOVED, on any other node: one whose model is signed in nowhere, and
// which the removed one had last, starts as soon as this node has read of it.
//
// Mutations, each red: tell the seats' host nothing of who was removed; keep that to the node that sees to the
// removals.
func TestAnAgentIsTakenOnceTheNodeItWaitsForIsRemoved(t *testing.T) {
	t.Parallel()
	e := newSandboxNode(t, parseCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    signed: {harness: claude-code, model: claude-sonnet-5, auth: {mode: api-key, api_key: a-key}}
    unsigned: {harness: claude-code, model: claude-sonnet-5}
roles:
  - {name: Dev, handle: dev, llm: signed}
  - {name: Ops, handle: ops, llm: unsigned}
`))
	ops := coord.SeatResource(seatOf("ops"))
	was, _, err := e.backends.Coord.TryAcquire(t.Context(), ops, coord.AcquireOptions{Owner: "node-b:1", Preferred: "node-b",
		TTL: seat.SeatLeaseTTL, Ungated: true})
	if err != nil || was == nil {
		t.Fatalf("give ops to node-b: %v", err)
	}
	if _, err = e.backends.Coord.Release(t.Context(), ops, was.Owner, was.Epoch); err != nil {
		t.Fatal(err)
	}
	if err = e.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitHeld(t, e, "dev")
	if lease := held(t, e.backends.Coord, ops); lease != nil {
		t.Fatalf("ops, whose model nothing signs in, was taken by %s, want it to wait for node-b", lease.Owner)
	}
	asksFor(t, e.backends.Fleet, nil, "node-b")
	waitHeld(t, e, "ops")
}

// WHAT A RUN IN A DIRECT BOX FINDS IS ASKED OF A LOGIN SHELL OF ITS KIND, which runs the host's profile: once
// for each probe of the cells, never at every reading, and only where some agent's work runs in such a box.
//
// Mutations, each red: ask at every reading; go by the first answer for ever; ask where no agent has one.
func TestWhatARunFindsIsAskedOnceAProbe(t *testing.T) {
	t.Parallel()
	m := newLacksNode(t)
	m.readLacks(t.Context(), m.company)
	if m.lacks.path != nil {
		t.Errorf("for agents that all work in containers a shell was asked: %q", *m.lacks.path)
	}
	direct := companyFor(t, `
name: Acme
providers:
  sandbox: {local: {}, default_run_in: direct}
  llm:
    plan: {harness: claude-code, model: claude-sonnet-5}
roles:
  - {name: Dev, handle: dev, llm: plan}
`)
	m.readLacks(t.Context(), atWorkOn(m.Engine, direct))
	asked := m.lacks.path
	if asked == nil || !strings.HasSuffix(*asked, os.Getenv("PATH")) {
		t.Fatalf("for an agent that works on the host a shell says %v, want the engine's PATH behind its own", asked)
	}
	m.readLacks(t.Context(), direct)
	if m.lacks.path != asked {
		t.Error("the next reading asked it again")
	}
	m.epoch.current.Store(direct)
	before := m.lacks.latest.Load()
	m.startRunnerProbe(t.Context())
	waitFor(t, "the reading after a probe", func() bool { return m.lacks.latest.Load() != before })
	m.stopRunnerProbe()
	if m.lacks.path == asked {
		t.Error("the reading after a probe goes by what the shell said before it")
	}
}

// A PROGRAM IS FOUND AS THE SHELL OF A RUN FINDS IT: in an absolute directory of its PATH, never in one
// that depends on where the run stands, and a path as it is.
//
// Mutations, each red: look in a relative directory; find a file that nobody may run; go by the engine's
// own PATH where the shell's is known.
func TestAProgramIsFoundAsARunsShellFindsIt(t *testing.T) {
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "bin", "there"), "#!/bin/sh\n", 0o700)
	putFile(t, filepath.Join(dir, "bin", "unrunnable"), "#!/bin/sh\n", 0o600)
	putFile(t, filepath.Join(dir, "own", "engines"), "#!/bin/sh\n", 0o700)
	t.Chdir(dir)
	t.Setenv("PATH", filepath.Join(dir, "own"))
	bin := filepath.Join(dir, "bin")
	for _, tc := range []struct {
		path  []string
		name  string
		found bool
	}{
		{[]string{"/nowhere", bin}, "there", true},
		{[]string{"/nowhere", bin}, "unrunnable", false},
		{[]string{"/nowhere"}, "there", false},
		{[]string{"bin", "."}, "there", false},
		{[]string{bin}, "engines", false},
		{nil, "engines", true},
		{[]string{"/nowhere"}, filepath.Join(bin, "there"), true},
		{[]string{bin}, filepath.Join(dir, "there"), false},
	} {
		path := strings.Join(tc.path, string(filepath.ListSeparator))
		if got := onPath(path, tc.name); got != tc.found {
			t.Errorf("on %q %s is found %v, want %v", path, tc.name, got, tc.found)
		}
	}
}
