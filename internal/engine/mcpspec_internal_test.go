package engine

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/tools"
)

// specCompany parses a company document into the epoch a seat's specs are
// built from.
func specCompany(t *testing.T, doc string) *Company {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	company, err := NewCompany(cfg)
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	return company
}

// A SEAT'S CREDENTIALS REACH A PER-ROLE SERVER THROUGH WHAT ITS TRANSPORT
// AUTHENTICATES WITH: the environment of a stdio child, the headers of an http
// connection, which reads no environment (an `Authorization: Bearer …` there
// would be dropped, dialling as the template alone for every seat). The stdio
// neighbour holds the other half: its credential stays in the environment,
// and the http child carries none.
func TestASeatsCredentialsReachAnHTTPServerAsHeaders(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: github
    tools: {default: allow}
    transport: http
    shared: false
    url: "https://mcp.example.com/"
    headers:
      X-Workspace: "acme"
  - name: tracker
    tools: {default: allow}
    shared: false
    command: "tracker-server"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      github:
        Authorization: "Bearer ${CEO_GITHUB_TOKEN}"
      tracker:
        SEAT_TOKEN: "${CEO_TRACKER_TOKEN}"
`)
	env := config.NewResolver(config.MapSource{
		"CEO_GITHUB_TOKEN": "ghp-ceo", "CEO_TRACKER_TOKEN": "tracker-ceo",
	})
	specs, outcomes := seatSpecs(company, company.Org.AgentSeatByHandle("ceo"), env, nil)
	if len(outcomes) != 0 || len(specs) != 2 {
		t.Fatalf("specs = %+v, outcomes = %+v: want both servers launchable", specs, outcomes)
	}
	byName := map[string]int{}
	for i, spec := range specs {
		byName[spec.Server()] = i
	}

	github := specs[byName["github"]]
	wantHeaders := map[string]string{"X-Workspace": "acme", "Authorization": "Bearer ghp-ceo"}
	if !maps.Equal(github.Headers, wantHeaders) {
		t.Errorf("the http child's headers are %v, want the template's with the seat's "+
			"credential over them, %v", github.Headers, wantHeaders)
	}
	if len(github.Env) != 0 {
		t.Errorf("the http child carries an environment it never reads: %v", github.Env)
	}

	tracker := specs[byName["tracker"]]
	if got := tracker.Env["SEAT_TOKEN"]; got != "tracker-ceo" {
		t.Errorf("the stdio child's SEAT_TOKEN is %q, want the seat's credential", got)
	}
	if len(tracker.Headers) != 0 {
		t.Errorf("the stdio child carries headers no pipe sends: %v", tracker.Headers)
	}
}

// waitingOn is an engine whose one integration issues the seats in ready their token at
// use, and waits on a person's step for every other seat.
func waitingOn(ready ...string) *Engine {
	return &Engine{issuers: []seatIssuer{newFakeIssuer(ready...)}}
}

// issuedDoc is a company of two agents, each of which names in its block for the server
// `cloud` the token that [fakeIssuer] issues it.
const issuedDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: cloud
    shared: false
    tools: {default: allow}
    command: "/nonexistent/definitely-not-a-cloud-server"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env: {cloud: {CLOUD_TOKEN: "${FAKECLOUD_TOKEN_CEO}"}}
  - name: SWE
    handle: swe
    llm: zulu
    mcp_env: {cloud: {CLOUD_TOKEN: "${FAKECLOUD_TOKEN_SWE}"}}
`

// heldBackCompany has per-role servers that name missing binaries, so an attempted
// start comes back failed and an unattempted one leaves nothing. The CEO's token is
// [fakeIssuer]'s to issue; the CTO's tracker token is a variable nothing sets.
func heldBackCompany(t *testing.T) *Company {
	t.Helper()
	return specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: cloud
    tools: {default: allow}
    shared: false
    command: "/nonexistent/definitely-not-a-cloud-server"
    access: {seats: [ceo]}
  - name: tracker
    tools: {default: allow}
    shared: false
    command: "/nonexistent/definitely-not-a-tracker-server"
    access: {seats: [cto]}
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      cloud:
        CLOUD_TOKEN: "${FAKECLOUD_TOKEN_CEO}"
  - name: CTO
    handle: cto
    llm: zulu
    mcp_env:
      tracker:
        SEAT_TOKEN: "${CTO_TRACKER_TOKEN}"
`)
}

// A SEAT'S CHILD WHOSE CREDENTIAL IS NOT THERE IS NOT STARTED: held back as
// waiting where an integration will issue it, failed where nothing will supply it,
// retried by neither, and started by the first pass after it is there.
//
// A vendor's server refuses an empty credential, so nothing may reach a bridge
// before that. The status counts the CEO's child as waiting (not failed),
// naming what it waits for, and the CTO's as failed, naming the variable to
// set. Neither arms a retry: nothing changes until a person acts.
func TestASeatChildWithoutItsCredentialIsHeldBackNotStarted(t *testing.T) {
	t.Parallel()
	issuer := newFakeIssuer()
	e := &Engine{mcp: mcp.NewBridge(nil, mcp.Supervision{}), issuers: []seatIssuer{issuer}}
	company := heldBackCompany(t)
	e.epoch.current.Store(company)
	always := func() bool { return true }
	ceo := heldSeatChildren(t, e, "ceo", always)
	cto := heldSeatChildren(t, e, "cto", always)

	e.convergeSeat(t.Context(), ceo, true)
	e.convergeSeat(t.Context(), cto, true)
	for _, s := range []*seatChildren{ceo, cto} {
		if servers := s.bridge.Servers(); len(servers) != 0 {
			t.Errorf("%s: a child reached the bridge with its credential missing: %v", s.handle, servers)
		}
		s.mu.Lock()
		armed := s.retry != nil
		s.mu.Unlock()
		if armed {
			t.Errorf("%s: a child held back for its credential armed a retry, which can "+
				"start nothing until a person acts", s.handle)
		}
	}

	ceoID, _ := company.Org.AgentIDFor(company.Org.AgentSeatByHandle("ceo"))
	ctoID, _ := company.Org.AgentIDFor(company.Org.AgentSeatByHandle("cto"))
	rows := map[string]coord.MCPServerStatus{}
	for _, row := range e.mcpStatus(t.Context()) {
		rows[row.Server] = row
	}
	cloudRow := rows["cloud"]
	if cloudRow.Waiting != 1 || cloudRow.Failed != 0 || cloudRow.Started != 0 ||
		cloudRow.WaitSeat != ceoID || cloudRow.Error != "" {
		t.Errorf("cloud row = %+v: want the CEO's child waiting, and not failed", cloudRow)
	}
	for _, said := range []string{"${FAKECLOUD_TOKEN_CEO}", "fakecloud integration",
		"starts once the agent's fake cloud account is made"} {
		if !strings.Contains(cloudRow.Wait, said) {
			t.Errorf("the waiting child's sentence %q does not say %q", cloudRow.Wait, said)
		}
	}
	trackerRow := rows["tracker"]
	if trackerRow.Failed != 1 || trackerRow.Waiting != 0 || trackerRow.ErrorSeat != ctoID {
		t.Errorf("tracker row = %+v: want the CTO's child failed, its credential being "+
			"one no integration issues", trackerRow)
	}
	for _, said := range []string{"${CTO_TRACKER_TOKEN} is not set", "no integration issues it",
		"crewlet secrets set", "restart"} {
		if !strings.Contains(trackerRow.Error, said) {
			t.Errorf("the unset credential's sentence %q does not say %q", trackerRow.Error, said)
		}
	}

	// The CEO's account is made, and the CTO's token sealed, as the next apply sees
	// them: the apply asks each seat's runner for a pass.
	issuer.mu.Lock()
	issuer.ready["ceo"] = true
	issuer.mu.Unlock()
	e.secretsMu.Lock()
	e.installSecrets(map[string]string{"CTO_TRACKER_TOKEN": "tracker-cto"})
	e.secretsMu.Unlock()
	for _, s := range []*seatChildren{ceo, cto} {
		e.convergeSeat(t.Context(), s, true)
		outcomes := seatOutcomes(e, s.handle)
		var missing *credentialMissing
		if len(outcomes) != 1 || outcomes[0].err == nil || errors.As(outcomes[0].err, &missing) {
			t.Fatalf("%s: outcomes once the credential is there = %+v: want the child's start "+
				"attempted (and failed, its binary being absent)", s.handle, outcomes)
		}
	}
}

// A HARNESS IS NOT OFFERED A SERVER WHOSE SEAT CREDENTIALS ARE MISSING,
// by the rule a seat's own child is started by: offered, the agent would spend
// a round finding out, or the server would act as nobody. The neighbour whose
// credential resolves is still offered, with it.
func TestAHarnessIsNotOfferedAServerWhoseSeatCredentialIsMissing(t *testing.T) {
	t.Parallel()
	company := heldBackCompany(t)
	// Granted to every agent, so the CEO's box may hold it.
	configured(t, company, "tracker").Access = nil
	seat := company.Org.AgentSeatByHandle("ceo")
	seat.MCPEnv["tracker"] = map[string]string{"SEAT_TOKEN": "${CEO_TRACKER_TOKEN}"}
	e := waitingOn()
	e.environ = config.MapSource{"CEO_TRACKER_TOKEN": "tracker-ceo"}
	env, tokens := e.seatResolver(t.Context(), company, seat, toolTokenLife)
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"cloud", "tracker"}}}

	got, withheld := sandboxMCP(t.Context(), env, company, seat, gate, &seatMint{kinds: e.mintedFor(company, "ceo"), token: tokens})
	if _, offered := got["cloud"]; offered {
		t.Error("the box was offered the cloud server with the seat's credentials missing")
	}
	if len(withheld) != 1 || withheld[0].server != "cloud" || !withheld[0].waiting() {
		t.Errorf("withheld = %+v: want the cloud server, waiting for the integration that issues "+
			"its credentials, handed back for the launch to say", withheld)
	}
	tracker, offered := got["tracker"]
	if !offered {
		t.Fatalf("the box was not offered the tracker, whose credential resolves: %v", got)
	}
	if tracker.Env["SEAT_TOKEN"] != "tracker-ceo" {
		t.Errorf("the tracker was offered with SEAT_TOKEN %q, want the seat's credential",
			tracker.Env["SEAT_TOKEN"])
	}
}

// A BOX'S TOOL SERVER READS ITS OWN REFERENCES THROUGH THE ENGINE, as the
// engine's own child of the same server does: its env, headers and url, beside
// the seat's credentials. Left as `${VAR}` text, OpenCode (which reads
// `{env:VAR}`) sends the literal, and Claude Code expands it from the run env,
// which holds no company secret.
func TestABoxsToolServerReadsItsOwnReferencesThroughTheEngine(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: search
    tools: {default: allow}
    command: "search-server"
    env:
      SEARCH_KEY: "${SEARCH_KEY}"
  - name: docs
    tools: {default: allow}
    transport: http
    shared: false
    url: "https://${DOCS_HOST}/mcp"
    headers:
      X-Workspace: "${DOCS_WORKSPACE}"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    mcp_env:
      docs:
        Authorization: "Bearer ${CEO_DOCS_TOKEN}"
`)
	seat := company.Org.AgentSeatByHandle("ceo")
	env := config.NewResolver(config.MapSource{
		"SEARCH_KEY": "search-secret", "DOCS_HOST": "docs.example.com",
		"DOCS_WORKSPACE": "acme", "CEO_DOCS_TOKEN": "docs-ceo",
	})
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"search", "docs"}}}

	got, withheld := sandboxMCP(t.Context(), env, company, seat, gate, nil)
	if len(withheld) != 0 {
		t.Fatalf("withheld = %+v: every reference resolves", withheld)
	}
	if key := got["search"].Env["SEARCH_KEY"]; key != "search-secret" {
		t.Errorf("the box's search server is given SEARCH_KEY %q, want the stored value", key)
	}
	docs := got["docs"]
	if docs.URL != "https://docs.example.com/mcp" {
		t.Errorf("the box's docs server is dialled at %q, want its url resolved", docs.URL)
	}
	want := map[string]string{"X-Workspace": "acme", "Authorization": "Bearer docs-ceo"}
	if !maps.Equal(docs.Headers, want) {
		t.Errorf("the box's docs server sends %v, want %v", docs.Headers, want)
	}
}

// A BOX'S OWN SERVER CARRIES WHAT THE COMPANY SAYS IT IS FOR, which the run's
// environment brief lists beside its name: the box reaches it past the bridge,
// whose endpoint says a bridged server's description as its MCP instructions,
// so nothing else tells the model which of the box's servers to look in. One
// whose entry says nothing carries nothing.
//
// Mutation: leave Description out of sandboxMCP's server, and this goes red.
func TestABoxsOwnServerCarriesWhatTheCompanySaysItIsFor(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: handbook
    description: Searches the engineering handbook and the runbooks
    tools: {default: allow}
    command: "handbook-server"
  - name: tracker
    tools: {default: allow}
    transport: http
    url: "https://tracker.example.com/mcp"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	seat := company.Org.AgentSeatByHandle("ceo")
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"handbook", "tracker"}}}

	got, withheld := sandboxMCP(t.Context(), config.NewResolver(nil), company, seat, gate, nil)
	if len(withheld) != 0 || len(got) != 2 {
		t.Fatalf("the box was given %+v and %+v withheld: want both servers, neither reading a value",
			got, withheld)
	}
	if said := got["handbook"].Description; said != "Searches the engineering handbook and the runbooks" {
		t.Errorf("the box's handbook server says it is for %q, want its entry's description", said)
	}
	if said := got["tracker"].Description; said != "" {
		t.Errorf("the box's tracker server says it is for %q, and its entry says nothing", said)
	}
}

// A SERVER IN A BOX IS HELD TO THE LIMITS ITS ENTRY SETS ON ITS START AND ON A
// CALL, whatever its transport, and one whose entry sets none to the engine's own:
// the same limits the engine's own child of the server has.
//
// Mutations, each red: hand the box no limit; hand it the entry's alone.
func TestAServerInABoxHasItsEntrysLimits(t *testing.T) {
	t.Parallel()
	company := specCompany(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
mcp_servers:
  - name: files
    tools: {default: allow}
    command: "files-server"
    request_timeout_seconds: 1800
    startup_timeout_seconds: 5
  - name: docs
    tools: {default: allow}
    transport: http
    url: "https://docs.example.com/mcp"
    request_timeout_seconds: 2.5
    startup_timeout_seconds: 600
  - name: tracker
    tools: {default: allow}
    command: "tracker-server"
roles:
  - name: CEO
    handle: ceo
    llm: zulu
`)
	seat := company.Org.AgentSeatByHandle("ceo")
	gate := &org.RoleSandbox{MCP: org.RoleSandboxMCP{Servers: []string{"files", "docs", "tracker"}}}
	got, withheld := sandboxMCP(t.Context(), config.NewResolver(nil), company, seat, gate, nil)
	if len(withheld) != 0 || len(got) != 3 {
		t.Fatalf("the box was given %+v and %+v withheld: want the three servers", got, withheld)
	}
	for name, want := range map[string]struct{ call, start time.Duration }{
		"files": {30 * time.Minute, 5 * time.Second}, "docs": {2500 * time.Millisecond, 10 * time.Minute},
		"tracker": {mcp.DefaultRequestTimeout, mcp.DefaultStartupTimeout},
	} {
		if s := got[name]; s.CallTimeout != want.call || s.StartTimeout != want.start {
			t.Errorf("the box's %s server is limited to %s a call and %s to start, want %s and %s", name,
				s.CallTimeout, s.StartTimeout, want.call, want.start)
		}
	}
}

// A SERVER THE BRIDGE SERVES CARRIES NO WORDS FOR THE RUN'S BRIEF, though the
// company says what it is for: the bridge's endpoint for it says that as the
// server's MCP instructions, which the harness hands its model, so a
// description on its entry would have the brief say it a second time.
//
// Mutation: give each of bridgeServers' servers what its tools carry of it
// (their ServerDescription, which its endpoint says) as its description, and
// this goes red.
func TestAServerTheBridgeServesCarriesNoWordsForTheBrief(t *testing.T) {
	t.Parallel()
	reg := tools.NewRegistry()
	if err := reg.Register(waitedTool{name: "create_issue"}, tools.Origin("github")); err != nil {
		t.Fatalf("Register(create_issue): %v", err)
	}
	reg.DescribeServers(map[string]string{"github": "The company's code host."})
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "swe"}
	surface := tools.NewSurface("execute", reg.Snapshot(), []string{"create_issue"}).
		ForTurn(&turnctx.Turn{RunID: "run-1", Seat: seat})
	described := false
	for _, entry := range surface.Universe().Entries() {
		if server, fromMCP := entry.FromMCP(); fromMCP && server == "github" && entry.ServerDescription != "" {
			described = true
		}
	}
	if !described {
		t.Fatal("github's tools carry nothing of what it is for, so the case holds nothing")
	}

	servers := bridgeServers("https://engine.example.com/mcp/job-token", &mcpbridge.Session{Surface: surface},
		time.Minute)
	if _, served := servers["github"]; !served {
		t.Fatal("the bridge does not serve github under its own name, so the case holds nothing")
	}
	for name, server := range servers {
		if server.Description != "" {
			t.Errorf("the bridge's %s server carries %q for the run's brief, which its endpoint "+
				"says already", name, server.Description)
		}
	}
}
