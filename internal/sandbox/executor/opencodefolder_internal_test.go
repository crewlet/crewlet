package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// openCodeFolderNames is testdata/opencode/2.7.0/folder/name.json: what OpenCode keeps in one of its three
// folders for itself, its settings there, and what else a person keeps there, each by its path below it.
func openCodeFolderNames(t *testing.T, name string) (opencodes, settings, persons []string) {
	t.Helper()
	var list struct {
		OpenCodes []string `json:"opencodes"`
		Settings  []string `json:"settings"`
		Persons   []string `json:"persons"`
	}
	raw, err := os.ReadFile("testdata/opencode/2.7.0/folder/" + name + ".json")
	if err = errors.Join(err, json.Unmarshal(raw, &list)); err != nil || len(list.OpenCodes) == 0 || len(list.Settings) == 0 ||
		len(list.Persons) == 0 {
		t.Fatalf("%s.json reads as %d names of OpenCode's, %d settings and %d files of a person's (%v)", name,
			len(list.OpenCodes), len(list.Settings), len(list.Persons), err)
	}
	return list.OpenCodes, list.Settings, list.Persons
}

// openCodeFolders is each of the three by the name of its list.
var openCodeFolders = map[string]string{"global": openCodeFolder, "home": openCodeHomeFolder, "project": openCodeWorkFolder}

// WHAT AN OPENCODE RUN WRITES FOR ITSELF IS IN THE SEAT'S NEXT BOX: a file of any name in any of its three folders, the
// skills it reads beside them, its instructions of the home and of the directory a run starts in, and its own memory, each
// by its kind and with its executable bit; and one the run deletes is gone from it. NEVER WHAT OPENCODE KEEPS THERE FOR
// ITSELF, its database beside its memory among it, which no take names either, a closed directory of its, nor a settings
// file without a setting; nor the rest of the home and of the directory a run starts in, its work and its repositories.
//
// Mutations, each red: drop any one of openCodeScopes; keep the global AGENTS.md, or its memory, as configuration; walk a
// directory of OpenCode's own, which the closed one fails; keep its whole data directory for its memory.
func TestWhatAnOpenCodeRunWritesForItselfIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), storesBox(t)
	home := PathsFor(box).Home
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	beside := []string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".claude/skills/beta/SKILL.md",
		"workspace/.agents/skills/there/SKILL.md", "workspace/.claude/skills/here/SKILL.md", "AGENTS.md", "CLAUDE.md",
		".claude/CLAUDE.md", "workspace/AGENTS.md", "workspace/CLAUDE.md"}
	memory := under(openCodeFiles, []string{"memory/how.md", "memory/projects/web.md", "docs/plan.html", "scripts/count.py"})
	theirs := []string{"notes.txt", ".claude/agents/theirs.md", ".config/other/AGENTS.md", "workspace/notes.txt",
		"workspace/repo/AGENTS.md", "workspace/repo/.opencode/skills/lint/SKILL.md", "workspace/repo/.opencode/agents/a.md",
		".agents/skills/alpha/__pycache__/x.pyc", openCodeFolder + "/lib/__pycache__/x.pyc",
		path.Dir(openCodeFiles) + "/opencode.db", path.Dir(openCodeFiles) + "/log/opencode.log",
		openCodeFiles + "/scripts/__pycache__/count.pyc", openCodeFiles + "/memory/.opencode-copy-1.tmp"}
	wrote := slices.Concat(beside, memory)
	for name, folder := range openCodeFolders {
		opencodes, settings, persons := openCodeFolderNames(t, name)
		wrote, theirs = append(wrote, under(folder, persons)...), slices.Concat(theirs, under(folder, opencodes), under(folder, settings))
	}
	instructions := append([]string{openCodeFolder + "/AGENTS.md"}, beside[5:]...)
	seats := map[string]executorkeep.FileKind{}
	for _, p := range wrote {
		switch {
		case strings.Contains(p, "/skills/"), strings.Contains(p, "/skill/"):
			seats[p] = executorkeep.FileSkill
		case slices.Contains(instructions, p):
			seats[p] = executorkeep.FileInstructions
		case slices.Contains(memory, p):
			seats[p] = executorkeep.FileMemory
		default:
			seats[p] = executorkeep.FileConfig
		}
		put(t, home, p, "of "+p+"\n")
	}
	for _, p := range theirs {
		put(t, home, p, "{}\n")
	}
	runs := []string{openCodeFolder + "/skills/mine/scripts/run.sh", openCodeWorkFolder + "/bin/tool.sh", memory[3]}
	for _, p := range runs {
		if err := os.Chmod(filepath.Join(home, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, home, openCodeHomeFolder+"/bin/closed/f", "x")
	opened := closeDir(t, filepath.Join(home, openCodeHomeFolder+"/bin/closed"))
	got, left := taken(t, r, box)
	opened()
	mem := &sandbox.HarnessMemory{}
	for p, kind := range seats {
		c, ok := got[p]
		if delete(got, p); !ok || c.Kind != kind || c.Executable != slices.Contains(runs, p) {
			t.Errorf("%s came back %v, as %q, executable %v; want it as %q", p, ok, c.Kind, c.Executable, kind)
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: "of " + p + "\n", Executable: slices.Contains(runs, p)})
	}
	if len(got) != 0 || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v beside the run's own files, want neither", keysOf(got), left)
	}

	box = storesBox(t)
	home = PathsFor(box).Home
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for p := range seats {
		info, err := os.Stat(filepath.Join(home, p))
		if err != nil || readBoxFile(home, p) != "of "+p+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, p) {
			t.Errorf("in the next box %s holds %q (%v)", p, readBoxFile(home, p), err)
		}
	}
	gone := []string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".claude/CLAUDE.md", "AGENTS.md",
		openCodeFolder + "/plugins/two.ts", openCodeHomeFolder + "/agents/reviewer.md", openCodeWorkFolder + "/commands/ship.md",
		"workspace/AGENTS.md", memory[0]}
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

// WHAT IS LEFT OUT OF OPENCODE'S THREE FOLDERS IS WHAT ITS PROGRAM KEEPS THERE, AND A PERSON'S SETTINGS FOR ONE PROJECT: no
// such name is the seat's, and every other one is, its settings files a setting at a time; and nothing is left out beside
// them but what Python makes again.
//
// Mutations, each red: drop a name of a folder's own; add one; widen one until it holds a person's (`cli.json*`); keep a
// settings file whole, or a project's.
func TestTheNamesOpenCodeKeepsForItselfAreItsPrograms(t *testing.T) {
	t.Parallel()
	row, _ := memoryOf(OpenCodeName)
	for name, folder := range openCodeFolders {
		opencodes, settings, persons := openCodeFolderNames(t, name)
		seats := func(rel string) bool {
			_, in := row.scopeOf(Paths{Home: "/home/crewlet"}, path.Join(folder, rel))
			return in
		}
		for _, rel := range opencodes {
			if seats(rel) {
				t.Errorf("%s: %s would be kept as the seat's, which is OpenCode's own there", name, rel)
			}
		}
		for _, rel := range settings {
			_, one := row.Layered[path.Join(folder, rel)]
			if want := !strings.HasPrefix(rel, "project/"); seats(rel) != want || one != want {
				t.Errorf("%s: %s is the seat's: %v, and a setting at a time: %v; want both %v", name, rel, seats(rel), one, want)
			}
		}
		for _, rel := range persons {
			if !seats(rel) {
				t.Errorf("%s: %s is left out, which is a person's own there", name, rel)
			}
		}
		scope := row.Scopes[slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Dir == folder })]
		for _, own := range scope.Folder.Own {
			one := &memoryFolder{Own: []string{own}}
			if own != "**/__pycache__" && !slices.ContainsFunc(opencodes, one.own) {
				t.Errorf("%s: %s is left out as OpenCode's own, which its program does not keep there", name, own)
			}
		}
	}
}

// WHERE THE DIRECTORY AN OPENCODE RUN STARTS IN IS A REPOSITORY'S CHECKOUT, WHAT IT READS THERE IS THE REPOSITORY'S:
// no launch writes over, adds to or removes any of it and no take hands it back; what the run went without, or the
// repository has, is named.
//
// Mutation: have one of its scopes there say nothing of a checkout, and it goes red.
func TestWhatOpenCodeReadsInARepositoryIsTheRepositorys(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), storesBox(t)
	home := PathsFor(box).Home
	repositoryWorkspace(t, box)
	theirs := map[string]string{"workspace/AGENTS.md": "theirs\n", "workspace/.opencode/agents/theirs.md": "theirs\n",
		"workspace/opencode.json": `{"username":"theirs"}`, "workspace/.opencode/opencode.json": `{"username":"theirs"}`,
		"workspace/.opencode/skills/lint/SKILL.md": hermesSkill("lint"), "workspace/.agents/skills/lint/SKILL.md": hermesSkill("lint"),
		"workspace/.claude/skills/lint/SKILL.md": hermesSkill("lint")}
	for p, text := range theirs {
		put(t, home, p, text)
	}
	homes := sandbox.HarnessMemoryFile{Path: openCodeFolder + "/AGENTS.md", Content: "the home's\n"}
	mem := memoryOfFiles(homes)
	for p := range theirs {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: "the seat's\n"})
	}
	for _, p := range []string{"workspace/CLAUDE.md", "workspace/.opencode/agents/mine.md", "workspace/.opencode/skills/mine/SKILL.md"} {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: "the seat's\n"})
	}
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	want := maps.Clone(theirs)
	want[homes.Path] = homes.Content
	have := map[string]string{homes.Path: readBoxFile(home, homes.Path)}
	for at, entry := range treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir)) {
		if entry != "directory" && !strings.HasPrefix(at, "/.git/") {
			have[sandbox.WorkspaceSubdir+at] = readBoxFile(home, sandbox.WorkspaceSubdir+at)
		}
	}
	if !maps.Equal(have, want) {
		t.Errorf("after the launch the repository and the home hold\n%v\nwant\n%v", have, want)
	}

	put(t, home, "workspace/AGENTS.md", "theirs, changed\n")
	put(t, home, "workspace/opencode.json", `{"username":"changed"}`)
	put(t, home, "workspace/.opencode/plugins/new.ts", "theirs, added\n")
	put(t, home, "workspace/.opencode/skills/lint/more.md", "theirs, added\n")
	const in = executorkeep.LeftInCheckout
	got, left := memoryTaken(t, r, box)
	if len(got) != 0 || !maps.Equal(left, map[string]executorkeep.LeftOutReason{"workspace/AGENTS.md": in, "workspace/CLAUDE.md": in,
		"workspace/opencode.json": in, openCodeWorkFolder: in, openCodeWorkFolder + "/skills": in, "workspace/.agents/skills": in, "workspace/.claude/skills": in}) {
		t.Errorf("the take hands back %v and leaves out %v, want the repository's named and nothing kept", got, left)
	}
}

// A SKILL LINKED FROM ONE OF THE FOLDERS OPENCODE READS SKILLS OF INTO ANOTHER IS TAKEN ONCE, where it lies: OpenCode
// lists one of them (measured, 2.3.2 and 2.7.0), so the link is neither the seat's nor named. A link that leads
// elsewhere in the home is taken as its files, which OpenCode reads through it (measured).
//
// Mutations, each red: read the link's files too; name the link; read no link.
func TestASkillLinkedBetweenOpenCodesFoldersIsTakenOnce(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), storesBox(t)
	home := PathsFor(box).Home
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	put(t, home, ".agents/skills/installed/SKILL.md", hermesSkill("installed"))
	link(t, "../../../.agents/skills/installed", filepath.Join(home, openCodeFolder+"/skills/installed"))
	link(t, "../../.agents/skills/installed", filepath.Join(home, ".claude/skills/installed"))
	link(t, "../../../.agents/skills/installed", filepath.Join(home, openCodeWorkFolder+"/skills/installed"))
	put(t, home, "src/far/SKILL.md", hermesSkill("far"))
	link(t, "../../../src/far", filepath.Join(home, openCodeFolder+"/skills/far"))

	got, left := taken(t, r, box)
	if want := []string{".agents/skills/installed/SKILL.md", openCodeFolder + "/skills/far/SKILL.md"}; !slices.Equal(keysOf(got), want) ||
		!left.Empty() {
		t.Fatalf("the take hands back %v and leaves out %+v; want %v", keysOf(got), left, want)
	}
	launchMemory(t, r, box, setOf(got), sandbox.MemorySetup{From: last})
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("of a run that changed nothing the take hands back %v and leaves out %+v", keysOf(got), left)
	}
}

// foldersOpenCode is the part of a stand-in `opencode` before [AskedOpenCode] that loads what OpenCode loads of its
// folders, each of its variables set by the files there, which are shell here: a plugin's `id` is its path unless it
// sets one, and OpenCode's own of that id then fails. It writes each server it starts to ~/servers, with what it loaded.
const foldersOpenCode = `echo >> "$HOME/calls"
dirs=${OPENCODE_CONFIG_DIR:-$HOME/.config/opencode}
[ -n "${OPENCODE_CONFIG_PROJECT_DISABLE-}" ] || dirs="$dirs $HOME/.opencode $HOME/workspace/.opencode"
docs=; [ -n "${OPENCODE_CONFIG_PROJECT_DISABLE-}" ] || docs=$(cat "$HOME/documents" 2> /dev/null)
plugins= loaded=
for dir in $dirs; do
  for at in "$dir"/plugin/* "$dir"/plugins/* "$dir"/agents/build.md "$dir"/modes/build.md; do
    case $at in *.md | *.js | *.ts) code=$at ;; *) code=$at/index.ts ;; esac
    [ -e "$code" ] || continue
    id=$at; real=$(readlink -f "$code"); loaded="$loaded ${real#"$HOME"/}"
    . "$code"
    case $at in *.md) continue ;; esac
    plugins="$plugins"'{"id":"'"$id"'","source":{"type":"local","path":"'"$at"'"},"state":{"status":"active"}},'
    case $id in opencode.*) plugins="$plugins"'{"id":"'"$id"'","source":{"type":"builtin"},"state":{"status":"failed"}},' ;; esac
  done
done
[ "$1" != serve ] || echo "$loaded" >> "$HOME/servers"
`

// openCodeDeny is an agent file of the stand-in's whose rule denies action on resource.
func openCodeDeny(action, resource string) string {
	return `after="$after"',{"action":"` + action + `","resource":"` + resource + `","effect":"deny"}'` + "\n"
}

// A PLUGIN OR AN AGENT FILE THAT WOULD STOP THE SEAT'S LATER RUNS IS NOT KEPT, NOR ONE THAT TAKES FROM THEM WHAT THEIR
// LAUNCH GIVES, each by its reason, and every other one is: a plugin that never finishes its setup or ends OpenCode, one
// under an id of the engine's or of a reader of OpenCode's configuration, an agent file that switches the run's agent off,
// cuts its requests, or denies it the engine's tools or skills. So it is where a file the plugin imports brings that, and
// each file of a plugin goes with it. NOTHING ELSE COSTS ANYTHING: OpenCode is asked of no other file, once where there is
// no fault, and about each part alone where there is one, so a fault of the box's own refuses nothing.
//
// Mutations, each red: ask of a command; ask one by one though none is at fault, or for a document's rule; ask only of the
// whole box; judge by less than a launch does (its policy, its steps, its plugins' ids, what it allows); leave out what a
// plugin imports; say one reason for all; wait for a package the box lacks; call a project's own sound by a start that
// loads none of it.
func TestAPluginOrAgentFileThatWouldStopLaterRunsIsNotKept(t *testing.T) {
	t.Parallel()
	const global, home, work = openCodeFolder + "/", openCodeHomeFolder + "/", openCodeWorkFolder + "/"
	const build, switched, count = global + "agents/build.md", global + "modes/build.md", home + "plugins/count.js"
	const sound, waits = global + "plugins/sound.ts", global + "plugins/waits.ts"
	const fine, other, clock = work + "plugin/fine/index.ts", home + "plugins/other.ts", global + "lib/clock.ts"
	const projects = openCodeProjects + "/0a1b/"
	const overrules, invalid = executorkeep.LeftOverrules, executorkeep.LeftInvalid
	type files = map[string]string
	type faults = map[string]executorkeep.LeftOutReason
	several := files{sound: "", fine: "", home + "agents/helper.md": ""}
	for name, c := range map[string]struct {
		kept, changed files // those the run did not change, and those it did
		want          faults
		asked         []string // what each server loaded, in order; nil where it is not looked at
	}{
		"no file it runs": {kept: several, asked: []string{}, changed: files{global + "commands/ship.md": "", global + "AGENTS.md": "",
			home + "skills/mine/scripts/run.ts": "", work + "themes/dark.json": "", global + "agents/notes.txt": "",
			global + "plugins/data.json": "{}", home + "notes.txt": "", ".claude/CLAUDE.md": ""}},
		"one sound plugin":      {changed: files{sound: ""}, asked: []string{sound}},
		"several sound ones":    {changed: several, asked: []string{sound + " " + fine}},
		"one that never starts": {kept: several, changed: files{waits: "looks=1000"}, want: faults{waits: invalid}, asked: []string{waits}},
		"a project's own, which no other start loads": {changed: files{sound: "", projects + "plugins/waits.ts": "looks=1000", projects + "notes.ts": ""},
			want: faults{projects + "plugins/waits.ts": invalid}, asked: []string{sound, projects + "plugins/waits.ts"}},
		"a project's own agent alone": {changed: files{projects + "agents/build.md": "agentless=1"}, want: faults{projects + "agents/build.md": overrules}},
		"a package that ends OpenCode": {changed: files{work + "plugins/ends/index.ts": "ends=7", work + "plugins/ends/package.json": "{}"},
			want: faults{work + "plugins/ends/index.ts": invalid, work + "plugins/ends/package.json": invalid}},
		"each of several by its own": {changed: files{sound: "", waits: "looks=1000", count: "id=crewlet.count",
			home + "agents/helper.md": "", work + "agents/build.md": "steps=3"},
			want: faults{waits: invalid, count: overrules, work + "agents/build.md": overrules},
			asked: []string{strings.Join([]string{sound, waits, count, work + "agents/build.md"}, " "), sound, waits, "", count,
				work + "agents/build.md"}},
		"a reader of OpenCode's taken": {changed: files{sound: "id=opencode.config.instruction"}, want: faults{sound: overrules}},
		"another of OpenCode's taken":  {changed: files{sound: "id=opencode.browser"}},
		"the agent switched off":       {changed: files{switched: "agentless=1"}, want: faults{switched: overrules}},
		"the engine's tools denied":    {changed: files{build: openCodeDeny("crewlet_*", "*")}, want: faults{build: overrules}},
		"one of them denied":           {changed: files{build: openCodeDeny("crewlet_send_message", "*")}, want: faults{build: overrules}},
		"everything denied":            {changed: files{build: openCodeDeny("*", "*")}, want: faults{build: overrules}},
		"a seat skill denied":          {changed: files{build: openCodeDeny("skill", "crewlet:deploy")}, want: faults{build: overrules}},
		"every skill denied":           {changed: files{build: openCodeDeny("skill", "*")}, want: faults{build: overrules}},
		"a person's guard":             {changed: files{build: openCodeDeny("shell", "rm *") + openCodeDeny("skill", "deploy")}},
		"what a plugin imports": {kept: files{sound: `. "${real%/*}/../lib/clock.ts"`, other: ""},
			changed: files{clock: "looks=1000", global + "notes.txt": ""}, want: faults{clock: invalid},
			asked: []string{sound + " " + other, sound, other}},
		"code beside sound plugins": {kept: several, changed: files{global + "plugins/clock.mjs": "looks=1000"},
			asked: []string{sound + " " + fine}},
		"a fault of the box's own": {changed: several, kept: files{"documents": `[{"type":"document","path":"/c/o.json","info":{"policies":` +
			`[{"action":"skill.use","resource":"crewlet:*","effect":"deny"}]}}]`}},
		"a document's own deny": {changed: several, kept: files{"documents": `[{"type":"document","path":"/c/o.json","info":{"permissions":` +
			`[{"action":"crewlet_*","resource":"*","effect":"deny"}]}}]`}, asked: []string{sound + " " + fine}},
		"what a launch allows again": {changed: files{build: `before='{"action":"*","resource":"*","effect":"deny"},'`}},
		"a package that never comes": {kept: files{"documents": `[{"type":"document","path":"/c/o.json","info":{"plugins":["slow@1"]}}]`},
			changed: files{sound: "fetches=1000", fine: ""}, asked: []string{sound + " " + fine, sound + " " + fine}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := bringingBox(t, foldersOpenCode)
			put(t, box.Home(), "calls", "")
			ends := false
			for _, group := range []files{c.kept, c.changed} {
				for p, text := range group {
					put(t, box.Home(), p, text)
					ends = ends || strings.Contains(text, "ends=")
				}
			}
			times := openCodeAskedTimes()
			times.clock = askedClock(ends)
			got, err := openCodeFaultsAt(t.Context(), box, PathsFor(box), slices.Sorted(maps.Keys(c.changed)), times)
			if err != nil || !maps.Equal(got, c.want) {
				t.Errorf("of what the run changed %v is refused (%v), want %v", got, err, c.want)
			}
			if c.asked == nil {
				return
			}
			servers := []string{}
			for line := range strings.Lines(readBoxFile(box.Home(), "servers")) {
				servers = append(servers, strings.TrimSpace(line))
			}
			if !slices.Equal(servers, c.asked) {
				t.Errorf("OpenCode was started on %q, want %q", servers, c.asked)
			}
		})
	}
}

// ASKING OPENCODE LEAVES A TAKE THE TIME TO KEEP WHAT IT READ: a box that never answers has half of what is left of it, and
// what it was asked about is kept, as unchecked. One question at a time, and none after one without an answer. What needs
// none is refused all the same: a file in a directory where OpenCode reads a settings file.
//
// Mutations, each red: give the questions all of the time left; refuse what the box did not answer for; go on asking; lose
// what was known before one without an answer, of the whole box or of one part.
func TestABoxWhoseOpenCodeNeverAnswersLeavesATakeItsTime(t *testing.T) {
	t.Parallel()
	const known = openCodeFolder + "/opencode.json/notes.md"
	for of, files := range map[string][]string{
		"one part":      {known, openCodeFolder + "/plugins/one.ts"},
		"the whole box": {known, openCodeFolder + "/plugins/one.ts", openCodeFolder + "/plugins/two.ts"},
	} {
		t.Run(of, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				asked := 0
				box := sandbox.NewFakeSandbox("silent")
				box.ExecFunc = func(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
					if strings.Contains(cmd, "plugin.list") {
						asked++
					}
					ctx, cancel := context.WithTimeout(ctx, time.Duration(opts.TimeoutSec*float64(time.Second)))
					defer cancel()
					<-ctx.Done()
					return sandbox.ExecResult{}, ctx.Err()
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				began := time.Now()
				faults, err := openCodeFaults(ctx, box, PathsFor(box), files)
				want := map[string]executorkeep.LeftOutReason{known: executorkeep.LeftInvalid}
				if took := time.Since(began); err == nil || !maps.Equal(faults, want) || asked != 1 || took > 30*time.Second+pointCleanupWait {
					t.Errorf("after %s and %d questions %v is refused (%v); want one question of 30 s at most and its cleanup, %v "+
						"refused, and an error", took, asked, faults, err, want)
				}
			})
		})
	}
}

// A SKILL IN AN OPENCODE FOLDER IS THE SEAT'S BY ITS DIRECTORY'S NAME, which OpenCode knows it by whatever its header says
// (measured, 2.3.2 and 2.7.0): one in a directory of a launched skill's name hides that skill or is hidden by it, and is not
// kept; one whose header alone has such a name is.
//
// Mutations, each red: go by the header's name; drop the row's Reserved.
func TestAnOpenCodeSkillIsTheSeatsByItsDirectorysName(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), storesBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	const kept = openCodeFolder + "/skills/deploy/SKILL.md"
	runs := []string{openCodeFolder + "/skills/crewlet:deploy/SKILL.md", ".agents/skills/crewlet:probe/SKILL.md"}
	put(t, PathsFor(box).Home, kept, hermesSkill("crewlet:deploy"))
	for _, p := range runs {
		put(t, PathsFor(box).Home, p, hermesSkill("plain"))
	}
	got, left := memoryTaken(t, r, box)
	want := map[string]executorkeep.LeftOutReason{runs[0]: executorkeep.LeftDelivered, runs[1]: executorkeep.LeftDelivered}
	if !slices.Equal(got, []string{kept}) || !maps.Equal(left, want) {
		t.Errorf("the take hands back %v and leaves out %v, want %s alone and %v", got, left, kept, want)
	}
}

// WHAT A TAKE DOES NOT KEEP OF OPENCODE'S IS NAMED, AND THE BOX'S COPY GOES WITH THE SEAT'S NEXT LAUNCH, while the file
// the seat held there before stands; and NO TAKE ASKS OPENCODE WHILE ITS RUN MAY STILL WORK there, since nothing of it
// is kept.
//
// Mutations, each red: keep what OpenCode can't start with; drop the seat's own copy of it; ask while the run may work.
func TestATakeNamesThePluginThatWouldStopTheSeatsRuns(t *testing.T) {
	t.Parallel()
	r, box := New(OpenCode{}), bringingBox(t, foldersOpenCode)
	home := box.Home()
	put(t, home, "calls", "")
	const was, now = openCodeFolder + "/plugins/was.ts", openCodeFolder + "/plugins/now.ts"
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: was, Content: "# sound\n"})
	last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	put(t, home, was, "ends=7\n")
	put(t, home, now, "# sound too\n")
	if _, err := r.TakeMemory(t.Context(), box, nil, nil, false); err != nil || readBoxFile(home, "servers") != "" {
		t.Errorf("a take of a run that may still work starts OpenCode on %q (%v)", readBoxFile(home, "servers"), err)
	}
	got, left := taken(t, r, box)
	if want := []executorkeep.LeftOut{{Path: was, Why: executorkeep.LeftInvalid, Config: true}}; !slices.Equal(keysOf(got), []string{now}) ||
		!slices.Equal(left.Files, want) {
		t.Fatalf("the take hands back %v and leaves out %+v, want %s alone and %+v", keysOf(got), left, now, want)
	}
	launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
	if text := readBoxFile(home, was); text != "# sound\n" {
		t.Errorf("after the next launch %s holds %q, want the seat's own", was, text)
	}
}

// AN OPENCODE LAUNCH IS JUDGED WITH THE SEAT'S FILES IN ITS BOX: OpenCode is asked what it brings once they lie there, so a
// kept plugin or agent file that takes something of the run's refuses it, as one of the image's does, and the refusal says
// which the seat keeps, its settings files among them, and where a person deletes them. WITH NONE KEPT it names none.
//
// Mutations, each red: lay the seat's files after the configuration is written; say nothing of what the seat keeps, or
// call every kept file one.
func TestAnOpenCodeLaunchIsJudgedWithTheSeatsFilesInItsBox(t *testing.T) {
	t.Parallel()
	const plugin, agent = openCodeFolder + "/plugins/count.ts", openCodeHomeFolder + "/agents/build.md"
	for name, c := range map[string]struct {
		image, kept map[string]string
		wants       []string
		not         string
	}{
		"kept": {kept: map[string]string{plugin: "id=crewlet.count\n", agent: "# sound\n", openCodeFolder + "/commands/ship.md": "Ship.\n",
			"opencode.json": `{"username":"Ada"}`}, not: "ship.md",
			wants: []string{`has the id "crewlet.count" of the run's plugin`, "; the seat keeps \"" + plugin + "\", \"" + agent +
				"\" and \"opencode.json\", each deleted under Memory on its Activity tab"}},
		"an agent file": {kept: map[string]string{agent: openCodeDeny("crewlet_*", "*")},
			wants: []string{`deny "crewlet_*"`, "; the seat keeps \"" + agent + "\", each deleted"}},
		"the image's": {image: map[string]string{plugin: "id=crewlet.count\n"}, kept: map[string]string{openCodeFolder + "/AGENTS.md": "x\n"},
			wants: []string{`has the id "crewlet.count" of the run's plugin`}, not: "the seat keeps"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box := New(OpenCode{}), bringingBox(t, foldersOpenCode)
			put(t, box.Home(), "calls", "")
			for p, text := range c.image {
				put(t, box.Home(), p, text)
			}
			mem := &sandbox.HarnessMemory{}
			for _, p := range slices.Sorted(maps.Keys(c.kept)) {
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: c.kept[p]})
			}
			_, err := r.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true},
				MCPServers: map[string]sandbox.MCPServer{"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP,
					URL: "http://127.0.0.1:7/mcp/x", AlwaysLoaded: true}}})
			if err == nil {
				t.Fatal("the run starts, want it refused for what its box brings")
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q:\n%v", want, err)
				}
			}
			if c.not != "" && strings.Contains(err.Error(), c.not) {
				t.Errorf("the refusal says %q:\n%v", c.not, err)
			}
		})
	}
}

// A PLUGIN THE SEAT KEEPS MARKS THE BOX'S POINT, as one of the box's own does, though the box does not have it yet: the run's
// start lays it there, after the question. An agent file of the seat's marks nothing.
//
// Mutations, each red: read the point without the seat's files; take any kept file for a plugin.
func TestAPluginTheSeatKeepsMarksTheBoxsPoint(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t) // one without an opencode, whose own answer is another mark
	ask := sandbox.PointAsk{Model: "standin/model", Release: "2.7.0", Writer: "2.7.0"}
	for p, marked := range map[string]bool{openCodeWorkFolder + "/plugins/mine/index.ts": true, openCodeFolder + "/agents/build.md": false} {
		ask.Memory = memoryOfFiles(sandbox.HarnessMemoryFile{Path: p, Content: "x\n"})
		point, err := (OpenCode{}).readBoxPoint(t.Context(), box, ask, nil)
		if err != nil || point.Mark == sandbox.PointPlugin != marked ||
			marked && !strings.Contains(point.Why, `"`+openCodeWorkFolder+`/plugins/mine"`) {
			t.Errorf("with %s kept the point reads %q, %q (%v), want a plugin's mark: %v", p, point.Mark, point.Why, err, marked)
		}
	}
}
