package config

import (
	"slices"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/words"
)

// WHO MAY READ A SEAT'S CREDENTIAL.
//
// Two readers of one variable is why per-seat access is a stored setting: the
// engine keeps each seat's credentials at the connected modules under the seat's
// own names ([Company.agentReads]), and each has one reader. So another seat's
// sealed name and a company `integrations` variable are refused in a seat, a
// variable two seats' tools name is refused in both, and in its box so is a name
// its executor signs in by ([Company.validateSeatSignIns]). Admission rules;
// internal/seataccess holds the vendor to them.

// sealedOwners is every agent seat's sealed name, mapped to the seat it
// belongs to.
func (c *Company) sealedOwners() map[string]string {
	out := map[string]string{}
	for role := range c.EachRole() {
		handle := role.IdentityKey()
		if role.Kind == org.KindHuman || handle == "" {
			continue
		}
		for name := range c.agentReads(handle) {
			out[name] = handle
		}
	}
	return out
}

// engineOnly is handle's sealed names that no tool reads: at a module, what
// waits for its vendor to end it.
func (c *Company) engineOnly(handle string) map[string]bool {
	out := map[string]bool{}
	for _, name := range c.Connections() {
		if d, ok := c.Connected(name); ok && d.Revokes() {
			out[c.retired(name, handle)] = true
		}
	}
	return out
}

// validateSeatCredentials is the rules above, over the whole document.
func (c *Company) validateSeatCredentials(refs VariableReferences) error {
	var p problems
	owners := c.sealedOwners()
	for role, path := range c.EachRole() {
		own := role.IdentityKey()
		if role.Kind == org.KindHuman || own == "" {
			continue
		}

		// EXCLUSIVE: no other seat's credential positions name this seat's.
		for _, name := range sortedKeys(refs.SeatCredentials[own]) {
			var others []string
			for _, handle := range sortedKeys(refs.SeatCredentials) {
				if handle != own && refs.SeatCredentials[handle][name] > 0 {
					others = append(others, handle)
				}
			}
			if len(others) > 0 {
				seats := "seat"
				if len(others) > 1 {
					seats = "seats"
				}
				p.add(path, ErrConflict,
					"${%s} holds this agent's credential and is also named by %s %s: an "+
						"agent's credential has one reader. Give each agent its own "+
						"variable", name, seats, words.And(others))
			}
		}

		// A VALUE ONLY THE ENGINE READS is named nowhere: never a box, a
		// tool or a setting.
		mine := c.engineOnly(own)
		for _, name := range sortedKeys(refs.Seats[own]) {
			if mine[name] {
				p.add(path, ErrConflict,
					"${%s} is a value the engine holds for this agent and reads only itself, "+
						"which no box, tool or setting may be handed: remove the reference", name)
			}
		}

		// ANYWHERE IN THE SEAT: another seat's sealed name, or a company
		// credential.
		for _, name := range sortedKeys(refs.Seats[own]) {
			switch owner := owners[name]; {
			case owner != "" && owner != own:
				p.add(path, ErrConflict,
					"${%s} is seat %s's own credential, which no other seat may read: "+
						"remove the reference", name, owner)
			case owner == "" && refs.Integrations[name] > 0:
				p.add(path, ErrConflict,
					"${%s} is a company integration's credential, which no seat may "+
						"read: remove the reference (a value every agent's tool needs goes "+
						"in the mcp_servers entry)", name)
			}
		}
	}
	return p.err()
}

// SeatCredentialVariables is every variable the agent seat with handle has one of
// its own credentials in, mapped to the connection it is a credential at
// ([Company.agentReads]). Empty for a human seat and a handle no seat holds.
//
// A value of the seat's box that references one is the seat's credential for a
// tool, which never signs its executor's harness in: config refuses it under a
// name the executor signs in by ([Company.validateSeatSignIns]), and a launch
// judges a run's sign-in without it (internal/engine).
func (c *Company) SeatCredentialVariables(handle string) map[string]string {
	for role := range c.EachRole() {
		if role.Kind != org.KindHuman && handle != "" && role.IdentityKey() == handle {
			return c.agentReads(handle)
		}
	}
	return map[string]string{}
}

// ExecutorSignIns is every name a member of the executor chain of the agent
// seat with handle signs its harness in by
// ([harnessprofile.Profile.CredentialEnvNames]), to the first such member's
// providers.llm key. Empty for a handle no agent seat with a chain holds.
func (c *Company) ExecutorSignIns(handle string) map[string]string {
	for seat := range c.executorSeats() {
		if seat.role.IdentityKey() == handle {
			return c.signIns(seat)
		}
	}
	return map[string]string{}
}

// signIns is [Company.ExecutorSignIns] for seat.
func (c *Company) signIns(seat executorSeat) map[string]string {
	signs := map[string]string{}
	for _, key := range c.runners(seat.chain) {
		provider := c.Providers.LLM[key]
		profile, err := harnessprofile.Load(provider.HarnessName(), provider.Overrides)
		if err != nil {
			continue
		}
		for _, name := range profile.CredentialEnvNames(provider.Env) {
			if _, seen := signs[name]; !seen {
				signs[name] = key
			}
		}
	}
	return signs
}

// validateSeatSignIns refuses a value of an agent seat's own box settings that
// carries one of the seat's credentials ([Company.SeatCredentialVariables])
// under a name a member of its executor chain signs its harness in by
// ([harnessprofile.Profile.CredentialEnvNames]).
//
// EVERY MEMBER THAT CAN RUN THE EXECUTOR, not the head's alone: a launch falls
// back down the chain ([Company.runners]), and the member it lands on runs in
// the box this seat's settings fill. A member whose profile does not load is
// skipped here, because that entry is refused where it is written
// ([LLMProvider.validateCredentials]) and names no sign-in to compare.
func (c *Company) validateSeatSignIns() error {
	var p problems
	for seat := range c.executorSeats() {
		box := seat.role.Sandbox
		if box == nil {
			continue
		}
		signs := c.signIns(seat)
		mine := c.agentReads(seat.role.IdentityKey())
		check := func(here Path, name, value string) {
			key, signsIn := signs[name]
			if !signsIn {
				return
			}
			refs := envref.Names(value)
			i := slices.IndexFunc(refs, func(ref string) bool { return mine[ref] != "" })
			if i < 0 {
				return
			}
			kind := mine[refs[i]]
			provider := c.Providers.LLM[key]
			p.add(here, ErrConflict,
				"%s is also how providers.llm.%s, the %s harness that runs this agent's executor, signs in "+
					"to its model, so this line would sign the agent's model calls in with its own %s "+
					"credential ${%s}. Give this agent the %s tools instead and remove the line, or run its "+
					"executor on an entry that does not sign in by %s (another harness, or another model "+
					"provider)",
				name, key, provider.HarnessName(), kind, refs[i], kind, name)
		}
		for _, name := range sortedKeys(box.Env) {
			check(entry(at(seat.path, "sandbox.env"), name), name, box.Env[name])
		}
		for i, step := range box.Setup {
			for _, name := range sortedKeys(step.Env) {
				check(entry(at(idx(at(seat.path, "sandbox.setup"), i), "env"), name), name, step.Env[name])
			}
		}
	}
	return p.err()
}
