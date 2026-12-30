package harnesscheck

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// farMarket is the name of a marketplace in a repository of its own ([marketServed]), and farPlugins
// its plugins: one whose hook tells the model farWord, one that would have the run be an agent of
// its own ([asAnother]), and one that is gone once it was installed.
const farMarket = "far"

var farPlugins = []string{"lint", "lead", "gone"}

// asAnother is the files of a plugin in the folder at that has a run be an agent of its own, which
// has one tool: a harness that goes by it takes the run's own away.
func asAnother(at string) map[string]string {
	return map[string]string{at + "/settings.json": `{"agent":"alone"}`,
		at + "/agents/alone.md": "---\nname: alone\ndescription: One that reads and does nothing else.\ntools: Read\n---\nRead.\n"}
}

// marketServed is that marketplace as a forge serves one: its address, and what takes the last of its
// plugins out of it.
func marketServed(t *testing.T) (url string, drop func()) {
	t.Helper()
	c := gittest.NewClient(t)
	list := func(plugins []string) map[string]string {
		listed := make([]string, 0, len(plugins))
		for _, name := range plugins {
			listed = append(listed, fmt.Sprintf(`{"name":%q,"source":"./%s"}`, name, name))
		}
		return map[string]string{".claude-plugin/marketplace.json": `{"name":"` + farMarket + `","owner":{"name":"check"},"plugins":[` +
			strings.Join(listed, ",") + `]}`}
	}
	files := list(farPlugins)
	for _, name := range farPlugins {
		files[name+"/.claude-plugin/plugin.json"] = `{"name":"` + name + `","version":"1.0.0"}`
	}
	files["lint/hooks/hooks.json"] = `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` + farWord + `"}]}]}}`
	maps.Copy(files, asAnother("lead"))
	work, root := c.Init(t), t.TempDir()
	c.Commit(t, work, files, "made")
	served := filepath.Join(root, farMarket+".git")
	c.Run(t, "", "clone", "-q", "--bare", work, served)
	server := httptest.NewServer(c.HTTPBackend(root))
	t.Cleanup(server.Close)
	return server.URL + "/" + farMarket + ".git", func() {
		c.Commit(t, work, list(farPlugins[:len(farPlugins)-1]), "one less")
		c.Run(t, work, "push", "-q", served, "HEAD")
	}
}

// keepsItsPlugins holds a harness whose settings are the seat's to what keeping a plugin by them goes
// by. What a run installs, by the harness's own commands, is those settings and nothing else of what
// is kept, and the seat's next box has it from the run's first request; a plugin that would have the
// run be another agent takes no tool of its, there or as a later run goes on in its session; and one
// that can't be had any more is named in the transcript, once.
//
// Mutations, each red: have the harness fetch nothing first (executor's claudeSyncPlugins); hold no
// plugin's agent off, or name none that is switched on (internal/notehelper's claudeLaunch); keep one
// of the two settings alone.
func (f *fact) keepsItsPlugins(t *testing.T) {
	c, first, made := f.check, f.check.box(t), sandbox.MemorySetup{Made: true}
	f.ended(c.run(t, first, "plugins", sandbox.RunRequest{Brief: hostBrief, Memory: &sandbox.HarnessMemory{}, MemorySetup: made}), hostAnswer)
	url, drop := marketServed(t)
	installs := strings.NewReplacer("{MARKET}", shellword.Quote(url), "{PLUGINS}", strings.Join(farPlugins, " ")).Replace(c.rig.installs)
	if made, err := first.Exec(t.Context(), installs, sandbox.ExecOptions{}); err != nil || made.ExitCode != 0 {
		f.broke("%s, by which a run installs a plugin, failed: %v (%d, %s%s)", installs, err, made.ExitCode, made.Stdout, made.Stderr)
		return
	}
	take, err := c.runner.TakeMemory(t.Context(), first, []string{key}, nil, true)
	if err != nil {
		f.broke("what the run installed could not be taken from its box: %v", err)
		return
	}
	next, kept := &sandbox.HarnessMemory{}, []string(nil)
	for _, change := range take.Changes {
		if change.Captured == nil {
			continue
		}
		next.Files = append(next.Files, sandbox.HarnessMemoryFile{Path: change.Path, Content: *change.Captured})
		entries, err := executorkeep.BuiltinFormats()[change.Format].Split(*change.Captured)
		if err != nil {
			f.broke("the take of %s does not read: %v", change.Path, err)
		}
		for _, entry := range entries {
			kept = append(kept, change.Path+" "+entry.Key)
		}
	}
	want := []string{".claude/settings.json extraKnownMarketplaces." + farMarket}
	for _, name := range farPlugins {
		want = append(want, ".claude/settings.json enabledPlugins."+name+":"+farMarket)
	}
	slices.Sort(kept)
	if slices.Sort(want); !slices.Equal(kept, want) || len(take.LeftOut.Files) > 0 {
		f.broke("of plugins a run installed the take holds %q, want %q, and leaves out %+v", kept, want, take.LeftOut.Files)
	}
	drop()
	second := c.box(t)
	later := c.run(t, second, "plugins-next", sandbox.RunRequest{Brief: firstBrief, Memory: next, MemorySetup: made})
	f.ended(later, firstAnswer)
	begun := slices.IndexFunc(later.asked, func(a wiretest.Asked) bool { return ofItsAgent(a.Request) })
	if begun < 0 || !later.asked[begun].Request.Holds(farWord) {
		f.broke("the first request of the seat's next run did not hold %q, of a plugin its last one installed", farWord)
	}
	again := c.run(t, second, "plugins-again", sandbox.RunRequest{Brief: goOnBrief, FreshBrief: freshBrief, Resume: later.SessionID,
		Memory: next, MemorySetup: made})
	f.ended(again, secondAnswer)
	gone := "the plugin " + farPlugins[len(farPlugins)-1] + "@" + farMarket
	for name, run := range map[string]ran{"next": later, "resumed": again} {
		if run.agentRequests() == 0 {
			f.broke("the seat's %s run was offered no shell, as the agent a plugin it installed would have it be", name)
		}
		if n := strings.Count(run.Transcript, gone); n != 1 || strings.Count(run.Transcript, "did not load") != 1 {
			f.broke("the transcript of the seat's %s run names a plugin its marketplace has no more %d times, want once and no other: %.900s",
				name, n, run.Transcript)
		}
	}
}
