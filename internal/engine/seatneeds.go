package engine

import (
	"iter"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// WHAT AN AGENT'S WORK RUNS ON: its models' harnesses, the cell its runs' boxes are made in, what
// signs those models in, and what its tool servers start with. Worked out from the company alone, so
// every node weighs a seat alike. Which of it a node has, the node reads of itself (seatlacks.go), and
// where the agent then goes is placement's (internal/seat/placement).
//
// ONLY WHAT IS CERTAIN IS A NEED. One too many keeps an agent from a node where it works; one left out
// shows as its work failing there. So a box whose setup may bring its own programs needs none of the
// machine's, and a name that holds a `${VAR}` is no need.

// seatNeeds is what each agent seat of c needs of its node, by handle. Worked out as the epoch is
// installed ([Engine.installEpoch]), since the sweep asks for it every few seconds.
func (e *Engine) seatNeeds(c *Company) map[string]placement.Needs {
	if c == nil || c.Config == nil || c.Models == nil {
		return nil // no model, so no turn is taken and nothing is needed
	}
	needs := map[string]placement.Needs{}
	for seat := range c.Org.AllRoles() {
		if seat.IsAgent() {
			needs[seat.Handle()] = e.needsOf(c, seat)
		}
	}
	return needs
}

// needsOf is what the work of seat, an agent of c, needs of its node.
func (e *Engine) needsOf(c *Company, seat *org.Role) placement.Needs {
	var n needsFound
	declared := e.declaredNow(c, seat)
	for _, t := range c.runsOn(seat, declared) {
		n.needs.Runs = withNeed(n.needs.Runs, t)
	}
	for _, ph := range c.phasesRun(seat) {
		members, run := c.members(seat, ph)
		switch {
		case ph != phase.Execute:
			n.signedIn(members)
		case !slices.ContainsFunc(run, func(m seatModel) bool { return signsItselfIn(c, seat, m.agent, declared) }):
			n.signedIn(run)
		}
	}
	direct := slices.Contains(n.needs.Runs, placement.CellThing.Named(string(config.PlacementDirect)))
	for i := range c.Config.MCPServers {
		server := &c.Config.MCPServers[i] // One that is reached over HTTP has no command, and needs nothing here.
		if server.Grants(seat) {
			n.needs.Tools = withNeed(n.needs.Tools, placement.ProgramThing.Named(server.Command))
		}
		if direct && seat.Sandbox != nil && slices.Contains(seat.Sandbox.MCP.Servers, server.Name) &&
			boxHolds(server, seat) == nil && !bringsPrograms(c, seat, declared) {
			n.needs.Tools = withNeed(n.needs.Tools, placement.BoxProgramThing.Named(server.Command))
		}
	}
	return n.needs
}

// phasesRun is the phases of seat's work that run on a harness.
func (c *Company) phasesRun(seat *org.Role) []phase.Phase {
	return slices.DeleteFunc(slices.Clone(phase.All), func(ph phase.Phase) bool {
		return ph == phase.Intake && !seat.Sandbox.DecidesIntake() || ph == phase.Execute && playsRuns(c)
	})
}

// runsOn is each thing that seat's work runs in, with the key of the entry whose harness does.
func (c *Company) runsOn(seat *org.Role, declared map[string]declaredLayer) iter.Seq2[string, placement.Thing] {
	return func(yield func(string, placement.Thing) bool) {
		for _, ph := range c.phasesRun(seat) {
			_, run := c.members(seat, ph)
			for _, m := range run {
				for _, t := range c.runsIn(seat, ph, m, declared) {
					if !yield(m.key, t) {
						return
					}
				}
			}
		}
	}
}

// runsIn is what ph of seat's work runs in where it is on m: the harness's program on the engine's host,
// and for a run the cell of its box and, in a direct one, the program it starts there.
func (c *Company) runsIn(seat *org.Role, ph phase.Phase, m seatModel, declared map[string]declaredLayer) []placement.Thing {
	if ph != phase.Execute {
		return []placement.Thing{placement.ProgramThing.Named(string(m.agent.Profile().Binary))}
	}
	cell := c.Config.EntryCell(m.key)
	in := []placement.Thing{placement.CellThing.Named(string(cell))}
	if cell == config.PlacementDirect && !bringsPrograms(c, seat, declared) {
		if builtin, known := harnessprofile.Builtin(m.agent.Harness()); known {
			// The box's own, by its name: an entry's `binary` is a file of the engine host's.
			in = append(in, placement.BoxProgramThing.Named(string(builtin.Binary)))
		}
	}
	return in
}

// seatModel is a model entry that one of an agent's phases may run on.
type seatModel struct {
	key   string
	agent *harness.Provider
}

// members is who seat's ph may run on, as a turn resolves it ([phase.Resolve]), and run those of them
// whose harness has to be there.
//
// A CHAIN'S FIRST ALONE, and all of an LLM fleet's, which takes its members in turn. A fallback stands in
// for a model that is out, and never for a program that is not installed ([llm.KindFatal]).
func (c *Company) members(seat *org.Role, ph phase.Phase) (members, run []seatModel) {
	res := phase.Resolve(seat, ph, c.Config.Providers.PhaseModels())
	for _, key := range res.Keys {
		provider, _ := c.Models.Provider(key)
		agent, isHarness := provider.(*harness.Provider)
		if !isHarness {
			continue
		}
		if _, boxed := harnessprofile.ExecutorOf(agent.Harness()); ph == phase.Execute && !boxed {
			continue // a launch passes it over ([executorWalk])
		}
		members = append(members, seatModel{key: key, agent: agent})
	}
	if res.Fleet == "" {
		return members, members[:min(len(members), 1)]
	}
	return members, members
}

// bringsPrograms reports whether seat's box may have programs of its own beside the machine's: a setup
// step can install one, and a PATH of its own can lead to one.
func bringsPrograms(c *Company, seat *org.Role, declared map[string]declaredLayer) bool {
	_, path := declared["PATH"]
	return path || slices.ContainsFunc(boxSetup(c.defaultSetup(), seat.Sandbox), func(step sandbox.SetupStep) bool {
		return len(step.Files)+len(step.Commands) > 0
	})
}

// playsRuns reports whether c's runs are played in process, with no box and no harness.
func playsRuns(c *Company) bool {
	return c.Config.Providers.Sandbox.Enabled() && c.Config.Providers.Sandbox.Fake
}

// signsItselfIn reports whether seat signs its harness's run on agent in by what it declares itself,
// so that the entry's sign-in is no part of the run. By the names alone, as a launch judges them
// ([agentSignInOf]) before it knows what any holds.
func signsItselfIn(c *Company, seat *org.Role, agent *harness.Provider, declared map[string]declaredLayer) bool {
	uses := readSignIns(agent, layerTexts(signInLayers(c, seat.Handle(), agent, declared)))
	return slices.ContainsFunc(uses.Own(), func(name string) bool {
		return !uses.ProviderKnown() || uses.SignsProvider(name)
	})
}

// needsFound collects what a seat needs, each once.
type needsFound struct{ needs placement.Needs }

// signedIn adds that a sign-in of one of members is needed.
func (n *needsFound) signedIn(members []seatModel) {
	var group []placement.Thing
	for _, m := range members {
		group = withNeed(group, placement.SignInThing.Named(m.key))
	}
	if len(group) > 0 && !slices.ContainsFunc(n.needs.SignIns, func(g []placement.Thing) bool { return slices.Equal(g, group) }) {
		n.needs.SignIns = append(n.needs.SignIns, group)
	}
}

// withNeed is things with t, unless it is among them or its name is a node's own to resolve.
func withNeed(things []placement.Thing, t placement.Thing) []placement.Thing {
	if t.Name() == "" || len(envref.Names(t.Name())) > 0 || slices.Contains(things, t) {
		return things
	}
	return append(things, t)
}
