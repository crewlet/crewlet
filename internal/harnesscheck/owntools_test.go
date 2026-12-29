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
// another name, which would be the run's too under the new one, is named here. A harness
// with no switch for those offers the run each all the same ([rig.refusal]).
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
		if slices.Contains(runs, name) && f.check.rig.refusal == "" {
			f.broke("a run is offered %s, which this build refuses it", name)
		}
		if !slices.Contains(persons, name) {
			f.broke("this build refuses a run %s, which a person's session is not offered: look for the name it has now", name)
		}
	}
}

// refusesEach has the agent of a run call each tool its harness offers it though this build
// refuses it, and holds the run to refusing each by its hook, in the words this build reads
// that by, and to going on to its answer. JUDGED BY WHAT THE MODEL READS, so a call its
// harness turned down before the hook saw it is no refusal of ours.
//
// Mutation: leave one of them out of the matcher of Antigravity CLI's hook.
func (f *fact) refusesEach(t *testing.T) {
	t.Helper()
	c := f.check
	for _, name := range c.rig.refused {
		c.model.barred = append(c.model.barred, wiretest.Tool{Name: name}.Call(c.rig.barred[name]))
	}
	run := c.run(t, c.box(t), "refused-tools", sandbox.RunRequest{Brief: barredBrief})
	f.ended(run, firstAnswer)
	var read []string
	for _, a := range run.asked {
		if a.Request.Prompted(barredBrief) && len(a.Request.Results) > len(read) {
			read = a.Request.Results
		}
	}
	for i, name := range c.rig.refused {
		if i >= len(read) {
			f.broke("the model asked for %s, which this build refuses a run, and read nothing of it", name)
		} else if !strings.Contains(read[i], c.rig.refusal) {
			f.broke("the model asked for %s, which this build refuses a run, and read %.300q, want %q", name, read[i], c.rig.refusal)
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
