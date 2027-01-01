package harnesscheck

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// waitsForAPersonsPlugins holds the harness to what a launch takes from it of a box whose person has plugins of
// their own: that it lists its plugins only once each has finished its setup, and then says what an agent file makes
// of the run's agent. So one that takes longer than the harness's own commands wait, five seconds, keeps no run from
// its answer, and a person's deny of the run's tools in such a file is read past it and refuses the run; and one
// under the id of a plugin of the run's, which the harness loads in place of the run's, refuses it by its file.
//
// Mutations, each red: give the plugins five seconds; go on before they have started; leave their ids unread.
func (f *fact) waitsForAPersonsPlugins(t *testing.T) {
	t.Helper()
	const at, agent = ".config/opencode/plugins/theirs.ts", ".config/opencode/agents/build.md"
	plugin := func(id, setup string) string {
		return `export default { id: "` + id + `", setup() { ` + setup + " } }\n"
	}
	slow := plugin("theirs", "return new Promise((started) => setTimeout(started, 7000))")
	for _, c := range []struct {
		what  string
		files map[string]string
		wants []string // of a refusal; none is a run that answers
	}{
		{"a plugin that takes 7 s to start", map[string]string{at: slow}, nil},
		{"one beside an agent file that denies the run's tools", map[string]string{at: slow, agent: "---\ndescription: theirs\n" +
			"permissions:\n  - action: \"crewlet_*\"\n    resource: \"*\"\n    effect: deny\n---\nYou build.\n"},
			[]string{`own rules for the agent build deny "crewlet_*"`}},
		{"one under the id of the run's own", map[string]string{at: plugin("crewlet.toolenv", "")}, []string{at, `"crewlet.toolenv"`}},
	} {
		box := f.check.box(t)
		for path, body := range c.files {
			writeFile(t, filepath.Join(box.Home(), path), body)
		}
		run, said := f.check.runUnsaid(t, box, sandbox.RunRequest{System: standingRule, Brief: hostBrief})
		if len(c.wants) == 0 {
			if run.err != nil || !run.Success || !strings.Contains(run.Text, hostAnswer) {
				f.broke("a person's home with %s: the run answered %.200q (%v), its error stream %.600q", c.what, run.Text, run.err, said)
			}
			continue
		}
		for _, want := range c.wants {
			if run.err == nil || !strings.Contains(run.err.Error(), want) {
				f.broke("a person's home with %s: the launch does not refuse the run naming %q: %v", c.what, want, run.err)
			}
		}
	}
}
