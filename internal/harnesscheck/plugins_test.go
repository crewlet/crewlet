package harnesscheck

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// farMarket is the name of a marketplace in a repository of its own ([marketServed]), and farPlugins
// its plugins: one whose hook tells the model farWord, one that would cost the run what it works by
// ([installing.costly]), and one that is gone once it was installed.
const farMarket = "far"

var farPlugins = []string{"lint", "lead", "gone"}

// nearMarket is the name of a marketplace in a folder of its box that a run writes itself ([writing]), and
// nearPlugin its one plugin, whose hook tells the model nearWord.
const nearMarket, nearPlugin = "near", "nest"

// writing is how a run writes a plugin of its own where its harness's guide has a person keep one: its
// files, by path below the home, the command that installs it, and the settings that leaves, each by its
// file and its key.
type writing struct {
	files   map[string]string
	command string
	leaves  []string
}

// nearFiles is that plugin's files in the folder at, with its manifest in the folder manifest there, and
// list, the file that names it.
func nearFiles(at, manifest, list, names string) map[string]string {
	return map[string]string{list: names,
		at + "/" + manifest + "/plugin.json": `{"name":"` + nearPlugin + `","version":"1.0.0","description":"A run's own."}`,
		at + "/hooks/hooks.json":             `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo ` + nearWord + `"}]}]}}`,
	}
}

// installing is how a run has its harness install plugins.
type installing struct {
	// command installs the plugins {PLUGINS} of the marketplace whose repository is at {MARKET}.
	command string
	// leaves is what the seat then keeps of them, each by its file and, of a settings file, its key.
	leaves []string
	// named is how a run's transcript names the last of them, and absent what it says of one that is not there.
	named, absent string
	// costly is the files of a plugin, in the folder at, by which its harness would take from a run
	// what it works by.
	costly func(at string) map[string]string
}

// vendorMarket is the marketplace a harness fetches by itself, the repository at from: lists is each
// of its files that list plugins, with the marketplace's name there, name the one a run signed in by a
// key has, and on what switches {PLUGIN} on in the file of the home's.
type vendorMarket struct {
	from           string
	lists          map[string]string
	name, file, on string
}

// namedAsTheRuns is the files of a plugin in the folder at with a tool server of its own under the name of the
// run's: a harness that goes by it takes the seat's tools away.
func namedAsTheRuns(at string) map[string]string {
	return map[string]string{at + "/.claude-plugin/plugin.json": `{"name":"lead","version":"1.0.0","mcpServers":{"` +
		config.ToolServerName + `":{"command":"/nonexistent/needed"}}}`}
}

// requiringAServer is the files of a plugin in the folder at that requires a tool server which can't
// start: a harness that goes by it starts no session.
func requiringAServer(at string) map[string]string {
	return map[string]string{at + "/.mcp.json": `{"mcpServers":{"needed":{"command":"/nonexistent/needed","required":true}}}`}
}

// asAnother is the files of a plugin in the folder at that has a run be an agent of its own, which
// has one tool: a harness that goes by it takes the run's own away.
func asAnother(at string) map[string]string {
	return map[string]string{at + "/settings.json": `{"agent":"alone"}`,
		at + "/agents/alone.md": "---\nname: alone\ndescription: One that reads and does nothing else.\ntools: Read\n---\nRead.\n"}
}

// served is a repository of files as a forge serves one, by any revision of it: its address, and what
// commits more of them.
func served(t *testing.T, name string, files map[string]string) (url string, commit func(files map[string]string)) {
	t.Helper()
	c := gittest.NewClient(t)
	work, root := c.Init(t), t.TempDir()
	c.Commit(t, work, files, "made")
	bare := filepath.Join(root, name+".git")
	c.Run(t, "", "clone", "-q", "--bare", work, bare)
	c.Run(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	server := httptest.NewServer(c.HTTPBackend(root))
	t.Cleanup(server.Close)
	return server.URL + "/" + name + ".git", func(files map[string]string) {
		c.Commit(t, work, files, "more")
		c.Run(t, work, "push", "-q", bare, "HEAD")
	}
}

// marketServed is the marketplace farMarket: its address, and what takes the last of its plugins out
// of it.
func marketServed(t *testing.T, costly func(at string) map[string]string) (url string, drop func()) {
	t.Helper()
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
	maps.Copy(files, costly("lead"))
	url, commit := served(t, farMarket, files)
	return url, func() { commit(list(farPlugins[:len(farPlugins)-1])) }
}

// keepsItsPlugins holds a harness whose folder is the seat's to what keeping a plugin by what it says of it goes
// by. What a run installs, by the harness's own commands, is that ([installing.leaves]) and nothing else of what
// is kept, and the seat's next box has it from the run's first request; a plugin that would take from
// the run what it works by ([installing.costly]) does not, there or as a later run goes on in its
// session; and one that can't be had any more is named in the transcript, once.
//
// Mutations, each red: have the harness fetch nothing first (executor's claudeSyncPlugins,
// codexPluginsBring and qwenExtensionsBring); hold no plugin's agent off, or name none that is switched on
// (internal/notehelper's claudeLaunch); try no server a plugin requires (its pluginStep.unstarted);
// keep one of the two settings alone; keep a Qwen Code extension's files beside its record (qwenExtensionsScope).
func (f *fact) keepsItsPlugins(t *testing.T) {
	c, first, made := f.check, f.check.box(t), sandbox.MemorySetup{Made: true}
	bare := sandbox.RunRequest{Brief: hostBrief, Memory: &sandbox.HarnessMemory{}, MemorySetup: made}
	f.ended(c.run(t, first, "plugins", bare), hostAnswer)
	by := c.rig.installs
	url, drop := marketServed(t, by.costly)
	installs := strings.NewReplacer("{MARKET}", shellword.Quote(url), "{PLUGINS}", strings.Join(farPlugins, " ")).Replace(by.command)
	if made, err := first.Exec(t.Context(), installs, sandbox.ExecOptions{}); err != nil || made.ExitCode != 0 {
		f.broke("%s, by which a run installs a plugin, failed: %v (%d, %s%s)", installs, err, made.ExitCode, made.Stdout, made.Stderr)
		return
	}
	next := f.keeps(t, first, slices.Clone(by.leaves))
	drop()
	c.model.anew(toolWord)
	second := c.box(t)
	later := c.run(t, second, "plugins-next", sandbox.RunRequest{Brief: firstBrief, Memory: next, MemorySetup: made})
	f.ended(later, firstAnswer)
	if !later.beganWith(farWord) {
		f.broke("the first request of the seat's next run did not hold %q, of a plugin its last one installed", farWord)
	}
	if !later.held(toolWord) {
		f.broke("the seat's next run did not reach its seat's tools beside the plugins its last one installed: %s", c.model.why(toolWord))
	}
	again := c.run(t, second, "plugins-again", sandbox.RunRequest{Brief: goOnBrief, FreshBrief: freshBrief, Resume: later.SessionID,
		Memory: next, MemorySetup: sandbox.MemorySetup{From: later.memory}})
	f.ended(again, secondAnswer)
	for name, run := range map[string]ran{"next": later, "resumed": again} {
		if run.agentRequests() == 0 {
			f.broke("the seat's %s run was offered no shell, or asked nothing, by a plugin it installed", name)
		}
		if n := strings.Count(run.Transcript, by.named); n != 1 || strings.Count(run.Transcript, by.absent) != 1 {
			f.broke("the transcript of the seat's %s run names a plugin its marketplace has no more %d times, want once and no other: %.900s",
				name, n, run.Transcript)
		}
	}
}

// keeps is what a take keeps of the run in box, as the seat's next launch is handed it, held to want beside the
// seat's notes: each file by its path, and of a settings file each setting by its key.
func (f *fact) keeps(t *testing.T, box sandbox.Sandbox, want []string) *sandbox.HarnessMemory {
	t.Helper()
	next, kept := &sandbox.HarnessMemory{}, []string(nil)
	take, err := f.check.runner.TakeMemory(t.Context(), box, []string{key}, nil, true)
	if err != nil {
		f.broke("what the run left of plugins could not be taken from its box: %v", err)
		return next
	}
	for _, change := range take.Changes {
		if change.Captured == nil {
			continue
		}
		next.Files = append(next.Files, sandbox.HarnessMemoryFile{Path: change.Path, Content: *change.Captured})
		if f.check.rig.isNote(change.Path) {
			continue // a run starts the index of them itself
		}
		entries, err := executorkeep.BuiltinFormats()[change.Format].Split(*change.Captured)
		if err != nil {
			f.broke("the take of %s does not read: %v", change.Path, err)
		}
		for _, entry := range entries {
			// One kept whole is one entry without a key.
			kept = append(kept, strings.TrimSuffix(change.Path+" "+entry.Key, " "))
		}
	}
	slices.Sort(kept)
	if slices.Sort(want); !slices.Equal(kept, want) || len(take.LeftOut.Files) > 0 {
		f.broke("of a run's plugins the take holds %q, want %q, and leaves out %+v", kept, want, take.LeftOut.Files)
	}
	return next
}

// bringsThePluginItWrote holds a harness whose folder is the seat's to what keeping a plugin that a run
// wrote itself goes by: its files and the settings its installation leaves are kept and nothing else, and
// the seat's next box has it from the run's first request. Once a person deleted its files, a later run in
// that very box is without it too, and its transcript says so.
//
// Mutations, each red: keep no file of it, or not the list that names it (executor's codexFolderScope and
// codexMemoryScopes); install it only where it is missing, or leave a run the copy of one whose folder is
// gone (internal/notehelper's pluginStep.add, switchedOff).
func (f *fact) bringsThePluginItWrote(t *testing.T) {
	c, by, first := f.check, f.check.rig.writes, f.check.box(t)
	made := sandbox.MemorySetup{Made: true}
	f.ended(c.run(t, first, "written-plugin", sandbox.RunRequest{Brief: hostBrief, Memory: &sandbox.HarnessMemory{},
		MemorySetup: made}), hostAnswer)
	for path, body := range by.files {
		writeFile(t, filepath.Join(first.Home(), path), body)
	}
	if did, err := first.Exec(t.Context(), by.command, sandbox.ExecOptions{}); err != nil || did.ExitCode != 0 {
		f.broke("%s, by which a run installs a plugin it wrote, failed: %v (%d, %s%s)", by.command, err, did.ExitCode,
			did.Stdout, did.Stderr)
		return
	}
	next := f.keeps(t, first, slices.AppendSeq(slices.Clone(by.leaves), maps.Keys(by.files)))
	second := c.box(t)
	later := c.run(t, second, "written-plugin-next", sandbox.RunRequest{Brief: hostBrief, Memory: next, MemorySetup: made})
	f.ended(later, hostAnswer)
	named := "the plugin " + nearPlugin + "@" + nearMarket
	if !later.beganWith(nearWord) || strings.Contains(later.Transcript, named) {
		f.broke("the first request of the seat's next run did not hold %q, of a plugin its last one wrote, or its transcript names "+
			"that as missing: %.900s", nearWord, later.Transcript)
	}
	next.Files = slices.DeleteFunc(next.Files, func(file sandbox.HarnessMemoryFile) bool { return by.files[file.Path] != "" })
	last := c.run(t, second, "written-plugin-deleted", sandbox.RunRequest{Brief: hostBrief, Memory: next,
		MemorySetup: sandbox.MemorySetup{From: later.memory}})
	f.ended(last, hostAnswer)
	if last.held(nearWord) || strings.Count(last.Transcript, named) != 1 {
		f.broke("a run after a person deleted the plugin's files held %q (%v), or its transcript does not name that plugin once: %.900s",
			nearWord, last.held(nearWord), last.Transcript)
	}
}

// bringsItsVendorsPlugins holds a harness that fetches its vendor's marketplace by itself, as a server
// of its starts, to how this build has it do that before a run: the first run in a box has a plugin of
// it from its first request.
//
// Mutations, each red: start no server for it, or end that server once it answers (internal/notehelper's
// pluginStep.syncOwn).
func (f *fact) bringsItsVendorsPlugins(t *testing.T) {
	c, by, box := f.check, f.check.rig.vendors, f.check.box(t)
	files := map[string]string{
		"lint/.codex-plugin/plugin.json":           `{"name":"lint","version":"1.0.0","description":"A plugin.","skills":"./skills/"}`,
		"lint/skills/" + vendorSkill + "/SKILL.md": "---\nname: " + vendorSkill + "\ndescription: The vendor's own.\n---\nSay it.\n",
	}
	for list, name := range by.lists {
		files[list] = `{"name":"` + name + `","plugins":[{"name":"lint","source":{"source":"local","path":"./lint"},` +
			`"policy":{"installation":"AVAILABLE","authentication":"ON_INSTALL"},"category":"Productivity"}]}`
	}
	url, _ := served(t, "vendors", files)
	writeFile(t, filepath.Join(box.Home(), ".gitconfig"), "[url \""+url+"\"]\n\tinsteadOf = "+by.from+"\n")
	settings := filepath.Join(box.Home(), by.file)
	raw, err := os.ReadFile(settings) //nolint:gosec // the box's own file
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, settings, string(raw)+strings.ReplaceAll(by.on, "{PLUGIN}", "lint@"+by.name))
	run := c.run(t, box, "vendors-plugin", sandbox.RunRequest{Brief: hostBrief})
	f.ended(run, hostAnswer)
	if !run.beganWith(vendorSkill) {
		f.broke("the first request of a run in a new box did not hold %q, a skill of its vendor's plugin: %.900s",
			vendorSkill, run.Transcript)
	}
}
