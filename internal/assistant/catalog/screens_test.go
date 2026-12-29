package catalog_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/plan"
)

// EVERY WRITE TOOL NAMES ITS SCREEN, so a plan's change step can take the
// person to where its change shows, and a generic change shows on the screen
// of its route's family, the configuration where none is closer. Mutation:
// add a write with no screen, or drop a family, and this fails.
func TestEveryWriteToolNamesItsScreen(t *testing.T) {
	t.Parallel()
	for _, tool := range catalog.Tools() {
		if tool.Kind != catalog.KindWrite {
			continue
		}
		if catalog.ScreenOf(tool, assistanttest.ExampleArgs(t, tool.Parameters)) == nil {
			t.Errorf("%s names no screen its change shows on", tool.Name)
		}
	}
	_, _, generic := generic(t, admin)
	for route, want := range map[string]string{
		"PUT /config/roles/{id}":         "#/company/org/seats/release",
		"PUT /config/units/{id}":         "#/company/org",
		"PUT /config/llm-providers/{id}": "#/settings/models",
		"PUT /config/mcp-servers/{name}": "#/settings/mcp-tools",
		"PATCH /config":                  "#/settings/config/revisions",

		"PATCH /fleet/settings":                 "#/settings/nodes",
		"PATCH /fleet/settings/{node}":          "#/settings/nodes/node-b/settings",
		"POST /fleet/settings/{node}/keep":      "#/settings/nodes/node-b/settings",
		"POST /fleet/restart/{node}":            "#/settings/nodes/node-b",
		"POST /fleet/remove/{node}":             "#/settings/nodes",
		"POST /fleet/readmit/{node}":            "#/settings/nodes",
		"POST /fleet/broker/remove-peer/{peer}": "#/settings/nodes",
	} {
		link := catalog.ScreenOf(generic, map[string]any{"route": route,
			"path": map[string]any{"id": "release", "name": "sentry", "node": "node-b", "peer": "9iReXzcw"}})
		if link == nil || link.Href != want {
			t.Errorf("%s shows on %+v, want %s", route, link, want)
		}
	}
}

// ONE AGENT'S ACCESS SHOWS ON ITS OWN ROW of the integration's Agents tab:
// set_seat_access's change, by the integration its lane belongs to (Jira is
// Atlassian's), and a setup plan's step for a waiting agent, named by the
// agent. A connection to a module is its own integration, however its name is
// written. Mutation: point either at the bare Agents tab, or take the lane as
// the page's key, and this fails.
func TestOneAgentsAccessShowsOnItsOwnRow(t *testing.T) {
	t.Parallel()
	tool, _ := catalog.Lookup("set_seat_access")
	for lane, want := range map[string]string{
		"github": "#/company/integrations/github?seat=release&tab=agents",
		"jira":   "#/company/integrations/atlassian?seat=release&tab=agents",

		"SSH":       "#/company/integrations/ssh?seat=release&tab=agents",
		"Stripe EU": "#/company/integrations/stripe_eu?seat=release&tab=agents",
	} {
		link := catalog.ScreenOf(tool, map[string]any{"handle": "release", "integration": lane})
		if link == nil || link.Screen != "integration-agent" || link.Href != want {
			t.Errorf("set_seat_access on %s shows on %+v, want the agent's row %s", lane, link, want)
		}
	}
	saved := catalog.ScreenOf(assistanttest.Tool(t, catalog.DoSetupStepTool), map[string]any{"integration": "SSH", "step": "x"})
	if saved == nil || saved.Href != "#/company/integrations/ssh?edit=settings" {
		t.Errorf("a setup's step shows on %+v, want the form it is a box of", saved)
	}
	row := catalog.PlanInput(plan.Setup{Kind: "ssh"}).Agent("sre", "Site Reliability Engineer")
	if row.Href != "#/company/integrations/ssh?seat=sre&tab=agents" ||
		row.Label != "Site Reliability Engineer on SSH" {
		t.Errorf("a setup plan's agent row = %+v", row)
	}
}
