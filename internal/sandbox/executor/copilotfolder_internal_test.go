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

// copilotHomeNames is testdata/copilot/1.0.129/folder/home.json: what Copilot keeps in its folder for itself, the
// settings files it reads there, and what a person keeps there, each by its path below it.
func copilotHomeNames(t *testing.T) (copilots, settings, persons []string) {
	t.Helper()
	var list struct {
		Copilots []string `json:"copilots"`
		Settings []string `json:"settings"`
		Persons  []string `json:"persons"`
	}
	raw, err := os.ReadFile("testdata/copilot/1.0.129/folder/home.json")
	if err = errors.Join(err, json.Unmarshal(raw, &list)); err != nil || len(list.Copilots) == 0 || len(list.Settings) == 0 ||
		len(list.Persons) == 0 {
		t.Fatalf("home.json reads as %d names of Copilot's, %d settings files and %d names of a person's (%v)", len(list.Copilots),
			len(list.Settings), len(list.Persons), err)
	}
	return list.Copilots, list.Settings, list.Persons
}

// copilotBox is a real box on the engine host, a Copilot runner and the box's home.
func copilotBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	_, box, _ := memoryBox(t)
	return NewCopilot(), box, box.Home()
}

// WHAT A COPILOT RUN WRITES FOR ITSELF IS IN THE SEAT'S NEXT BOX: a file of any name in its folder, and what Copilot
// reads beside it in the home and where a run starts, each by its kind and with its executable bit; and one the run
// deletes is gone from it. NEVER WHAT COPILOT KEEPS THERE FOR ITSELF, its settings files among it, which no take names
// either, a closed directory of its included; nor the run's own extension, nor a repository's skill, which the run's
// script copied there and a killed run left; nor a settings text kept beside its file; nor the rest of the directory a
// run starts in, its work, its repositories and what Copilot reads of it only once a person trusts it.
//
// Mutations, each red: drop any one of copilotScopes; keep its instructions as configuration; walk a directory of
// Copilot's own, which the closed one fails; take a copied skill, the run's extension or a kept text for the seat's.
func TestWhatACopilotRunWritesForItselfIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, home := copilotBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	copilots, settings, persons := copilotHomeNames(t)
	byKind := map[executorkeep.FileKind][]string{
		executorkeep.FileInstructions: {"workspace/AGENTS.md", "workspace/CLAUDE.md", "workspace/GEMINI.md",
			"workspace/.claude/CLAUDE.md", "workspace/.claude/rules/clock.py", "workspace/.claude/rules/deep/style.md",
			"workspace/.github/copilot-instructions.md", "workspace/.github/instructions/deep/go.instructions.md",
			"workspace/.github/instructions/notes.md"},
		executorkeep.FileSkill: {".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".github/skills/above/SKILL.md",
			"workspace/.agents/skills/there/SKILL.md", "workspace/.claude/skills/near/SKILL.md", "workspace/.github/skills/here/SKILL.md"},
		executorkeep.FileConfig: {".github/agents/above.agent.md", "workspace/.claude/agents/one.md",
			"workspace/.claude/commands/deep/ship.md", "workspace/.github/agents/two.agent.md"},
	}
	for _, rel := range persons {
		kind := executorkeep.FileConfig
		switch {
		case strings.HasPrefix(rel, "skills/"):
			kind = executorkeep.FileSkill
		case rel == "copilot-instructions.md" || strings.HasPrefix(rel, "instructions/"):
			kind = executorkeep.FileInstructions
		}
		byKind[kind] = append(byKind[kind], path.Join(copilotFolder, rel))
	}
	seats := map[string]executorkeep.FileKind{}
	for kind, names := range byKind {
		for _, p := range names {
			seats[p] = kind
			put(t, home, p, "of "+p+"\n")
		}
	}
	for _, p := range slices.Concat(under(copilotFolder, copilots), under(copilotFolder, settings), []string{
		".copilot/extensions/" + copilotExtensionName + "-0a1b2c3d4e5f/extension.mjs", ".copilot/hooks/__pycache__/format.pyc",
		".copilot/skills/mine/__pycache__/x.pyc", ".copilot/skills/repo:lint/SKILL.md", ".copilot/skills" + heldShared + ".lock",
		".copilot/skills" + heldShared + ".d/0a1b", ".copilot/config.json" + heldShared, ".copilot/settings.json" + heldShared,
		".copilot/settings.json" + heldAside + "-4e5f6a7b", ".copilot/shared/mine.json" + heldAside + "-8c9d0e1f",
		".claude/CLAUDE.md", ".github/workflows/ci.yml", "AGENTS.md", "workspace/notes.txt", "workspace/repo/AGENTS.md",
		"workspace/repo/.github/skills/lint/SKILL.md", "workspace/.github/workflows/ci.yml", "workspace/.github/hooks/one.json",
		"workspace/.github/copilot/settings.json", "workspace/.mcp.json", "workspace/.copilot/skills/one/SKILL.md",
		"workspace/.claude/settings.json", "workspace/.claude/agents/__pycache__/x.pyc"}) {
		put(t, home, p, "{}\n")
	}
	put(t, home, ".copilot/skills"+copyLists+"/repo:lint", copyListOf("f SKILL.md", "{}\n"))
	runs := []string{".copilot/hooks/format.sh", ".copilot/skills/mine/scripts/run.sh"}
	for _, p := range runs {
		if err := os.Chmod(filepath.Join(home, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, home, ".copilot/session-state/closed/f", "x")
	opened := closeDir(t, filepath.Join(home, ".copilot/session-state/closed"))
	got, left := taken(t, r, box)
	opened()
	mem := &sandbox.HarnessMemory{}
	for p, kind := range seats {
		c, ok := got[p]
		if delete(got, p); !ok || c.Kind != kind || c.Executable != slices.Contains(runs, p) {
			t.Errorf("%s came back %v, as %q, executable %v; want it as %q", p, ok, c.Kind, c.Executable, kind)
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: "of " + p + "\n",
			Executable: slices.Contains(runs, p)})
	}
	if len(got) != 0 || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v beside the run's own files, want neither", keysOf(got), left)
	}

	r, box, home = copilotBox(t)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for p := range seats {
		info, err := os.Stat(filepath.Join(home, p))
		if err != nil || readBoxFile(home, p) != "of "+p+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, p) {
			t.Errorf("in the next box %s holds %q (%v)", p, readBoxFile(home, p), err)
		}
	}
	gone := []string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".copilot/copilot-instructions.md",
		".copilot/extensions/mine/extension.mjs", ".copilot/skills/team/inner/SKILL.md", "workspace/AGENTS.md",
		"workspace/.github/agents/two.agent.md"}
	for _, p := range gone {
		if err := os.Remove(filepath.Join(home, p)); err != nil {
			t.Fatal(err)
		}
	}
	got, left = taken(t, r, box)
	for _, p := range gone {
		if c := got[p]; !c.Removed() || c.Kind != seats[p] {
			t.Errorf("%s, which the run deleted, came back as %+v, want its removal", p, c)
		}
	}
	if len(got) != len(gone) || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v, want the removals alone", keysOf(got), left)
	}
}

// WHAT IS LEFT OUT OF COPILOT'S FOLDER IS WHAT ITS PROGRAM KEEPS THERE, no name of it the seat's and every other name;
// and nothing is left out beside it but the settings files, the run's extension, what a run's script holds or sets
// aside there and what Python makes again.
//
// Mutations, each red: drop a name of the folder's own; add one; widen one until it holds a person's (`session-*`).
func TestTheNamesCopilotKeepsForItselfAreItsPrograms(t *testing.T) {
	t.Parallel()
	copilots, settings, persons := copilotHomeNames(t)
	row, _ := memoryOf(CopilotName)
	seats := func(rel string) bool {
		_, in := row.scopeOf(Paths{Home: "/home/crewlet"}, path.Join(copilotFolder, rel))
		return in
	}
	for _, rel := range slices.Concat(copilots, settings) {
		if seats(rel) {
			t.Errorf("%s would be kept as the seat's, which Copilot keeps there for itself or reads its settings from", rel)
		}
	}
	for _, rel := range persons {
		if !seats(rel) {
			t.Errorf("%s is left out, which is a person's own there", rel)
		}
	}
	crewlets := []string{heldShared, heldAside, copilotExtensionName}
	for _, own := range copilotFolderScope.Folder.Own {
		one := &memoryFolder{Own: []string{own}}
		if own != "**/__pycache__" && !slices.ContainsFunc(crewlets, func(s string) bool { return strings.Contains(own, s) }) &&
			!slices.ContainsFunc(slices.Concat(copilots, settings), one.own) {
			t.Errorf("%s is left out as Copilot's own, which its program does not keep there", own)
		}
	}
}

// WHERE THE DIRECTORY A COPILOT RUN STARTS IN IS A REPOSITORY'S CHECKOUT, WHAT COPILOT READS THERE IS THE REPOSITORY'S:
// no launch writes over, adds to or removes any of it and no take hands it back; what the run went without, or the
// repository has, is named, each place by itself.
//
// Mutation: have any one of its scopes there say nothing of a checkout, and it goes red.
func TestWhatCopilotReadsInARepositoryIsTheRepositorys(t *testing.T) {
	t.Parallel()
	r, box, home := copilotBox(t)
	repositoryWorkspace(t, box)
	put(t, home, "workspace/AGENTS.md", "theirs\n")
	put(t, home, "workspace/.github/skills/lint/SKILL.md", hermesSkill("lint"))
	put(t, home, "workspace/.github/workflows/ci.yml", "on: push\n")
	before := treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir))
	homes := []sandbox.HarnessMemoryFile{{Path: ".copilot/copilot-instructions.md", Content: "the home's\n"},
		{Path: ".agents/skills/mine/SKILL.md", Content: hermesSkill("mine")}}
	mem, want := memoryOfFiles(homes...), map[string]executorkeep.LeftOutReason{}
	for scope, file := range map[string]string{"AGENTS.md": "", "CLAUDE.md": "", "GEMINI.md": "", ".claude/CLAUDE.md": "",
		".github/copilot-instructions.md": "", ".agents/skills": "/one/SKILL.md", ".claude/skills": "/one/SKILL.md",
		".github/skills": "/lint/SKILL.md", ".claude/agents": "/one.md", ".claude/commands": "/one.md", ".claude/rules": "/one.md",
		".github/agents": "/one.agent.md", ".github/instructions": "/one.instructions.md"} {
		at := path.Join(sandbox.WorkspaceSubdir, scope)
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: at + file, Content: hermesSkill("mine")})
		want[at] = executorkeep.LeftInCheckout
	}
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	if after := treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir)); !maps.Equal(after, before) {
		t.Errorf("the launch left the repository\n%v\nwant it as it stood\n%v", after, before)
	}
	for _, f := range homes {
		if got := readBoxFile(home, f.Path); got != f.Content {
			t.Errorf("in a repository the home's own %s holds %q, want %q", f.Path, got, f.Content)
		}
	}
	put(t, home, "workspace/AGENTS.md", "theirs, changed\n")
	put(t, home, "workspace/.github/skills/lint/more.md", "theirs, added\n")
	if got, left := memoryTaken(t, r, box); len(got) != 0 || !maps.Equal(left, want) {
		t.Errorf("the take hands back %v and leaves out %v, want what the repository has and what the seat has of it: %v", got,
			left, want)
	}
}

// A SKILL LINKED FROM ONE OF COPILOT'S FOLDERS INTO ANOTHER IS TAKEN ONCE, where it lies, as Copilot lists it once
// (measured, 1.0.129): the link is neither the seat's nor named. ONE THE RUN MOVED there, a link left in its place, is
// taken as moved. A link that leads elsewhere in the home is taken as its files. So each is in the next launch of the
// same box, where nothing of it changes again.
//
// Mutations, each red: read the link's files too; name the link; hold what the run moved back.
func TestASkillLinkedBetweenCopilotsFoldersIsTakenOnce(t *testing.T) {
	t.Parallel()
	r, box, home := copilotBox(t)
	moved := sandbox.HarnessMemoryFile{Path: ".copilot/skills/moved/SKILL.md", Content: hermesSkill("moved")}
	last := launchMemory(t, r, box, memoryOfFiles(moved), sandbox.MemorySetup{Made: true})
	put(t, home, ".agents/skills/installed/SKILL.md", hermesSkill("installed"))
	link(t, "../../.agents/skills/installed", filepath.Join(home, ".copilot/skills/installed"))
	put(t, home, "workspace/.agents/skills/here/SKILL.md", hermesSkill("here"))
	link(t, "../../.agents/skills/here", filepath.Join(home, "workspace/.github/skills/here"))
	put(t, home, "src/far/SKILL.md", hermesSkill("far"))
	link(t, "../../src/far", filepath.Join(home, ".copilot/skills/far"))
	if err := os.Rename(filepath.Join(home, ".copilot/skills/moved"), filepath.Join(home, ".agents/skills/moved")); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(home, ".agents/skills/moved"), filepath.Join(home, ".copilot/skills/moved"))

	got, left := taken(t, r, box)
	if want := []string{".agents/skills/installed/SKILL.md", ".agents/skills/moved/SKILL.md", ".copilot/skills/far/SKILL.md",
		moved.Path, "workspace/.agents/skills/here/SKILL.md"}; !slices.Equal(keysOf(got), want) || !got[moved.Path].Removed() ||
		!left.Empty() {
		t.Fatalf("the take hands back %v, the moved one's old place removed %v, and leaves out %+v; want %v", keysOf(got),
			got[moved.Path].Removed(), left, want)
	}
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{From: last})
	for _, p := range keysOf(got) {
		if there := readBoxFile(home, p) != ""; there == got[p].Removed() {
			t.Errorf("after the next launch %s is there: %v", p, there)
		}
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("of a run that changed nothing the take hands back %v and leaves out %+v", keysOf(got), left)
	}
}

// A SEAT'S SKILL UNDER A LAUNCHED SKILL'S NAME IS NOT THE SEAT'S, WHICHEVER OF COPILOT'S FOLDERS EITHER IS IN, THE NAMES
// READ AS COPILOT READS THEM (measured, 1.0.129): the header's, or the directory's where that names none, each run of
// spaces one hyphen, and one for two that differ in case alone. So is a launched one's that is a link out of the box's
// folders, by the name it stands at.
//
// Mutations, each red: judge each folder by itself; compare the names as written, in their spaces, their case or a
// link's.
func TestACopilotSkillUnderALaunchedSkillsNameIsNotTheSeats(t *testing.T) {
	t.Parallel()
	r, box, home := copilotBox(t)
	put(t, home, ".copilot/skills/release/SKILL.md", hermesSkill("release notes"))
	put(t, home, ".copilot/skills/Team  Tools/SKILL.md", "---\ndescription: The team's.\n---\nUse them.\n")
	link(t, "../../away/Linked One", filepath.Join(home, ".copilot/skills/Linked One"))
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	want := map[string]executorkeep.LeftOutReason{}
	for p, name := range map[string]string{".agents/skills/a/SKILL.md": "release  notes",
		".copilot/skills/b/SKILL.md": "Release-Notes", "workspace/.claude/skills/c/SKILL.md": "team-tools",
		".github/skills/d/SKILL.md": "linked one"} {
		put(t, home, p, hermesSkill(name))
		want[p] = executorkeep.LeftDelivered
	}
	const own = ".agents/skills/release/SKILL.md"
	put(t, home, own, hermesSkill("deploy"))
	if got, left := memoryTaken(t, r, box); !slices.Equal(got, []string{own}) || !maps.Equal(left, want) {
		t.Errorf("the take hands back %v and leaves out %v, want %s alone and %v", got, left, own, want)
	}
}

// A SKILL FILE STRAIGHT IN COPILOT'S SKILLS FOLDER IS NOT KEPT, AND NAMED: it makes that folder one skill and hides every
// other in it, those of the run's repositories that a launch copies there among them (measured, 1.0.129). It goes with
// the box's next launch. In another folder of skills one hides only that folder's, the seat's own, and is kept.
//
// Mutations, each red: keep it; leave it in the box; take one of another folder for it.
func TestASkillFileThatHidesACopilotRunsOthersIsNotKept(t *testing.T) {
	t.Parallel()
	r, box, home := copilotBox(t)
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, home, copilotOneSkill, hermesSkill("everything"))
	put(t, home, ".copilot/skills/mine/SKILL.md", hermesSkill("mine"))
	put(t, home, ".agents/skills/SKILL.md", hermesSkill("one"))
	got, left := taken(t, r, box)
	if want := []executorkeep.LeftOut{{Path: copilotOneSkill, Why: executorkeep.LeftOverrules}}; !slices.Equal(left.Files, want) ||
		!slices.Equal(keysOf(got), []string{".agents/skills/SKILL.md", ".copilot/skills/mine/SKILL.md"}) {
		t.Fatalf("the take hands back %v and leaves out %+v, want the other two and %+v", keysOf(got), left, want)
	}
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{From: last})
	if text := readBoxFile(home, copilotOneSkill); text != "" {
		t.Errorf("after the next launch %s holds %q, want it gone", copilotOneSkill, text)
	}
}

// ANY AGENT'S WEB TOOL MARKS A COPILOT RUN'S TAKE, a sub-agent's as its own: 1.0.129 writes every agent's calls on the
// run's stream (testdata/copilot/1.0.129/web, each a real run's). One that used none is not marked.
//
// Mutation: leave web_fetch out of its marks.
func TestAnyAgentsWebToolMarksACopilotRun(t *testing.T) {
	t.Parallel()
	r, box, _ := copilotBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	for name, web := range map[string]bool{"web/own.stream.jsonl": true, "web/subagent.stream.jsonl": true, "tool.stream.jsonl": false} {
		stream := string(copilotFixture(t, name))
		for line := range strings.Lines(stream) {
			if strings.Contains(line, `"toolName":"web_fetch"`) && strings.Contains(line, `"agentId"`) != strings.Contains(name, "subagent") {
				t.Errorf("%s does not hold the call of the agent it is named for: %s", name, line)
			}
		}
		if err := box.WriteFile(t.Context(), PathsFor(box).Result(), []byte(stream)); err != nil {
			t.Fatal(err)
		}
		if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || take.Web != web {
			t.Errorf("the take of a run with the stream %s is marked %v (%v), want %v", name, take.Web, err, web)
		}
	}
}
