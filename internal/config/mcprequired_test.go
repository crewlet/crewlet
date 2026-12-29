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
	linear := "name: Acme\nmcp_servers:\n  - {name: linear, transport: http, url: \"https://mcp.linear.app/mcp\""
	mustCompany(t, linear+", headers: {Authorization: \"Bearer ${LINEAR}\"}}\n")
	mustCompany(t, linear+", oauth: {client: dcr}}\n")
	err := rejects(t, linear+", headers: {X-Team: edge}}\n", "mcp_servers[0].headers.Authorization")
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
      linear: {Authorization: "Bearer ${OPS_LINEAR}"}
  - name: Dev
    handle: dev
` + second + `
mcp_servers:
  - {name: linear, transport: http, url: "https://mcp.linear.app/mcp", shared: false, access: {seats: [ops, dev]}}
`
	}
	mustCompany(t, doc(""))
	none := strings.Replace(doc(""), "    mcp_env:\n      linear: {Authorization: \"Bearer ${OPS_LINEAR}\"}\n", "", 1)
	rejects(t, none, "mcp_servers[0].headers.Authorization")
	mustCompany(t, strings.Replace(none, "access: {seats: [ops, dev]}", "access: {seats: []}", 1))
}
