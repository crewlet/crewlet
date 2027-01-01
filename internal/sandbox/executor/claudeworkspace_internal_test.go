package executor

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// workBox is a real box on the engine host, a Claude Code runner whose stand-in finds no fault in any
// settings, and the directory a run starts in.
func workBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	r, box, _, _ := settingsBox(t, "", "")
	return r, box, filepath.Join(PathsFor(box).Home, sandbox.WorkspaceSubdir)
}

// inWork is rel, a path below that directory, as a stored set names it.
func inWork(rel string) string { return path.Join(sandbox.WorkspaceSubdir, rel) }

// workOf is a stored set of files, by their paths below that directory.
func workOf(files map[string]string) *sandbox.HarnessMemory {
	mem := &sandbox.HarnessMemory{}
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: inWork(rel), Content: files[rel]})
	}
	return mem
}

// claudesOwnInAProject is what Claude Code keeps in a project's `.claude` for itself, each by its path below
// it: testdata/claude/2.1.358/folder/project.json.
func claudesOwnInAProject(t *testing.T) []string {
	t.Helper()
	var list struct {
		Ignored []string `json:"ignored"`
	}
	raw, err := os.ReadFile("testdata/claude/2.1.358/folder/project.json")
	if err = errors.Join(err, json.Unmarshal(raw, &list)); err != nil || len(list.Ignored) == 0 {
		t.Fatalf("project.json reads as %d names (%v)", len(list.Ignored), err)
	}
	var out []string
	for _, pattern := range list.Ignored {
		rel, in := strings.CutPrefix(strings.TrimSuffix(pattern, "/"), "**/.claude/")
		if !in {
			t.Fatalf("%s is no path below a project's .claude", pattern)
		}
		out = append(out, rel)
	}
	return out
}

// WHAT A RUN WRITES FOR ITSELF WHERE IT STARTS IS IN THE SEAT'S NEXT BOX: the instructions there and the
// `.claude`, a file of any name in it, each by its kind and with its executable bit; the instructions of the
// home above it, which every run there reads too; and one the run deletes is gone from it. NOT THE REST OF
// EITHER DIRECTORY, which is the run's work and its repositories, NOR WHAT CLAUDE CODE KEEPS THERE FOR ITSELF, a
// schedule among it, which no take names.
//
// Mutations, each red: drop any one of claudeWorkScopes, or the folder around them; keep its instructions as
// configuration; drop a name from the folder's own.
func TestWhatARunWritesWhereItStartsIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, dir := workBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	config, words, skill := executorkeep.FileConfig, executorkeep.FileInstructions, executorkeep.FileSkill
	seats := map[string]executorkeep.FileKind{"CLAUDE.md": words, "CLAUDE.local.md": words, "AGENTS.md": words,
		".claude/CLAUDE.md": words, ".claude/rules/go/tests.md": words, ".claude/agents/reviewer.md": config,
		".claude/commands/ship.md": config, ".claude/hooks/format.sh": config, ".claude/extra/deep/imported.md": config,
		".claude/skills/mine/SKILL.md": skill, ".claude/skills/mine/scripts/run.sh": skill,
		"../CLAUDE.md": words, "../CLAUDE.local.md": words, "../AGENTS.md": words}
	for rel := range seats {
		put(t, dir, rel, "of "+rel+"\n")
	}
	for _, rel := range claudesOwnInAProject(t) {
		if rel != "agent-memory-local" { // a memory, by its own scope
			put(t, dir, path.Join(claudeFolder, rel, "f"), "{}\n")
		}
	}
	for _, rel := range []string{"notes.txt", "repo/CLAUDE.md", "repo/.claude/agents/a.md", ".agents/skills/x/SKILL.md",
		".claude/hooks/__pycache__/format.pyc", ".claude/skills/mine/__pycache__/x.pyc", "../notes.txt", "../QWEN.md", "../repo/CLAUDE.md"} {
		put(t, dir, rel, "{}\n")
	}
	runs := []string{".claude/hooks/format.sh", ".claude/skills/mine/scripts/run.sh"}
	for _, rel := range runs {
		if err := os.Chmod(filepath.Join(dir, rel), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got, left := taken(t, r, box)
	mem := &sandbox.HarnessMemory{}
	for rel, kind := range seats {
		c, ok := got[inWork(rel)]
		if delete(got, inWork(rel)); !ok || c.Kind != kind || c.Executable != slices.Contains(runs, rel) {
			t.Errorf("%s came back %v, as %q, executable %v; want it as %q", rel, ok, c.Kind, c.Executable, kind)
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: inWork(rel), Content: "of " + rel + "\n",
			Executable: slices.Contains(runs, rel)})
	}
	if len(got) != 0 || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v beside the run's own files, want neither", keysOf(got), left)
	}

	r, box, dir = workBox(t)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for rel := range seats {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || readBoxFile(dir, rel) != "of "+rel+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, rel) {
			t.Errorf("in the next box %s holds %q (%v)", rel, readBoxFile(dir, rel), err)
		}
	}
	gone := map[string]executorkeep.FileKind{"AGENTS.md": words, "../CLAUDE.md": words, ".claude/agents/reviewer.md": config,
		".claude/skills/mine/SKILL.md": skill, ".claude/skills/mine/scripts/run.sh": skill}
	for rel := range gone {
		if err := os.Remove(filepath.Join(dir, rel)); err != nil {
			t.Fatal(err)
		}
	}
	got, left = taken(t, r, box)
	for rel, kind := range gone {
		if c := got[inWork(rel)]; !c.Removed() || c.Kind != kind {
			t.Errorf("%s, which the run deleted, came back as %+v, want its removal", rel, c)
		}
	}
	if len(got) != len(gone) || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v, want the removals alone", keysOf(got), left)
	}
}

// WHAT CLAUDE CODE KEEPS IN A PROJECT FOR ITSELF IS ITS PROGRAM'S OWN LIST, no name of it the seat's and none
// left out beside it but a memory, a scope of its own, and what Python makes again.
//
// Mutations, each red: drop a name of the folder's own; add one.
func TestTheWorkspacesOwnNamesAreTheProgramsList(t *testing.T) {
	t.Parallel()
	listed := claudesOwnInAProject(t)
	for _, rel := range listed {
		if !claudeWorkFolderScope.Folder.own(rel) {
			t.Errorf("%s would be kept as the seat's, which Claude Code has git ignore in a project as its own", rel)
		}
	}
	for _, own := range claudeWorkFolderScope.Folder.Own {
		if own != "agent-memory*" && own != "**/__pycache__" && !slices.Contains(listed, own) {
			t.Errorf("%s is left out as Claude Code's own, which its program's list does not hold", own)
		}
	}
}

// workFiles is each file that directory and the home have carried by its path alone, with what a turn writes
// there in word's place.
func workFiles(t *testing.T) map[string]func(word string) string {
	t.Helper()
	out := map[string]func(string) string{}
	for _, s := range claudeMemoryScopes {
		if !s.File || s.Part != nil {
			continue
		}
		out[s.stored()] = func(word string) string { return "the " + word + "'s\n" }
		if path.Base(s.stored()) == claudeHomeServersStored {
			out[s.stored()] = func(word string) string { return laidOut(t, `{"mcpServers":{"mine":{"command":"`+word+`"}}}`) }
		}
	}
	if len(out) != 8 {
		t.Fatalf("the row carries %d files by their paths, want four of the directory a run starts in and four of the home", len(out))
	}
	return out
}

// workTurns are the turns of one box, kept from each to the next as by says ([keptBoxLaunches]), each launched
// with what the seat has then.
type workTurns struct {
	r    *Runner
	box  sandbox.Sandbox
	home string
	by   string
	last string
	has  []sandbox.HarnessMemoryFile
}

// launch is the next turn's launch, after which the box holds each of files.
func (w *workTurns) launch(t *testing.T, what string, files ...sandbox.HarnessMemoryFile) {
	t.Helper()
	src := sandbox.MemorySetup{Made: true}
	if w.last != "" {
		src = linkedStore{runner: w.r}.next(t, w.box, w.last, w.by)
	}
	w.last = launchMemory(t, w.r, w.box, memoryOfFiles(w.has...), src)
	for _, f := range files {
		if got := readBoxFile(w.home, f.Path); got != f.Content {
			t.Errorf("%s has %q at %s, want %q", what, got, f.Path, f.Content)
		}
	}
}

// takes holds that turn's take to handing back the files changed and to naming at alone for why, nothing for
// none.
func (w *workTurns) takes(t *testing.T, what, at string, why executorkeep.LeftOutReason, changed ...string) {
	t.Helper()
	want := map[string]executorkeep.LeftOutReason{}
	if why != "" {
		want[at] = why
	}
	if got, left := memoryTaken(t, w.r, w.box); !slices.Equal(got, changed) || !maps.Equal(left, want) {
		t.Errorf("%s the take hands back %v and leaves out %v, want %v and %v", what, got, left, changed, want)
	}
}

// ONE FILE OF THAT DIRECTORY, OR OF THE HOME, IS THE SEAT'S AS ONE OF A FOLDER IS: every turn in a kept box has it, each turn's
// change to it is taken, one a person deleted is gone from the box, and a link a run left in its place goes,
// what it led to left alone. A DIRECTORY IN ITS PLACE STANDS, and costs that file alone, for as long as it does.
//
// Mutations, each red: clear no shared file; remove a directory there; fail the launch by one; say nothing of
// it; list the file through its link.
func TestAFileWhereARunStartsIsTheSeatsInEveryTurn(t *testing.T) {
	t.Parallel()
	for stored, text := range workFiles(t) {
		for _, by := range keptBoxLaunches {
			t.Run(stored+"/"+by, func(t *testing.T) {
				t.Parallel()
				r, box, _ := workBox(t)
				w := &workTurns{r: r, box: box, home: PathsFor(box).Home, by: by}
				rule := sandbox.HarnessMemoryFile{Path: inWork(".claude/rules/r.md"), Content: "a rule\n"}
				file := sandbox.HarnessMemoryFile{Path: stored, Content: text("seat")}
				at := filepath.Join(w.home, stored)
				for _, word := range []string{"first", "second", "third"} {
					w.has = []sandbox.HarnessMemoryFile{file, rule}
					w.launch(t, "the "+word+" turn", file, rule)
					file.Content = text(word)
					put(t, w.home, stored, file.Content)
					w.takes(t, "of the "+word+" turn's change", "", "", stored)
				}
				w.has = []sandbox.HarnessMemoryFile{file, rule}

				put(t, w.home, "target", "the target's\n")
				if err := os.Remove(at); err != nil {
					t.Fatal(err)
				}
				link(t, filepath.Join(w.home, "target"), at)
				w.takes(t, "of a link in its place", stored, executorkeep.LeftBadPath)
				w.launch(t, "after a run's link", file, rule, sandbox.HarnessMemoryFile{Path: "target", Content: "the target's\n"})
				if fi, err := os.Lstat(at); err != nil || !fi.Mode().IsRegular() {
					t.Errorf("where a run left a link stands %v (%v), want the seat's own file", fi, err)
				}
				w.takes(t, "of a turn that changed nothing", "", "")

				if err := os.Remove(at); err != nil {
					t.Fatal(err)
				}
				inner := sandbox.HarnessMemoryFile{Path: stored + "/inner", Content: "a run's\n"}
				put(t, w.home, inner.Path, inner.Content)
				w.takes(t, "of a directory in its place", stored, executorkeep.LeftBadPath)
				for range 2 {
					w.launch(t, "beside a run's directory", rule, inner)
					w.takes(t, "beside a run's directory", stored, executorkeep.LeftPlaceUnusable)
				}
				if err := os.RemoveAll(at); err != nil {
					t.Fatal(err)
				}
				w.launch(t, "once the directory is gone", file, rule)
				w.has = []sandbox.HarnessMemoryFile{rule}
				w.launch(t, "once a person deleted the file", rule)
				if _, err := os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("a file a person deleted stands in the next turn (%v)", err)
				}
				w.takes(t, "once a person deleted the file", "", "")
			})
		}
	}
}

// ONE THE BOX'S SETUP LEFT THERE IS THE SETUP'S, the seat's of its name in the set alone: what a run does to it
// is named and is gone in the next turn. One it left as a link stays that, and what the link leads to is
// neither written over nor taken: a `CLAUDE.md` that leads to the `AGENTS.md` beside it, say.
//
// Mutations, each red: restore over the setup's; take a run's change to it; leave the change in a kept box;
// clear the link; restore through it.
func TestAFileTheSetupLeftWhereARunStartsStaysTheSetups(t *testing.T) {
	t.Parallel()
	for stored := range workFiles(t) {
		if path.Base(stored) == claudeHomeServersStored {
			continue // kept a server at a time: TestTheServersWhereARunStartsAreKeptOneAtATime
		}
		for _, by := range keptBoxLaunches {
			t.Run(stored+"/"+by, func(t *testing.T) {
				t.Parallel()
				r, box, _ := workBox(t)
				w := &workTurns{r: r, box: box, home: PathsFor(box).Home, by: by}
				rule := sandbox.HarnessMemoryFile{Path: inWork(".claude/rules/r.md"), Content: "a rule\n"}
				setups := sandbox.HarnessMemoryFile{Path: stored, Content: "the setup's\n"}
				w.has = []sandbox.HarnessMemoryFile{{Path: stored, Content: "the seat's\n"}, rule}
				put(t, w.home, stored, setups.Content)
				w.launch(t, "the first turn", setups, rule)
				w.takes(t, "of a turn that changed nothing", "", "")
				for range 2 {
					put(t, w.home, stored, "a run's\n")
					w.takes(t, "of a run's change to the setup's", stored, executorkeep.LeftDelivered)
					w.launch(t, "the turn after a run's change", setups, rule)
				}
				w.takes(t, "of a turn that changed nothing", "", "")

				r, box, _ = workBox(t)
				w = &workTurns{r: r, box: box, home: PathsFor(box).Home, by: by, has: w.has}
				target := sandbox.HarnessMemoryFile{Path: "handbook.md", Content: "the setup's handbook\n"}
				put(t, w.home, target.Path, target.Content)
				leads := strings.Repeat("../", strings.Count(stored, "/")) + target.Path
				link(t, leads, filepath.Join(w.home, stored))
				for range 2 {
					w.launch(t, "beside the setup's link", target, rule, sandbox.HarnessMemoryFile{Path: stored, Content: target.Content})
					if to, err := os.Readlink(filepath.Join(w.home, stored)); err != nil || to != leads {
						t.Errorf("the setup's link leads to %q (%v)", to, err)
					}
					w.takes(t, "beside the setup's link", stored, executorkeep.LeftPlaceUnusable)
				}
			})
		}
	}
}

// WHERE THE WORKSPACE IS A REPOSITORY'S CHECKOUT ALL OF THAT IS THE REPOSITORY'S, as in a session of Claude
// Code's own cloud: no launch removes, writes over or adds to it and no take hands any of it back, in every
// turn, also once a run has removed the `.git`. What the home holds is the seat's as in any box. IT IS NAMED
// WHERE THERE IS ANY, or where the run went without the seat's, and no other part: every take of such a box
// would name them all.
//
// Mutations, each red: carry a file, or the folder, of a repository's; ask each launch afresh whether it is
// one; name every part of it; name none the run went without.
func TestARepositorysOwnConfigurationIsTheRepositorys(t *testing.T) {
	t.Parallel()
	for _, by := range keptBoxLaunches {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			r, box, dir := workBox(t)
			w := &workTurns{r: r, box: box, home: PathsFor(box).Home, by: by}
			repositoryWorkspace(t, box)
			w.launch(t, "a repository with none of it")
			w.takes(t, "of a repository with none of it", "", "")
			for rel, content := range map[string]string{"CLAUDE.md": "theirs\n", ".claude/settings.json": `{"model":"haiku"}`,
				".claude/agent-memory/a/MEMORY.md": "- theirs\n"} {
				put(t, dir, rel, content)
			}
			homes := []sandbox.HarnessMemoryFile{{Path: inFolder("agents/a.md"), Content: "the home's\n"},
				{Path: "CLAUDE.md", Content: "the home's\n"}}
			w.has = append(workOf(map[string]string{"CLAUDE.md": "the seat's\n", ".mcp.json": `{"mcpServers":{"mine":{"command":"c"}}}`,
				".claude/skills/x/SKILL.md": hermesSkill("x"), ".claude/agent-memory-local/a/MEMORY.md": "- the seat's\n"}).Files, homes...)
			for i, removes := range []string{"", ".git", ""} {
				before := treeOf(t, dir)
				w.launch(t, "a turn in a repository", homes...)
				if after := treeOf(t, dir); !maps.Equal(after, before) {
					t.Fatalf("launch %d in the repository left\n%v\nwant it as it stood\n%v", i, after, before)
				}
				put(t, dir, "CLAUDE.md", "theirs, changed\n")
				put(t, dir, ".claude/commands/"+strings.Repeat("c", i+1)+".md", "theirs, added\n")
				if removes != "" {
					if err := os.RemoveAll(filepath.Join(dir, removes)); err != nil {
						t.Fatal(err)
					}
				}
				const in = executorkeep.LeftInCheckout
				if got, left := memoryTaken(t, r, box); len(got) != 0 || !maps.Equal(left, map[string]executorkeep.LeftOutReason{
					inWork("CLAUDE.md"): in, inWork(".mcp.json"): in, claudeWorkFolder: in, inWork(".claude/skills"): in,
					claudeProjectAgentStored: in, claudeLocalAgentStored: in}) {
					t.Errorf("the take hands back %v and leaves out %v, want what the repository has and what the seat has of it", got, left)
				}
			}
		})
	}
}

// keptOf is the seat's stored file at p, stored, "" for none, once the change got to it is merged into it.
func keptOf(t *testing.T, f executorkeep.Format, p, stored string, got map[string]executorkeep.FileChange) string {
	t.Helper()
	c, changed := got[p]
	if !changed {
		return stored
	}
	if c.Format != f.Name() || c.Kind != executorkeep.FileConfig {
		t.Errorf("%s came back as %+v, want configuration of the format %s", p, c, f.Name())
	}
	var was *string
	if stored != "" {
		was = &stored
	}
	m, err := executorkeep.MergeOn(f, was, c.Base, c.Captured)
	if err != nil {
		t.Fatal(err)
	}
	if m.Content == nil {
		return ""
	}
	return *m.Content
}

// leftEntries is what a take left out, each a file, an entry of it and why.
func leftEntries(left executorkeep.LeftOuts) []string {
	var out []string
	for _, f := range left.Files {
		out = append(out, f.Path+" "+f.Entry+" "+string(f.Why))
	}
	slices.Sort(out)
	return out
}

// THE SETTINGS OF THAT DIRECTORY ARE KEPT A SETTING AT A TIME, AS THE HOME'S ARE, each file's its own beside
// what the box's setup left in it: Claude Code is asked of each file a run changed, and one that would decide
// what the launch gives its run is left out and named. WHAT THE SETUP OPENS IN ANY FILE HOLDS FOR ALL: a
// cloud's route turned on in the home's settings has the launch hold that cloud's names in these too.
//
// Mutations, each red: keep either file whole; ask of the home's settings alone; judge an entry by its own
// file's setup alone.
func TestTheSettingsWhereARunStartsAreKeptOneAtATime(t *testing.T) {
	t.Parallel()
	r, box, _, asked := settingsBox(t, `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`, "")
	dir := filepath.Join(PathsFor(box).Home, sandbox.WorkspaceSubdir)
	put(t, dir, ".claude/settings.json", `{"env":{"SETUPS":"1"}}`)
	shared := laidOut(t, `{"env":{"AWS_PROFILE":"dev","MINE":"1"}}`)
	local := laidOut(t, `{"permissions":{"allow":["Bash(npm *)"]}}`)
	launchMemory(t, r, box, workOf(map[string]string{".claude/settings.json": shared, ".claude/settings.local.json": local}),
		sandbox.MemorySetup{Made: true})
	if got, want := readBoxFile(dir, ".claude/settings.json"), laidOut(t, `{"env":{"SETUPS":"1","MINE":"1"}}`); got != want {
		t.Errorf("the run has the settings\n%s\nwant the setup's and the seat's, less the profile of the route the home opens\n%s",
			got, want)
	}
	if got := readBoxFile(dir, ".claude/settings.local.json"); got != local {
		t.Errorf("the run has the local settings\n%s\nwant the seat's", got)
	}
	put(t, dir, ".claude/settings.json", `{"env":{"SETUPS":"1","MINE":"2"},"outputStyle":"short"}`)
	if _, left := taken(t, r, box); !slices.Equal(leftEntries(left), []string{claudeWorkSettingsStored + " env.AWS_PROFILE overrules_launch"}) {
		t.Errorf("left out are %q, want the setting the launch withheld", leftEntries(left))
	}
	if about := readBoxFile(asked, "about"); about != laidOut(t, `{"env":{"MINE":"2"},"outputStyle":"short"}`) {
		t.Errorf("Claude Code was asked about\n%s\nwant what is kept of the run's change", about)
	}
	put(t, dir, ".claude/settings.local.json", `{"permissions":{"allow":["Bash(npm *)","Bash(go *)"]},"disableAllHooks":true}`)
	got, left := taken(t, r, box)
	if want := []string{claudeWorkSettingsStored, claudeWorkLocalSettingsStored}; !slices.Equal(keysOf(got), want) {
		t.Fatalf("the take hands back %v, want %v", keysOf(got), want)
	}
	if now, want := keptOf(t, executorkeep.ClaudeSettings, claudeWorkSettingsStored, shared, got),
		laidOut(t, `{"env":{"AWS_PROFILE":"dev","MINE":"2"},"outputStyle":"short"}`); now != want {
		t.Errorf("the set keeps the settings\n%s\nwant\n%s", now, want)
	}
	if now, want := keptOf(t, executorkeep.ClaudeSettings, claudeWorkLocalSettingsStored, local, got),
		laidOut(t, `{"permissions":{"allow":["Bash(npm *)","Bash(go *)"]}}`); now != want {
		t.Errorf("the set keeps the local settings\n%s\nwant\n%s", now, want)
	}
	if want := []string{claudeWorkSettingsStored + " env.AWS_PROFILE overrules_launch",
		claudeWorkLocalSettingsStored + " disableAllHooks overrules_launch"}; !slices.Equal(leftEntries(left), want) {
		t.Errorf("left out are %q, want %q", leftEntries(left), want)
	}
}

// THE SERVERS OF THAT DIRECTORY'S .mcp.json ARE KEPT ONE AT A TIME, beside those the box's setup lists there:
// one a run takes out is the seat's no more, one that goes by the launch's own name, or that holds a secret, is
// left out and named, and costs the seat none of the others.
//
// Mutations, each red: keep the file whole; judge no name in it.
func TestTheServersWhereARunStartsAreKeptOneAtATime(t *testing.T) {
	t.Parallel()
	const secret = "sk-test-handed-to-the-job-0123456789"
	for _, at := range []string{claudeWorkServersStored, claudeHomeServersStored} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			r, box, _ := workBox(t)
			home := PathsFor(box).Home
			put(t, home, at, `{"mcpServers":{"setups":{"command":"setups"}}}`)
			stored := laidOut(t, `{"mcpServers":{"a":{"command":"a"},"b":{"command":"b"}}}`)
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: at, Content: stored})
			launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			both := laidOut(t, `{"mcpServers":{"setups":{"command":"setups"},"a":{"command":"a"},"b":{"command":"b"}}}`)
			if got := readBoxFile(home, at); got != both {
				t.Errorf("the run has\n%s\nwant\n%s", got, both)
			}
			put(t, home, at, `{"mcpServers":{"setups":{"command":"setups"},"b":{"command":"b"},
				"c":{"command":"c","args":["`+home+`/x"]},"crewlet":{"command":"c"},"crewlet__x":{"command":"c"},
				"keyed":{"env":{"KEY":"`+secret+`"}}}}`)
			got, left := taken(t, r, box, secret)
			if now, want := keptOf(t, executorkeep.ClaudeServers, at, stored, got),
				laidOut(t, `{"mcpServers":{"b":{"command":"b"},"c":{"command":"c","args":["${BOX_HOME}/x"]}}}`); now != want || len(got) != 1 {
				t.Errorf("of %v the set keeps\n%s\nwant\n%s", keysOf(got), now, want)
			}
			if want := []string{at + " mcpServers.crewlet overrules_launch", at + " mcpServers.crewlet__x overrules_launch",
				at + " mcpServers.keyed holds_secret"}; !slices.Equal(leftEntries(left), want) {
				t.Errorf("left out are %q, want %q", leftEntries(left), want)
			}
			r, box, _ = workBox(t)
			launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			if got := readBoxFile(PathsFor(box).Home, at); got != stored {
				t.Errorf("a box whose setup lists none has\n%s\nwant the seat's", got)
			}
		})
	}
}

// AN AGENT EVERY SESSION IS TO RUN AS IS JUDGED BY THE DEFINITION A RUN FINDS, in the directory it starts in or
// in a checkout below it. There the workspace's holds over the home's of its name; here the home's is the one
// of the two, by the home's setting alone. One with fewer tools than the run's own, or none, is refused.
//
// Mutations, each red: hold the home's over the workspace's; forget the run that starts in a checkout; judge
// the workspace's setting as the home's.
func TestTheAgentARunStartsAsIsTheOneItsDirectoryDefines(t *testing.T) {
	t.Parallel()
	const all, few, none = "---\nname: lead\n---\nLead.\n", "---\nname: lead\ntools: Read\n---\nRead.\n", ""
	for _, c := range []struct {
		home, work   string // the two definitions
		homes, works bool   // whether the home's setting, and the workspace's, may name it
	}{
		{all, none, true, true},
		{none, all, false, true},
		{all, all, true, true},
		{few, all, false, true},
		{all, few, false, false},
		{few, none, false, false},
		{none, few, false, false},
		{none, none, false, false},
	} {
		for _, in := range []string{"agents/l.md", "skills/s/agents/l.md"} {
			files := map[string]string{}
			for dir, definition := range map[string]string{claudeFolder: c.home, claudeWorkFolder: c.work} {
				if definition != none {
					files[dir+"/"+in] = definition
				}
			}
			for at, may := range map[string]bool{claudeSettingsStored: c.homes, claudeWorkSettingsStored: c.works,
				claudeWorkLocalSettingsStored: c.works} {
				why, _ := claudeSettingRefused(executorkeep.Entry{Text: `{"agent":"lead"}`}, layeredIn{at: at, files: files,
					own:   NewClaudeCode().launchOwn(t.Context(), settingsRequest, Paths{Home: "/home/crewlet"}, memoryPlacing{}),
					under: func(string) bool { return false }})
				if (why == "") != may {
					t.Errorf("with the home's %s %q and the workspace's %q, %s naming it is refused as %q; may it: %v", in, c.home, c.work, at, why, may)
				}
			}
		}
	}
}
