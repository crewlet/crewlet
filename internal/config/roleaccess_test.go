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
		{"a GitLab role GitLab does not have", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {gitlab: {enabled: false, access_level: 35}}}
`, "roles[0].integrations.gitlab.access_level", ErrUnknownValue},
		{"a default and a custom GitLab role at once", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {gitlab: {enabled: false, access_level: 30, member_role_id: 4}}}
`, "roles[0].integrations.gitlab.member_role_id", ErrConflict},
		{"a GitHub permission an agent's app does not hold", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {github: {enabled: false, permissions: {administration: write}}}}
`, "roles[0].integrations.github.permissions.administration", ErrUnknownValue},
		{"Workflows read-only, which GitHub does not grant", `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {github: {enabled: false, permissions: {workflows: read}}}}
`, "roles[0].integrations.github.permissions.workflows", ErrUnknownValue},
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
  - {name: Founder, handle: founder, kind: human, integrations: {gitlab: {enabled: false}}}
`, "roles[0].integrations.gitlab", ErrConflict},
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

// THE ENGINE BINDS A SEAT'S OWN CREDENTIAL TO ITS PER-SEAT SERVER (D15), under
// the key the server reads, and only for a seat that is on. Both integrations
// are ones the engine provisions, so the credential is the one it seals (D4b).
func TestTheOrgModelBindsASeatsCredentialToItsTool(t *testing.T) {
	t.Parallel()
	c := parsedDoc(t, `
name: Acme
integrations:
  cloudflare: {enabled: true, provisioning: {account_id: 0123456789abcdef0123456789abcdef, api_token: "${CLOUDFLARE_API_TOKEN}"}}
  gitlab: {enabled: true, url: "https://gitlab.example.com", provisioning: {group: acme}}
mcp_servers:
  - {name: cloudflare, transport: http, url: "https://mcp.cloudflare.com/mcp", shared: false}
  - {name: gitlab, command: gitlab-mcp, shared: false}
roles:
  - name: SRE
    handle: sre
    mcp_env: {cloudflare: {authorization: "stale"}}
    integrations:
      cloudflare: {enabled: true, level: read}
      gitlab: {enabled: true, access_level: 30}
  - name: CTO
    handle: cto
    integrations:
      cloudflare: {enabled: false, level: read}
`)
	o, err := c.Organization()
	if err != nil {
		t.Fatalf("Organization: %v", err)
	}
	sre := o.AgentSeatByHandle("sre")
	if got := sre.MCPEnv["cloudflare"]; len(got) != 1 || got["Authorization"] != "Bearer ${CLOUDFLARE_API_TOKEN_SRE}" {
		t.Errorf("sre's cloudflare block = %v, want only Authorization bound to its own token", got)
	}
	if got := sre.MCPEnv["gitlab"]["GITLAB_PERSONAL_ACCESS_TOKEN"]; got != "${GITLAB_TOKEN_SRE}" {
		t.Errorf("sre's gitlab variable = %q", got)
	}
	if _, bound := o.AgentSeatByHandle("cto").MCPEnv["cloudflare"]; bound {
		t.Error("a seat that is off was bound a tool")
	}
}

// THE REFERENCES ARE COUNTED BY WHO NAMES THEM.
func TestReferencesAreCountedByWhoNamesThem(t *testing.T) {
	t.Parallel()
	c := parsedDoc(t, `
name: Acme
integrations:
  github: {enabled: false, webhook_secret: "${HOOK}"}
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

// THE ENGINE-WRITTEN FIELDS are reported when a write changes them: a GitHub
// App's record on a seat, matched by its derived handle wherever it moved; one
// on a seat new to the document; and the migration's marker. An unchanged
// record, and the marker in another order, are not changes.
func TestEngineWrittenChanges(t *testing.T) {
	t.Parallel()
	prior := parsedDoc(t, `
name: Acme
seat_access_migrated: [github, slack]
roles:
  - {name: SRE, handle: sre, integrations: {github: {enabled: true, app_id: 7, app_slug: acme-sre, installation_id: 9}}}
  - {name: Planner, integrations: {github: {enabled: true, app_id: 5, app_slug: acme-planner}}}
`)
	same := parsedDoc(t, `
name: Acme
seat_access_migrated: [slack, github]
units:
  - name: Ops
    roles:
      - {name: SRE, handle: sre, integrations: {github: {enabled: false, app_id: 7, app_slug: acme-sre, installation_id: 9}}}
roles:
  - {name: Planner, integrations: {github: {enabled: true, app_id: 5, app_slug: acme-planner}}}
`)
	if got := EngineWrittenChanges(prior, same); len(got) != 0 {
		t.Fatalf("a write that moved and switched seats but kept their records changed %v", got)
	}
	next := parsedDoc(t, `
name: Acme
seat_access_migrated: [github]
roles:
  - {name: SRE, handle: sre, integrations: {github: {enabled: true, app_id: 8, app_slug: acme-sre, installation_id: 9}}}
  - {name: Planner, integrations: {github: {enabled: true, app_id: 5, app_slug: acme-planner}}}
  - {name: CTO, handle: cto, integrations: {github: {enabled: true, app_id: 3}}}
`)
	got := EngineWrittenChanges(prior, next)
	want := []string{"seat_access_migrated", "roles[0].integrations.github.app_id",
		"roles[2].integrations.github.app_id"}
	if !slices.Equal(got, want) {
		t.Fatalf("changes = %v, want %v", got, want)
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
// account was given there, so `enabled: true` alone is a whole block. Where the
// engine provisions it, the level is required, because it is what the engine
// grants. Mutation: require the level whatever the mode, and the migrated
// company with external seats fails its own admission again.
func TestALevelIsRequiredOnlyWhereTheEngineGrantsIt(t *testing.T) {
	t.Parallel()
	external := `
name: Acme
roles:
  - {name: SRE, handle: sre, integrations: {github: {enabled: true}, gitlab: {enabled: true}}}
`
	if _, err := ParseCompany([]byte(external)); err != nil {
		t.Fatalf("an external seat that is on with no level was refused: %v", err)
	}
	engine := `
name: Acme
integrations:
  gitlab: {enabled: true, url: "https://gitlab.example.com", provisioning: {group: acme}}
roles:
  - {name: SRE, handle: sre, integrations: {gitlab: {enabled: true}}}
`
	if err := rejects(t, engine, "roles[0].integrations.gitlab.access_level"); !errors.Is(err, ErrMissing) {
		t.Fatalf("an engine-provisioned seat with no role: want ErrMissing, got %v", err)
	}
}

// A DISCONNECT TURNS OFF THE AGENTS ON THROUGH THE CONNECTION IT REMOVES, and
// nothing else: each keeps the rest of its block for a reconnect, a seat
// already off or with no block is left alone, a lane whose connection stays
// (Slack, which needs no company block) is untouched, and the result is a
// document the per-seat rules accept. The CONTROL is the same document with
// the block gone and nothing turned off, which those rules refuse.
//
// Mutation: turn off every lane, not only the disconnected ones, and the Slack
// seat is turned off too; leave the seats on and the document is refused.
func TestADisconnectTurnsOffOnlyTheAgentsOnThroughIt(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
integrations:
  jira: {url: "https://acme.example.com", token: t, webhook_secret: s}
roles:
  - {name: SRE, handle: sre, project: ENG, integrations: {jira: {enabled: true, project_role: "10101", projects: [ENG]}, slack: {enabled: true}}}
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
	if !SeatAccessOn(roles["sre"].Integrations.Slack.Enabled) {
		t.Error("sre was turned off at Slack, whose connection the disconnect did not touch")
	}
	if roles["reviewer"].Integrations.Jira != nil {
		t.Error("the reviewer, who had no block, was given one")
	}
	if again := next.TurnOffDisconnected(next); len(again) != 0 {
		t.Errorf("a document with nothing disconnected turned off %v", again)
	}
}
