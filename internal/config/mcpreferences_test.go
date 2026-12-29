package config

import (
	"encoding/json"
	"slices"
	"testing"
)

// referencesDoc names the server `tracker` from every kind of field, at every
// depth, beside two servers of its own.
const referencesDoc = `
name: Acme
mcp_servers:
  - {name: tracker, command: tracker-mcp, shared: false, tools: {default: allow}}
  - {name: search, command: search-mcp, tools: {default: allow}}
  - {name: issues, transport: http, url: "https://api.example.com/mcp", shared: false, tools: {default: allow}}
roles:
  - name: CEO
    handle: ceo
    mcp_env:
      tracker: {TOKEN: "${CEO_TRACKER}"}
      search: {KEY: "${SEARCH_KEY}"}
    sandbox:
      mcp: {servers: [search, tracker]}
units:
  - name: Eng
    id: eng
    mcp_env:
      tracker: {REGION: "${TRACKER_REGION}"}
    roles:
      - name: Dev
        handle: dev
        mcp_env:
          issues: {Authorization: "Bearer ${DEV_ISSUES}"}
        sandbox:
          max_turns: 40
          mcp: {servers: [tracker, issues]}
    children:
      - name: Core
        id: core
        mcp_env:
          tracker: {TOKEN: "${CORE_TRACKER}"}
        roles:
          - name: Ops
            handle: ops
            sandbox: {mcp: {servers: [tracker]}}
`

// referenceRow is a reference as a test compares it.
type referenceRow struct {
	Field      MCPReferenceField
	Seat, Unit string
	Segments   string
}

func rowsOf(t *testing.T, refs []MCPServerReference) []referenceRow {
	t.Helper()
	out := make([]referenceRow, 0, len(refs))
	for _, ref := range refs {
		segments, err := json.Marshal(ref.Segments)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, referenceRow{Field: ref.Field, Seat: ref.Seat, Unit: ref.Unit,
			Segments: string(segments)})
	}
	return out
}

// EVERY FIELD THAT NAMES A SERVER IS ONE OF ITS REFERENCES, wherever it is
// written, in document order, and only that server's.
//
// The walk is what a removal clears and what the reference rule refuses, so a
// field it misses is one a removal leaves behind naming nothing.
//
// Mutation: drop the sandbox walk, or the units walk, and this fails.
func TestEveryFieldThatNamesAServerIsOneOfItsReferences(t *testing.T) {
	t.Parallel()
	cfg := mustCompany(t, referencesDoc)

	got := rowsOf(t, cfg.MCPServerReferences("tracker"))
	want := []referenceRow{
		{MCPReferenceEnv, "ceo", "", `["roles",0,"mcp_env","tracker"]`},
		{MCPReferenceSandbox, "ceo", "", `["roles",0,"sandbox","mcp","servers",1]`},
		{MCPReferenceSandbox, "dev", "", `["units",0,"roles",0,"sandbox","mcp","servers",0]`},
		{MCPReferenceSandbox, "ops", "",
			`["units",0,"children",0,"roles",0,"sandbox","mcp","servers",0]`},
		{MCPReferenceEnv, "", "eng", `["units",0,"mcp_env","tracker"]`},
		{MCPReferenceEnv, "", "core", `["units",0,"children",0,"mcp_env","tracker"]`},
	}
	if !slices.Equal(got, want) {
		t.Errorf("tracker's references:\n got %+v\nwant %+v", got, want)
	}

	if issues := cfg.MCPServerReferences("issues"); len(issues) != 2 {
		t.Errorf("issues' references = %+v, want dev's block and dev's box entry", issues)
	}
	if refs := cfg.MCPServerReferences("absent"); len(refs) != 0 {
		t.Errorf("a name nothing writes has references: %+v", refs)
	}
}

// A REMOVAL CLEARS EVERY FIELD THAT NAMES THE SERVER, AND NOTHING ELSE.
//
// The server leaves `mcp_servers`; every seat's and unit's block for it and
// every box entry listing it go; a mapping left empty is dropped rather than
// written as `{}`; another server's fields stay; and what remains validates,
// because nothing names what is gone.
//
// Mutation: skip the units, or keep an emptied sandbox, and this fails.
func TestRemovingAServerClearsEveryFieldThatNamesIt(t *testing.T) {
	t.Parallel()
	cfg := mustCompany(t, referencesDoc)
	want := rowsOf(t, cfg.MCPServerReferences("tracker"))

	cleared, found := cfg.RemoveMCPServer("tracker")
	if !found {
		t.Fatal("a declared server was not found")
	}
	if got := rowsOf(t, cleared); !slices.Equal(got, want) || len(got) != 6 {
		t.Errorf("cleared:\n got %+v\nwant every one of tracker's six references %+v", got, want)
	}
	if len(cfg.MCPServerReferences("tracker")) != 0 {
		t.Errorf("tracker is still named: %+v", cfg.MCPServerReferences("tracker"))
	}
	if slices.ContainsFunc(cfg.MCPServers, func(s MCPServer) bool { return s.Name == "tracker" }) {
		t.Error("the entry is still declared")
	}
	ceo, dev, ops := &cfg.Roles[0], &cfg.Units[0].Roles[0], &cfg.Units[0].Children[0].Roles[0]
	if ceo.MCPEnv["search"]["KEY"] != "${SEARCH_KEY}" ||
		!slices.Equal(ceo.Sandbox.MCP.Servers, []string{"search"}) {
		t.Errorf("another server's fields moved: %+v %+v", ceo.MCPEnv, ceo.Sandbox)
	}
	if dev.Sandbox == nil || dev.Sandbox.MaxTurns == nil ||
		!slices.Equal(dev.Sandbox.MCP.Servers, []string{"issues"}) {
		t.Errorf("dev's sandbox = %+v, want its own settings and issues kept", dev.Sandbox)
	}
	if ops.Sandbox != nil {
		t.Errorf("ops's sandbox held only tracker and is %+v, want it dropped", ops.Sandbox)
	}
	if cfg.Units[0].MCPEnv != nil || cfg.Units[0].Children[0].MCPEnv != nil {
		t.Errorf("an emptied unit block stays: %v %v", cfg.Units[0].MCPEnv,
			cfg.Units[0].Children[0].MCPEnv)
	}
	assertStillValid(t, cfg)

	if cleared, found := cfg.RemoveMCPServer("tracker"); found || cleared != nil {
		t.Errorf("a second removal found %v and cleared %+v", found, cleared)
	}
}

// assertStillValid holds c, written back out, to every rule a submitted
// document answers to.
func assertStillValid(t *testing.T, c *Company) {
	t.Helper()
	document, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCompany(document); err != nil {
		t.Errorf("the document a removal leaves does not validate: %v", err)
	}
}
