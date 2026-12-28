package cards_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/coord"
)

// ONE NODE IS ADDRESSABLE, and so are its settings and one of them: the address carries the node's id and the
// setting's path, reads back as the screen that wrote it, and is named by both. An id that no node can have, or a
// setting that no node's file holds, builds no link.
//
// Mutations: hold {node} to anything but a node id's own definition; hold {setting} to a path's shape rather than to
// the settings there are; or let ScreenOf match by the path alone. This fails.
func TestANodeAndItsSettingsAreAddressable(t *testing.T) {
	t.Parallel()
	node := map[string]string{"node": "Node_1.eu"}
	setting := map[string]string{"node": "Node_1.eu", "setting": "api.external_url"}
	for _, tc := range []struct {
		screen, href, label string
		params              map[string]string
	}{
		{"node", "#/settings/nodes/Node_1.eu", "Node_1.eu", node},
		{"node-settings", "#/settings/nodes/Node_1.eu/settings", "Node_1.eu's settings", node},
		{"node-setting", "#/settings/nodes/Node_1.eu/settings?q=api.external_url", "api.external_url on Node_1.eu", setting},
	} {
		link, err := cards.Link(tc.screen, tc.params, "")
		if err != nil || link.Href != tc.href || link.Label != tc.label {
			t.Errorf("%s = %q %q (%v), want %q %q", tc.screen, link.Href, link.Label, err, tc.href, tc.label)
		}
		if screen, params, ok := cards.ScreenOf(tc.href); !ok || screen != tc.screen || !mapsEqual(params, tc.params) {
			t.Errorf("%s reads back as %s %v (%v), want %s", tc.href, screen, params, ok, tc.screen)
		}
	}
	// AN ADDRESS THAT THE TABLE WOULD NOT WRITE reads back as no screen, whatever its path opens.
	for _, stray := range []string{
		"#/settings/nodes/Node_1.eu?q=api.port",
		"#/settings/nodes/Node_1.eu/settings?q=api",
	} {
		if screen, params, ok := cards.ScreenOf(stray); ok {
			t.Errorf("%s reads back as %s %v, want no screen", stray, screen, params)
		}
	}
	for name, params := range map[string]map[string]string{
		"no id":                         {"node": "", "setting": "api.port"},
		"a path as an id":               {"node": "../org", "setting": "api.port"},
		"an id kept for something else": {"node": coord.OperatorBackupOwner, "setting": "api.port"},
		"no such setting":               {"node": "node-b", "setting": "store.max_conns"},
		"a block of settings":           {"node": "node-b", "setting": "store"},
		"an entry of a setting":         {"node": "node-b", "setting": "node.labels.zone"},
	} {
		if link, err := cards.Link("node-setting", params, ""); !errors.Is(err, cards.ErrNoLink) {
			t.Errorf("%s: Link = %+v, %v, want ErrNoLink", name, link, err)
		}
	}
}
