package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/tools"
)

// twoSeatCompany is a company whose one per-seat MCP server, `tracker`, is
// the suite's helper tool server granted to the CEO and the CTO, started with
// the extra environment env.
func twoSeatCompany(t *testing.T, env map[string]string) *Company {
	t.Helper()
	full := map[string]string{
		ToolServerModeEnv:     "server",
		ToolServerLaunchesEnv: t.TempDir(),
		procgrouptest.GORACE:  procgrouptest.StandInRaceOptions(),
	}
	for k, v := range env {
		full[k] = v
	}
	var block strings.Builder
	for k, v := range full {
		fmt.Fprintf(&block, "      %s: %q\n", k, v)
	}
	cfg, err := config.ParseCompany([]byte(fmt.Sprintf(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: tracker
    shared: false
    command: %q
    tool_prefix: "tracker_"
    env:
%sroles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      tracker:
        SEAT_TOKEN: "ceo-token"
  - name: CTO
    handle: cto
    llm: zulu
    mcp_env:
      tracker:
        SEAT_TOKEN: "cto-token"
`, os.Args[0], block.String())))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	company, err := NewCompany(cfg)
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	return company
}

// childOf is one seat's tracker child as its bridge sees it now.
func childOf(s *seatChildren, role string) mcp.Health {
	h, _ := s.bridge.Health(mcp.InstanceName("tracker", role))
	return h
}

// A RESTART REQUEST NAMING A SEAT REACHES THE SEAT'S HOLDER ONLY: another
// node's children of the same server are left as they are. A request for every
// instance restarts each node's own, and a record heard again restarts nothing
// more, since the child came up after the ask its age dates.
func TestARestartRequestReachesTheSeatsHolderOnly(t *testing.T) {
	t.Parallel()
	company := twoSeatCompany(t, nil)
	fleet := coordmem.NewFleet()
	holder := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), mcpRetryBase: 50 * time.Millisecond,
		backends: &Backends{Fleet: fleet}}
	holder.epoch.current.Store(company)
	ceo := heldSeatChildren(t, holder, "ceo", func() bool { return true })
	holder.convergeSeat(t.Context(), ceo, false)
	peer := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), mcpRetryBase: 50 * time.Millisecond,
		backends: &Backends{Fleet: fleet}}
	peer.epoch.current.Store(company)
	cto := heldSeatChildren(t, peer, "cto", func() bool { return true })
	peer.convergeSeat(t.Context(), cto, false)
	if !childOf(ceo, "CEO").Serving || !childOf(cto, "CTO").Serving {
		t.Fatalf("precondition: both children serving: %+v, %+v", childOf(ceo, "CEO"), childOf(cto, "CTO"))
	}
	ceoID, _ := company.Org.AgentIDFor(company.Org.AgentSeatByHandle("ceo"))
	ctoSince := childOf(cto, "CTO").Since

	asked := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Seat: ceoID, Mode: coord.MCPRestartAll,
		At: time.Now(), By: "jane.doe", ByKind: iam.ActorHuman})
	holder.applyMCPRestart(t.Context(), asked)
	peer.applyMCPRestart(t.Context(), asked)
	pollUntil(t, 30*time.Second, "the CEO's child to be restarted", func() bool {
		h := childOf(ceo, "CEO")
		return h.Serving && h.Since.After(asked.At)
	})
	if h := childOf(cto, "CTO"); !h.Since.Equal(ctoSince) || h.Restarts != 0 {
		t.Errorf("a node that does not hold the seat restarted its own child: %+v", h)
	}

	// HEARD AGAIN, a record restarts nothing more.
	holder.restarts.mu.Lock()
	delete(holder.restarts.applied, asked.Entry())
	holder.restarts.mu.Unlock()
	holder.applyMCPRestart(t.Context(), asked)
	time.Sleep(200 * time.Millisecond)
	if h := childOf(ceo, "CEO"); h.Restarts != 1 {
		t.Errorf("the same request read twice restarted the child %d times, want once", h.Restarts)
	}

	every := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: coord.MCPRestartAll, At: time.Now(),
		By: "jane.doe", ByKind: iam.ActorHuman})
	peer.applyMCPRestart(t.Context(), every)
	pollUntil(t, 30*time.Second, "the CTO's child to be restarted by a request for every instance", func() bool {
		h := childOf(cto, "CTO")
		return h.Serving && h.Since.After(every.At)
	})
}

// EITHER REQUEST TRIES A SEAT'S CHILD WHOSE FIRST START FAILED NOW, AND STARTS
// ITS SCHEDULE AGAIN, through a pass of the seat's runner. The schedule's base
// is an hour, so a child that comes up within the test came up because it was
// asked, by an asker whose clock is an hour behind: the outage is dated against
// the ask on this node's clock, never the asker's.
//
// Mutation: judge the outage's start against the record's At, and this fails.
func TestARequestTriesAFailedSeatChildNowAndStartsItsScheduleAgain(t *testing.T) {
	t.Parallel()
	for _, mode := range []coord.MCPRestartMode{coord.MCPRestartAll, coord.MCPRestartDown} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			ready := filepath.Join(t.TempDir(), "vendor-up")
			company := twoSeatCompany(t, map[string]string{ToolServerReadyEnv: ready})
			fleet := coordmem.NewFleet()
			e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), mcpRetryBase: time.Hour,
				backends: &Backends{Fleet: fleet}}
			e.epoch.current.Store(company)
			ceo := heldSeatChildren(t, e, "ceo", func() bool { return true })
			e.convergeSeat(t.Context(), ceo, false)
			outcomes := seatOutcomes(e, "ceo")
			if len(outcomes) != 1 || outcomes[0].err == nil || outcomes[0].since.IsZero() {
				t.Fatalf("precondition: the first start failed and is dated: %+v", outcomes)
			}
			if err := os.WriteFile(ready, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			ceoID, _ := company.Org.AgentIDFor(company.Org.AgentSeatByHandle("ceo"))
			e.applyMCPRestart(t.Context(), putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Seat: ceoID,
				Mode: mode, At: time.Now().Add(-time.Hour), By: "jane.doe", ByKind: iam.ActorHuman}))
			pollUntil(t, 30*time.Second, "the child, tried now", func() bool { return childOf(ceo, "CEO").Serving })
		})
	}
}

// A RETRY ENDS NO SESSION: the shared server and a seat's child that serve are
// left as they are, though both began before the ask, where a restart of the
// same server ends them. Anyone may then ask for a retry without costing an
// agent its tools.
//
// Mutation: start a retry's instances with RestartBefore, and this fails.
func TestARetryLeavesEveryServingInstanceAlone(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	shared := sharedTracker(t, fleet)
	node, seat := seatTracker(t, fleet, twoSeatCompany(t, nil), "ceo", "CEO")
	wasShared, wasSeat := trackerOf(shared), childOf(seat, "CEO")
	ask := func(mode coord.MCPRestartMode) {
		r := putRestart(t, fleet, coord.MCPRestart{Server: "tracker", Mode: mode, At: time.Now(), By: "jane.doe",
			ByKind: iam.ActorHuman})
		shared.applyMCPRestart(t.Context(), r)
		node.applyMCPRestart(t.Context(), r)
	}
	ask(coord.MCPRestartDown)
	if !sameSession(wasShared, trackerOf(shared)) || !sameSession(wasSeat, childOf(seat, "CEO")) {
		t.Errorf("a retry left the shared server %+v and the seat's child %+v, want %+v and %+v kept",
			trackerOf(shared), childOf(seat, "CEO"), wasShared, wasSeat)
	}
	ask(coord.MCPRestartAll)
	if sameSession(wasShared, trackerOf(shared)) || sameSession(wasSeat, childOf(seat, "CEO")) {
		t.Errorf("a restart left the shared server %+v and the seat's child %+v, want both restarted",
			trackerOf(shared), childOf(seat, "CEO"))
	}
}

// A RESTART IS REFUSED FOR WHAT IT CANNOT RESTART, naming why (each
// [Engine.RestartMCPServer] error), and nothing is recorded; an accepted one is
// recorded with its stamp, for every node to hear.
func TestARestartIsRefusedForWhatItCannotRestart(t *testing.T) {
	t.Parallel()
	company := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    command: search-server
  - name: tracker
    shared: false
    command: tracker-server
    access: {seats: [ceo]}
  - name: wiki
    enabled: false
    command: wiki-server
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      tracker:
        SEAT_TOKEN: "ceo-token"
  - name: CTO
    handle: cto
    llm: zulu
`)
	fleet := coordmem.NewFleet()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	e := &Engine{backends: &Backends{Fleet: fleet}, testNode: "node-a", clock: func() time.Time { return now }}
	e.epoch.current.Store(company)
	jane := iam.Actor{Name: "jane.doe", Kind: iam.ActorHuman, OperatorID: "session:abc"}
	for _, tc := range []struct {
		server, seat string
		want         error
	}{
		{"nothing", "", ErrNoMCPServer},
		{"wiki", "", ErrMCPServerOff},
		{"search", "ceo", ErrMCPSeatOnShared},
		{"tracker", "nobody", ErrNoAgentSeat},
		{"tracker", "cto", ErrMCPSeatNotGranted},
	} {
		for _, mode := range []coord.MCPRestartMode{coord.MCPRestartAll, coord.MCPRestartDown} {
			if _, err := e.RestartMCPServer(t.Context(), tc.server, tc.seat, mode, jane); !errors.Is(err, tc.want) {
				t.Errorf("restart %s of %s (seat %q) = %v, want %v", mode, tc.server, tc.seat, err, tc.want)
			}
		}
	}
	if all, _ := fleet.ListMCPRestarts(t.Context()); len(all) != 0 {
		t.Fatalf("a refused request was recorded: %+v", all)
	}

	got, err := e.RestartMCPServer(t.Context(), "tracker", "ceo", coord.MCPRestartDown, jane)
	if err != nil || got.Server != "tracker" || got.Seat != "ceo" || !got.At.Equal(now) || got.Node != "node-a" {
		t.Fatalf("restart = %+v, %v", got, err)
	}
	ceoID, _ := company.Org.AgentIDFor(company.Org.AgentSeatByHandle("ceo"))
	stored, found, err := fleet.MCPRestart(t.Context(), coord.MCPRestartEntry("tracker", ceoID, coord.MCPRestartDown))
	if err != nil || !found || stored.By != "jane.doe" || stored.OperatorID != "session:abc" || !stored.At.Equal(now) ||
		stored.Mode != coord.MCPRestartDown {
		t.Errorf("recorded %+v (found %v, %v), want jane's request at its stamp, in its mode", stored, found, err)
	}
	if _, err := e.RestartMCPServer(t.Context(), "search", "", coord.MCPRestartAll, jane); err != nil {
		t.Errorf("a restart of every instance of a shared server: %v", err)
	}
}

// A RESTART GOES WITH WHAT IT RESTARTED: the record has no age, so the apply
// that removes a server or a seat deletes the requests naming it, and only
// the fleet's current company clears one, as it clears a removed seat's pause.
func TestARestartGoesWithTheServerOrSeatItNamed(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	e := &Engine{backends: &Backends{Fleet: fleet}}
	origin := coord.RevisionOrigin{Author: "maya", AuthorKind: iam.ActorHuman, Source: "api", CreatedAt: time.Now()}
	current, err := fleet.Activate(t.Context(), coord.ActivationRequest{
		RevisionID: "rev-1", Payload: []byte("{}"), At: time.Now(), Origin: origin})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	ghost := uuid.MustParse("00000000-0000-7000-8000-0000000000ff")
	at, all, down := time.Now(), coord.MCPRestartAll, coord.MCPRestartDown
	for _, r := range []coord.MCPRestart{
		{Server: "tracker", Mode: all, At: at, Ask: uuid.New(), By: "jane.doe", ByKind: iam.ActorHuman},
		{Server: "tracker", Seat: seatOf("ceo"), Mode: all, At: at, Ask: uuid.New(), By: "jane.doe", ByKind: iam.ActorHuman},
		{Server: "tracker", Seat: ghost, Mode: all, At: at, Ask: uuid.New(), By: "jane.doe", ByKind: iam.ActorHuman},
		{Server: "removed", Mode: down, At: at, Ask: uuid.New(), By: "jane.doe", ByKind: iam.ActorHuman},
	} {
		if _, err := fleet.PutMCPRestart(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	next := companyFor(t, `
name: Acme
mcp_servers:
  - name: tracker
    shared: false
    command: tracker-server
roles:
  - name: CEO
    handle: ceo
`)
	e.clearRemovedMCPRestarts(t.Context(), e.clearing(next))
	if left, _ := fleet.ListMCPRestarts(t.Context()); len(left) != 4 {
		t.Fatalf("a company no activation named cleared restarts: %+v", left)
	}
	next.ActivatedAt = current.At
	e.clearRemovedMCPRestarts(t.Context(), e.clearing(next))
	left, err := fleet.ListMCPRestarts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, r := range left {
		kept = append(kept, r.Entry())
	}
	want := []string{"tracker", coord.MCPRestartEntry("tracker", seatOf("ceo"), all)}
	if fmt.Sprint(kept) != fmt.Sprint(want) {
		t.Errorf("restarts kept %v, want %v: the server's and the seat it still has", kept, want)
	}
}

// ALWAYS ALLOW DOES NOT RESTART THE SEAT'S CHILD. Its revision moves only the
// tool's level, so the seat's pass refiles the child, and the approved call,
// made through the surface built before that pass, is made.
//
// Mutation: have mcp.Bridge.Runs compare every field, and the pass restarts
// the child under the approved call, which is refused.
func TestAlwaysAllowRefilesTheSeatsChildWithoutRestartingIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	launches := t.TempDir()
	at := func(level string) *Company {
		return specCompany(t, fmt.Sprintf(`
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: tracker
    shared: false
    command: %q
    env:
      %s: "server"
      %s: %q
      %s: %q
    tools: {levels: {probe: %s}}
roles:
  - {name: CEO, handle: ceo, llm: zulu}
`, os.Args[0], ToolServerModeEnv, ToolServerLaunchesEnv, launches, procgrouptest.GORACE,
			procgrouptest.StandInRaceOptions(), level))
	}
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{})}
	asking := at("approve")
	e.epoch.current.Store(asking)
	s := heldSeatChildren(t, e, "ceo", func() bool { return true })
	e.convergeSeat(ctx, s, false)
	before := e.ToolsFor("ceo")
	if entry, ok := before.Lookup("probe"); !ok || entry.Tool.(*mcp.Tool).Level() != mcp.LevelApprove {
		t.Fatal("precondition: the seat's surface holds probe at approve")
	}
	turn := &turnctx.Turn{RunID: "run-1", Seat: asking.Org.AgentSeatByHandle("ceo"), Org: asking.Org}
	approved := tools.NewSurface("execute", before.Snapshot(), []string{"probe"}).ForTurn(turn)

	e.epoch.current.Store(at("allow"))
	e.convergeSeat(ctx, s, false)
	if entries, _ := os.ReadDir(launches); len(entries) != 1 {
		t.Fatalf("the seat's child was launched %d times, want once: Always allow restarted it", len(entries))
	}
	if entry, ok := e.ToolsFor("ceo").Lookup("probe"); !ok || entry.Tool.(*mcp.Tool).Level() != mcp.LevelAllow {
		t.Fatal("the seat's surface does not hold probe at allow after the pass")
	}
	if res, err := approved.RunApproved(ctx, "probe", map[string]any{}); err != nil || res.Output != "ok" {
		t.Fatalf("the approved call = %q (%v), want it made", res.Output, err)
	}
}
