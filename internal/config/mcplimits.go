package config

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// A TEAM'S LEAD NARROWS A SERVER; ONLY ITS ENTRY GRANTS IT.
//
// `mcp_limits` on a seat or unit holds its agent seats to less than the server
// entries give: a server turned off (`enabled: false`), a tool at `approve` or
// `blocked` ([org.MCPLimits]). Each seat is held to the strictest of its own
// block, every enclosing unit's, and the entry: [MCPServer.Grants] reads a
// limit turning a server off; the engine cuts each tool (`grantedSurface`).
//
// A LIMIT IS NOT A GRANT: it may precede the grant and holds from the day the
// grant does. It must name a declared server or a module's connection
// ([Company.validateMCPServerReferences]), so removing either clears it. A LEAD
// MAY ONLY NARROW: a loosening write is an administrator's ([OrgDiff.Widened]).

// validateMCPLimits holds every `mcp_limits` block to what a limit can say, and
// refuses an executor box listing of a server some of whose tools a seat's
// limits hold back.
//
//   - A block holding nothing back is refused, as is `enabled: true`: only the
//     server's own entry turns it on.
//   - A tool is held at `approve` or `blocked`, keyed by a name a server can
//     list; `allow` is refused, a limit never loosens.
//   - A box reaches a server whole, past the engine, so it is not given a server
//     a seat's limits hold a tool of back ([Company.validateBoxToolLevels]).
//
// ADMISSION rule: a stored revision breaking it runs and warns.
func (c *Company) validateMCPLimits(o *org.Organization) error {
	var p problems
	for role, path := range c.EachRole() {
		validateLimits(&p, at(path, "mcp_limits"), role.MCPLimits)
	}
	for unit, path := range c.EachUnit() {
		validateLimits(&p, at(path, "mcp_limits"), unit.MCPLimits)
	}
	servers := map[string]*MCPServer{}
	for i := range c.MCPServers {
		servers[c.MCPServers[i].Name] = &c.MCPServers[i]
	}
	for role, path := range c.EachRole() {
		if role.Sandbox == nil {
			continue
		}
		seat := o.Role(role.IdentityKey())
		for j, name := range role.Sandbox.MCP.Servers {
			server, declared := servers[name]
			// A SERVER ITS ENTRY ALREADY HOLDS BACK is refused in the box
			// by that rule, in its words; one refusal at a place is enough.
			if !declared || !server.Tools.AllowsEveryTool() {
				continue
			}
			limit := seat.LimitOn(name)
			if len(limit.Tools) == 0 {
				continue
			}
			p.add(idx(at(path, "sandbox.mcp.servers"), j), ErrConflict,
				"the limits on this seat hold tools of %q back (%s), and an executor box reaches a "+
					"server whole: the harness in the box dials it itself, past the engine, so it "+
					"would reach the tools held back and call a tool that asks a person first without "+
					"asking. Take %q out of the box, where the seat still reaches its tools over the "+
					"engine's bridge, each at its level", name, heldBy(limit), name)
		}
	}
	return p.err()
}

// validateLimits holds one seat's or unit's `mcp_limits`, written at path.
func validateLimits(p *problems, path Path, limits org.MCPLimits) {
	for _, server := range slices.Sorted(maps.Keys(limits)) {
		here := entry(path, server)
		limit := limits[server]
		if limit.Enabled.Or(false) {
			p.add(at(here, "enabled"), ErrConflict, "a limit cannot turn %q on: only its own "+
				"entry does. Write enabled: false to turn it off for these seats, or leave "+
				"enabled out", server)
		} else if limit.IsZero() {
			p.add(here, ErrMissing, "holds nothing back: set enabled: false to turn %q off, "+
				"hold one of its tools at approve or blocked, or remove the entry", server)
			continue
		}
		for _, tool := range slices.Sorted(maps.Keys(limit.Tools)) {
			key := entry(at(here, "tools"), tool)
			if level := limit.Tools[tool]; !level.Valid() {
				p.add(key, ErrUnknownValue, "%q (want %s): a limit holds a tool back, and "+
					"allow is the level the server's own entry sets", level, words.Or(org.ToolLimits))
			}
			toolKey(p, key, tool)
		}
	}
}

// toolKey refuses a key that names no tool a server can list: nothing, or a
// name holding a space or a control character, which no tool name carries. A
// well-formed name the server does not list is a fact about the server, not
// the document, and is reported beside the listing instead.
func toolKey(p *problems, path Path, tool string) {
	if strings.TrimSpace(tool) == "" {
		p.add(path, ErrMissing, "an empty key names no tool: key a level by the "+
			"server's own name for the tool")
	} else if strings.ContainsFunc(tool, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		p.add(path, ErrUnknownValue, "%q holds a space or a control character, which "+
			"no tool name does: key a level by the server's own name for the tool", tool)
	}
}

// heldBy is each tool a seat's limits hold back, sorted, with its level and
// the block that holds it there, in a person's words.
func heldBy(limit org.ServerLimit) string {
	named := make([]words.Said, 0, len(limit.Tools))
	for _, tool := range slices.Sorted(maps.Keys(limit.Tools)) {
		held := limit.Tools[tool]
		by := "the seat's own limits"
		if held.By != "" {
			by = fmt.Sprintf("unit %q's limits", held.By)
		}
		named = append(named, words.Said(fmt.Sprintf("%q at %s by %s", tool, held.Level, by)))
	}
	return words.And(named)
}

// DropDisconnectedLimits takes out every limit on a module's connection that
// prior held and c no longer holds, and answers the seats and units it took one
// from. As [Company.RemoveMCPServer] clears a server's: one left behind names
// nothing, and would hold back whatever takes the name next.
func (c *Company) DropDisconnectedLimits(prior *Company) (seats, units []string) {
	drop := func(limits *org.MCPLimits) bool {
		held := len(*limits)
		for _, name := range prior.Connections() {
			if _, still := c.Integrations.Connections[name]; !still {
				delete(*limits, name)
			}
		}
		dropped := len(*limits) < held
		if len(*limits) == 0 {
			*limits = nil
		}
		return dropped
	}
	for role := range c.EachRole() {
		if drop(&role.MCPLimits) {
			seats = append(seats, role.IdentityKey())
		}
	}
	for unit := range c.EachUnit() {
		if drop(&unit.MCPLimits) {
			units = append(units, unit.IdentityKey())
		}
	}
	return seats, units
}

// widened is every limit turning before into after lifts or loosens for an
// agent seat both hold, judged by the servers after declares
// ([OrgDiff.Widened]), ONLY WHERE IT CHANGES WHAT THE SEAT GETS:
//   - a server that reaches the seat after, on or not ([MCPServer.Reach]): a
//     limit lifted from a server nobody grants hands nothing, one lifted from a
//     turned-off server hands it the day it is turned back on;
//   - a tool whose entry does not already hold it as far, by its own level or
//     the entry's default: what the entry leaves to a tool's hints is decided
//     from a listing no document holds, so it is taken to run at allow;
//   - no tool of a server still turned off for the seat, nor of one it was
//     turned off before, which is listed once, as the server.
func widened(before, after *org.Organization, c *Company) []OrgWidening {
	if before == nil || after == nil {
		return nil
	}
	servers := map[string]*MCPServer{}
	for i := range c.MCPServers {
		servers[c.MCPServers[i].Name] = &c.MCPServers[i]
	}
	// A CONNECTION'S TOOLS reach the seats turned on at it, each at allow: no
	// entry of it holds one back.
	connected := map[string]map[string]RoleConnection{}
	for role := range c.EachRole() {
		connected[role.IdentityKey()] = role.Integrations.Connections
	}
	reach := func(name string, seat *org.Role) (holds func(string, org.ToolLimit) bool, reached bool) {
		if server, declared := servers[name]; declared {
			_, reached = server.Reach(seat)
			return server.Tools.holds, reached
		}
		return func(string, org.ToolLimit) bool { return false }, SeatAccessOn(connected[seat.Handle()][name].Enabled)
	}
	var out []OrgWidening
	for seat := range after.AllRoles() {
		was := before.Role(seat.Handle())
		if !seat.IsAgent() || was == nil || !was.IsAgent() {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(was.Limits)) {
			holds, reached := reach(name, seat)
			if !reached {
				continue
			}
			held, now := was.Limits[name], seat.LimitOn(name)
			switch {
			case now.Off:
				continue
			case held.Off:
				out = append(out, OrgWidening{Seat: seat.Handle(), Server: name})
				continue
			}
			for _, tool := range slices.Sorted(maps.Keys(held.Tools)) {
				level := held.Tools[tool].Level
				if still, ok := now.Tool(tool); ok && !level.Stricter(still) {
					continue
				}
				if holds(tool, level) {
					continue
				}
				out = append(out, OrgWidening{Seat: seat.Handle(), Server: name, Tool: tool})
			}
		}
	}
	slices.SortFunc(out, func(a, b OrgWidening) int {
		return cmp.Or(cmp.Compare(a.Seat, b.Seat), cmp.Compare(a.Server, b.Server), cmp.Compare(a.Tool, b.Tool))
	})
	return out
}
