package engine

import (
	"cmp"
	"iter"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/fleet"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// WHAT AN AGENT'S WORK RUNS ON: its models' harnesses, the cell its runs' boxes are made in, what
// signs those models in, and what its tool servers start with. Worked out from the company document
// alone, as it is written, so every node weighs a seat alike. Which of it a node has, the node reads of
// itself (seatlacks.go), and where the agent then goes is placement's (internal/seat/placement).
//
// ONLY WHAT IS CERTAIN IS A NEED. One too many keeps an agent from a node where it works; one left out
// shows as its work failing there. So a box whose setup may bring its own programs needs none of the
// machine's, and a name that holds a `${VAR}` is no need.

// workPart is a phase of an agent's work, by the model entries it may run on.
type workPart struct {
	phase phase.Phase
	// fleet says that they are an LLM fleet's members, of which its balancer takes one that runs on the
	// node ([Company.elsewhere]), and not a chain, whose later ones stand in for the first.
	fleet bool
	on    []seatModel
}

// seatModel is a model entry that a part of an agent's work may run on, and what it needs of its node there.
type seatModel struct {
	key string
	placement.Way
}

// seatNeeds is the work of each agent seat of c, and what it needs of its node, by handle. Worked out as
// the epoch is installed ([Engine.installEpoch]), since the sweep asks for it every few seconds.
func (e *Engine) seatNeeds(c *Company) (map[string][]workPart, map[string]placement.Needs) {
	if c == nil || c.Config == nil || c.Models == nil {
		return nil, nil // no model, so no turn is taken and nothing is needed
	}
	work, needs := map[string][]workPart{}, map[string]placement.Needs{}
	models := c.Config.Providers.PhaseModels()
	for seat := range c.Org.AllRoles() {
		if seat.IsAgent() {
			declared := e.declaredNow(c, seat)
			parts := c.workOf(seat, models, declared)
			work[seat.Handle()], needs[seat.Handle()] = parts, c.needsOf(seat, parts, declared)
		}
	}
	return work, needs
}

// workOf is the parts of seat's work that run on a harness, each on the models that a turn resolves for it
// ([phase.Resolve]).
func (c *Company) workOf(seat *org.Role, models phase.Models, declared map[string]declaredLayer) []workPart {
	brings, own := bringsPrograms(c, seat, declared), layerTexts(harnessLayers(c, seat.Handle(), declared))
	var parts []workPart
	for _, ph := range phase.All {
		if ph == phase.Intake && !seat.Sandbox.DecidesIntake() || ph == phase.Execute && playsRuns(c) {
			continue
		}
		res := phase.Resolve(seat, ph, models)
		part := workPart{phase: ph, fleet: res.Fleet != ""}
		for _, key := range res.Keys {
			provider, _ := c.Models.Provider(key)
			agent, isHarness := provider.(*harness.Provider)
			if !isHarness {
				continue
			}
			m := seatModel{key: key, Way: placement.Way{SignIn: placement.SignInThing.Named(key)}}
			if ph != phase.Execute {
				m.In = certain(placement.ProgramThing.Named(string(agent.Profile().Binary)))
				part.on = append(part.on, m)
				continue
			}
			if _, boxed := harnessprofile.ExecutorOf(agent.Harness()); !boxed {
				continue // a launch passes it over ([executorWalk])
			}
			m.In = c.runsIn(key, agent, brings)
			if c.signsItselfIn(own, key, agent) {
				m.SignIn = ""
			}
			part.on = append(part.on, m)
		}
		parts = append(parts, part)
	}
	return parts
}

// runsIn is what a run on the entry with key runs in: the cell of its box and, in a direct one that brings
// no programs of its own, the program it starts there.
func (c *Company) runsIn(key string, agent *harness.Provider, brings bool) []placement.Thing {
	cell := c.Config.EntryCell(key)
	in := []placement.Thing{placement.CellThing.Named(string(cell))}
	if builtin, known := harnessprofile.Builtin(agent.Harness()); known && cell == config.PlacementDirect && !brings {
		// The box's own, by its name: an entry's `binary` is a file of the engine host's.
		in = append(in, placement.BoxProgramThing.Named(string(builtin.Binary)))
	}
	return certain(in...)
}

// needsOf is what seat, whose work has parts, needs of its node.
func (c *Company) needsOf(seat *org.Role, parts []workPart, declared map[string]declaredLayer) placement.Needs {
	var n placement.Needs
	direct := false
	for _, part := range parts {
		same := func(ways []placement.Way) bool { return slices.EqualFunc(ways, part.ways(), placement.Way.Equal) }
		if len(part.on) > 0 && !slices.ContainsFunc(n.Work, same) {
			n.Work = append(n.Work, part.ways())
		}
		direct = direct || slices.ContainsFunc(part.firsts(), func(m seatModel) bool {
			return slices.Contains(m.In, placement.CellThing.Named(string(config.PlacementDirect)))
		})
	}
	for i := range c.Config.MCPServers {
		server := &c.Config.MCPServers[i] // One that is reached over HTTP has no command, and needs nothing here.
		if server.Grants(seat) {
			n.Tools = append(n.Tools, placement.ProgramThing.Named(server.Command))
		}
		if direct && seat.Sandbox != nil && slices.Contains(seat.Sandbox.MCP.Servers, server.Name) &&
			boxHolds(server, seat) == nil && !bringsPrograms(c, seat, declared) {
			n.Tools = append(n.Tools, placement.BoxProgramThing.Named(server.Command))
		}
	}
	n.Tools = certain(n.Tools...)
	return n
}

// ways is how the part can be done ([placement.Needs.Work]): on any member of a fleet, and on a chain's
// first. A CALL on the engine's host goes on from a model that is not signed in to the next, and never from
// one whose program is not there ([llm.KindFatal]), so it is done on that one too, with the programs of
// those before it. A RUN goes on to the next only while one sits out its plan ([executorWalk]).
func (p workPart) ways() []placement.Way {
	var ways []placement.Way
	if p.fleet || p.phase == phase.Execute {
		for _, m := range p.firsts() {
			ways = append(ways, m.Way)
		}
		return ways
	}
	var in []placement.Thing
	for _, m := range p.on {
		in = certain(slices.Concat(in, m.In)...)
		ways = append(ways, placement.Way{In: in, SignIn: m.SignIn})
	}
	return ways
}

// firsts is the models that the part is done on where nothing stands in for them: a chain's first, and each
// member of a fleet.
func (p workPart) firsts() []seatModel {
	if p.fleet {
		return p.on
	}
	return p.on[:min(len(p.on), 1)]
}

// reaches is the entries that the part may run on at a node without lacks: of a fleet's members those that
// run there, and every one of a chain, as each stands in for those before it.
func (p workPart) reaches(lacks []placement.Thing) (keys []string) {
	for _, m := range p.on {
		if !p.fleet || len(m.KeptBy(lacks)) == 0 {
			keys = append(keys, m.key)
		}
	}
	return keys
}

// runsOn is each thing that the work of the seat with handle runs in, with the key of the entry whose
// harness does ([workPart.firsts]).
func (c *Company) runsOn(handle string) iter.Seq2[string, placement.Thing] {
	return func(yield func(string, placement.Thing) bool) {
		for _, part := range c.work[handle] {
			for _, m := range part.firsts() {
				for _, t := range m.In {
					if !yield(m.key, t) {
						return
					}
				}
			}
		}
	}
}

// elsewhere is why this node can't do job's work on key, a member of its LLM fleet, in a person's words, or
// "" where it can: the fleet's balancer passes the member over ([phase.Balance.Elsewhere]). A helper's work
// is no seat's, and leaves out a member once that failed here ([helperRun.ready]).
func (c *Company) elsewhere(job fleet.Job, key string) string {
	if c.here == nil {
		return "" // an epoch that is not installed, which runs nothing
	}
	node := c.here()
	for _, part := range c.work[job.Subject] {
		for _, m := range part.on {
			if kept := m.KeptBy(node.Lacks); part.phase.String() == job.Job && m.key == key && len(kept) > 0 {
				said := lackSaid(kept[0])
				return strings.ToUpper(said[:1]) + said[1:] + " " + node.ID
			}
		}
	}
	return ""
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

// signsItselfIn reports whether an agent that sets own, each variable with its text, signs its run on the
// entry with key in itself, so that the entry's sign-in is no part of the run.
//
// BY WHAT THE DOCUMENT SAYS, of the entry too. What a name resolves to is each node's own (its environment,
// a secret it can't reach now), and nodes that answered apart would hand the agent to and fro. A launch
// reads the values ([agentSignInOf]).
func (c *Company) signsItselfIn(own map[string]string, key string, agent *harness.Provider) bool {
	profile, spec := agent.Profile(), c.Config.Providers.LLM[key]
	uses := profile.SignIns(own, writtenEnv(key, spec, profile), profile.ModelArgument(spec.Model))
	return slices.ContainsFunc(uses.Own(), func(name string) bool {
		return !uses.ProviderKnown() || uses.SignsProvider(name)
	})
}

// writtenEnv is what the entry with key brings into a run's box ([harness.Provider.SandboxEnv]), each name
// with its text as spec has it. What an entry takes from its host's environment (auth.mode inherit-env) is
// in no document, and is left out.
func writtenEnv(key string, spec config.LLMProvider, profile harnessprofile.Profile) map[string]string {
	auth := harness.Auth{Mode: harness.AuthMode(spec.ResolvedAuthMode()), Token: spec.Auth.Token}
	switch auth.Mode {
	case harness.AuthAPIKey:
		from := spec.CredentialSources(key).APIKey
		auth.APIKey = cmp.Or(from.Value, "${"+from.Fallback+"}")
	case harness.AuthInheritEnv:
		auth.Mode = harness.AuthEnv
	}
	return harness.SandboxEnvOf(profile, spec.Env, auth)
}

// certain is things, each once, less any whose name is a node's own to resolve, or none.
func certain(things ...placement.Thing) []placement.Thing {
	var out []placement.Thing
	for _, t := range things {
		if t.Name() != "" && len(envref.Names(t.Name())) == 0 && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}
