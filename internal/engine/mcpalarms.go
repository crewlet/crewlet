package engine

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE MCP ALARMS' INPUTS (M11): each configured server's condition joined
// across every live node's status record rows for it, judged at the thresholds
// the restart schedule and the provisioning pass keep
// ([statelog.KindMCPServerFailing] and the three beside it).
//
// FLEET-WIDE: an instance is down on its own node and a wait held on its
// seat's, and every node writes its servers on its status record within a
// renew period, so one listing of the records, joined to the presence leases,
// is every server's condition, the same on every data node.
// It is the model alarms' listing ([Engine.entriesReading]), which carries the
// last good one across a blip. `mcp_servers_status` sums the same three counts
// over the same rows, so the alarm and the page cannot disagree.

// mcpConditions joins every node's MCP rows into one condition per server the
// active configuration runs, in name order; one only a node on another
// revision reports is that node's apply, which the control plane names, and
// gets none.
//
// grants are the OAuth grants by server ([Engine.grantsReading]). Only a server
// a person signs in to gets a sign-in condition: nobody signs in to a service
// identity's, and a credential its vendor refuses fails its instances, which
// the failing and partial kinds read.
func mcpConditions(c *Company, statuses map[string]coord.NodeStatusRecord,
	grants map[string]coord.OAuthGrant, now time.Time) []statelog.MCPServerCondition {

	servers := make([]string, 0, len(c.Config.MCPServers))
	signedIn := map[string]bool{}
	for i := range c.Config.MCPServers {
		if c.Config.MCPServers[i].IsEnabled() {
			servers = append(servers, c.Config.MCPServers[i].Name)
			signedIn[c.Config.MCPServers[i].Name] = c.Config.MCPServers[i].PersonSignIn()
		}
	}
	slices.Sort(servers)
	nodes := slices.Sorted(maps.Keys(statuses))
	out := make([]statelog.MCPServerCondition, 0, len(servers))
	for _, server := range servers {
		cond := statelog.MCPServerCondition{Server: server}
		refused := map[string]struct{}{}
		for _, node := range nodes {
			for _, row := range statuses[node].MCP {
				if row.Server != server {
					continue
				}
				cond.Started += row.Started
				cond.Failed += row.Failed
				cond.Waiting += row.Waiting
				// THE INSTANCE DOWN LONGEST ACROSS THE FLEET, ties to the
				// lower node id: each row already names its own node's
				// longest, with its failure, seat and class beside it.
				if row.Failed > 0 && datedBefore(row.DownSince, cond.DownSince) {
					cond.DownSince = row.DownSince
					cond.Down = statelog.MCPInstanceNote{Node: node, Seat: c.Org.AgentHandleByID(row.ErrorSeat),
						Class: row.ErrorClass, Said: row.Error}
				}
				if row.Waiting > 0 && datedBefore(row.WaitingSince, cond.WaitingSince) {
					cond.WaitingSince = row.WaitingSince
					cond.Wait = statelog.MCPInstanceNote{Node: node, Seat: c.Org.AgentHandleByID(row.WaitSeat),
						Said: row.Wait}
				}
				for _, r := range row.Refused {
					refused[r.Tool] = struct{}{}
				}
				cond.RefusedCount = max(cond.RefusedCount, row.RefusedCount)
			}
		}
		cond.Refused = slices.Sorted(maps.Keys(refused))
		cond.RefusedCount = max(cond.RefusedCount, len(cond.Refused))
		if signedIn[server] {
			cond.SignIn = signInCondition(grants, server, now)
		}
		out = append(out, cond)
	}
	return out
}

// signInCondition is a server's sign-in as its grant record holds it at now, or
// none held.
func signInCondition(grants map[string]coord.OAuthGrant, server string, now time.Time) *statelog.MCPSignInCondition {
	g, held := grants[server]
	if !held {
		return &statelog.MCPSignInCondition{}
	}
	out := &statelog.MCPSignInCondition{Held: true, Failure: g.Failure}
	if g.FailedAt != nil {
		out.FailedAt = *g.FailedAt
	}
	out.Expiry, _ = g.Ends(now)
	return out
}

// grantsReading is every MCP server's OAuth grant, by server, for an alarm
// reading: read afresh where a person signs c in to any server, and the last
// good reading carried across a store that cannot answer, as the status records
// are. Nil where no server is signed in to by a person's grant.
func (e *Engine) grantsReading(ctx context.Context, c *Company, out *statelog.Reading) map[string]coord.OAuthGrant {
	if !slices.ContainsFunc(c.Config.MCPServers, func(s config.MCPServer) bool { return s.PersonSignIn() }) ||
		e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	in := &e.entryInputs
	grants, err := e.backends.Fleet.ListOAuthGrants(ctx, coord.MCPGrantFamily)
	in.mu.Lock()
	defer in.mu.Unlock()
	if err != nil {
		log.WarnContext(ctx, "mcp_alarms_grants_unread", "error", err,
			"detail", "the MCP sign-in alarms are judged on the last grants this node read")
		out.Misses(statelog.SourceGrants, in.grants != nil)
		return in.grants
	}
	in.grants = make(map[string]coord.OAuthGrant, len(grants))
	for _, g := range grants {
		in.grants[g.Name] = g
	}
	return in.grants
}

// heldConditions lays the calls the fleet's runs hold for a person's approval
// over each server's condition (ADR-0077): how many still wait on an answer,
// and the one waiting longest, ties to the lower turn id so every data node
// names the same one. A call already answered, or whose run is not parked on
// it, waits on nobody; a server no condition names (turned off, or not this
// revision's) raises nothing.
//
// OFF THE RUNS, NOT THE HEARTBEAT: a held call is a run's question, on the
// run's row in the coordination store, which every node reads alike.
func heldConditions(conds []statelog.MCPServerCondition, runs []sandbox.PendingRun) {
	at := make(map[string]int, len(conds))
	for i := range conds {
		at[conds[i].Server] = i
	}
	runs = slices.Clone(runs)
	slices.SortFunc(runs, func(a, b sandbox.PendingRun) int { return cmp.Compare(a.TurnID, b.TurnID) })
	for _, run := range runs {
		held := run.HeldCall
		if held == nil || held.LaunchID != run.LaunchID || run.Answer != nil ||
			!slices.Contains(sandbox.Awaiting, run.Status) {
			continue
		}
		i, ok := at[held.Server]
		if !ok {
			continue
		}
		cond := &conds[i]
		cond.Approvals++
		if datedBefore(held.HeldAt, cond.ApprovalSince) {
			cond.ApprovalSince = held.HeldAt
			cond.Approval = statelog.MCPApprovalNote{Seat: run.AgentHandle, Tool: held.Tool}
		}
	}
}
