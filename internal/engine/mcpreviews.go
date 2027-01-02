package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcpreview"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tracing"
)

// WHAT EACH MCP TOOL'S LEVEL WAS DECIDED ON, WATCHED; AND A SERVER'S FIRST
// LISTING, ACCEPTED (ADR-0078, internal/coord's mcpaccepted.go).
//
// A tool's level holds only for the definition it was decided on. This node's
// watched copy of every accepted definition decides each MCP call it files
// ([Engine.toolUnreviewed]), which servers a box gets ([Engine.boxServers]) and
// what the alarm counts; each beat of its listings' publisher accepts every
// server's first listing, and the changes of one set to auto-accept them.
//
// UNANSWERED IS UNREVIEWED: until the watch's first answer (a moment after
// start) a changed tool cannot be told from an accepted one, so every allowed
// tool asks a person and a box gets no server. No coordination store, no say.

// mcpReviews is this node's watched copy of the fleet's accepted definitions.
type mcpReviews struct {
	mu sync.RWMutex
	// records is every accepted definition by its key, and index the same
	// by server and tool, rebuilt with every change.
	records map[string]coord.MCPAcceptedTool
	index   mcpreview.Index
	// watching is whether this node watches the copy at all; answered
	// whether the watch's first answer is in; answering the keys the
	// current watch's first answer has delivered, nil once its marker has
	// come.
	watching  bool
	answered  bool
	answering map[string]struct{}
}

// watchReviews marks this node as one that watches the accepted definitions:
// from here on, a call decided before the watch's first answer is held
// ("unanswered is unreviewed").
func (e *Engine) watchReviews() {
	e.reviews.mu.Lock()
	e.reviews.watching = true
	e.reviews.mu.Unlock()
}

// watchMCPAccepted keeps the watched copy until ctx ends.
func (e *Engine) watchMCPAccepted(ctx context.Context) {
	e.watchReviews()
	// EVERY WATCH'S FIRST ANSWER REPLACES THE COPY: a record removed while a
	// lost watch reopened is in no answer, so it goes at the marker.
	watch := func(ctx context.Context) (<-chan coord.MCPAcceptedUpdate, error) {
		updates, err := e.backends.Fleet.WatchMCPAccepted(ctx)
		if err == nil {
			e.reviews.mu.Lock()
			e.reviews.answering = map[string]struct{}{}
			e.reviews.mu.Unlock()
		}
		return updates, err
	}
	marker := func(u coord.MCPAcceptedUpdate) bool {
		if u.Current {
			e.mcpAcceptedAnswered()
		}
		return u.Current
	}
	watchRecords(ctx, "mcp_accepted", watch, marker, e.applyMCPAccepted)
}

// applyMCPAccepted takes one change off the watch into the watched copy.
func (e *Engine) applyMCPAccepted(_ context.Context, u coord.MCPAcceptedUpdate) {
	r := &e.reviews
	key := coord.MCPAcceptedKey(u.Server, u.Tool)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.records == nil {
		r.records = map[string]coord.MCPAcceptedTool{}
	}
	if u.Accepted != nil {
		r.records[key] = *u.Accepted
	} else {
		delete(r.records, key)
	}
	if r.answering != nil {
		r.answering[key] = struct{}{}
	}
	r.index = mcpreview.IndexOf(slices.Collect(maps.Values(r.records)))
}

// mcpAcceptedAnswered ends a watch's first answer: every record it did not
// deliver was removed since the copy was last current.
func (e *Engine) mcpAcceptedAnswered() {
	r := &e.reviews
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.records {
		if _, delivered := r.answering[key]; !delivered {
			delete(r.records, key)
		}
	}
	r.answering, r.answered = nil, true
	r.index = mcpreview.IndexOf(slices.Collect(maps.Values(r.records)))
}

// toolUnreviewed is [mcpreview.Index.Unreviewed] by this node's copy, true for
// every tool until its first answer is in ("unanswered is unreviewed"): what
// this node's bridges decide a call by ([mcp.Supervision.Unreviewed]).
func (e *Engine) toolUnreviewed(server, tool, digest string) bool {
	r := &e.reviews
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.watching {
		return false
	}
	return !r.answered || r.index.Unreviewed(server, tool, digest)
}

// unreviewedDecider is what this node's bridges decide a call by: nil on a
// node with no coordination store, which has no fleet to agree with and holds
// no tool for a change.
func (e *Engine) unreviewedDecider() func(server, tool, digest string) bool {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return e.toolUnreviewed
}

// errMCPAcceptedUnanswered is a read of the accepted definitions before this
// node's watch has answered.
var errMCPAcceptedUnanswered = errors.New("engine: this node has not yet read the fleet's accepted " +
	"MCP tool definitions; ask again in a moment")

// MCPAccepted is every accepted definition in this node's watched copy,
// ordered by server and tool. An error until the watch has given its first
// answer, which is not a fleet that has accepted nothing.
func (e *Engine) MCPAccepted(context.Context) ([]coord.MCPAcceptedTool, error) {
	r := &e.reviews
	r.mu.RLock()
	defer r.mu.RUnlock()
	if !r.answered {
		return nil, errMCPAcceptedUnanswered
	}
	out := slices.Collect(maps.Values(r.records))
	coord.SortMCPAccepted(out)
	return out, nil
}

// acceptedRecords is every accepted definition in this node's copy, answered
// or not.
func (e *Engine) acceptedRecords() []coord.MCPAcceptedTool {
	r := &e.reviews
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Collect(maps.Values(r.records))
}

// reviewIndex is this node's copy by server and tool, and whether it has been
// answered.
func (e *Engine) reviewIndex() (mcpreview.Index, bool) {
	r := &e.reviews
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.index, r.answered
}

// reviewsWatched reports whether this node watches the accepted definitions.
func (e *Engine) reviewsWatched() bool {
	e.reviews.mu.RLock()
	defer e.reviews.mu.RUnlock()
	return e.reviews.watching
}

// baselineMCPTools accepts the first listing of every server in desired that
// no record names yet, as this node lists it (mcpreview's "a server's first
// listing is accepted as it is").
//
// READ FROM THE STORE BEFORE WRITING, not the watched copy alone: a copy a
// moment behind a peer that baselined the server would accept a tool added
// since as part of its first listing. A record is created only where none is
// held, so two nodes listing a server first at once accept the union.
func (e *Engine) baselineMCPTools(ctx context.Context, desired map[string]nodeListing, now time.Time) {
	index, answered := e.reviewIndex()
	if !answered {
		return
	}
	var pending []string
	for _, server := range slices.Sorted(maps.Keys(desired)) {
		if len(desired[server].listing.Tools) > 0 && !index.Baselined(server) {
			pending = append(pending, server)
		}
	}
	if len(pending) == 0 {
		return
	}
	held, err := e.backends.Fleet.ListMCPAccepted(ctx)
	if err != nil {
		log.WarnContext(ctx, "mcp_tools_baseline_unread", "servers", pending, "error", err,
			"detail", "the first listing of each is accepted at the next beat")
		return
	}
	stored := mcpreview.IndexOf(held)
	for _, server := range pending {
		if stored.Baselined(server) {
			continue
		}
		// KEPT counts records now in the store, written here or by a peer at
		// the same moment: one baselines the server, so a write refused after
		// it leaves the rest of the listing read as added.
		written, kept := 0, 0
		var putErr error
		for _, a := range mcpreview.Baseline(desired[server].listing, now) {
			var wrote bool
			if _, wrote, putErr = e.backends.Fleet.PutMCPAccepted(ctx, a, 0); putErr != nil {
				break
			}
			kept++
			if wrote {
				written++
			}
		}
		switch {
		case putErr != nil && kept == 0:
			log.WarnContext(ctx, "mcp_tools_baseline_not_written", "server", server, "error", putErr,
				"detail", "nothing of its first listing is accepted yet; it is accepted at the next beat")
		case putErr != nil:
			log.WarnContext(ctx, "mcp_tools_baseline_not_written", "server", server, "tools", kept,
				"error", putErr, "detail", "its first listing is accepted in part: each tool of it left "+
					"out reads as added, and asks a person before each call until somebody accepts it")
		default:
			log.InfoContext(ctx, "mcp_tools_baselined", "server", server, "tools", written,
				"detail", "the server's first listing is accepted as it is: a tool it changes or "+
					"adds from now asks a person before each call until somebody accepts the change")
		}
	}
}

// autoAcceptMCPChanges accepts and audits the changes of every server set to
// auto-accept them ([mcpreview.AutoAccepts]), each written at the version the
// store holds, so a peer at the same beat writes it once and only it audits.
func (e *Engine) autoAcceptMCPChanges(ctx context.Context, now time.Time) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return
	}
	live, ok := e.LiveMCPListings()
	index, answered := e.reviewIndex()
	if !ok || !answered {
		return
	}
	byServer := map[string][]coord.MCPListing{}
	for _, l := range live {
		byServer[l.Server] = append(byServer[l.Server], l)
	}
	var pending []string
	for i := range c.Config.MCPServers {
		entry := &c.Config.MCPServers[i]
		if entry.Tools.AutoAcceptChanges && entry.IsEnabled() &&
			len(mcpreview.AutoAccepts(byServer[entry.Name], index[entry.Name])) > 0 {
			pending = append(pending, entry.Name)
		}
	}
	if len(pending) == 0 {
		return
	}
	held, err := e.backends.Fleet.ListMCPAccepted(ctx)
	if err != nil {
		log.WarnContext(ctx, "mcp_tools_auto_accept_unread", "servers", pending, "error", err,
			"detail", "their changes are accepted at the next beat, and each changed tool asks first until then")
		return
	}
	stored := mcpreview.IndexOf(held)
	node := e.nodeID()
	for _, server := range pending {
		var accepted []mcpreview.Change
		for _, change := range mcpreview.AutoAccepts(byServer[server], stored[server]) {
			var version uint64
			if before, ok := stored[server][change.Tool]; ok {
				version = before.Version
			}
			_, wrote, putErr := e.backends.Fleet.PutMCPAccepted(ctx,
				mcpreview.AutoAccepting(server, change, node, now), version)
			if putErr != nil {
				log.WarnContext(ctx, "mcp_tools_auto_accept_not_written", "server", server,
					"tool", change.Tool, "error", putErr,
					"detail", "the change is accepted at the next beat, and the tool asks first until then")
				break
			}
			if wrote {
				accepted = append(accepted, change)
			}
		}
		if len(accepted) > 0 {
			e.auditAutoAccepted(ctx, server, node, accepted)
		}
	}
}

// auditAutoAccepted records changes accepted automatically as the node's own
// `mcp_server_acted`, each with what it moved ([types.MCPToolChangeRecord]).
// The records stand whether or not the audit lands; the log names them too.
func (e *Engine) auditAutoAccepted(ctx context.Context, server, node string, accepted []mcpreview.Change) {
	rec := types.MCPServerActed{ActorName: node, ActorKind: string(iam.ActorSystem),
		Action: types.MCPServerAutoAcceptChanges, Server: server, Outcome: types.AuditApplied}
	for _, c := range accepted {
		rec.Accepted = append(rec.Accepted, c.Tool)
		rec.Changes = append(rec.Changes, changeRecord(c))
	}
	log.InfoContext(ctx, "mcp_tools_auto_accepted", "server", server, "tools", rec.Accepted,
		"detail", "the server's entry sets tools.auto_accept_changes, so each change was accepted as listed")
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	ev := events.NewFrom(types.NewMCPServerActed(rec), tracing.TraceOf(ctx))
	ev.Source = types.OperatorSource
	// A FRESH BUDGET: the records are written, and the beat's may be spent.
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operator.AuditPublishBudget)
	defer cancel()
	if err := e.backends.Queue.Publish(publishCtx, topics.Event(ev.Type), ev); err != nil {
		log.WarnContext(ctx, "mcp_tools_auto_accept_not_audited", "server", server, "tools", rec.Accepted,
			"error", err, "detail", "the changes are accepted; this log line is their record")
	}
}

// changeRecord is what an audit keeps of a change accepted unreviewed: its
// kind, the parts it moved, and each definition's digest, words and hints.
func changeRecord(c mcpreview.Change) types.MCPToolChangeRecord {
	out := types.MCPToolChangeRecord{Tool: c.Tool, Kind: string(c.Kind), Loosened: c.Loosened}
	for _, p := range c.Parts {
		out.Parts = append(out.Parts, string(p))
	}
	if b := c.Before; b != nil && !b.Removed {
		out.Before = toolWords(b.Digest, b.Title, b.Description, b.Hints)
	}
	if a := c.After; a != nil {
		out.After = toolWords(a.Digest, a.Title, a.Description, a.Declared)
	}
	return out
}

// digestOfChange is the digest a change lists its tool under, "" for a removal.
func digestOfChange(c mcpreview.Change) string {
	if c.After == nil {
		return ""
	}
	return c.After.Digest
}

// toolWords is one definition as a change record keeps it.
func toolWords(digest, title, description string, h coord.MCPToolHints) *types.MCPToolWords {
	return &types.MCPToolWords{Digest: digest, Title: title, Description: description,
		ReadOnly: h.ReadOnly, Destructive: h.Destructive, Idempotent: h.Idempotent, OpenWorld: h.OpenWorld}
}

// acceptedDigests is every digest an accepted definition names: a definition
// the sweep keeps for as long as a change is shown beside it.
func acceptedDigests(accepted []coord.MCPAcceptedTool) map[string]struct{} {
	out := make(map[string]struct{}, len(accepted))
	for _, a := range accepted {
		if !a.Removed {
			out[a.Digest] = struct{}{}
		}
	}
	return out
}

// sweepMCPAccepted removes every accepted definition of a server the applied
// revision does not declare and no live listing names, reporting how many
// went, so a server added later under a removed one's name lists afresh.
//
// DECLARED OR LISTED KEEPS IT: else a node on a revision older than the one
// adding a server would remove its baseline while its listings are live, and
// the next beat would accept whatever it lists then. A node with no applied
// revision removes nothing.
func (e *Engine) sweepMCPAccepted(ctx context.Context, accepted []coord.MCPAcceptedTool,
	live []coord.MCPListing) (int64, error) {

	c := e.Company()
	if c == nil || c.Config == nil {
		return 0, nil
	}
	kept := map[string]struct{}{}
	for i := range c.Config.MCPServers {
		kept[c.Config.MCPServers[i].Name] = struct{}{}
	}
	for _, l := range live {
		kept[l.Server] = struct{}{}
	}
	var removed int64
	for _, a := range accepted {
		if _, ok := kept[a.Server]; ok {
			continue
		}
		gone, err := e.backends.Fleet.DeleteMCPAccepted(ctx, a.Server, a.Tool, a.Version)
		if err != nil {
			return removed, err
		}
		if gone {
			removed++
		}
	}
	return removed, nil
}

// changedConditions lays each server's tool changes over its condition
// (ADR-0078): how many changes hold a tool at Needs approval, how many of
// those claim less risk than before, the change seen first and when. A server
// whose listings or accepted copy this node has not read, or that no live node
// lists, is marked unread ([statelog.MCPServerCondition.ChangesUnread]): it
// raises nothing, rather than every allowed tool at once, and clears nothing.
//
// A REMOVAL OR A CHANGE THAT HOLDS NOTHING (a tool that already asks, or is
// blocked) is not counted: nothing waits on its review. Nor is a change its
// server's `tools.auto_accept_changes` accepts at the next beat.
//
// It reports whether the listings and the accepted copy were read at all.
func (e *Engine) changedConditions(ctx context.Context, c *Company, conds []statelog.MCPServerCondition) bool {
	live, ok := e.LiveMCPListings()
	index, answered := e.reviewIndex()
	if !ok || !answered {
		for i := range conds {
			conds[i].ChangesUnread = true
		}
		return false
	}
	at := make(map[string]int, len(conds))
	for i := range conds {
		at[conds[i].Server] = i
	}
	byServer := map[string][]coord.MCPListing{}
	for _, l := range live {
		byServer[l.Server] = append(byServer[l.Server], l)
	}
	var digests []string
	type pending struct {
		cond   *statelog.MCPServerCondition
		change mcpreview.Change
	}
	var holding []pending
	for i := range c.Config.MCPServers {
		entry := &c.Config.MCPServers[i]
		j, ok := at[entry.Name]
		if !ok {
			continue
		}
		if len(byServer[entry.Name]) == 0 {
			// NO LIVE NODE LISTS IT: a server stopped or not yet started, not
			// one whose changes were accepted. One that runs for each agent by
			// itself, and that no agent gets, runs nowhere: it has none.
			conds[j].ChangesUnread = entry.IsShared() || anAgentGets(c.Org, entry)
			continue
		}
		auto := map[string]bool{}
		if entry.Tools.AutoAcceptChanges {
			// ACCEPTED AT THE NEXT BEAT, so raised by nothing: the alarm
			// counts only what waits on a person.
			for _, c := range mcpreview.AutoAccepts(byServer[entry.Name], index[entry.Name]) {
				auto[c.Tool+"\n"+digestOfChange(c)] = true
			}
		}
		for _, change := range mcpreview.Changes(byServer[entry.Name], index[entry.Name]) {
			if auto[change.Tool+"\n"+digestOfChange(change)] || !mcpreview.Holds(entry.Tools, change) {
				continue
			}
			holding = append(holding, pending{&conds[j], change})
			if change.After.DefinitionKept {
				digests = append(digests, change.After.Digest)
			}
		}
	}
	seen := e.seenAt(ctx, digests)
	for _, p := range holding {
		cond := p.cond
		cond.Changes++
		if p.change.Loosened {
			cond.Loosened++
		}
		since := seen[p.change.After.Digest]
		if cond.Change.Tool == "" || datedBefore(since, cond.ChangeSince) {
			cond.ChangeSince = since
			cond.Change = statelog.MCPChangeNote{Tool: p.change.Tool, Kind: string(p.change.Kind),
				Loosened: p.change.Loosened}
		}
	}
	return true
}

// anAgentGets reports whether any agent of o is granted server.
func anAgentGets(o *org.Organization, server *config.MCPServer) bool {
	for seat := range o.AllRoles() {
		if seat.IsAgent() && server.Grants(seat) {
			return true
		}
	}
	return false
}

// seenAt is when the fleet first stored each definition digest names, by its
// definition record's stamp: what a change's `seen_at` is. A digest whose
// definition is not stored is left out.
func (e *Engine) seenAt(ctx context.Context, digests []string) map[string]time.Time {
	out := make(map[string]time.Time, len(digests))
	if len(digests) == 0 {
		return out
	}
	definitions, err := e.MCPToolDefinitions(ctx, slices.Compact(slices.Sorted(slices.Values(digests))))
	if err != nil {
		log.WarnContext(ctx, "mcp_change_definitions_unread", "error", err,
			"detail", "the changes are dated by the definitions this node holds")
	}
	for digest, s := range definitions {
		out[digest] = s.At
	}
	return out
}

// boxHoldsChange reports whether a box may not be given server because a tool
// of it is listed under a definition nobody accepted, and which: a box reaches
// a server whole, so no call it makes could be held for a person. True while
// this node has not read the fleet's listings or what was accepted.
func (e *Engine) boxHoldsChange(server string) (bool, string) {
	live, ok := e.LiveMCPListings()
	index, answered := e.reviewIndex()
	if !ok || !answered {
		return true, ""
	}
	for _, l := range live {
		if l.Server != server {
			continue
		}
		for _, t := range l.Tools {
			if !t.Blocked && index.Unreviewed(server, t.Raw, t.Digest) {
				return true, t.Raw
			}
		}
	}
	return false, ""
}

// withoutChangedServers takes out of a box's scoped servers every one a tool
// of which is held for a change ([Engine.boxHoldsChange]), saying so: the seat
// reaches the server's tools over the bridge instead, where each call is
// decided.
func (e *Engine) withoutChangedServers(ctx context.Context, seat string,
	servers map[string]sandbox.MCPServer) map[string]sandbox.MCPServer {

	if !e.reviewsWatched() {
		return servers
	}
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		held, tool := e.boxHoldsChange(name)
		if !held {
			continue
		}
		delete(servers, name)
		detail := "the executor is not given this server in its box: this node has not yet read " +
			"which of its tools' definitions were accepted, and a box reaches a server whole"
		if tool != "" {
			detail = "the executor is not given this server in its box: " + tool + " changed since " +
				"its level was decided (or was added), and asks a person before each call until " +
				"somebody accepts the change, which a box reaching the server whole could not; the " +
				"seat reaches its tools over the bridge"
		}
		log.WarnContext(ctx, "sandbox_mcp_server_changed", "seat", seat, "server", name,
			"tool", tool, "detail", detail)
	}
	if len(servers) == 0 {
		return nil
	}
	return servers
}
