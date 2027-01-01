package harnesscheck

import (
	"net/http"
	"net/http/httptest"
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
// A package whose registry never answers costs the run that plugin alone: the launch gives it ten seconds, in which
// the harness's list does not name it, the run starts without it, where the harness's own bounds would hold it past the
// check's, and its transcript says why, which the harness says in its log alone.
//
// Mutations, each red: give the plugins five seconds; go on before they have started, or before the package has
// failed; leave their ids unread; deny it under no name the harness judges it by; read no cause off its log.
func (f *fact) waitsForAPersonsPlugins(t *testing.T) {
	t.Helper()
	const at, agent = ".config/opencode/plugins/theirs.ts", ".config/opencode/agents/build.md"
	plugin := func(id, setup string) string {
		return `export default { id: "` + id + `", setup() { ` + setup + " } }\n"
	}
	slow := plugin("theirs", "return new Promise((started) => setTimeout(started, 7000))")
	const missing = "crewlet-check-missing@1.0.0"
	registry := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(func() { registry.CloseClientConnections(); registry.Close() })
	for _, c := range []struct {
		what  string
		files map[string]string
		wants []string // of a refusal; none is a run that answers
		says  []string // of its transcript
	}{
		{"a plugin that takes 7 s to start", map[string]string{at: slow}, nil, nil},
		{"a package whose registry never answers", map[string]string{".npmrc": "registry=" + registry.URL + "/\n",
			"workspace/opencode.json": `{"plugins":["` + missing + `"]}`}, nil,
			[]string{"the plugin " + missing + ", which ", "did not load: Failed to install " + missing + ": network timeout"}},
		{"one beside an agent file that denies the run's tools", map[string]string{at: slow, agent: "---\ndescription: theirs\n" +
			"permissions:\n  - action: \"crewlet_*\"\n    resource: \"*\"\n    effect: deny\n---\nYou build.\n"},
			[]string{`own rules for the agent build deny "crewlet_*"`}, nil},
		{"one under the id of the run's own", map[string]string{at: plugin("crewlet.toolenv", "")}, []string{at, `"crewlet.toolenv"`}, nil},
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
			for _, want := range c.says {
				if !strings.Contains(run.Transcript, want) {
					f.broke("a person's home with %s: the run's transcript does not say %q: %.1000q", c.what, want, run.Transcript)
				}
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
