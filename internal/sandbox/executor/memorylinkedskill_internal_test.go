package executor

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// setOf is what a seat's set holds once a take's changes are applied to an empty one.
func setOf(changes map[string]executorkeep.FileChange) *sandbox.HarnessMemory {
	mem := &sandbox.HarnessMemory{}
	for _, p := range slices.Sorted(maps.Keys(changes)) {
		if c := changes[p]; !c.Removed() {
			mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: *c.Captured, Executable: c.Executable})
		}
	}
	return mem
}

// whys is why each file of left was left out, by path.
func whys(left executorkeep.LeftOuts) map[string]executorkeep.LeftOutReason {
	return leftByPath(sandbox.MemoryTake{LeftOut: left})
}

// A SKILL A RUN LINKED INTO A FOLDER OF THEM IS TAKEN AS THE FILES BEHIND THE LINK, each by its
// path below the link and with its executable bit, as an installer leaves one in the home or in the
// directory a run starts in (`npx skills add` 1.13.1, with `-g` and without). It IS A DIRECTORY OF
// THE FOLDER'S in the seat's next box and from the next launch in this one, which leaves what the
// link led to as the run left it, as it does what one that leads to no skill did. A newer copy a run
// links there changes the seat's, and one whose link it removes is the seat's no more.
//
// Mutations, each red: list no link's files; name the link too; read what is behind one at a
// clear, which removes it; drop the executable bit; read links in the home's folder alone.
func TestASkillARunLinkedInIsTakenAsItsFiles(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{"the home's": "", "where a run starts": sandbox.WorkspaceSubdir} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := folderBox(t)
			below := func(box sandbox.Sandbox) string { return filepath.Join(PathsFor(box).Home, in) }
			last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			const at = claudeFolder + "/skills/the report's"
			installed, linked := filepath.Join(below(box), ".agents/skills/the report's"), filepath.Join(below(box), at)
			text, script := path.Join(in, at, "SKILL.md"), path.Join(in, at, "scripts/run.sh")
			put(t, installed, "SKILL.md", hermesSkill("report"))
			put(t, installed, "scripts/run.sh", "#!/bin/sh\necho report\n")
			if err := os.Chmod(filepath.Join(installed, "scripts/run.sh"), 0o700); err != nil {
				t.Fatal(err)
			}
			link(t, "../../.agents/skills/the report's", linked)
			got, left := taken(t, r, box)
			if !slices.Equal(keysOf(got), []string{text, script}) || got[text].Kind != executorkeep.FileSkill ||
				got[text].Executable || !got[script].Executable || !left.Empty() {
				t.Fatalf("the take hands back %+v and leaves out %+v, want the two files behind the link", got, left)
			}
			mem, behind := setOf(got), treeOf(t, installed)

			launches := func(where string, r *Runner, box sandbox.Sandbox, src sandbox.MemorySetup) {
				t.Helper()
				launchMemory(t, r, box, mem, src)
				dir := filepath.Join(below(box), at)
				info, err := os.Lstat(dir)
				runs, errRuns := os.Stat(filepath.Join(dir, "scripts/run.sh"))
				if err != nil || !info.IsDir() || readBoxFile(dir, "SKILL.md") != hermesSkill("report") || errRuns != nil || runs.Mode()&0o100 == 0 {
					t.Errorf("%s the seat's skill is not a directory with its two files (%v, %v)", where, err, errRuns)
				}
				if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
					t.Errorf("%s an untouched skill comes back as %v, left out %+v", where, keysOf(got), left)
				}
			}
			r2, box2, _ := folderBox(t)
			launches("in the next box", r2, box2, sandbox.MemorySetup{Made: true})
			papers := filepath.Join(PathsFor(box).Home, "papers")
			put(t, papers, "README.md", "no skill\n")
			link(t, papers, filepath.Join(filepath.Dir(linked), "papers"))
			launches("at the next launch here", r, box, sandbox.MemorySetup{From: last})
			if now := treeOf(t, installed); !maps.Equal(now, behind) {
				t.Errorf("the launch changed what the link led to: %v, want %v", now, behind)
			}
			if got := readBoxFile(papers, "README.md"); got != "no skill\n" {
				t.Errorf("behind a link to no skill the launch left %q", got)
			}

			put(t, installed, "SKILL.md", hermesSkill("report")+"Newer.\n")
			if err := os.RemoveAll(linked); err != nil {
				t.Fatal(err)
			}
			link(t, installed, linked)
			got, left = taken(t, r, box)
			if c := got[text]; len(got) != 1 || c.Removed() || c.Base == nil || !left.Empty() {
				t.Errorf("a newer copy linked in comes back as %+v, left out %+v; want the changed file alone", got, left)
			}
			if err := os.Remove(linked); err != nil {
				t.Fatal(err)
			}
			got, left = taken(t, r, box)
			if len(got) != 2 || !got[text].Removed() || !got[script].Removed() || !left.Empty() {
				t.Errorf("a skill whose link is gone comes back as %+v, left out %+v; want both files removed", got, left)
			}
		})
	}
}

// A LINKED SKILL IS READ ONLY WHERE IT LEADS TO ONE THAT CAN BE THE SEAT'S, judged on its
// physical path under every shell a box may have. One in a checkout in the workspace is the
// repository's; one outside the home, or that is or holds the home, a harness's directory or a
// scope, is not; nor is one in the executor's own directory: each is named by where it leads,
// which holds back nothing the run deleted. A skill an installer or a run keeps elsewhere in the
// home is, a clone in it too. A link that leads to no skill is a path the set cannot hold, one
// over a stored skill hides that, and one the box's setup left is nobody's work.
//
// Mutations, each red: look for a `.git` as a directory alone, at the skill alone, or past the
// workspace; let one outside the home, the home, a harness's directory, the scope or the
// executor's own directory pass; refuse one below a harness's directory; follow one with no
// SKILL.md, or with a link for one; name every refused link a bad path; take the setup's.
func TestALinkedSkillIsReadOnlyWhereItCanBeTheSeats(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	paths, elsewhere := PathsFor(box), t.TempDir()
	home, skills := paths.Home, filepath.Join(dir, "skills")
	const skill = "a skill\n"
	put(t, home, "team/SKILL.md", hermesSkill("team"))
	link(t, "../../team", filepath.Join(skills, "team"))
	mem := folderOf(map[string]string{"skills/hidden/SKILL.md": "stored\n", "skills/hidden/more.md": "stored\n"})
	mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a note\n"})
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	put(t, home, "team/more.md", "the run's, behind the setup's link\n")
	if err := errors.Join(os.Remove(filepath.Join(paths.claudeMemoryDir(), "a.md")), os.RemoveAll(filepath.Join(skills, "hidden"))); err != nil {
		t.Fatal(err)
	}

	checkout, harness, outside := executorkeep.LeftInCheckout, executorkeep.LeftHoldsHarnessFiles, executorkeep.LeftOutsideHome
	put(t, home, "workspace/repo/.git/config", "[core]\n")
	put(t, home, "workspace/tree/.git", "gitdir: ../repo/.git/worktrees/tree\n")
	put(t, home, "src/cloned/.git/config", "[core]\n")
	leads := map[string]struct {
		to  string // below the home, or a path
		why executorkeep.LeftOutReason
	}{
		"an installer's":               {to: ".agents/skills/installed"},
		"another harness's skill":      {to: ".codex/skills/one"},
		"a clone in the home":          {to: "src/cloned"},
		"made in the workspace":        {to: "workspace/made"},
		"a repository's":               {to: "workspace/repo/.claude/skills/lint", why: checkout},
		"a checkout itself":            {to: "workspace/repo", why: checkout},
		"a worktree's":                 {to: "workspace/tree/skill", why: checkout},
		"hidden":                       {to: "workspace/repo/skill", why: checkout},
		"the executor's":               {to: workDirName + "/plugin/skills/run", why: harness},
		"the home":                     {to: "", why: harness},
		"what holds the home":          {to: filepath.Dir(home), why: outside},
		"the folder":                   {to: ".claude", why: harness},
		"the skills folder":            {to: ".claude/skills", why: harness},
		"what holds the notes":         {to: ".claude/projects", why: harness},
		"another harness's own folder": {to: ".codex", why: harness},
		"outside the home":             {to: elsewhere, why: outside},
	}
	reads, refused := []string{}, map[string]executorkeep.LeftOutReason{}
	for name, l := range leads {
		at := l.to
		if !filepath.IsAbs(at) {
			at = filepath.Join(home, at)
		}
		put(t, at, "SKILL.md", skill)
		link(t, at, filepath.Join(skills, name))
		if p := inFolder("skills/" + name); l.why == "" {
			reads = append(reads, p)
		} else {
			refused[p] = l.why
		}
	}
	slices.Sort(reads)
	theirs := func(p string) bool { return p == inFolder("skills/team") }
	row, _ := memoryOf(ClaudeCodeName)
	places := readLaunchRecord(t, box).Places
	judged := func(when string) {
		t.Helper()
		for _, sh := range boxShellsAndTools(t) {
			got, err := row.linkedSkills(t.Context(), underShellBox{homeBox: asHomeBox(box), argv: sh.argv}, paths, places,
				map[string]bool{}, theirs)
			if slices.Sort(got.read); err != nil || !slices.Equal(got.read, reads) || !maps.Equal(got.refused, refused) {
				t.Errorf("%s, %s reads %v and refuses %v (%v), want %v and %v", when, sh.name, got.read, got.refused, err, reads, refused)
			}
		}
	}
	judged("with a checkout in the workspace")
	got, left := taken(t, r, box)
	want := maps.Clone(refused)
	want[inFolder("skills/hidden")] = executorkeep.LeftUntaken
	want[inFolder("skills/a clone in the home/.git")] = executorkeep.LeftNeverCarried
	if !maps.Equal(whys(left), want) || left.More != 0 {
		t.Errorf("the take leaves out %v and %d more, want %v", whys(left), left.More, want)
	}
	for _, p := range reads {
		if c := got[p+"/SKILL.md"]; c.Captured == nil || *c.Captured != skill {
			t.Errorf("behind %s the take read %+v", p, c)
		}
	}
	for p := range refused {
		if slices.ContainsFunc(keysOf(got), func(q string) bool { return within(q, p) }) {
			t.Errorf("the take read behind %s: %v", p, keysOf(got))
		}
	}
	for _, f := range left.Files {
		if f.Holds() != (f.Why == executorkeep.LeftUntaken) {
			t.Errorf("%s is left out as %+v, which holds back what the run deleted: %v", f.Path, f, f.Holds())
		}
	}

	// The workspace's own .git makes all of it a checkout, and one above it none.
	put(t, home, "workspace/.git/config", "[core]\n")
	put(t, home, ".git/config", "[core]\n")
	reads = slices.DeleteFunc(reads, func(p string) bool { return p == inFolder("skills/made in the workspace") })
	refused[inFolder("skills/made in the workspace")] = checkout
	judged("in a workspace that is one")

	for p := range refused {
		if err := os.Remove(filepath.Join(home, p)); err != nil {
			t.Fatal(err)
		}
	}
	clear(refused)
	put(t, home, "none/README.md", "no skill\n")
	put(t, home, "half/README.md", "a skill's file\n")
	link(t, "../none/README.md", filepath.Join(home, "half/SKILL.md"))
	want = map[string]executorkeep.LeftOutReason{inFolder("skills/a clone in the home/.git"): executorkeep.LeftNeverCarried}
	for name, to := range map[string]string{"dangling": "gone", "no skill": "none", "a linked SKILL.md": "half", "a file": "none/README.md"} {
		link(t, filepath.Join(home, to), filepath.Join(skills, name))
		want[inFolder("skills/"+name)] = executorkeep.LeftBadPath
	}
	judged("beside links to no skill")
	if _, left = taken(t, r, box); !maps.Equal(whys(left), want) || left.More != 0 {
		t.Errorf("beside links to no skill the take leaves out %v and %d more, want %v", whys(left), left.More, want)
	}
}

// A TAKE READS AS MANY LINKED SKILLS AS ONE COMMAND NAMES, and names each past them, so no
// folder of links fails a take.
//
// Mutation, red: name every link in the command, which no shell is handed whole.
func TestMoreLinkedSkillsThanACommandNamesFailNoTake(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	home := PathsFor(box).Home
	put(t, home, ".agents/skills/one/SKILL.md", "one\n")
	// Twice the bytes of a command's bound, and past what the system hands a program.
	name := func(i int) string { return fmt.Sprintf("%0220d", i) }
	links := 2*memoryCommandBytes/(len(shellword.Quote(inFolder("skills/"+name(0))))+1) + 64
	for i := range links {
		link(t, filepath.Join(home, ".agents/skills/one"), filepath.Join(dir, "skills", name(i)))
	}
	got, left := taken(t, r, box)
	unlisted := slices.ContainsFunc(left.Files, func(f executorkeep.LeftOut) bool { return f.Why == executorkeep.LeftUnlisted })
	if named := len(left.Files) + left.More; len(got) == 0 || !unlisted || len(got)+named != links {
		t.Errorf("of %d linked skills the take kept %d and named %d, %v among them; want each one or the other, and some %s",
			links, len(got), named, whys(left), executorkeep.LeftUnlisted)
	}
}

// A SKILL NAMED AS ONE THE LAUNCH BRINGS IS NOT THE SEAT'S: Claude Code lists a directory of
// the folder by its own name, so one named `crewlet:<name>` would hide the launch's plugin's
// skill in every later run. So would one named as a skill the box's setup left where a run
// starts, since of two of a name Claude Code runs the home's (its documentation). One whose
// header alone says such a name hides none and is the seat's, as is a tree a program fetched in
// a skill, named once.
//
// Mutations, each red: reserve no name; read a skill's name from its header; judge each folder by
// itself; name what a skill came back without once a list.
func TestASkillUnderALaunchedSkillsNameIsNotTheSeats(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	put(t, PathsFor(box).Home, inWork(".claude/skills/release/SKILL.md"), hermesSkill("release"))
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, dir, "skills/crewlet:deploy/SKILL.md", hermesSkill("deploy"))
	put(t, dir, "skills/deploy/SKILL.md", hermesSkill("crewlet:deploy"))
	put(t, dir, "skills/deploy/.git/config", "[core]\n")
	put(t, dir, "skills/deploy/node_modules/x/index.js", "x\n")
	put(t, dir, "skills/release/SKILL.md", hermesSkill("release"))
	got, left := taken(t, r, box)
	want := []executorkeep.LeftOut{{Path: inFolder("skills/crewlet:deploy/SKILL.md"), Why: executorkeep.LeftDelivered},
		{Path: inFolder("skills/release/SKILL.md"), Why: executorkeep.LeftDelivered},
		{Path: inFolder("skills/deploy/.git"), Why: executorkeep.LeftNeverCarried},
		{Path: inFolder("skills/deploy/node_modules"), Why: executorkeep.LeftNeverCarried}}
	if !slices.Equal(keysOf(got), []string{inFolder("skills/deploy/SKILL.md")}) || !slices.Equal(left.Files, want) || left.More != 0 {
		t.Errorf("the take hands back %v and leaves out %+v, want %+v", keysOf(got), left, want)
	}
}
