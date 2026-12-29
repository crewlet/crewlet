package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// THE PER-SEAT BLOCKS' OWN RULES, refused on submit and placed where written.
func TestASeatAccessBlockIsHeldToItsTerms(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, seat, path string
		kind             error
	}{
		{"a seat on at an integration the company has not connected",
			"handle: sre, integrations: {ssh: {enabled: true, hosts: [web]}}", "roles[0].integrations.ssh.enabled", ErrConflict},
		{"a seat on at an app the company has not connected",
			"handle: sre, integrations: {desk: {enabled: true}}", "roles[0].integrations.desk.enabled", ErrConflict},
		{"a level the integration has not",
			"handle: sre, integrations: {ssh: {enabled: false, level: root}}", "roles[0].integrations.ssh.level", ErrUnknownValue},
		{"a server the company does not have",
			"handle: sre, integrations: {ssh: {enabled: false, hosts: [web]}}", "roles[0].integrations.ssh.hosts[0]", ErrUnknownValue},
		{"a block on a human seat",
			"handle: sre, kind: human, integrations: {ssh: {enabled: false}}", "roles[0].integrations.ssh", ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := rejects(t, "name: Acme\nroles:\n  - {name: SRE, "+tc.seat+"}\n", tc.path)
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
  ssh: {provisioning: {certificate_authority: "${AUTHORITY}"}}
mcp_servers:
  - {name: weather, command: weather-mcp, env: {KEY: "${ORG_KEY}"}}
roles:
  - {name: SRE, handle: sre, mcp_env: {weather: {TOKEN: "${SRE_TOKEN}"}}}
`)
	refs, err := c.References()
	if err != nil {
		t.Fatal(err)
	}
	if refs.Integrations["AUTHORITY"] != 1 || refs.SeatCredentials["sre"]["SRE_TOKEN"] != 1 {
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

// A DISCONNECT TURNS OFF THE AGENTS ON THROUGH THE CONNECTION IT REMOVES, and
// nothing else: each keeps the rest of its block for a reconnect, a seat
// already off or with no block is left alone, a lane whose connection stays
// (SSH) is untouched, and the result is a document the per-seat rules accept.
// The CONTROL is the same document with the connection gone and nothing turned
// off, which those rules refuse.
//
// Mutation: turn off every lane, not only the disconnected ones, and the seat is
// turned off at SSH too; leave the seats on and the document is refused.
func TestADisconnectTurnsOffOnlyTheAgentsOnThroughIt(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
integrations:
  desk: {}
  ssh: {hosts: [{id: web}]}
roles:
  - {name: SRE, handle: sre, integrations: {desk: {enabled: true, scope: [ENG]}, ssh: {enabled: true, hosts: [web]}}}
  - {name: Builder, handle: builder, integrations: {desk: {enabled: true}}}
  - {name: Writer, handle: writer, integrations: {desk: {enabled: false}}}
  - {name: Reviewer, handle: reviewer}
`
	prior := parsedDoc(t, doc)
	next := parsedDoc(t, doc)
	if err := next.validateSeatBlocks(); err != nil {
		t.Fatalf("the document is refused while the app is connected: %v", err)
	}
	delete(next.Integrations.Connections, "desk")
	if err := next.validateSeatBlocks(); err == nil {
		t.Fatal("the connection removed with agents still on was accepted, so the case asserts nothing")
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
	if desk := roles["sre"].Integrations.Connections["desk"]; desk.Enabled == nil || *desk.Enabled ||
		!slices.Equal(desk.Scope, []string{"ENG"}) {
		t.Errorf("sre's block for the app is %+v, want it off with its scope kept", desk)
	}
	if !roles["sre"].SeatAccessEnabled("ssh") {
		t.Error("sre was turned off at SSH, whose connection the disconnect did not touch")
	}
	if _, given := roles["reviewer"].Integrations.Connections["desk"]; given {
		t.Error("the reviewer, who had no block, was given one")
	}
	if again := next.TurnOffDisconnected(next); len(again) != 0 {
		t.Errorf("a document with nothing disconnected turned off %v", again)
	}
}

// AN AGENT KEEPS ITS SERVERS AND ITS LEVEL WHEN SSH IS DISCONNECTED, on or off before, and
// turning it on again is held to the servers there are then.
//
// Mutation: hold an agent that is off to the company's list, and SSH can't be disconnected
// while any agent names a server.
func TestSSHIsDisconnectedWithTheAgentsServersKept(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
integrations:
  ssh: {hosts: [{id: web}, {id: db}]}
roles:
  - {name: SRE, handle: sre, integrations: {ssh: {enabled: true, level: operate, hosts: [web]}}}
  - {name: Writer, handle: writer, integrations: {ssh: {enabled: false, level: read, hosts: [db]}}}
`
	prior, next := parsedDoc(t, doc), parsedDoc(t, doc)
	next.Integrations.SSH = nil
	if off := next.TurnOffDisconnected(prior); !slices.Equal(off, []string{"sre"}) {
		t.Errorf("turned off %v, want the one agent that was on", off)
	}
	if err := next.validateSeatBlocks(); err != nil {
		t.Errorf("SSH can't be disconnected: %v", err)
	}
	seats := map[string]*RoleSSH{}
	for role := range next.EachRole() {
		seats[role.Handle] = role.Integrations.SSH
	}
	if b := seats["sre"]; b.Level != SSHLevelOperate || !slices.Equal(b.Hosts, []string{"web"}) {
		t.Errorf("sre keeps %+v, want its level and its server", b)
	}
	if b := seats["writer"]; b.Level != SSHLevelRead || !slices.Equal(b.Hosts, []string{"db"}) {
		t.Errorf("writer keeps %+v, want its level and its server", b)
	}

	on := true
	next.Integrations.SSH = &SSH{Hosts: []SSHHost{{ID: "web"}}}
	seats["sre"].Enabled = &on
	if err := next.validateSeatBlocks(); err != nil {
		t.Errorf("SRE can't be turned on at the server it kept: %v", err)
	}
	seats["writer"].Enabled = &on
	if err := next.validateSeatBlocks(); err == nil || !strings.Contains(err.Error(),
		`host "db" is not in integrations.ssh.hosts and is granted to "writer"`) {
		t.Errorf("Writer turned on at a server that is gone: %v, want it refused", err)
	}
}
