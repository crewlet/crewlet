package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// needsDoc is a company whose agent dev is as seat says, on models that run as sandbox says, with a
// colleague beside it that has a tool server of its own where rest gives it one.
func needsDoc(sandbox, seat, rest string) string {
	return fmt.Sprintf(`
name: Acme
providers:
  sandbox: %s
  llm:
    claude: {harness: claude-code, model: claude-sonnet-5}
    codex: {harness: codex, model: gpt-5.2-codex}
    own: {harness: claude-code, model: claude-sonnet-5, overrides: {binary: /opt/wrapped/claude}}
    boxed: {harness: claude-code, model: claude-sonnet-5, run_in: container}
  llm_fleets:
    both: {name: Both, members: [claude, own]}
    apart: {name: Apart, members: [claude, boxed]}
%s
roles:
  - {name: Other, handle: other, llm: claude}
  - name: Dev
    handle: dev
%s
`, sandbox, rest, seat)
}

const (
	onTheHost    = "{local: {}, default_run_in: direct}"
	withAnImage  = "{local: {image: registry.example.com/coding:1}, default_run_in: direct}"
	inContainers = "{local: {image: registry.example.com/coding:1}, default_run_in: container}"
)

// AN AGENT NEEDS WHAT ITS WORK IS CERTAIN TO RUN ON, and nothing it may do without: of its runs and its
// reviews one way each, with the cell and the program of that way's model and its sign-in, and what its
// tool servers start with. Any member of an LLM fleet is a way. A chain's run has one, its first model; its
// calls go on to the next, on a node that has the first's program.
//
// Mutations, each red: give a run its chain's others; take a fleet for a chain, or its first member alone; let
// a call go on without the first's program; ask for the intake's of an agent that takes work on by the
// number; a box's program in a container, or one the box may bring itself; an entry's own binary in its
// box; the entry's sign-in for the run of an agent that signs its model in itself; what an http server, one
// that is off or one that the agent has not starts with; list one need twice.
func TestAnAgentNeedsWhatItsWorkRunsOn(t *testing.T) {
	t.Parallel()
	const servers = `
mcp_servers:
  - {name: files, transport: stdio, command: npx, args: ["-y", "files"], tools: {default: allow}}
  - {name: notes, transport: stdio, command: uvx, enabled: false}
  - {name: wiki, transport: http, url: "https://wiki.example.com/mcp", tools: {default: allow}}
  - {name: theirs, transport: stdio, command: their-server, access: {seats: [other]}}
  - {name: byvar, transport: stdio, command: "${SERVER_HOME}/server"}
`
	for name, tc := range map[string]struct {
		sandbox, seat, rest string
		want                string
	}{
		"a run on the host": {onTheHost, "    llm: claude", "",
			"cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude"},
		"a run in a container": {inContainers, "    llm: claude", "",
			"cell:container sign-in:claude | program:claude sign-in:claude"},
		"runs that are played": {"{fake: true}", "    llm: claude", "",
			"program:claude sign-in:claude"},
		"an entry's own cell": {withAnImage, "    llm: boxed", "",
			"cell:container sign-in:boxed | program:claude sign-in:boxed"},
		"a chain": {onTheHost, "    llm: [claude, codex]", "",
			"cell:direct box-program:claude sign-in:claude | " +
				"program:claude sign-in:claude or program:claude program:codex sign-in:codex"},
		"a fleet": {onTheHost, `    llm: "fleet:both"`, "",
			"cell:direct box-program:claude sign-in:claude or cell:direct box-program:claude sign-in:own | " +
				"program:claude sign-in:claude or program:/opt/wrapped/claude sign-in:own"},
		"a fleet in two cells": {withAnImage, `    llm: "fleet:apart"`, "",
			"cell:direct box-program:claude sign-in:claude or cell:container sign-in:boxed | " +
				"program:claude sign-in:claude or program:claude sign-in:boxed"},
		"a program of the entry's own": {onTheHost, "    llm: own", "",
			"cell:direct box-program:claude sign-in:own | program:/opt/wrapped/claude sign-in:own"},
		"another model for a phase": {onTheHost, "    llm: claude\n    llm_review: codex\n    llm_intake: own", "",
			"cell:direct box-program:claude sign-in:claude | program:codex sign-in:codex"},
		"one that decides what it takes on": {onTheHost,
			"    llm: claude\n    llm_intake: codex\n    sandbox: {concurrency: auto}", "",
			"cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude | program:codex sign-in:codex"},
		"one that decides it on the model it is reviewed on": {onTheHost, "    llm: claude\n    sandbox: {concurrency: auto}", "",
			"cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude"},
		"a box that sets itself up": {onTheHost,
			"    llm: claude\n    sandbox: {setup: [{name: tools, commands: [./install.sh]}]}", "",
			"cell:direct sign-in:claude | program:claude sign-in:claude"},
		"a box with a PATH of its own": {onTheHost, "    llm: claude\n    sandbox: {env: {PATH: /opt/tools}}", "",
			"cell:direct sign-in:claude | program:claude sign-in:claude"},
		"a run signed in by the agent": {onTheHost,
			"    llm: claude\n    llm_review: codex\n    sandbox: {env: {ANTHROPIC_API_KEY: \"${DEV_KEY}\"}}", "",
			"cell:direct box-program:claude | program:codex sign-in:codex"},
		"its tool servers": {onTheHost, "    llm: claude", servers,
			"cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude + program:npx"},
		"a tool server in its box": {onTheHost, "    llm: claude\n    sandbox: {mcp: {servers: [files, wiki]}}", servers,
			"cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude + program:npx"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := companyFor(t, needsDoc(tc.sandbox, tc.seat, tc.rest))
			_, needs := (&Engine{}).seatNeeds(c)
			if got := needsSaid(needs["dev"]); got != tc.want {
				t.Errorf("it needs %q,\nwant          %q", got, tc.want)
			}
		})
	}
}

// needsSaid is needs in one line: each part of the work with its ways, and its tool servers' programs last.
func needsSaid(n placement.Needs) string {
	words := func(things []placement.Thing) string {
		var out []string
		for _, t := range things {
			out = append(out, string(t))
		}
		return strings.Join(out, " ")
	}
	var parts []string
	for _, part := range n.Work {
		var ways []string
		for _, w := range part {
			ways = append(ways, strings.TrimSpace(words(w.In)+" "+string(w.SignIn)))
		}
		parts = append(parts, strings.Join(ways, " or "))
	}
	said := strings.Join(parts, " | ")
	if len(n.Tools) > 0 {
		said += " + " + words(n.Tools)
	}
	return said
}

// workIn and workSignedBy are the needs of an agent whose work runs in thing, or whose one model thing signs in.
func workIn(thing placement.Thing) placement.Needs {
	return placement.Needs{Work: [][]placement.Way{{{In: []placement.Thing{thing}}}}}
}

func workSignedBy(thing placement.Thing) placement.Needs {
	return placement.Needs{Work: [][]placement.Way{{{SignIn: thing}}}}
}

// atWorkOn is c with what its agents' work needs of a node, and e for the node it is on, as an installed
// epoch has them.
func atWorkOn(e *Engine, c *Company) *Company {
	c.work, c.needs = e.seatNeeds(c)
	c.here = e.itself
	return c
}

// EVERY NODE WORKS OUT THE SAME NEEDS OF ONE COMPANY, also where a name resolves on one of them alone: an
// agent that signs its model in with a cloud's key in place of the entry's does so wherever the entry's own
// resolves, and nodes that judged it by the values would hand the agent to and fro. An entry whose
// sign-in is the engine host's own is read by its mode.
//
// Mutations, each red: read the entry's values; read the agent's.
func TestEveryNodeWorksOutTheSameNeeds(t *testing.T) {
	t.Parallel()
	for auth, signs := range map[string]struct{ entry, agent string }{
		"env": {entry: `env: {CLAUDE_CODE_USE_BEDROCK: "${USE_BEDROCK}", AWS_ACCESS_KEY_ID: "${ENTRY_KEY}", AWS_REGION: eu-west-1}`,
			agent: `AWS_ACCESS_KEY_ID: "${DEV_KEY}", AWS_SECRET_ACCESS_KEY: "${DEV_SECRET}"`},
		"inherit-env": {entry: "env: {}", agent: `ANTHROPIC_API_KEY: "${DEV_KEY}"`},
	} {
		company := parseCompany(t, fmt.Sprintf(`
name: Acme
providers:
  sandbox: {local: {}, default_run_in: direct}
  llm:
    cloud: {harness: claude-code, model: claude-sonnet-5, auth: {mode: %s}, %s}
roles:
  - {name: Dev, handle: dev, llm: cloud, sandbox: {env: {%s}}}
`, auth, signs.entry, signs.agent))
		for name, values := range map[string]config.MapSource{
			"a node that reads them all": {"USE_BEDROCK": "1", "ENTRY_KEY": "AKIAENTRY", "DEV_KEY": "AKIADEV", "DEV_SECRET": "shh"},
			"one that reads none":        {},
			"one where both are alike":   {"USE_BEDROCK": "1", "ENTRY_KEY": "AKIAENTRY", "DEV_KEY": "AKIAENTRY", "DEV_SECRET": "shh"},
		} {
			c, err := NewCompanyWith(company, config.NewResolver(values))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			const want = "cell:direct box-program:claude | program:claude sign-in:cloud"
			if _, needs := (&Engine{}).seatNeeds(c); needsSaid(needs["dev"]) != want {
				t.Errorf("auth.mode %s, %s: the agent needs %q, want %q", auth, name, needsSaid(needs["dev"]), want)
			}
		}
	}
}

// WHAT A NODE'S OWN ENVIRONMENT SIGNS IN COUNTS FOR NOTHING HERE: it is in no document, and the other nodes
// have another one.
//
// Mutation: read the entry by its mode.
func TestNoNodeWeighsAnAgentByItsOwnEnvironment(t *testing.T) {
	profile, known := harnessprofile.Builtin("claude-code")
	if !known {
		t.Fatal("no claude-code profile")
	}
	t.Setenv(profile.APIKeyEnv, "a-key-of-this-host")
	entry := config.LLMProvider{Harness: "claude-code", Auth: config.HarnessAuth{Mode: config.AuthInheritEnv}}
	if env := writtenEnv("cloud", entry, profile); env[profile.APIKeyEnv] != "" {
		t.Errorf("the entry brings %v into a box, want nothing of this host's", slices.Sorted(maps.Keys(env)))
	}
}

// A FLEET'S WORK ON A NODE GOES TO THE MEMBERS THAT NODE CAN RUN, each by what it runs in there, and goes
// back to the others once the node has what it lacked. What keeps one away is said, for whoever reads why
// its work moved. A review, which runs beside the engine, is not kept by the cell of the runs.
//
// Mutations, each red: judge a member by another phase's needs, or by the company's as it was parsed; say
// it without the node; take the whole fleet for what keeps one member.
func TestAFleetsWorkGoesToTheMembersThatTheNodeCanRun(t *testing.T) {
	t.Parallel()
	c := companyFor(t, needsDoc(withAnImage, `    llm: "fleet:apart"`, ""))
	dev := c.Org.AgentSeatByHandle("dev")
	e := epochEngine(c)
	e.profile.ID = "node-a"
	walks := func(ph phase.Phase) []string {
		t.Helper()
		walk, err := c.Models.Walk(dev, ph)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, m := range walk.Members {
			keys = append(keys, m.Key)
		}
		slices.Sort(keys)
		return keys
	}
	both, claude := []string{"boxed", "claude"}, []string{"claude"}
	lacks := func(things ...placement.Thing) { e.lacks.latest.Store(&seatLacks{of: c, lacks: things}) }
	lacks("cell:container")
	if got := walks(phase.Execute); !slices.Equal(got, both) {
		t.Errorf("an epoch that nobody installed walks %v, want the whole fleet", got)
	}
	atWorkOn(e, c)
	if got := walks(phase.Execute); !slices.Equal(got, claude) {
		t.Errorf("without containers a run walks %v, want claude alone", got)
	}
	if got := walks(phase.Review); !slices.Equal(got, both) {
		t.Errorf("without containers a review walks %v, want the whole fleet", got)
	}
	job := fleet.Job{Fleet: "apart", Subject: "dev", Job: "execute"}
	if said, want := c.elsewhere(job, "boxed"), "No run starts in a container on node-a"; said != want {
		t.Errorf("what keeps boxed away is said as %q, want %q", said, want)
	}
	if said := c.elsewhere(job, "claude"); said != "" {
		t.Errorf("claude, which runs here, is kept away: %q", said)
	}
	lacks()
	if got := walks(phase.Execute); !slices.Equal(got, both) {
		t.Errorf("once containers start here, a run walks %v, want the whole fleet", got)
	}
}

// THE COMPANY'S OWN SETUP STEPS MAY BRING EVERY BOX ITS PROGRAMS, as an agent's do its own, and a step
// that writes nothing and runs nothing brings none.
//
// Mutation: read the agent's steps alone, and the machine's program is needed.
func TestACompanysSetupBringsABoxItsPrograms(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		step  sandbox.SetupStep
		needs bool
	}{
		"a command": {sandbox.SetupStep{Name: "tools", Commands: []string{"./install.sh"}}, false},
		"a file":    {sandbox.SetupStep{Name: "tools", Files: map[string]string{".profile": "PATH=$HOME/bin:$PATH"}}, false},
		"neither":   {sandbox.SetupStep{Name: "tools"}, true},
	} {
		c := companyFor(t, needsDoc(onTheHost, "    llm: claude", ""))
		manager, err := sandbox.NewManager(sandbox.ManagerOptions{DefaultSetup: []sandbox.SetupStep{tc.step},
			Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
			Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")}})
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		c.catalogue = manager
		_, needs := (&Engine{}).seatNeeds(c)
		got := needsSaid(needs["dev"])
		if needed := strings.Contains(got, "box-program:claude"); needed != tc.needs {
			t.Errorf("with %s, the machine's claude is needed %v, want %v (%s)", name, needed, tc.needs, got)
		}
	}
}

// ONLY AGENTS NEED ANYTHING, AND NOBODY DOES IN A COMPANY WITH NO MODEL, whose agents take no turn. What
// a company's agents need is on the list of its seats once it is the company in force.
//
// Mutations: leave the needs off the seats as the company is installed, and the list holds none; work
// them out without a model, and the boxes' cell is needed for no run.
func TestTheSeatsOfTheCompanyInForceSayWhatTheyNeed(t *testing.T) {
	t.Parallel()
	c := companyFor(t, needsDoc(onTheHost, "    llm: claude", "")+`
  - {name: Boss, handle: boss, kind: human}
`)
	e, _ := engineOn(t)
	e.installEpoch(t.Context(), c)
	needs := map[string]string{}
	for _, seat := range e.Company().Seats() {
		needs[seat.Handle] = needsSaid(seat.Needs)
	}
	const each = "cell:direct box-program:claude sign-in:claude | program:claude sign-in:claude"
	if want := map[string]string{"dev": each, "other": each}; !maps.Equal(needs, want) {
		t.Errorf("the seats say they need %v, want %v", needs, want)
	}
	c.Models = nil
	if work, got := e.seatNeeds(c); len(work)+len(got) > 0 {
		t.Errorf("with no model its agents need %v", got)
	}
}
