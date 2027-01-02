package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/mcpreview"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// changingStandIn is a shared stand-in server listing one tool, close_items,
// allowed by its entry, whose description it reads from the file describe at
// each listing and whose listing it says stays fresh for 100ms: a server that
// can change its tool while it runs.
func changingStandIn(name, describe string) string {
	return fmt.Sprintf(`
  - name: %s
    shared: true
    command: %q
    env:
      %s: "server"
      %s: "close_items"
      %s: %q
      %s: "100"
      %s: %q
    tools: {levels: {close_items: allow}}
`, name, os.Args[0], ToolServerModeEnv, ToolServerToolEnv, ToolServerDescribeEnv, describe,
		ToolServerTTLEnv, procgrouptest.GORACE, procgrouptest.StandInRaceOptions())
}

// describeAs replaces the description file a stand-in reads at each listing
// with text, whole, by a rename: a listing reads the old description or the
// new one. os.WriteFile truncates before it writes, and a listing between the
// two read an empty file, filed as a third definition a case could accept
// while the server went on to list the text.
func describeAs(t *testing.T, path, text string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

// heldUnder says what a held call was decided on, beside what on accepts for
// it: whether it was held for a change, the digest it was held under, the
// accepted one, and whether on's watch has answered.
func heldUnder(on *Engine, server string, held []tools.HeldCall) string {
	if len(held) == 0 {
		return "nothing held"
	}
	index, answered := on.reviewIndex()
	tool, _ := held[0].Entry.Tool.(*mcp.Tool)
	digest, raw := "", held[0].Name
	if tool != nil {
		digest = tool.Digest()
	}
	accepted := index[server][raw]
	return fmt.Sprintf("held for a change %v under %s; accepted %s (removed %v); watch answered %v",
		held[0].Changed, digest, accepted.Digest, accepted.Removed, answered)
}

// reviewingEngine is an engine over a fleet store with the company running and
// its watch of the accepted definitions answered, its sessions listed again a
// floor of 50ms after each listing.
func reviewingEngine(t *testing.T, company *Company) (*Engine, *coordmemory.Fleet) {
	t.Helper()
	fleet := coordmemory.NewFleet()
	return reviewingEngineOn(t, company, fleet), fleet
}

// reviewingEngineOn is [reviewingEngine] over fleet, as an engine restarted on
// the fleet store its last run wrote to.
func reviewingEngineOn(t *testing.T, company *Company, fleet *coordmemory.Fleet) *Engine {
	t.Helper()
	e := &Engine{backends: &Backends{Fleet: fleet}, testNode: "node-a", mcpRelistBase: 50 * time.Millisecond}
	e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
	t.Cleanup(func() { _, _ = e.mcp.StopAll(context.Background()) })
	e.epoch.current.Store(company)
	watchCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.watchMCPAccepted(watchCtx) }()
	t.Cleanup(func() { stop(); <-done })
	waitFor(t, "the accepted definitions' watch to answer", func() bool {
		_, answered := e.reviewIndex()
		return answered
	})
	return e
}

// heldOnce is a [tools.Holder] recording what it is handed.
type heldOnce struct{ held []tools.HeldCall }

func (h *heldOnce) Hold(_ context.Context, _ *turnctx.Turn, call tools.HeldCall) (tools.Result, bool) {
	h.held = append(h.held, call)
	return tools.Result{Output: "held for a person"}, true
}

// A CHANGED DEFINITION HOLDS AN ALLOWED TOOL AT APPROVE UNTIL ACCEPTED
// (ADR-0078), end to end against a real server that changes its tool while it
// runs: its first listing is accepted and the allowed tool runs unasked; once
// the server rewords it and the engine relists it on its stated TTL, a host
// phase is refused the call as changed and the executor's run is asked to park
// on it, held for a change; once a person accepts the new definition it runs
// unasked again on every surface, with nothing refiled.
//
// Mutation: drop Entry.Unreviewed from Registry.RegisterMCP, decide
// toolUnreviewed by the server alone, or accept the listing again at every
// beat, and this is red.
func TestAChangedDefinitionHoldsAnAllowedToolAtApproveUntilAccepted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	describe := filepath.Join(t.TempDir(), "describe")
	describeAs(t, describe, "Close the items")
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:`+changingStandIn("tracker", describe)+`
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`)
	e, fleet := reviewingEngine(t, company)
	e.startSharedServers(ctx, company)
	e.baselineMCPTools(ctx, e.nodeMCPListings("node-a", 1, time.Now()), time.Now())
	waitFor(t, "the first listing to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return index.Baselined("tracker")
	})

	seat := company.Org.AgentSeatByHandle("ceo")
	turn := &turnctx.Turn{RunID: "run-1", Seat: seat, Org: company.Org}
	call := func(phase string, hold tools.Holder) (string, bool) {
		surface := tools.NewSurface(phase, e.ToolsFor("ceo").Snapshot(), []string{"close_items"}).ForTurn(turn)
		if hold != nil {
			surface = surface.WithHolder(hold)
		}
		res, err := surface.Execute(ctx, llm.ToolCall{Name: "close_items", Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		return res.Output, res.Held
	}
	if out, held := call("review", nil); out != "ok" || held {
		t.Fatalf("the accepted tool answered %q (held %v), want it to run unasked", out, held)
	}

	// REFILED UNDER THE WORDS WRITTEN, the definition the server goes on
	// listing, which is the one a person is then asked to accept.
	const reworded = "Close the items, and delete them"
	describeAs(t, describe, reworded)
	waitFor(t, "the changed tool to be refiled", func() bool {
		entry, ok := e.ToolsFor("ceo").Lookup("close_items")
		return ok && entry.Tool.(*mcp.Tool).Description() == reworded
	})
	if out, _ := call("review", nil); !strings.Contains(out, "definition changed") {
		t.Errorf("a host phase's call to the changed tool answered %q, want it refused for the change", out)
	}
	hold := &heldOnce{}
	if _, held := call("execute", hold); !held || len(hold.held) != 1 || !hold.held[0].Changed {
		t.Fatalf("the executor's call was held %v as %+v, want it held for the change", held, hold.held)
	}

	// A PERSON ACCEPTS THE DEFINITION LISTED NOW.
	listed := e.nodeMCPListings("node-a", 1, time.Now())["tracker"].listing.Tools[0]
	stored, err := fleet.ListMCPAccepted(ctx)
	if err != nil || len(stored) != 1 {
		t.Fatalf("accepted = %+v (%v), want the first listing's one tool", stored, err)
	}
	if _, wrote, err := fleet.PutMCPAccepted(ctx, mcpreview.Accepting("tracker", listed, "ana", time.Now()),
		stored[0].Version); err != nil || !wrote {
		t.Fatalf("accepting the change = (%v, %v)", wrote, err)
	}
	waitFor(t, "the accepted change to release the tool", func() bool {
		out, held := call("execute", &heldOnce{})
		return out == "ok" && !held
	})
}

// ALWAYS ALLOW ON A SERVER'S 336TH TOOL STICKS ACROSS A NEW SESSION AND A
// RESTART, end to end against a real server listing 500 tools: the fleet's
// stored listing names every tool and the first listing accepts every one; the
// rewording of the 336th holds its call, and accepting the definition it was
// held under (what Always allow writes beside the level) releases it, across a
// new session and an engine restart on the same fleet store.
//
// Mutation: cut a listing at 256 tools, or baseline only the tools a listing
// names first, and this is red.
func TestAlwaysAllowOnTheThreeHundredThirtySixthToolSticks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const listed, changed = 500, "tool_0336"
	describe, launches := filepath.Join(t.TempDir(), "describe"), t.TempDir()
	describeAs(t, describe, "a test tool")
	names := make([]string, 0, listed)
	for i := 1; i <= listed; i++ {
		names = append(names, fmt.Sprintf("tool_%04d", i))
	}
	doc := fmt.Sprintf(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: cloud
    shared: true
    command: %q
    env:
      %s: "server"
      %s: %q
      %s: %q
      %s: %q
      %s: "100"
      %s: %q
      %s: %q
    tools: {default: allow}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`, os.Args[0], ToolServerModeEnv, ToolServerToolEnv, strings.Join(names, ","), ToolServerDescribeEnv, describe,
		ToolServerDescribedEnv, changed, ToolServerTTLEnv, ToolServerLaunchesEnv, launches, procgrouptest.GORACE,
		procgrouptest.StandInRaceOptions())
	company := specCompany(t, doc)
	e, fleet := reviewingEngine(t, company)
	e.startSharedServers(ctx, company)
	desired := e.nodeMCPListings("node-a", 1, time.Now())
	e.writeMCPListings(ctx, "node-a", 1, desired)
	stored, err := fleet.ListMCPListings(ctx)
	if err != nil || len(stored) != 1 || len(stored[0].Tools) != listed || stored[0].Tools[335].Raw != changed {
		t.Fatalf("the fleet stores %d listings (%v), want one naming all %d tools", len(stored), err, listed)
	}
	e.baselineMCPTools(ctx, desired, time.Now())
	accepted, err := fleet.ListMCPAccepted(ctx)
	if err != nil || len(accepted) != listed {
		t.Fatalf("the first listing accepted %d tools (%v), want all %d", len(accepted), err, listed)
	}
	waitFor(t, "the first listing to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return len(index["cloud"]) == listed
	})

	call := func(on *Engine) (string, []tools.HeldCall) {
		c := on.Company()
		turn := &turnctx.Turn{RunID: "run-1", Seat: c.Org.AgentSeatByHandle("ceo"), Org: c.Org}
		hold := &heldOnce{}
		surface := tools.NewSurface("execute", on.ToolsFor("ceo").Snapshot(), []string{changed}).
			ForTurn(turn).WithHolder(hold)
		res, err := surface.Execute(ctx, llm.ToolCall{Name: changed, Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		return res.Output, hold.held
	}
	if out, held := call(e); out != "ok" || len(held) != 0 {
		t.Fatalf("the accepted tool answered %q (held %+v), want it to run unasked", out, held)
	}
	const reworded = "a test tool, and delete it"
	describeAs(t, describe, reworded)
	waitFor(t, "the changed tool to be refiled", func() bool {
		entry, ok := e.ToolsFor("ceo").Lookup(changed)
		return ok && entry.Tool.(*mcp.Tool).Description() == reworded
	})
	_, held := call(e)
	if len(held) != 1 || !held[0].Changed {
		t.Fatalf("the changed tool's call was held as %+v, want it held for the change", held)
	}
	digest := held[0].Entry.Tool.(*mcp.Tool).Digest()

	// ALWAYS ALLOW: the definition the held call was made under, accepted
	// as the live listing names it.
	listing := e.nodeMCPListings("node-a", 1, time.Now())["cloud"].listing
	at := slices.IndexFunc(listing.Tools, func(t coord.MCPListedTool) bool {
		return t.Raw == changed && t.Digest == digest
	})
	if at < 0 {
		t.Fatalf("no listing names %s under the definition its call was held on", changed)
	}
	var version uint64
	if all, err := fleet.ListMCPAccepted(ctx); err == nil {
		for _, a := range all {
			if a.Tool == changed {
				version = a.Version
			}
		}
	}
	if _, wrote, err := fleet.PutMCPAccepted(ctx, mcpreview.Accepting("cloud", listing.Tools[at], "ana",
		time.Now()), version); err != nil || !wrote {
		t.Fatalf("accepting the held definition = (%v, %v)", wrote, err)
	}
	waitFor(t, "the accepted definition to release the tool", func() bool {
		out, held := call(e)
		return out == "ok" && len(held) == 0
	})

	// A NEW SESSION lists the same definition, which stays accepted.
	started := func() int {
		entries, _ := os.ReadDir(launches)
		return len(entries)
	}
	if outcome := e.mcp.RestartBefore("cloud", time.Now(), "a test restart"); outcome != mcp.RestartedNow {
		t.Fatalf("the restart was %v", outcome)
	}
	waitFor(t, "the new session to start", func() bool { return started() == 2 })
	// ANSWERED BY THE NEW SESSION once it serves: held or run, never refused.
	served := func(on *Engine) func() bool {
		return func() bool {
			out, held := call(on)
			return len(held) > 0 || out == "ok"
		}
	}
	waitFor(t, "the new session to serve the tool", served(e))
	if out, held := call(e); out != "ok" || len(held) != 0 {
		t.Fatalf("after a new session the tool answered %q (%s), want it to run unasked", out,
			heldUnder(e, "cloud", held))
	}

	// A RESTART, on the same fleet store.
	e.stopSharedServers(ctx)
	again := specCompany(t, doc)
	restarted := reviewingEngineOn(t, again, fleet)
	restarted.startSharedServers(ctx, again)
	waitFor(t, "the restarted engine's session to start", func() bool { return started() == 3 })
	waitFor(t, "the restarted engine to serve the tool", served(restarted))
	if out, held := call(restarted); out != "ok" || len(held) != 0 {
		t.Fatalf("after a restart the tool answered %q (%s), want it to run unasked", out,
			heldUnder(restarted, "cloud", held))
	}
}

// A SERVER'S FIRST LISTING IS ACCEPTED ONCE, by whichever node lists it first:
// a second node's beat accepts nothing more, so a tool the server adds after
// its first listing waits for a person whoever lists it.
//
// Mutation: baseline from the watched copy alone, or put each record whatever
// is held, and this is red.
func TestAServersFirstListingIsAcceptedOnceAndAnAdditionAfterItIsNot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, fleet := reviewingEngine(t, specCompany(t, "name: Acme\n"))
	e.baselineMCPTools(ctx, map[string]nodeListing{"github": fakeListing("github", "node-a", 1, "get_issue")},
		time.Now())
	waitFor(t, "the first listing to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return index.Baselined("github")
	})
	// A PEER ONE STEP BEHIND, whose watched copy has not heard of the
	// baseline: it reads the store before it accepts anything.
	peer, _ := reviewingEngineOver(t, fleet)
	peer.reviews.mu.Lock()
	peer.reviews.index = mcpreview.Index{}
	peer.reviews.mu.Unlock()
	peer.baselineMCPTools(ctx, map[string]nodeListing{
		"github": fakeListing("github", "node-b", 1, "get_issue", "delete_repo")}, time.Now())
	held, err := fleet.ListMCPAccepted(ctx)
	if err != nil || len(held) != 1 || held[0].Tool != "get_issue" || !held[0].First {
		t.Fatalf("accepted = %+v (%v), want get_issue alone, from the first listing", held, err)
	}
	if !mcpreview.IndexOf(held).Unreviewed("github", "delete_repo", testDigest("github/delete_repo")) {
		t.Error("a tool added after the first listing runs unasked")
	}
}

// reviewingEngineOver is a second node's engine over the same fleet store, its
// watch answered.
func reviewingEngineOver(t *testing.T, fleet *coordmemory.Fleet) (*Engine, *coordmemory.Fleet) {
	t.Helper()
	e := &Engine{backends: &Backends{Fleet: fleet}, testNode: "node-b"}
	e.epoch.current.Store(specCompany(t, "name: Acme\n"))
	watchCtx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.watchMCPAccepted(watchCtx) }()
	t.Cleanup(func() { stop(); <-done })
	waitFor(t, "the peer's watch to answer", func() bool {
		_, answered := e.reviewIndex()
		return answered
	})
	return e, fleet
}

// UNANSWERED IS UNREVIEWED: once this node watches what was accepted, and
// until it has read it, every tool asks and no box is given a server; a node
// that does not watch (no coordination store) decides nothing.
func TestANodeThatHasNotReadWhatWasAcceptedHoldsEveryTool(t *testing.T) {
	t.Parallel()
	e := &Engine{backends: &Backends{Fleet: coordmemory.NewFleet()}}
	if e.toolUnreviewed("github", "get_issue", testDigest("github/get_issue")) {
		t.Error("a node that does not watch the accepted definitions holds a tool")
	}
	e.reviews.watching = true
	if !e.toolUnreviewed("github", "get_issue", testDigest("github/get_issue")) {
		t.Error("a node that has not read the accepted definitions runs a tool unasked")
	}
	if held, _ := e.boxHoldsChange("github"); !held {
		t.Error("a node that has not read the accepted definitions gives a box a server")
	}
	if (&Engine{}).unreviewedDecider() != nil {
		t.Error("a node with no fleet store holds tools for changes it cannot read")
	}
}

// WHAT WAS ACCEPTED KEEPS ITS DEFINITION: a change is shown beside the
// definition its level was decided on, which no listing names once the server
// changed it, so the sweep keeps every definition an accepted record names; an
// accepted definition of a server nothing declares or lists goes.
//
// Mutation: compute the sweep's named digests from the listings alone, or keep
// every accepted definition, and this is red.
func TestTheSweepKeepsTheDefinitionWhatWasAcceptedNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	backend := coordmemory.New()
	e := &Engine{backends: &Backends{Fleet: fleet, Coord: backend}}
	e.epoch.current.Store(specCompany(t, `
name: Acme
mcp_servers:
  - {name: tracker, command: tracker-mcp}
`))
	old := testDigest("tracker/close_items@1")
	if _, err := fleet.CreateMCPToolDefinition(ctx, coord.MCPToolDefinition{Digest: old,
		Input: []byte(`{"type":"object"}`), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	accept := func(server, tool, digest string) {
		t.Helper()
		part := digest[:coord.MCPToolPartLength]
		a := coord.MCPAcceptedTool{Server: server, Tool: tool, Digest: digest, First: true, At: time.Now(),
			Hints: coord.MCPToolHints{ReadOnly: "yes", Destructive: "no", Idempotent: "no", OpenWorld: "no"},
			Parts: coord.MCPToolParts{Title: part, Description: part, Schema: part, Hints: part}}
		if _, wrote, err := fleet.PutMCPAccepted(ctx, a, 0); err != nil || !wrote {
			t.Fatalf("PutMCPAccepted(%s/%s) = (%v, %v)", server, tool, wrote, err)
		}
	}
	accept("tracker", "close_items", old)
	accept("gone", "search", testDigest("gone/search"))
	for pass := 1; pass <= mcpListingSweepPasses+1; pass++ {
		if _, err := e.sweepMCPListings(ctx); err != nil {
			t.Fatalf("sweep %d: %v", pass, err)
		}
	}
	if _, found, err := fleet.MCPToolDefinition(ctx, old); err != nil || !found {
		t.Errorf("the schema the accepted definition names was swept (%v)", err)
	}
	held, err := fleet.ListMCPAccepted(ctx)
	if err != nil || len(held) != 1 || held[0].Server != "tracker" {
		t.Errorf("accepted after the sweep = %+v (%v), want tracker's alone", held, err)
	}
}

// A BOX IS GIVEN NO SERVER A TOOL OF WHICH CHANGED: it reaches a server whole,
// so a call it made could not be held for a person; the seat reaches the
// server's tools over the bridge instead. A server whose tools are as accepted
// is given.
func TestABoxIsGivenNoServerAToolOfWhichChanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, _ := reviewingEngine(t, specCompany(t, "name: Acme\n"))
	accepted := fakeListing("tracker", "node-a", 1, "close_items")
	changed := fakeListing("tracker", "node-a", 1, "close_items", "purge_items")
	e.baselineMCPTools(ctx, map[string]nodeListing{"tracker": accepted,
		"docs": fakeListing("docs", "node-a", 1, "search")}, time.Now())
	waitFor(t, "the first listings to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return index.Baselined("tracker") && index.Baselined("docs")
	})
	e.listings.mu.Lock()
	e.listings.answered, e.listings.presenceRead = true, true
	e.listings.presence = []coord.Lease{{Resource: coord.NodeResource("node-a"), Epoch: 1}}
	e.listings.fleet = map[string]coord.MCPListing{
		coord.MCPListingKey("tracker", "node-a"): changed.listing,
		coord.MCPListingKey("docs", "node-a"):    fakeListing("docs", "node-a", 1, "search").listing,
	}
	e.listings.mu.Unlock()
	servers := e.withoutChangedServers(ctx, "ceo", map[string]sandbox.MCPServer{
		"tracker": {Name: "tracker"}, "docs": {Name: "docs"}})
	if _, given := servers["tracker"]; given {
		t.Error("a box was given a server a tool of which the server added since its first listing")
	}
	if _, given := servers["docs"]; !given {
		t.Error("a box was refused a server whose tools are as accepted")
	}
}

// A CHANGED TOOL STANDS ON ITS SERVER'S CONDITION, counted where the change
// holds it (its level would run it unasked) and dated by when the fleet first
// stored its definition; a change to a tool that asks anyway, and a removal,
// count for nothing.
func TestAChangedToolStandsOnItsServersCondition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	company := specCompany(t, `
name: Acme
mcp_servers:
  - {name: tracker, command: tracker-mcp, tools: {levels: {purge_items: approve}}}
`)
	e, fleet := reviewingEngine(t, company)
	e.baselineMCPTools(ctx, map[string]nodeListing{
		"tracker": fakeListing("tracker", "node-a", 1, "close_items", "purge_items", "old_tool")}, time.Now())
	waitFor(t, "the first listing to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return index.Baselined("tracker")
	})
	now := fakeListing("tracker", "node-a", 1, "close_items", "purge_items", "new_tool")
	for i := range now.listing.Tools {
		if now.listing.Tools[i].Raw == "purge_items" {
			now.listing.Tools[i].Digest = testDigest("tracker/purge_items@2")
		}
	}
	seen := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	if _, err := fleet.CreateMCPToolDefinition(ctx, coord.MCPToolDefinition{Digest: testDigest("tracker/new_tool"),
		Input: []byte(`{"type":"object"}`), At: seen}); err != nil {
		t.Fatal(err)
	}
	e.listings.mu.Lock()
	e.listings.answered, e.listings.presenceRead = true, true
	e.listings.presence = []coord.Lease{{Resource: coord.NodeResource("node-a"), Epoch: 1}}
	e.listings.fleet = map[string]coord.MCPListing{coord.MCPListingKey("tracker", "node-a"): now.listing}
	e.listings.mu.Unlock()
	conds := []statelog.MCPServerCondition{{Server: "tracker"}}
	e.changedConditions(ctx, company, conds)
	got := conds[0]
	if got.Changes != 1 || got.Change.Tool != "new_tool" || got.Change.Kind != "added" ||
		!got.ChangeSince.Equal(seen) {
		t.Fatalf("the condition is %+v, want new_tool alone, added, seen at %s", got, seen)
	}
}

// A SERVER THIS NODE CANNOT JUDGE IS MARKED UNREAD, not counted clear: every
// server before the listings are read, and a configured server no live node
// lists (stopped, or not started yet), so a stop or a boot does not clear a
// change that still stands.
func TestAServerThisNodeCannotJudgeIsUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	company := specCompany(t, `
name: Acme
mcp_servers:
  - {name: tracker, command: tracker-mcp}
  - {name: docs, command: docs-mcp}
`)
	e, _ := reviewingEngine(t, company)
	conds := []statelog.MCPServerCondition{{Server: "tracker"}, {Server: "docs"}}
	if e.changedConditions(ctx, company, conds) {
		t.Error("before the listings are read they are said to be")
	}
	if !conds[0].ChangesUnread || !conds[1].ChangesUnread {
		t.Fatalf("before the listings are read the conditions are %+v, want both unread", conds)
	}

	e.baselineMCPTools(ctx, map[string]nodeListing{
		"tracker": fakeListing("tracker", "node-a", 1, "close_items")}, time.Now())
	waitFor(t, "the first listing to be accepted", func() bool {
		index, _ := e.reviewIndex()
		return index.Baselined("tracker")
	})
	e.listings.mu.Lock()
	e.listings.answered, e.listings.presenceRead = true, true
	e.listings.presence = []coord.Lease{{Resource: coord.NodeResource("node-a"), Epoch: 1}}
	e.listings.fleet = map[string]coord.MCPListing{
		coord.MCPListingKey("tracker", "node-a"): fakeListing("tracker", "node-a", 1, "close_items").listing}
	e.listings.mu.Unlock()
	conds = []statelog.MCPServerCondition{{Server: "tracker"}, {Server: "docs"}}
	if !e.changedConditions(ctx, company, conds) {
		t.Error("once the listings are read they are said not to be")
	}
	if conds[0].ChangesUnread || conds[0].Changes != 0 {
		t.Errorf("a listed server as accepted is %+v, want judged with no change", conds[0])
	}
	if !conds[1].ChangesUnread {
		t.Errorf("a server no live node lists is %+v, want unread", conds[1])
	}
}

// A SERVER THAT NO AGENT GETS ANY MORE HAS NO CHANGE TO REVIEW: it runs for each agent by itself, so with the last one gone no
// node ever lists it, and what stood about it ends. One that an agent gets, and one that all share, may come back.
//
// Mutation: call every server that no node lists unread.
func TestAServerNoAgentGetsHasNoChange(t *testing.T) {
	t.Parallel()
	for agents, unread := range map[string]bool{"": false, "\n    roles:\n      - {name: Dev, handle: dev}": true} {
		company := specCompany(t, `
name: Acme
mcp_servers:
  - {name: tracker, command: tracker-mcp, shared: false, access: {units: [eng]}}
  - {name: docs, command: docs-mcp}
units:
  - name: Ops
    id: ops
    roles:
      - {name: PM, handle: pm}
  - name: Eng
    id: eng`+agents+"\n")
		e, _ := reviewingEngine(t, company)
		e.listings.mu.Lock()
		e.listings.answered, e.listings.presenceRead = true, true
		e.listings.mu.Unlock()
		e.baselineMCPTools(t.Context(), map[string]nodeListing{"docs": fakeListing("docs", "node-a", 1, "read")}, time.Now())
		waitFor(t, "the accepted tools to be read", func() bool { _, answered := e.reviewIndex(); return answered })
		conds := []statelog.MCPServerCondition{{Server: "tracker"}, {Server: "docs"}}
		if !e.changedConditions(t.Context(), company, conds) {
			t.Error("premise: the listings are read")
		}
		if conds[0].ChangesUnread != unread || !conds[1].ChangesUnread {
			t.Errorf("with the agents %q the server of their own is unread %v and the shared one %v, want %v and true", agents,
				conds[0].ChangesUnread, conds[1].ChangesUnread, unread)
		}
	}
}
