package queries_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/mcp"
)

// fakeInstances answers every read with read, and records which nodes each
// server's read asked.
type fakeInstances struct {
	read coord.MCPInstanceRead

	mu    sync.Mutex
	asked map[string][]string
}

func (f *fakeInstances) MCPInstances(_ context.Context, server string, nodes []string) (coord.MCPInstanceRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked == nil {
		f.asked = map[string][]string{}
	}
	f.asked[server] = slices.Clone(nodes)
	return f.read, nil
}

func (f *fakeInstances) nodesAsked(server string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[server]
}

// INSTANCE DETAIL FANS OUT TO EVERY NODE HOLDING AN INSTANCE: a server's
// detail asks each node whose last beat reports an instance of it, and every
// node whose beat carried no report (which may hold one nobody has heard of),
// and no other. Each instance comes back named by its seat's handle, a class
// this build does not name reads as none, and the server's last answer and last
// failure are the latest across its instances.
//
// Mutation: ask every live node whatever it reports, skip the node that did not
// report, or take the first instance's failure as the server's, and this is red.
func TestInstanceDetailFansOutToEveryNodeHoldingAnInstance(t *testing.T) {
	t.Parallel()
	backend := mcpFleet(t)
	surface, _ := configSurface(t, mcpCompany)
	cfg, err := config.ParseCompany([]byte(mcpCompany))
	if err != nil {
		t.Fatal(err)
	}
	organization, err := cfg.Organization()
	if err != nil {
		t.Fatal(err)
	}
	backendDev, _ := organization.AgentIDFor(organization.AgentSeatByHandle("backend-dev"))
	early := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	instances := &fakeInstances{read: coord.MCPInstanceRead{
		Instances: []coord.MCPInstance{
			{Server: "github", Seat: backendDev, Node: "node-a", State: coord.MCPInstanceRunning, Since: early,
				Restarts: 2, Tools: 26, LastAnswer: late,
				LastFailure: &coord.MCPInstanceFailure{Class: string(mcp.FailExited), Said: "exited", At: early}},
			{Server: "github", Seat: backendDev, Node: "node-b", State: coord.MCPInstanceFailed, Since: late,
				Failure:     &coord.MCPInstanceFailure{Class: "quantum", Said: "a class from a newer build", At: late},
				LastFailure: &coord.MCPInstanceFailure{Class: "quantum", Said: "a class from a newer build", At: late},
				LastAnswer:  early},
		},
		Nodes: []coord.MCPInstanceNode{
			{Node: "node-a", Answered: true, Count: 1},
			{Node: "node-b", Answered: true, Count: 1},
			{Node: "node-c", Reason: "did not answer within 2s"},
		},
	}}
	s := mcpSources(t, backend)
	s.Config, s.MCPListings, s.MCPInstances = surface, fakeListings{}, instances
	s, _ = withHistory(t, s)

	for server, want := range map[string][]string{
		"github": {"node-a", "node-b", "node-c"},
		"docs":   {"node-a", "node-c"},
		"linear": {"node-c"},
	} {
		if _, err := s.MCPServer(t.Context(), server); err != nil {
			t.Fatalf("MCPServer(%s): %v", server, err)
		}
		if got := instances.nodesAsked(server); !slices.Equal(got, want) {
			t.Errorf("%s's detail asked %v, want %v: the nodes reporting an instance and the "+
				"node that did not report", server, got, want)
		}
	}

	got, err := s.MCPServer(t.Context(), "github")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Instances) != 2 || len(got.InstanceNodes) != 3 {
		t.Fatalf("instances %+v, nodes %+v", got.Instances, got.InstanceNodes)
	}
	running, failed := got.Instances[0], got.Instances[1]
	if running.Seat != "backend-dev" || running.Node != "node-a" || running.Restarts != 2 ||
		running.Failure != nil || running.LastFailure == nil || running.LastFailure.Class != mcp.FailExited ||
		running.LastFailure.Seat != "backend-dev" || running.LastFailure.Node != "node-a" {
		t.Errorf("the running instance = %+v", running)
	}
	if failed.Failure == nil || failed.Failure.Class != "" || failed.Failure.Said != "a class from a newer build" {
		t.Errorf("a failure classed by a newer build = %+v, want its sentence and no class", failed.Failure)
	}
	if c := got.InstanceNodes[2]; c.Node != "node-c" || c.Answered || c.Reason == "" {
		t.Errorf("the node that did not answer = %+v", c)
	}
	if got.LastSuccess == nil || !got.LastSuccess.Equal(late) {
		t.Errorf("last success = %v, want %s, the latest answer of any instance", got.LastSuccess, late)
	}
	if got.LastFailure == nil || !got.LastFailure.At.Equal(late) || got.LastFailure.Node != "node-b" {
		t.Errorf("last failure = %+v, want node-b's, the latest", got.LastFailure)
	}

	none := s
	none.MCPInstances = nil
	quiet, err := none.MCPServer(t.Context(), "github")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(quiet)
	if !strings.Contains(string(raw), `"instances":[]`) || !strings.Contains(string(raw), `"instance_nodes":[]`) ||
		!strings.Contains(string(raw), `"last_success":null`) {
		t.Errorf("a detail with no instance reader sends %s; want empty lists and nulls", raw)
	}
}

// THE STATUS ROW'S NODE CELL SAYS SINCE WHEN THE SERVER HAS BEEN DOWN THERE, WHY
// IN A CLASS, AND HOW OFTEN IT CAME BACK, off the node's beat: a class this
// build does not name reads as none, and a node that has no outage reads null.
func TestTheStatusCellCarriesTheOutageItsClassAndRestarts(t *testing.T) {
	t.Parallel()
	down := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{
		{Server: "docs", Shared: true, Failed: 1, Error: "would not start", ErrorClass: "dns",
			DownSince: down, Restarts: 3},
	}})
	presentNode(t, backend, "node-b", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{
		{Server: "docs", Shared: true, Failed: 1, Error: "would not start", ErrorClass: "quantum"},
	}})
	presentNode(t, backend, "node-c", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{
		{Server: "docs", Shared: true, Started: 1, Tools: 4},
	}})
	status := answer(t, mcpSources(t, backend), "mcp_servers_status", nil).(queries.MCPStatusAnswer)
	i := slices.IndexFunc(status.Servers, func(r queries.MCPServerRow) bool { return r.Name == "docs" })
	if i < 0 {
		t.Fatal("no docs row")
	}
	cells := status.Servers[i].Nodes
	if a := cells[0]; a.ErrorClass != mcp.FailDNS || a.DownSince == nil || !a.DownSince.Equal(down) || a.Restarts != 3 {
		t.Errorf("node-a's cell = %+v, want dns, down since %s, three restarts", a, down)
	}
	if b := cells[1]; b.ErrorClass != "" {
		t.Errorf("a class this build does not name reads %q, want none", b.ErrorClass)
	}
	if c := cells[2]; c.DownSince != nil || c.ErrorClass != "" || c.Restarts != 0 {
		t.Errorf("a serving node's cell = %+v, want no outage", c)
	}
}

// A SERVER'S ADDRESS IS ANSWERED WITH ITS CREDENTIALS WITHHELD, in the status
// row and so in the detail that answers it: a vendor that takes a key in its
// query string has it shown to nobody.
func TestAServersAddressIsAnsweredWithItsCredentialsWithheld(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
mcp_servers:
  - name: search
    transport: http
    url: https://mcp.example.com/mcp?api_key=literal-key-never-sent&region=eu
`
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	surface, _ := configSurface(t, doc)
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{
		{Server: "search", Shared: true, Started: 1, Tools: 2},
	}})
	s, _ := withHistory(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend), Company: companySource(t, cfg),
		Config: surface, MCPListings: fakeListings{}})
	detail, err := s.MCPServer(t.Context(), "search")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(detail)
	if strings.Contains(string(raw), "literal-key-never-sent") {
		t.Errorf("the detail carries the key: %s", raw)
	}
	if detail.Server.URL != "https://mcp.example.com/mcp?api_key=redacted&region=eu" {
		t.Errorf("the address reads %q", detail.Server.URL)
	}
}

// THE FACTS THE ENGINE RESOLVES ABOUT A SERVER ARE ON ITS DETAIL, decided once
// so a screen never re-derives them: how it signs in (an integration's
// per-agent credential, configured values, or nothing), where a local one
// runs, the timeouts in force with the defaults applied, the boxes it is given
// with each box's cell, and the placements expected to fail: a local server in
// a box that runs its own image. A server the configuration does not declare
// has nothing resolved.
//
// Mutation: leave the default timeouts unapplied, warn about a box on the
// engine host, or warn about a remote server, and this is red.
func TestTheEngineResolvesAServersFactsOnItsDetail(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox:
    local: {image: "ghcr.io/example/box:1"}
    default_run_in: container
  llm:
    main: {model: sonnet}
    host: {model: sonnet, run_in: direct}
mcp_servers:
  - name: docs
    command: docs-mcp
    startup_timeout_seconds: 30
    tools: {default: allow}
    env:
      DOCS_TOKEN: "${DOCS_TOKEN}"
  - name: intranet
    transport: http
    url: http://10.0.0.5:8080/mcp
    tools: {default: allow}
  - name: atlassian
    shared: false
    command: mcp-atlassian
    args: ["stdio"]
roles:
  - name: SWE
    handle: swe
    llm: main
    sandbox: {mcp: {servers: [docs]}}
  - name: Researcher
    handle: researcher
    llm: main
    sandbox: {mcp: {servers: [intranet, docs]}}
  - name: Operator
    handle: operator
    llm: host
    sandbox: {mcp: {servers: [docs, intranet]}}
`
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	surface, _ := configSurface(t, doc)
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{}})
	s, _ := withHistory(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend), Company: companySource(t, cfg),
		Config: surface, MCPListings: fakeListings{}})
	read := func(name string) *queries.MCPResolved {
		t.Helper()
		got, err := s.MCPServer(t.Context(), name)
		if err != nil {
			t.Fatalf("MCPServer(%s): %v", name, err)
		}
		if got.Resolved == nil {
			t.Fatalf("%s has nothing resolved", name)
		}
		return got.Resolved
	}

	docs := read("docs")
	if docs.Auth != queries.MCPAuthHeaders || docs.RunsOn != queries.MCPRunsOnEngineHost || docs.Binding != nil {
		t.Errorf("docs = %+v, want configured values, on the engine host, no binding", docs)
	}
	if docs.Timeouts != (queries.MCPTimeouts{StartupSeconds: 30, RequestSeconds: mcp.DefaultRequestTimeout.Seconds(),
		RequestDefault: true}) {
		t.Errorf("docs' timeouts = %+v, want its own startup and the default per call", docs.Timeouts)
	}
	wantBoxes := []queries.MCPBoxSeat{{Seat: "swe", Cell: "container"}, {Seat: "researcher", Cell: "container"},
		{Seat: "operator", Cell: "direct"}}
	if !slices.Equal(docs.BoxSeats, wantBoxes) {
		t.Errorf("docs' boxes = %+v, want %+v", docs.BoxSeats, wantBoxes)
	}
	var seats []string
	for _, w := range docs.Warnings {
		seats = append(seats, w.Seat)
		if !strings.Contains(w.Message, "docs-mcp") {
			t.Errorf("a command warning that names no command: %q", w.Message)
		}
	}
	if want := []string{"swe", "researcher"}; !slices.Equal(seats, want) {
		t.Errorf("docs' warnings are for %v, want %v: a box on the engine host runs the host's command", seats, want)
	}

	intranet := read("intranet")
	if intranet.Auth != queries.MCPAuthNone || intranet.RunsOn != "" ||
		intranet.Timeouts != (queries.MCPTimeouts{StartupSeconds: mcp.DefaultStartupTimeout.Seconds(),
			RequestSeconds: mcp.DefaultRequestTimeout.Seconds(), StartupDefault: true, RequestDefault: true}) {
		t.Errorf("intranet = %+v, want no credential, no host, the defaults", intranet)
	}
	if len(intranet.Warnings) != 0 {
		t.Errorf("intranet's warnings = %+v, want none: a remote server is started by no box", intranet.Warnings)
	}

	atlassian := read("atlassian")
	if atlassian.Auth != queries.MCPAuthIntegration || atlassian.Binding == nil ||
		atlassian.Binding.Vendor != "atlassian" || atlassian.Binding.By != queries.MCPBindingRecognised ||
		len(atlassian.Binding.Keys) == 0 || atlassian.Binding.Keys[0].Key == "" {
		t.Errorf("atlassian = %+v (binding %+v), want atlassian's recognised binding", atlassian, atlassian.Binding)
	}
	if len(atlassian.BoxSeats) != 0 || len(atlassian.Warnings) != 0 {
		t.Errorf("atlassian is given to boxes nobody named: %+v", atlassian)
	}
}

// THE DETAIL SAYS WHO A SERVER REACHES AND WHY, from the one grant the engine
// starts and files by ([config.MCPServer.Reach]), so the page never re-derives
// it: every agent for a server with no access, a unit (the nearest one
// named) or the seat named, minus the seats left out, and the lane for a
// server reading each agent's own vendor credential. A box listing the grant
// does not back, which only a stored revision can carry, gives that box
// nothing, so it is not among the server's boxes.
//
// Mutation: list every agent seat in reachesOf, or drop the grant check from
// resolvedOf's boxes, and this is red.
func TestTheDetailSaysWhoAServerReachesAndWhy(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    main: {model: sonnet, run_in: direct}
integrations:
  jira: {url: "https://jira.example.com", token: t, webhook_secret: s}
mcp_servers:
  - {name: search, command: search-mcp}
  - {name: docs, command: docs-mcp, access: {units: [eng], seats: [ceo], except: [intern]}, tools: {default: allow}}
  - name: chat
    command: chat-mcp
    shared: false
    seat_credentials: [{kind: atlassian, key: JIRA_API_TOKEN}]
roles:
  - {name: Founder, handle: founder, kind: human}
  - {name: CEO, handle: ceo, integrations: {jira: {enabled: true}}}
  - {name: Ops, handle: ops, llm: main, sandbox: {mcp: {servers: [docs]}}}
units:
  - name: Eng
    id: eng
    roles:
      - {name: Dev, handle: dev, llm: main, sandbox: {mcp: {servers: [docs]}}}
      - {name: Intern, handle: intern}
`
	// STORED, not submitted: admission refuses ops' box listing.
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.Replace(doc, "  - {name: Ops, handle: ops, llm: main, sandbox: {mcp: {servers: [docs]}}}\n",
		"  - {name: Ops, handle: ops, llm: main}\n", 1)
	surface, _ := configSurface(t, valid)
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{}})
	s, _ := withHistory(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend), Company: companySource(t, cfg),
		Config: surface, MCPListings: fakeListings{}})
	via := func(v string) *string { return &v }
	for name, want := range map[string][]queries.MCPReachView{
		"search": {{Seat: "ceo", Reason: config.MCPReachEveryAgent}, {Seat: "ops", Reason: config.MCPReachEveryAgent},
			{Seat: "dev", Reason: config.MCPReachEveryAgent}, {Seat: "intern", Reason: config.MCPReachEveryAgent}},
		"docs": {{Seat: "ceo", Reason: config.MCPReachSeat}, {Seat: "dev", Reason: config.MCPReachUnit, Via: via("eng")}},
		"chat": {{Seat: "ceo", Reason: config.MCPReachIntegration, Via: via("jira")}},
	} {
		got, err := s.MCPServer(t.Context(), name)
		if err != nil {
			t.Fatalf("MCPServer(%s): %v", name, err)
		}
		if !slices.EqualFunc(got.Reaches, want, func(a, b queries.MCPReachView) bool {
			return a.Seat == b.Seat && a.Reason == b.Reason && (a.Via == nil) == (b.Via == nil) &&
				(a.Via == nil || *a.Via == *b.Via)
		}) {
			raw, _ := json.Marshal(got.Reaches)
			t.Errorf("%s reaches %s", name, raw)
		}
		if name == "docs" && !slices.Equal(got.Resolved.BoxSeats, []queries.MCPBoxSeat{{Seat: "dev", Cell: "direct"}}) {
			t.Errorf("docs' boxes = %+v, want dev's alone: ops is not granted it", got.Resolved.BoxSeats)
		}
	}
}

// THE DETAIL SAYS WHAT A TEAM'S LIMITS HOLD A SERVER TO FOR EACH SEAT IT
// REACHES, as the engine holds the seat ([org.Role.LimitOn]): the strictest of
// the seat's own block and every enclosing unit's, each part naming the block
// nearest the seat (a unit's key, or null for the seat's own), and null for a
// seat no limit holds. A server a limit turns off for a seat still reaches it,
// and the seat's box is not given it; nor is a box given a server a seat's
// limits hold a tool of back.
//
// Mutation: answer the seat's own block alone, or drop the limits from
// resolvedOf's boxes, and this is red.
func TestTheDetailSaysWhatEachSeatsLimitsHoldAServerTo(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    main: {model: sonnet, run_in: direct}
mcp_servers:
  - {name: docs, command: docs-mcp, tools: {default: allow}}
roles:
  - {name: CEO, handle: ceo, llm: main, sandbox: {mcp: {servers: [docs]}}}
units:
  - name: Eng
    id: eng
    mcp_limits:
      docs: {tools: {erase_doc: approve, read_doc: approve}}
    roles:
      - name: Dev
        handle: dev
        llm: main
        mcp_limits:
          docs: {tools: {erase_doc: blocked}}
  - name: Ops
    id: ops-team
    mcp_limits:
      docs: {enabled: false}
    roles:
      - {name: Ops, handle: ops, llm: main, sandbox: {mcp: {servers: [docs]}}}
`
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	surface, _ := configSurface(t, doc)
	backend := queries.StillLeases()
	presentNode(t, backend, "node-a", &coord.NodeStatusRecord{MCP: []coord.MCPServerStatus{}})
	s, _ := withHistory(t, queries.Sources{FleetTime: fleettime.New(nil, nil), Coord: backend, NodeStatuses: recordsOf(backend), Company: companySource(t, cfg),
		Config: surface, MCPListings: fakeListings{}})
	got, err := s.MCPServer(t.Context(), "docs")
	if err != nil {
		t.Fatal(err)
	}
	limited := map[string]string{}
	for _, reach := range got.Reaches {
		raw, err := json.Marshal(reach.Limited)
		if err != nil {
			t.Fatal(err)
		}
		limited[reach.Seat] = string(raw)
	}
	for seat, want := range map[string]string{
		"ceo": `null`,
		"dev": `{"off":false,"off_by":null,"tools":[` +
			`{"tool":"erase_doc","level":"blocked","by":null},{"tool":"read_doc","level":"approve","by":"eng"}]}`,
		"ops": `{"off":true,"off_by":"ops-team","tools":[]}`,
	} {
		if limited[seat] != want {
			t.Errorf("%s's limits read %s, want %s", seat, limited[seat], want)
		}
	}
	if !slices.Equal(got.Resolved.BoxSeats, []queries.MCPBoxSeat{{Seat: "ceo", Cell: "direct"}}) {
		t.Errorf("docs' boxes = %+v, want ceo's alone: ops' limits turn it off", got.Resolved.BoxSeats)
	}
}
