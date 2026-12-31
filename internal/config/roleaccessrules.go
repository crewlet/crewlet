package config

import (
	"errors"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
)

// THE DOCUMENT'S RULES FOR PER-SEAT ACCESS.
//
// ADMISSION RULES, refused on submit and warned on a stored document ([Company.AdmissionWarnings]):
// a revision stored before a rule runs as it did, and refusing it would take a working company down
// on upgrade. The access sync holds the same line at the vendor (internal/seataccess). Refused:
//
//   - a block that does not say `enabled`, one on a human seat, or one turning a seat on at an
//     unconnected integration;
//   - access the vendor does not offer where its set is fixed; live-listed ids are the sync's;
//   - a scope wider than the company's reach, or none on a lane whose agents must name one;
//   - a seat's credential that another seat reads, or one handed to its box under a name its
//     executor signs in by (seatcredentialrules.go).

// seatAccessOnHuman is the refusal of a per-seat access block on a human seat.
const seatAccessOnHuman = "a human seat holds no account the engine manages"

// validateSeatAccess is the per-seat access rules, run together.
func (c *Company) validateSeatAccess() error {
	refs, err := c.References()
	if err != nil {
		return err
	}
	return errors.Join(c.validateSeatBlocks(), c.validateSeatCredentials(refs), c.validateSeatSignIns())
}

// validateSeatBlocks checks every seat's per-integration blocks.
func (c *Company) validateSeatBlocks() error {
	var p problems
	for role, path := range c.EachRole() {
		in := role.Integrations
		base := at(path, "integrations")
		blocks := []struct {
			lane    string
			present bool
			enabled *bool
		}{}
		for _, lane := range role.seatLanes() {
			on, present := role.seatEnabled(lane)
			blocks = append(blocks, struct {
				lane    string
				present bool
				enabled *bool
			}{lane, present, on})
		}
		for _, b := range blocks {
			if !b.present {
				continue
			}
			here := at(base, b.lane)
			if role.Kind == org.KindHuman {
				p.add(here, ErrConflict, "%s: a person signs in as themselves. "+
					"Remove this block, or make the seat an agent seat", seatAccessOnHuman)
				continue
			}
			if _, ofModule := in.Connections[b.lane]; ofModule && !c.connects(b.lane) && (b.enabled == nil || *b.enabled) {
				p.add(at(here, "enabled"), ErrConflict, "the company has connected nothing called %s. Check the spelling of "+
					"the integration's name, add integrations.%s first, or turn the agent off", b.lane, b.lane)
				continue
			}
			if b.enabled == nil {
				p.add(at(here, "enabled"), ErrMissing,
					"required: say whether this agent is on at %s. An agent is off "+
						"until turned on, and the document states it rather than "+
						"leaving it to be inferred", b.lane)
				continue
			}
			if *b.enabled && !c.connected(b.lane) {
				p.add(at(here, "enabled"), ErrConflict,
					"this agent is turned on at %s, which the company has not "+
						"connected: add integrations.%s first, or turn the agent off",
					b.lane, b.lane)
			}
			if *b.enabled {
				checkScopeChosen(&p, here, role, b.lane, c.scopeRequired)
			}
		}
		if role.Kind == org.KindHuman {
			continue
		}
		c.checkSSH(&p, at(base, "ssh"), in.SSH)
	}
	return p.err()
}

// connected reports whether the company holds the connection a lane cannot
// work without: its SSH block, or the lane's own connection.
func (c *Company) connected(lane string) bool {
	if lane == "ssh" {
		return c.Integrations.SSH != nil
	}
	return c.connects(lane)
}

// namedContainers is every tracker project and knowledge space the document
// names.
func (c *Company) namedContainers() (projects, spaces []string) {
	add := func(list []string, v string) []string {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(list, v) {
			list = append(list, v)
		}
		return list
	}
	for role := range c.EachRole() {
		projects, spaces = add(projects, role.Project), add(spaces, role.Space)
	}
	for unit := range c.EachUnit() {
		projects, spaces = add(projects, unit.Project), add(spaces, unit.Space)
	}
	return projects, spaces
}

// UnitsName is every project, or every page space, that the company's units and seats name.
func (c *Company) UnitsName(of module.Units) []string {
	projects, spaces := c.namedContainers()
	if of == module.UnitsSpace {
		return spaces
	}
	return projects
}
