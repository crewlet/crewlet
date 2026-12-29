package config

import (
	"errors"
	"strings"
	"testing"
)

// AN AGENT TURNED ON AT A LANE THAT REQUIRES A SCOPE, WITH NONE CHOSEN, IS
// REFUSED AT ITS SCOPE'S KEY; one with an entry, and any lane that does not
// require one, is not.
func TestAnAgentOnALaneThatRequiresAScopeMustNameOne(t *testing.T) {
	t.Parallel()
	on := true
	role := func(hosts ...string) *Role {
		return &Role{Name: "SRE", Handle: "sre", Integrations: RoleIntegrations{
			SSH: &RoleSSH{Enabled: &on, Hosts: hosts}}}
	}
	none := func(string) bool { return false }
	here := field("roles.integrations.ssh")

	var p problems
	checkScopeChosen(&p, here, role(), "ssh", SeatScopeRequired)
	err := p.err()
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "hosts") ||
		!strings.Contains(err.Error(), "reach nothing") {
		t.Fatalf("no hosts: %v, want a missing scope at its hosts", err)
	}
	for name, tc := range map[string]struct {
		role     *Role
		required func(string) bool
	}{
		"a host chosen":                 {role("web"), SeatScopeRequired},
		"a lane that requires no scope": {role(), none},
	} {
		var p problems
		checkScopeChosen(&p, here, tc.role, "ssh", tc.required)
		if err := p.err(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	if key, entries := role("web").SeatScope("ssh"); key != "hosts" || len(entries) != 1 {
		t.Errorf("SeatScope = %q %v", key, entries)
	}
	if key, entries := role().SeatScope("desk"); key != "" || entries != nil {
		t.Errorf("a lane the seat has no block for has %q %v", key, entries)
	}
}
