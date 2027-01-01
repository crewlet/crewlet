package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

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

// AN AGENT NEEDS WHAT ITS WORK IS CERTAIN TO RUN ON, and nothing it may do without: the cell of its
// runs, the program of each model it starts on there and on the engine's host, one sign-in of those a
// call may go on to, and what its tool servers start with.
//
// Mutations, each red: need a fallback's program; a fleet's first alone; the intake's of an agent that
// takes work on by the number; a box's program in a container, or one the box may bring itself; an
// entry's own binary in its box; the entry's sign-in for the run of an agent that signs its model in
// itself; what an http server, one that is off or one that the agent has not starts with.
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
			"cell:direct box-program:claude program:claude | sign-in:claude |"},
		"a run in a container": {inContainers, "    llm: claude", "",
			"cell:container program:claude | sign-in:claude |"},
		"runs that are played": {"{fake: true}", "    llm: claude", "",
			"program:claude | sign-in:claude |"},
		"an entry's own cell": {withAnImage, "    llm: boxed", "",
			"cell:container program:claude | sign-in:boxed |"},
		"a chain": {onTheHost, "    llm: [claude, codex]", "",
			"cell:direct box-program:claude program:claude | sign-in:claude sign-in:claude,sign-in:codex |"},
		"a fleet": {onTheHost, `    llm: "fleet:both"`, "",
			"cell:direct box-program:claude program:claude program:/opt/wrapped/claude | sign-in:claude,sign-in:own |"},
		"a program of the entry's own": {onTheHost, "    llm: own", "",
			"cell:direct box-program:claude program:/opt/wrapped/claude | sign-in:own |"},
		"another model for a phase": {onTheHost, "    llm: claude\n    llm_review: codex\n    llm_intake: own", "",
			"cell:direct box-program:claude program:codex | sign-in:claude sign-in:codex |"},
		"one that decides what it takes on": {onTheHost,
			"    llm: claude\n    llm_intake: codex\n    sandbox: {concurrency: auto}", "",
			"cell:direct box-program:claude program:claude program:codex | sign-in:claude sign-in:codex |"},
		"a box that sets itself up": {onTheHost,
			"    llm: claude\n    sandbox: {setup: [{name: tools, commands: [./install.sh]}]}", "",
			"cell:direct program:claude | sign-in:claude |"},
		"a box with a PATH of its own": {onTheHost, "    llm: claude\n    sandbox: {env: {PATH: /opt/tools}}", "",
			"cell:direct program:claude | sign-in:claude |"},
		"a run signed in by the agent": {onTheHost,
			"    llm: claude\n    llm_review: codex\n    sandbox: {env: {ANTHROPIC_API_KEY: \"${DEV_KEY}\"}}", "",
			"cell:direct box-program:claude program:codex | sign-in:codex |"},
		"its tool servers": {onTheHost, "    llm: claude", servers,
			"cell:direct box-program:claude program:claude | sign-in:claude | program:npx"},
		"a tool server in its box": {onTheHost, "    llm: claude\n    sandbox: {mcp: {servers: [files, wiki]}}", servers,
			"cell:direct box-program:claude program:claude | sign-in:claude | program:npx box-program:npx"},
		"a tool server in its container": {inContainers, "    llm: claude\n    sandbox: {mcp: {servers: [files]}}", servers,
			"cell:container program:claude | sign-in:claude | program:npx"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := companyFor(t, needsDoc(tc.sandbox, tc.seat, tc.rest))
			needs := (&Engine{}).seatNeeds(c)
			if got := needsSaid(needs["dev"]); got != strings.TrimSpace(tc.want) {
				t.Errorf("it needs %q,\nwant          %q", got, strings.TrimSpace(tc.want))
			}
		})
	}
}

// needsSaid is needs in one line, what the work runs in first and its tool servers' programs last.
func needsSaid(n placement.Needs) string {
	words := func(things []placement.Thing) string {
		var out []string
		for _, t := range things {
			out = append(out, string(t))
		}
		return strings.Join(out, " ")
	}
	var groups []string
	for _, g := range n.SignIns {
		groups = append(groups, strings.ReplaceAll(words(g), " ", ","))
	}
	return strings.TrimSpace(strings.Join([]string{words(n.Runs), strings.Join(groups, " "), words(n.Tools)}, " | "))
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
		got := (&Engine{}).seatNeeds(c)["dev"].Runs
		if needed := slices.Contains(got, placement.BoxProgramThing.Named("claude")); needed != tc.needs {
			t.Errorf("with %s, the machine's claude is needed %v, want %v (%v)", name, needed, tc.needs, got)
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
	const each = "cell:direct box-program:claude program:claude | sign-in:claude |"
	if want := map[string]string{"dev": each, "other": each}; !maps.Equal(needs, want) {
		t.Errorf("the seats say they need %v, want %v", needs, want)
	}
	c.Models = nil
	if got := e.seatNeeds(c); len(got) > 0 {
		t.Errorf("with no model its agents need %v", got)
	}
}
