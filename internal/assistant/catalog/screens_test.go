package catalog_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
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
	} {
		link := catalog.ScreenOf(generic, map[string]any{"route": route,
			"path": map[string]any{"id": "release", "name": "sentry"}})
		if link == nil || link.Href != want {
			t.Errorf("%s shows on %+v, want %s", route, link, want)
		}
	}
}
