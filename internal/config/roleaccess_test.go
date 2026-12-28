package config

import (
	"errors"
	"slices"
	"testing"
)

// THE PER-SEAT BLOCKS' OWN RULES, refused on submit and placed where written.
func TestASeatAccessBlockIsHeldToItsVendorsTerms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, doc, path string
		kind            error
	}{
		{"a seat on at Jira with no site", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {jira: {enabled: true, project_role: "10101"}}}
`, "roles[0].integrations.jira.enabled", ErrConflict},
		{"a Confluence permission not written operation:target", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {confluence: {enabled: false, operations: [read]}}}
`, "roles[0].integrations.confluence.operations[0]", ErrUnknownValue},
		{"a Jira project the company does not reach", `
name: Acme
units:
  - name: Ops
    id: ops
    project: OPS
    roles:
      - {name: SRE, handle: sre, integrations: {jira: {enabled: false, projects: [GOP]}}}
`, "units[0].roles[0].integrations.jira.projects[0]", ErrConflict},
		{"a block on a human seat", `
name: Acme
roles:
  - {name: Founder, handle: founder, kind: human, integrations: {jira: {enabled: false}}}
`, "roles[0].integrations.jira", ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := rejects(t, tc.doc, tc.path)
			if !errors.Is(err, tc.kind) {
				t.Fatalf("want %v, got %v", tc.kind, err)
			}
		})
	}
}

// A COMPANY VARIABLE IN A SERVER'S OWN HEADERS IS ALLOWED, and a literal
// setting in a managed block is too.
func TestACompanyVariableInAServerHeaderIsAccepted(t *testing.T) {
	t.Parallel()
	_, err := ParseCompany([]byte(`
name: Acme
mcp_servers:
  - {name: metrics, transport: http, url: "https://mcp.example.com/", shared: false, headers: {X-Org-Key: "${METRICS_ORG_KEY}"}}
roles:
  - {name: SRE, handle: sre, mcp_env: {metrics: {X-Region: eu}}}
`))
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
}

// THE REFERENCES ARE COUNTED BY WHO NAMES THEM.
func TestReferencesAreCountedByWhoNamesThem(t *testing.T) {
	t.Parallel()
	c := parsedDoc(t, `
name: Acme
integrations:
  jira: {webhook_secret: "${HOOK}"}
mcp_servers:
  - {name: weather, command: weather-mcp, env: {KEY: "${ORG_KEY}"}}
roles:
  - {name: SRE, handle: sre, mcp_env: {weather: {TOKEN: "${SRE_TOKEN}"}}}
`)
	refs, err := c.References()
	if err != nil {
		t.Fatal(err)
	}
	if refs.Integrations["HOOK"] != 1 || refs.SeatCredentials["sre"]["SRE_TOKEN"] != 1 {
		t.Fatalf("refs = %+v", refs)
	}
	if refs.OutsideSeat("SRE_TOKEN", "sre") != 0 || refs.OutsideSeat("ORG_KEY", "sre") != 1 {
		t.Fatalf("outside: SRE_TOKEN %d, ORG_KEY %d", refs.OutsideSeat("SRE_TOKEN", "sre"),
			refs.OutsideSeat("ORG_KEY", "sre"))
	}
}

func parsedDoc(t *testing.T, doc string) *Company {
	t.Helper()
	c, err := ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return c
}

// PRODUCT ACCESS ONLY: a Jira or Confluence seat that is on with no role and
// no list is a setting of its own; a list without a role is refused, because
// the list names where a role is held.
func TestProductAccessOnlyIsASettingAndAListNeedsARole(t *testing.T) {
	t.Parallel()
	const connected = `
name: Acme
integrations:
  atlassian: {org_id: org-1, api_key: "${ATLASSIAN_KEY}"}
  jira: {url: "https://acme.atlassian.net", email: admin@acme.example, token: "${JIRA_TOKEN}", webhook_secret: "${JIRA_HOOK}"}
  confluence: {url: "https://acme.atlassian.net/wiki", email: admin@acme.example, token: "${CONF_TOKEN}"}
units:
  - name: Ops
    id: ops
    project: OPS
    space: ENG
    roles:
`
	if _, err := ParseCompany([]byte(connected +
		"      - {name: SRE, handle: sre, integrations: {jira: {enabled: true}, confluence: {enabled: true}}}\n")); err != nil {
		t.Fatalf("product access only was refused: %v", err)
	}
	for _, tc := range []struct{ seat, path string }{
		{"{jira: {enabled: true, projects: [OPS]}}", "units[0].roles[0].integrations.jira.project_role"},
		{"{confluence: {enabled: true, spaces: [ENG]}}", "units[0].roles[0].integrations.confluence.space_role"},
	} {
		err := rejects(t, connected+"      - {name: SRE, handle: sre, integrations: "+tc.seat+"}\n", tc.path)
		if !errors.Is(err, ErrMissing) {
			t.Fatalf("%s: want ErrMissing, got %v", tc.path, err)
		}
	}
}

// A KEY IS WITHIN REACH IN ANY CASE ITS VENDOR IGNORES: a seat's lower-case
// Jira project or Confluence space key is the upper-case one a unit names.
func TestAKeyIsWithinReachInAnyCaseItsVendorIgnores(t *testing.T) {
	t.Parallel()
	const company = `
name: Acme
integrations:
  atlassian: {org_id: org-1, api_key: "${ATLASSIAN_KEY}"}
  jira: {url: "https://acme.atlassian.net", email: admin@acme.example, token: "${JIRA_TOKEN}", webhook_secret: "${JIRA_HOOK}"}
  confluence: {url: "https://acme.atlassian.net/wiki", email: admin@acme.example, token: "${CONF_TOKEN}"}
units:
  - name: Ops
    id: ops
    project: OPS
    space: ENG
    roles:
`
	if _, err := ParseCompany([]byte(company + "      - {name: SRE, handle: sre, integrations: " +
		"{jira: {enabled: true, project_role: \"10101\", projects: [ops]}, " +
		"confluence: {enabled: true, space_role: r-1, spaces: [eng]}}}\n")); err != nil {
		t.Fatalf("keys in another case were refused: %v", err)
	}
	err := rejects(t, company+"      - {name: SRE, handle: sre, integrations: "+
		"{jira: {enabled: true, project_role: \"10101\", projects: [web]}}}\n",
		"units[0].roles[0].integrations.jira.projects[0]")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("a project outside reach: want ErrConflict, got %v", err)
	}
}

// A SEAT MANAGED OUTSIDE CREWLET NAMES NO LEVEL (D4b): where the engine does
// not provision the kind, an agent that is on holds whatever access its
// account was given there, so `enabled: true` alone is a whole block. Mutation:
// require a level of every seat that is on, and a company with external seats
// is refused.
func TestAnExternalSeatIsOnWithNoLevel(t *testing.T) {
	t.Parallel()
	if _, err := ParseCompany([]byte(`
name: Acme
integrations:
  jira: {url: "https://jira.example.com", token: t, webhook_secret: s}
roles:
  - {name: SRE, handle: sre, integrations: {jira: {enabled: true}}}
`)); err != nil {
		t.Fatalf("an external seat that is on with no level was refused: %v", err)
	}
}

// A DISCONNECT TURNS OFF THE AGENTS ON THROUGH THE CONNECTION IT REMOVES, and
// nothing else: each keeps the rest of its block for a reconnect, a seat
// already off or with no block is left alone, a lane whose connection stays
// (Confluence) is untouched, and the result is a document the per-seat rules
// accept. The CONTROL is the same document with the block gone and nothing
// turned off, which those rules refuse.
//
// Mutation: turn off every lane, not only the disconnected ones, and the
// seat is turned off at Confluence too; leave the seats on and the document is refused.
func TestADisconnectTurnsOffOnlyTheAgentsOnThroughIt(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
integrations:
  jira: {url: "https://acme.example.com", token: t, webhook_secret: s}
  confluence: {url: "https://wiki.example.com", token: t, webhook_secret: s}
roles:
  - {name: SRE, handle: sre, project: ENG, integrations: {jira: {enabled: true, project_role: "10101", projects: [ENG]}, confluence: {enabled: true}}}
  - {name: Builder, handle: builder, integrations: {jira: {enabled: true}}}
  - {name: Writer, handle: writer, integrations: {jira: {enabled: false}}}
  - {name: Reviewer, handle: reviewer}
`
	prior := parsedDoc(t, doc)
	next := parsedDoc(t, doc)
	next.Integrations.Jira = nil
	if err := next.validateSeatBlocks(); err == nil {
		t.Fatal("the block removed with agents still on was accepted, so the case asserts nothing")
	}

	off := next.TurnOffDisconnected(prior)
	if !slices.Equal(off, []string{"sre", "builder"}) {
		t.Errorf("turned off %v, want the two agents that were on", off)
	}
	if err := next.validateSeatBlocks(); err != nil {
		t.Errorf("the disconnected document is still refused: %v", err)
	}
	roles := map[string]*Role{}
	for role := range next.EachRole() {
		roles[role.Handle] = role
	}
	if jira := roles["sre"].Integrations.Jira; jira == nil || SeatAccessOn(jira.Enabled) ||
		!slices.Contains(jira.Projects, "ENG") {
		t.Errorf("sre's Jira block is %+v, want it off with its projects kept", jira)
	}
	if !SeatAccessOn(roles["sre"].Integrations.Confluence.Enabled) {
		t.Error("sre was turned off at Confluence, whose connection the disconnect did not touch")
	}
	if roles["reviewer"].Integrations.Jira != nil {
		t.Error("the reviewer, who had no block, was given one")
	}
	if again := next.TurnOffDisconnected(next); len(again) != 0 {
		t.Errorf("a document with nothing disconnected turned off %v", again)
	}
}
