package config

import (
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/module"
)

// PER-SEAT ACCESS, IN THE VENDOR'S OWN TERMS.
//
// Each agent seat carries one block per managed integration under
// `roles[].integrations.<lane>`: whether the seat is on (`enabled`, a stored setting, never
// inferred from a variable's presence), what it may do (the vendor API's own identifier, never
// a cross-vendor word), and where (a scope within the company block's reach).
// internal/seataccess reads these as desired state.
//
// THE SEAT'S CREDENTIALS ARE NOT HERE: the engine seals each under a derived name
// (seataccess.SinkName), so no writer can point it at a variable anything else reads (D4).

// SeatAccessOn reports a block's stored setting: on only where it says so.
//
// `enabled` is a pointer in every block so an absent value is told from false.
// An absent value is refused on submit, because every block states it, and a
// stored document that lacks one reads as off (D9: a seat is off until turned
// on).
func SeatAccessOn(enabled *bool) bool { return enabled != nil && *enabled }

// SeatAccessEnabled reports whether the seat is on at lane: its block is
// there and says `enabled: true`.
func (r *Role) SeatAccessEnabled(lane string) bool {
	on, _ := r.seatEnabled(lane)
	return SeatAccessOn(on)
}

// SeatAccessLanes is every per-seat block, by its key under
// `roles[].integrations`.
func SeatAccessLanes() []string {
	return []string{"ssh"}
}

// SeatScope is the key and the entries of r's scope at lane: the containers
// its access there reaches. Empty for a lane with no scope and for an absent
// block. The one place a lane's scope is read from the document.
func (r *Role) SeatScope(lane string) (string, []string) {
	in := r.Integrations
	if lane == "ssh" && in.SSH != nil {
		return "hosts", in.SSH.Hosts
	}
	if part, ok := in.Connections[lane]; ok {
		return "scope", part.Scope
	}
	return "", nil
}

// SeatScopeRequired reports whether an agent turned on at lane must name at
// least one scope entry, since one with none would reach nothing. The lane's
// vendor declares the same (seataccess.LaneSpec.ScopeRequired), and a test
// holds the two equal.
func SeatScopeRequired(lane string) bool {
	return slices.Contains(scopeRequiredLanes, lane)
}

// scopeRequiredLanes is every lane whose agents must name a scope entry:
// SSH's, whose certificates name one principal per host.
var scopeRequiredLanes = []string{"ssh"}

// checkScopeChosen refuses an agent turned on at lane with no scope entry
// where required says the lane needs one, and what the app and an entry are called.
func checkScopeChosen(p *problems, here Path, role *Role, lane string,
	required func(string) (app, one string, required bool)) {

	app, one, needed := required(lane)
	if !needed {
		return
	}
	key, entries := role.SeatScope(lane)
	if len(entries) > 0 {
		return
	}
	p.addSaying(at(here, key), ErrMissing,
		"Choose at least one "+one+" for "+role.Name+" at "+app+" first: an agent turned on with none can reach nothing there.",
		"required: choose at least one entry for this agent at %s. An agent turned on with none can reach nothing", lane)
}

// seatLanes is every lane the seat may hold a block for: the engine's own, then
// each connected module it has a part in, sorted.
func (r *Role) seatLanes() []string {
	return append(SeatAccessLanes(), slices.Sorted(maps.Keys(r.Integrations.Connections))...)
}

// seatEnabled is a seat's `enabled` for lane, and whether the block is there.
func (r *Role) seatEnabled(lane string) (*bool, bool) {
	if part, ok := r.Integrations.Connections[lane]; ok {
		return part.Enabled, true
	}
	field := r.seatEnabledField(lane)
	if field == nil {
		return nil, false
	}
	return *field, true
}

// turnOff turns the seat off at lane, and reports whether it was on.
func (r *Role) turnOff(lane string) bool {
	if !r.SeatAccessEnabled(lane) {
		return false
	}
	no := false
	if part, ok := r.Integrations.Connections[lane]; ok {
		part.Enabled = &no
		r.Integrations.Connections[lane] = part
		return true
	}
	*r.seatEnabledField(lane) = &no
	return true
}

// seatEnabledField is where a seat's `enabled` for one of the engine's own
// lanes is kept, nil where the seat carries no block for it: the one place a
// lane names its block, for the rule that reads it and for [Role.turnOff].
func (r *Role) seatEnabledField(lane string) **bool {
	if in := &r.Integrations; lane == "ssh" && in.SSH != nil {
		return &in.SSH.Enabled
	}
	return nil
}

// TurnOffDisconnected turns off every seat's access at a lane whose connection the company
// held in prior and no longer holds in c, and answers the handles of the seats it turned off,
// each once.
//
// A disconnect that dropped only the company's block would write a document its own rules
// refuse, since an agent on at an integration needs the company's connection
// ([Company.connected]). The engine turns those agents off at the vendor; this says the same
// in the document, in the same revision.
//
// OFF, NEVER REMOVED: the block keeps what the agent was given, so connecting again and
// turning it on restores it. ONLY THE LANES THIS CHANGE DISCONNECTED: a seat already on at a
// lane not connected before is the document's own finding, not this write's to settle.
func (c *Company) TurnOffDisconnected(prior *Company) []string {
	var off []string
	for role := range c.EachRole() {
		for _, lane := range role.seatLanes() {
			if prior != nil && prior.connected(lane) && !c.connected(lane) &&
				role.turnOff(lane) && !slices.Contains(off, role.Handle) {
				off = append(off, role.Handle)
			}
		}
	}
	return off
}

// PermissionLevel is how much of one of an app's permissions an agent holds. Absent
// is no access.
type PermissionLevel = module.PermissionLevel

// The two there are.
const (
	PermissionRead  = module.PermissionRead
	PermissionWrite = module.PermissionWrite
)
