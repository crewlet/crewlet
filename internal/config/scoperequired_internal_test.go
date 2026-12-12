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
	role := func(projects ...string) *Role {
		return &Role{Name: "SRE", Handle: "sre", Integrations: RoleIntegrations{
			Jira: &RoleJira{Enabled: &on, Projects: projects}}}
	}
	jira := func(lane string) bool { return lane == "jira" }
	none := func(string) bool { return false }
	here := field("roles.integrations.jira")

	var p problems
	checkScopeChosen(&p, here, role(), "jira", jira)
	err := p.err()
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "projects") ||
		!strings.Contains(err.Error(), "reach nothing") {
		t.Fatalf("no projects: %v, want a missing scope at its projects", err)
	}
	for name, tc := range map[string]struct {
		role     *Role
		required func(string) bool
	}{
		"a project chosen":              {role("OPS"), jira},
		"a lane that requires no scope": {role(), none},
	} {
		var p problems
		checkScopeChosen(&p, here, tc.role, "jira", tc.required)
		if err := p.err(); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	if key, entries := role("OPS").SeatScope("jira"); key != "projects" || len(entries) != 1 {
		t.Errorf("SeatScope = %q %v", key, entries)
	}
	if key, entries := role().SeatScope("datadog"); key != "" || entries != nil {
		t.Errorf("a lane with no scope has %q %v", key, entries)
	}
}
