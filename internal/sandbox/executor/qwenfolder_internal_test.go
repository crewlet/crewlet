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

// qwenFolderBox is a real box on the engine host whose `qwen` says its release, a Qwen Code runner, and
// the box's home.
func qwenFolderBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	box := storesBox(t)
	return NewQwenCode(), box, PathsFor(box).Home
}

// qwenFolderNames is testdata/qwen/0.35.1/folder/name.json: what Qwen Code keeps in one of its two
// folders for itself, and what a person keeps there, each by its path below it.
func qwenFolderNames(t *testing.T, name string) (qwens, persons []string) {
	t.Helper()
	var list struct {
		Qwens   []string `json:"qwens"`
		Persons []string `json:"persons"`
	}
	raw, err := os.ReadFile("testdata/qwen/0.35.1/folder/" + name + ".json")
	if err = errors.Join(err, json.Unmarshal(raw, &list)); err != nil || len(list.Qwens) == 0 || len(list.Persons) == 0 {
		t.Fatalf("%s.json reads as %d names of Qwen Code's and %d of a person's (%v)", name, len(list.Qwens), len(list.Persons), err)
	}
	return list.Qwens, list.Persons
}

// WHAT A QWEN CODE RUN WRITES FOR ITSELF IS IN THE SEAT'S NEXT BOX: a file of any name in its folder, in
// the home and where a run starts, the skills of `~/.agents`, and what it reads in both directories, each by
// its kind and with its executable bit; and one the run deletes is gone from it. NEVER WHAT QWEN CODE KEEPS
// THERE FOR ITSELF, which no take names either, a closed directory of its among them; nor a repository's skill,
// which the run's script copied there and a killed run left; nor the rest of the directory a run starts in, its
// work and its repositories. Its settings say nothing here, nor what that directory declares: each is kept one at
// a time ([TestWhatAQwenCodeRunSetsInItsHomeIsSetInTheSeatsLaterRuns], [TestWhatAQwenRunInstallsIsInItsNextBox]).
//
// Mutations, each red: drop any one of qwenFolderScopes; keep its instructions as configuration; walk a
// directory of Qwen Code's own, which the closed one fails; take a copied skill for the seat's.
func TestWhatAQwenRunWritesForItselfIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	qwens, persons := qwenFolderNames(t, "home")
	workQwens, workPersons := qwenFolderNames(t, "project")
	words := []string{"QWEN.md", "AGENTS.md", "output-language.md"}
	seats := map[string]executorkeep.FileKind{}
	for _, p := range slices.Concat(under(qwenFolder, persons), under(qwenWorkFolder, workPersons), []string{
		".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", "workspace/.agents/skills/there/SKILL.md",
		"workspace/QWEN.md", "workspace/AGENTS.md", "QWEN.md", "AGENTS.md"}) {
		switch {
		case path.Base(p) == "settings.json", p == qwenDeclaredStored:
			continue
		case strings.Contains(p, "/skills/"):
			seats[p] = executorkeep.FileSkill
		case strings.Contains(p, "/rules/"), slices.Contains(words, path.Base(p)):
			seats[p] = executorkeep.FileInstructions
		default:
			seats[p] = executorkeep.FileConfig
		}
		put(t, home, p, "of "+p+"\n")
	}
	for _, p := range slices.Concat(under(qwenFolder, qwens), under(qwenWorkFolder, workQwens), []string{
		".qwen/settings.json", "workspace/.qwen/settings.json", ".qwen/hooks/__pycache__/format.pyc",
		".qwen/skills/mine/__pycache__/x.pyc", "workspace/.qwen/hooks/__pycache__/format.pyc", ".qwen/skills/repo-lint/SKILL.md",
		".qwen/skills" + heldShared + ".lock", ".qwen/skills" + heldShared + ".d/0a1b", "workspace/notes.txt", "notes.txt", "CLAUDE.md",
		"workspace/repo/QWEN.md", "workspace/repo/.qwen/skills/lint/SKILL.md", "workspace/repo/.qwen/agents/a.md"}) {
		put(t, home, p, "{}\n")
	}
	put(t, home, ".qwen/skills"+copyLists+"/repo-lint", copyListOf("f SKILL.md", "{}\n"))
	runs := []string{".qwen/hooks/format.sh", ".qwen/skills/mine/scripts/run.sh", "workspace/.qwen/hooks/format.sh"}
	for _, p := range runs {
		if err := os.Chmod(filepath.Join(home, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, home, ".qwen/sessions/closed/f", "x")
	opened := closeDir(t, filepath.Join(home, ".qwen/sessions/closed"))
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

	r, box, home = qwenFolderBox(t)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for p := range seats {
		info, err := os.Stat(filepath.Join(home, p))
		if err != nil || readBoxFile(home, p) != "of "+p+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, p) {
			t.Errorf("in the next box %s holds %q (%v)", p, readBoxFile(home, p), err)
		}
	}
	gone := []string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".qwen/agents/reviewer.md",
		".qwen/rules/go/tests.md", "workspace/QWEN.md", "workspace/.qwen/commands/ship.md", "AGENTS.md"}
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

// WHAT IS LEFT OUT OF QWEN CODE'S TWO FOLDERS IS WHAT ITS PROGRAM KEEPS THERE, no name of it the seat's and
// every other name; and nothing is left out beside it but what the run's script keeps there and what Python makes
// again.
//
// Mutations, each red: drop a name of a folder's own; add one; widen one until it holds a person's
// (`managed-*`).
func TestTheNamesQwenCodeKeepsForItselfAreItsPrograms(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(QwenCodeName)
	ours := []string{"skills" + heldShared + "*", "**/__pycache__"}
	for name, folder := range map[string]memoryScope{"home": qwenFolderScope, "project": qwenWorkFolderScope} {
		qwens, persons := qwenFolderNames(t, name)
		seats := func(rel string) bool {
			_, in := row.scopeOf(Paths{Home: "/home/crewlet"}, path.Join(folder.Dir, rel))
			return in
		}
		for _, rel := range qwens {
			if seats(rel) {
				t.Errorf("%s: %s would be kept as the seat's, which Qwen Code keeps there for itself", name, rel)
			}
		}
		for _, rel := range persons {
			if !seats(rel) {
				t.Errorf("%s: %s is left out, which is a person's own there", name, rel)
			}
		}
		for _, own := range folder.Folder.Own {
			one := &memoryFolder{Own: []string{own}}
			if !slices.Contains(ours, own) && !slices.ContainsFunc(qwens, one.own) {
				t.Errorf("%s: %s is left out as Qwen Code's own, which its program does not keep there", name, own)
			}
		}
	}
}

// qwenCurated is the record Qwen Code's curator keeps of its skills, as it writes one (measured, 0.35.1),
// uses of auto-skill-steps counted in it.
func qwenCurated(uses string) string {
	return `{
  "version": 1,
  "skills": {
    "auto-skill-steps": {
      "skillName": "steps",
      "firstSeenAt": "2026-12-01T09:00:00.000Z",
      "lastActivityAt": "2026-12-30T09:00:00.000Z",
      "useCount": ` + uses + `,
      "state": "active",
      "pinned": false,
      "lastUsedAt": "2026-12-30T09:00:00.000Z"
    }
  },
  "lastRunAt": "2026-12-30T09:00:00.000Z"
}`
}

// QWEN CODE'S CURATOR GOES ON IN THE SEAT'S NEXT BOX FROM WHERE IT STOOD: its record of when a run last used
// each skill of the review's, and the skills it archived, are the seat's, so that one no run uses is archived
// as on a person's machine. No run loads either, and each is marked so; the record is no note, and keeps each
// skill's entry by itself. Its lock and the skills that wait for a person's word stay in the box.
//
// Mutations, each red: drop the record's scope, or the archive's; keep the record whole; mark either as loaded;
// let the lock out of the folder's own.
func TestQwensCuratorGoesOnInTheSeatsNextBox(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	const steps, idle = qwenWorkSkills + "/auto-skill-steps/SKILL.md", "/auto-skill-idle/SKILL.md"
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: steps, Content: hermesSkill("steps")},
		sandbox.HarnessMemoryFile{Path: qwenWorkSkills + idle, Content: hermesSkill("idle")},
		sandbox.HarnessMemoryFile{Path: qwenWorkArchived + "/auto-skill-old/SKILL.md", Content: hermesSkill("old")},
		sandbox.HarnessMemoryFile{Path: qwenWorkCurator, Content: qwenCurated("2")})
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for _, f := range mem.Files {
		if got := readBoxFile(home, f.Path); got != f.Content {
			t.Errorf("the next box has %s as %q, want %q", f.Path, got, f.Content)
		}
	}
	put(t, home, qwenWorkCurator, qwenCurated("3"))
	put(t, home, qwenWorkFolder+"/skill-curator.lock", "")
	put(t, home, qwenWorkFolder+"/pending-skills/auto-skill-next/SKILL.md", hermesSkill("next"))
	if err := os.Rename(filepath.Join(home, qwenWorkSkills+"/auto-skill-idle"),
		filepath.Join(home, qwenWorkArchived+"/auto-skill-idle")); err != nil {
		t.Fatal(err)
	}
	got, left := taken(t, r, box)
	if want := []string{qwenWorkArchived + idle, qwenWorkCurator, qwenWorkSkills + idle}; !slices.Equal(keysOf(got), want) || !left.Empty() {
		t.Fatalf("the take hands back %v and leaves out %+v, want %v", keysOf(got), left, want)
	}
	if c := got[qwenWorkCurator]; !c.Unloaded || !c.StateFile || c.Kind != executorkeep.FileMemory ||
		c.Format != executorkeep.QwenSkillCurator.Name() || c.Captured == nil || *c.Captured != qwenCurated("3") {
		t.Errorf("the curator's record comes back as %+v, want the run's, a state no run loads, kept a skill at a time", c)
	}
	if c := got[qwenWorkArchived+idle]; !c.Unloaded || c.StateFile || c.Kind != executorkeep.FileSkill || !got[qwenWorkSkills+idle].Removed() {
		t.Errorf("the skill the curator archived comes back as %+v, want it unloaded and gone from where it was", c)
	}
}

// WHERE THE DIRECTORY A QWEN CODE RUN STARTS IN IS A REPOSITORY'S CHECKOUT, WHAT IT READS THERE IS THE
// REPOSITORY'S: no launch writes over, adds to or removes any of it and no take hands it back; what the run went
// without, or the repository has, is named. BUT THE SKILLS ITS REVIEW MAKES, which it writes nowhere else, are
// the seat's beside the repository's, and so are their curator's record and archive.
//
// Mutations, each red: have one of its other scopes there say nothing of a checkout; have one of these three
// be the repository's.
func TestWhatQwenCodeReadsInARepositoryIsTheRepositorys(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	repositoryWorkspace(t, box)
	put(t, home, "workspace/QWEN.md", "theirs\n")
	put(t, home, "workspace/.qwen/rules/go.md", "theirs\n")
	put(t, home, "workspace/.agents/skills/lint/SKILL.md", hermesSkill("lint"))
	put(t, home, qwenWorkSkills+"/theirs/SKILL.md", hermesSkill("theirs"))
	reviews := memoryOfFiles(sandbox.HarnessMemoryFile{Path: qwenWorkSkills + "/auto-skill-steps/SKILL.md", Content: hermesSkill("steps")},
		sandbox.HarnessMemoryFile{Path: qwenWorkArchived + "/auto-skill-old/SKILL.md", Content: hermesSkill("old")},
		sandbox.HarnessMemoryFile{Path: qwenWorkCurator, Content: qwenCurated("2")})
	homes := sandbox.HarnessMemoryFile{Path: ".qwen/QWEN.md", Content: "the home's\n"}
	want := map[string]string{homes.Path: homes.Content, "workspace/QWEN.md": "theirs\n", "workspace/.qwen/rules/go.md": "theirs\n",
		"workspace/.agents/skills/lint/SKILL.md": hermesSkill("lint"), qwenWorkSkills + "/theirs/SKILL.md": hermesSkill("theirs")}
	for _, f := range reviews.Files {
		want[f.Path] = f.Content
	}
	mem := memoryOfFiles(append([]sandbox.HarnessMemoryFile{homes, {Path: "workspace/QWEN.md", Content: "the seat's\n"},
		{Path: "workspace/AGENTS.md", Content: "the seat's\n"}, {Path: "workspace/.qwen/rules/mine.md", Content: "the seat's\n"},
		{Path: "workspace/.qwen/agents/mine.md", Content: "the seat's\n"},
		{Path: "workspace/.agents/skills/lint/SKILL.md", Content: hermesSkill("mine")}}, reviews.Files...)...)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	have := map[string]string{}
	for at, entry := range treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir)) {
		if entry != "directory" && !strings.HasPrefix(at, "/.git/") {
			have[sandbox.WorkspaceSubdir+at] = readBoxFile(home, sandbox.WorkspaceSubdir+at)
		}
	}
	have[homes.Path] = readBoxFile(home, homes.Path)
	if !maps.Equal(have, want) {
		t.Errorf("after the launch the repository and the home hold\n%v\nwant\n%v", have, want)
	}

	put(t, home, "workspace/QWEN.md", "theirs, changed\n")
	put(t, home, "workspace/.agents/skills/lint/more.md", "theirs, added\n")
	put(t, home, qwenWorkFolder+"/agents/new.md", "theirs, added\n")
	put(t, home, qwenWorkSkills+"/auto-skill-new/SKILL.md", hermesSkill("new"))
	put(t, home, qwenWorkCurator, qwenCurated("3"))
	const in = executorkeep.LeftInCheckout
	got, left := memoryTaken(t, r, box)
	if !slices.Equal(got, []string{qwenWorkCurator, qwenWorkSkills + "/auto-skill-new/SKILL.md"}) || !maps.Equal(left,
		map[string]executorkeep.LeftOutReason{"workspace/QWEN.md": in, "workspace/AGENTS.md": in, qwenWorkFolder: in,
			"workspace/.agents/skills": in}) {
		t.Errorf("the take hands back %v and leaves out %v, want the review's skill and record alone, and the repository's "+
			"named", got, left)
	}
}

// A SKILL LINKED FROM ONE OF QWEN CODE'S FOLDERS INTO ANOTHER IS TAKEN ONCE, where it lies: Qwen Code lists one
// skill of a name (measured, 0.28.4 and 0.35.1), so the link is neither the seat's nor named. ONE THE RUN MOVED
// there, a link left in its place, is taken as moved. A link that leads elsewhere in the home is taken as its
// files, which Qwen Code reads through it (measured).
//
// Mutations, each red: read the link's files too; name the link; hold what the run moved back; read no link.
func TestASkillLinkedBetweenQwenCodesFoldersIsTakenOnce(t *testing.T) {
	t.Parallel()
	r, box, home := qwenFolderBox(t)
	moved := sandbox.HarnessMemoryFile{Path: ".qwen/skills/moved/SKILL.md", Content: hermesSkill("moved")}
	last := launchMemory(t, r, box, memoryOfFiles(moved), sandbox.MemorySetup{Made: true})
	put(t, home, ".agents/skills/installed/SKILL.md", hermesSkill("installed"))
	link(t, "../../.agents/skills/installed", filepath.Join(home, ".qwen/skills/installed"))
	link(t, "../../../.agents/skills/installed", filepath.Join(home, qwenWorkSkills+"/installed"))
	put(t, home, "src/far/SKILL.md", hermesSkill("far"))
	link(t, "../../src/far", filepath.Join(home, ".qwen/skills/far"))
	if err := os.Rename(filepath.Join(home, ".qwen/skills/moved"), filepath.Join(home, ".agents/skills/moved")); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(home, ".agents/skills/moved"), filepath.Join(home, ".qwen/skills/moved"))

	got, left := taken(t, r, box)
	if want := []string{".agents/skills/installed/SKILL.md", ".agents/skills/moved/SKILL.md", ".qwen/skills/far/SKILL.md",
		moved.Path}; !slices.Equal(keysOf(got), want) || !got[moved.Path].Removed() || !left.Empty() {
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
