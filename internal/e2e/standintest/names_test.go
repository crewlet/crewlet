package standintest

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY ENGINE NAME THE STAND-IN COPIES IS ITS OWNER'S: a rename the copy
// missed would have the stand-in call a tool or read a variable the engine no
// longer has. Mutation: change any copy, and this fails naming it.
func TestTheStandInSpellsTheEnginesNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ what, copied, owner string }{
		{"config.ToolServerName", toolServerName, config.ToolServerName},
		{"builtin.ListSessionsTool", listSessionsTool, builtin.ListSessionsTool},
		{"mcpbridge.SteerTool", steerTool, mcpbridge.SteerTool},
		{"sandbox.GitAccessFileVar", gitAccessFileVar, sandbox.GitAccessFileVar},
		{"sandbox.AskToManager", askToManager, sandbox.AskToManager},
	} {
		if c.copied != c.owner {
			t.Errorf("the stand-in spells %s %q, and its owner %q", c.what, c.copied, c.owner)
		}
	}
}
