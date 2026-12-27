package config

import (
	"errors"
	"strings"
	"testing"
)

// A REMOTE SERVER IS REFUSED WHEN NOTHING SENDS A HEADER IT REQUIRES; the
// entry's own header and an OAuth sign-in each send it. Mutation: drop the rule
// from validateAdmission, and the header sign-in passes.
func TestARemoteServerIsRefusedWithoutARequiredHeaderNothingSends(t *testing.T) {
	t.Parallel()
	rovo := "name: Acme\nmcp_servers:\n  - {name: rovo, transport: http, url: \"https://mcp.atlassian.com/v1/mcp\""
	mustCompany(t, rovo+", headers: {Authorization: \"Basic ${ROVO}\"}}\n")
	mustCompany(t, rovo+", oauth: {client: dcr}}\n")
	err := rejects(t, rovo+", headers: {X-Team: edge}}\n", "mcp_servers[0].headers.Authorization")
	said := Problems(err)
	if !errors.Is(err, ErrMissing) || len(said) != 1 || !strings.Contains(said[0].Said, "needs Authorization") {
		t.Errorf("a header sign-in without the header it needs: %v (the person is told %+v)", err, said)
	}
}

// A PER-AGENT SERVER IS SUPPLIED A HEADER BY ITS SEATS where a seat it reaches
// sends it (one without it is that seat's gap, on its instance), and refused
// where none does. One reaching nobody connects nowhere and lacks nothing.
func TestAPerAgentServersHeaderIsSuppliedByASeatItReaches(t *testing.T) {
	t.Parallel()
	doc := func(second string) string {
		return `
name: Acme
roles:
  - name: Ops
    handle: ops
    mcp_env:
      rovo: {Authorization: "Basic ${OPS_ROVO}"}
  - name: Dev
    handle: dev
` + second + `
mcp_servers:
  - {name: rovo, transport: http, url: "https://mcp.atlassian.com/v1/mcp", shared: false, access: {seats: [ops, dev]}}
`
	}
	mustCompany(t, doc(""))
	none := strings.Replace(doc(""), "    mcp_env:\n      rovo: {Authorization: \"Basic ${OPS_ROVO}\"}\n", "", 1)
	rejects(t, none, "mcp_servers[0].headers.Authorization")
	mustCompany(t, strings.Replace(none, "access: {seats: [ops, dev]}", "access: {seats: []}", 1))
}
