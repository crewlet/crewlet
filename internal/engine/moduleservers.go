package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
)

// THE VENDOR'S OWN MCP SERVERS, WHICH A MODULE NAMES FOR ITS AGENTS. Each is one
// more of a seat's servers (seatservers.go): it is connected to while this node
// holds the seat, brought back when it goes, and let go once the agent is off at
// the connection or what it signs in with changed. It differs in two ways. Each
// request is signed as it is sent ([call.Server]), and its tools are filed under
// the connection, beside the ones the module's file writes down.
//
// EACH OF ITS TOOLS RUNS, as the file's own do: turning the agent on at the
// connection is what allows them, and a company's limits hold them back.

// connectionServed is the connection a server is of, and false for a server of
// the company's own.
func connectionServed(server string) (string, bool) {
	return coord.MCPServerStatus{Server: server}.Connection()
}

// moduleServers is each vendor's server the seat is connected to. One it needs
// something for that nobody filled in is none, which the connection's page says
// as it does for all else there.
func (e *Engine) moduleServers(ctx context.Context, c *Company, seat *org.Role) []mcp.Spec {
	var out []mcp.Spec
	for _, name := range slices.Sorted(maps.Keys(c.connections)) {
		conn := c.connections[name]
		agent := conn.Module.Agent
		if agent == nil || len(agent.Servers) == 0 || !conn.On(seat.Handle()) || seat.LimitOn(name).Off {
			continue
		}
		if missing, _, err := e.moduleWaits(ctx, conn, seat.Handle()); err != nil {
			log.ErrorContext(ctx, "module_server_unconfigured", "connection", name, "seat", seat.Handle(), "error", err)
			continue
		} else if missing {
			continue // its tools say what for
		}
		by, err := e.moduleSender(conn)
		if err != nil {
			log.ErrorContext(ctx, "module_server_unconfigured", "connection", name, "seat", seat.Handle(), "error", err)
			continue
		}
		for i := range agent.Servers {
			server := &agent.Servers[i]
			if conn.WorksAsCompany(seat.Handle()) && conn.Module.ServerNeedsOwn(server) {
				continue
			}
			to, err := by.caller.Server(ctx, server, seat.Handle())
			if errors.Is(err, call.ErrNotServed) {
				continue
			}
			if err != nil {
				report := log.ErrorContext
				if _, missing := errors.AsType[*module.Missing](err); missing {
					report = log.DebugContext // said on the connection's page, and found on every pass
				}
				report(ctx, "module_server_unconfigured", "connection", name, "server", server.Name,
					"seat", seat.Handle(), "error", err)
				continue
			}
			out = append(out, mcp.Spec{
				Name: mcp.InstanceName(coord.ConnectionServer(name, server.Name), seat.Name), Transport: mcp.TransportHTTP,
				URL: to.Address(), Through: to, Connection: name, Place: i,
				ToolPrefix: module.ToolName(name, ""), Levels: mcp.Levels{Default: mcp.LevelAllow},
			})
		}
	}
	return out
}

// sameServer reports whether an MCP server's instance of that name is what
// serves entry.
func sameServer(entry tools.Entry, instance string) bool {
	t, ok := entry.Tool.(*mcp.Tool)
	return ok && t.Instance() == instance
}

// moduleServerFindings is what the fleet's nodes say of the servers of c: one
// that gives an agent no tools now, and each tool of theirs that no agent has.
func (e *Engine) moduleServerFindings(ctx context.Context, c *connection.Connection) []integration.Finding {
	if c.Module.Agent == nil || len(c.Module.Agent.Servers) == 0 {
		return nil
	}
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{MCP: true})
	if err != nil {
		log.WarnContext(ctx, "module_servers_unread", "connection", c.Name, "error", err)
		return nil
	}
	live := coord.LiveNodeStatuses(records, leases)
	return e.serversOf(c, slices.Collect(maps.Values(live)))
}

// serversOf is what records say of the servers of c.
func (e *Engine) serversOf(c *connection.Connection, records []coord.NodeStatusRecord) []integration.Finding {
	var down []coord.MCPServerStatus
	long, taken := map[string]bool{}, map[string]bool{}
	for _, r := range records {
		for _, row := range r.MCP {
			if name, ofModule := connectionServed(row.Server); !ofModule || name != c.Name {
				continue
			}
			if row.Failed > 0 {
				down = append(down, row)
			}
			for _, t := range row.Refused {
				if t.Reason == string(mcp.NameTooLong) {
					long[t.Tool] = true
				} else {
					taken[t.Tool] = true
				}
			}
			for _, t := range row.Shadowed {
				taken[t.Tool] = true
			}
		}
	}
	return serverFindings(c, down, long, taken, func(seat uuid.UUID) string { return e.roleName(seat, "") })
}

func serverFindings(
	c *connection.Connection, down []coord.MCPServerStatus, long, taken map[string]bool, nameOf func(uuid.UUID) string,
) []integration.Finding {
	finding := integration.Finding{Kind: integration.FindingCoveragePartial, Subject: "integrations." + c.Name}
	var out []integration.Finding
	if len(down) > 0 {
		slices.SortStableFunc(down, func(a, b coord.MCPServerStatus) int {
			return cmp.Or(a.DownSince.Compare(b.DownSince), cmp.Compare(a.Server, b.Server))
		})
		who := cmp.Or(nameOf(down[0].ErrorSeat), "An agent")
		// A ROW NAMES ONE AGENT and counts them, and one agent can lack two servers.
		if slices.ContainsFunc(down, func(row coord.MCPServerStatus) bool {
			return row.Failed > 1 || row.ErrorSeat != down[0].ErrorSeat
		}) {
			who += " and others"
		}
		why, remedy := whyDown(mcp.FailureClass(down[0].ErrorClass), c.Module.Title)
		f := finding
		f.Title = "Some tools can't be reached"
		f.Detail = who + " can't use the tools " + c.Module.Title + " serves itself: " + why + ". Crewlet tries again on its own"
		f.Remedy = remedy
		out = append(out, f)
	}
	if len(long) > 0 {
		names := slices.Sorted(maps.Keys(long))
		longest := 0
		for _, n := range names {
			longest = max(longest, len(n)-len(module.ToolName(c.Name, "")))
		}
		f := finding
		f.Subjects, f.Title = names, "Some tools have too long a name"
		f.Detail = integration.Count(len(names), "tool") + " of " + c.Module.Title + "'s can't be called by every model, so no agent has it"
		if most := harnessprofile.ToolNameMax() - longest - len(module.ToolName("", "")); most > 0 {
			f.Remedy = fmt.Sprintf("Connect it under a name of at most %d characters", most)
		}
		out = append(out, f)
	}
	if len(taken) > 0 {
		names := slices.Sorted(maps.Keys(taken))
		f := finding
		f.Subjects, f.Title = names, "Some tools are left out"
		f.Detail = words.And(names[:min(len(names), 3)]) + " would have the name of another tool, which agents have in its place"
		out = append(out, f)
	}
	return out
}

// whyDown is why a server gives an agent no tools, for a person, and what they can
// do about it where that is theirs. The vendor's own words are in the node's log.
func whyDown(class mcp.FailureClass, title string) (why, remedy string) {
	switch class {
	case mcp.FailCredentialRejected, mcp.FailNeedsSignIn:
		return "its server refuses how the agent signs in", "Check the agent's credential at " + title
	case mcp.FailMissingPermission:
		return "its server doesn't allow the agent's account", "Check what the agent's account may do at " + title
	case mcp.FailRateLimited:
		return "its server asked for fewer requests", ""
	case mcp.FailNoEndpoint, mcp.FailNotMCP, mcp.FailOldProtocol:
		return "what answers at its server's address offers no tools this version can use", ""
	}
	return "its server doesn't answer", ""
}
