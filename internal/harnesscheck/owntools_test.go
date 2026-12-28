package harnesscheck

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// offersEveryOther holds what run was offered of its harness's own tools to what its
// harness offers a session a person starts: every one but those the rig names, each of
// which that session has. So a tool a release adds is the run's, and one a release gives
// another name, which would be the run's too under the new one, is named here.
func (f *fact) offersEveryOther(t *testing.T, run ran) {
	t.Helper()
	persons, runs := f.check.personsTools(t), ownTools(run.asked)
	t.Logf("a person's session is offered %s", strings.Join(persons, " "))
	t.Logf("the run is offered %s", strings.Join(runs, " "))
	for _, name := range persons {
		if !slices.Contains(runs, name) && !slices.Contains(f.check.rig.refused, name) {
			f.broke("a run is not offered %s, which a person's session is and this build does not refuse it", name)
		}
	}
	for _, name := range f.check.rig.refused {
		if slices.Contains(runs, name) {
			f.broke("a run is offered %s, which this build refuses it", name)
		}
		if !slices.Contains(persons, name) {
			f.broke("this build refuses a run %s, which a person's session is not offered: look for the name it has now", name)
		}
	}
}

// personsTools is every tool of its own the harness offers a session started without the
// engine, as a person's script starts one, in a box of its own.
func (c *check) personsTools(t *testing.T) []string {
	t.Helper()
	box := c.box(t)
	before := len(c.server.Asked())
	ctx, stop := context.WithTimeout(t.Context(), runWait)
	defer stop()
	made, err := box.Exec(ctx, "mkdir -p "+shellword.Quote(sandbox.Workspace(box.Home()))+" && cd "+
		shellword.Quote(sandbox.Workspace(box.Home()))+" && git init -q && "+c.rig.asPerson+" "+
		shellword.Quote(hostBrief)+" < /dev/null", sandbox.ExecOptions{Env: c.env(box)})
	if err != nil || made.ExitCode != 0 {
		t.Fatalf("the harness on its own: %v (%d, %s%s)", err, made.ExitCode, made.Stdout, made.Stderr)
	}
	return ownTools(c.server.Asked()[before:])
}

// ownTools is every tool the requests offer but the engine's server's, once each.
func ownTools(asked []wiretest.Asked) []string {
	var out []string
	for _, a := range asked {
		for _, tool := range a.Request.Offers() {
			if !strings.Contains(tool.Namespace+tool.Name, config.ToolServerName) {
				out = append(out, tool.Name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
