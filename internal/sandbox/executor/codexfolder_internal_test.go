package executor

import (
	"bytes"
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

// codexAskedStandIn answers what Codex is asked of a seat's files. `codex execpolicy check` of a rules
// file by its first word: `broken` is one Codex can't read, and to `silent` it says nothing it is known
// to; each it is asked of is noted in the home's `asked`. And `codex features list` ([codexReadsLaid]): a
// config.toml with the word `nonsense` in it Codex can't read, and over one with `dies`, or where the home
// has a file `silent`, it says nothing it is known to; what it is asked about is kept in the home's
// `questions`, each by its number, and how it was asked in `asked-env` and `asked-in`. Asked with the directory
// it stands in trusted, that is the `.codex` there, over its home's, and `there` begins each of those names.
const codexAskedStandIn = `#!/bin/sh
if [ "$1 $2" = "features list" ]; then
  at=$CODEX_HOME; to=$HOME/
  if [ $# = 4 ] && [ "$3 $4" = '-c projects={"'"$(pwd -P)"'"={trust_level="trusted"}}' ]; then
    at=.codex; to=$HOME/there-; cp "$CODEX_HOME/config.toml" "${to}over"; ls -A . .. "$CODEX_HOME" > "${to}around"
  elif [ $# != 2 ]; then exit 9; fi
  mkdir -p "${to}questions"; n=$(ls "${to}questions" | wc -l); cp "$at/config.toml" "${to}questions/$((n+100))"
  env > "${to}asked-env"; { pwd -P; ls -A "$at"; } > "${to}asked-in"
  [ ! -e "$HOME/silent" ] && ! grep -q dies "$at/config.toml" || exit 7
  ! grep -q nonsense "$CODEX_HOME/config.toml" "$at/config.toml" || { echo "Error: unknown variant nonsense" >&2; exit 1; }
  exit 0
fi
[ "$1 $2 $3 $5 $6 $#" = "execpolicy check --rules -- true 6" ] || exit 9
printf '%s\n' "$4" >> "$HOME/asked"
read -r word _ < "$4"
case $word in broken) exit 1;; silent) exit 7;; esac
exit 0
`

// codexFolderBox is a real box on the engine host whose `codex` is [codexAskedStandIn], a Codex
// runner, and the box's home.
func codexFolderBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	writeHostProgram(t, filepath.Join(paths.BinDir(), "codex"), []byte(codexAskedStandIn), 0o755)
	return NewCodex(), box, paths.Home
}

// codexHomeNames is testdata/codex/0.180.0/folder/home.json: what Codex keeps in its folder for
// itself, and what a person keeps there, each by its path below it.
func codexHomeNames(t *testing.T) (codexs, persons []string) {
	t.Helper()
	var list struct {
		Codexs  []string `json:"codexs"`
		Persons []string `json:"persons"`
	}
	raw, err := os.ReadFile("testdata/codex/0.180.0/folder/home.json")
	if err = errors.Join(err, json.Unmarshal(raw, &list)); err != nil || len(list.Codexs) == 0 || len(list.Persons) == 0 {
		t.Fatalf("home.json reads as %d names of Codex's and %d of a person's (%v)", len(list.Codexs), len(list.Persons), err)
	}
	return list.Codexs, list.Persons
}

// WHAT A CODEX RUN WRITES FOR ITSELF IS IN THE SEAT'S NEXT BOX: a file of any name in its folder, in the
// home and where a run starts, the skills of `~/.agents`, and what Codex reads where a run starts, each by its
// kind and with its executable bit; and one the run deletes is gone from it. NEVER WHAT CODEX KEEPS THERE FOR ITSELF,
// which no take names either, a closed directory of its among them; nor a repository's skill, which
// the run's script copied there and a killed run left; nor a settings text kept beside its file, before
// the launch or since; nor the rest of the directory a run starts in, its work and its repositories.
//
// Mutations, each red: drop any one of codexMemoryScopes; keep its instructions as configuration;
// walk a directory of Codex's own, which the closed one fails; take a copied skill for the seat's; or a kept text.
func TestWhatACodexRunWritesForItselfIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, home := codexFolderBox(t)
	put(t, home, ".codex/config.toml"+heldAside+"-0a1b2c3d", "{}\n")
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	codexs, persons := codexHomeNames(t)
	seats := map[string]executorkeep.FileKind{}
	for _, p := range append([]string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md",
		".agents/plugins/marketplace.json", ".agents/plugins/near/skills/a/SKILL.md", "workspace/AGENTS.md",
		"workspace/AGENTS.override.md", "workspace/.codex/skills/here/SKILL.md", "workspace/.agents/skills/there/SKILL.md",
		"workspace/.codex/agents/a.toml", "workspace/.codex/hooks.json", "workspace/.codex/rules/mine.rules",
		"workspace/.codex/prompts/deep/x.md", "workspace/.codex/.gitignore"}, under(codexFolder, persons)...) {
		switch {
		case strings.Contains(p, "/skills/") && !strings.Contains(p, "/plugins/"):
			seats[p] = executorkeep.FileSkill
		case strings.HasPrefix(path.Base(p), "AGENTS."):
			seats[p] = executorkeep.FileInstructions
		default:
			seats[p] = executorkeep.FileConfig
		}
		put(t, home, p, "of "+p+"\n")
	}
	for _, p := range slices.Concat(under(codexFolder, codexs), []string{".codex/hooks/__pycache__/format.pyc",
		".codex/skills/mine/__pycache__/x.pyc", ".codex/skills/repo:lint/SKILL.md", ".codex/skills" + heldShared + ".lock",
		".codex/skills" + heldShared + ".d/0a1b", "workspace/notes.txt", ".codex/config.toml" + heldAside + "-4e5f6a7b",
		".codex/config.toml" + heldAside, ".codex/shared/mine.toml" + heldAside + "-8c9d0e1f",
		"workspace/repo/AGENTS.md", "workspace/repo/.codex/skills/lint/SKILL.md", "workspace/repo/.codex/agents/a.toml",
		"workspace/.codex/hooks/__pycache__/format.pyc", ".agents/plugins/near/hooks/__pycache__/x.pyc"}) {
		put(t, home, p, "{}\n")
	}
	put(t, home, ".codex/skills"+copyLists+"/repo:lint", copyListOf("f SKILL.md", "{}\n"))
	runs := []string{".codex/hooks/format.sh", ".codex/skills/mine/scripts/run.sh"}
	for _, p := range runs {
		if err := os.Chmod(filepath.Join(home, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, home, ".codex/sessions/closed/f", "x")
	opened := closeDir(t, filepath.Join(home, ".codex/sessions/closed"))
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

	r, box, home = codexFolderBox(t)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for p := range seats {
		info, err := os.Stat(filepath.Join(home, p))
		if err != nil || readBoxFile(home, p) != "of "+p+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, p) {
			t.Errorf("in the next box %s holds %q (%v)", p, readBoxFile(home, p), err)
		}
	}
	gone := []string{".agents/skills/alpha/SKILL.md", ".agents/skills/alpha/more.md", ".codex/agents/reviewer.toml",
		".codex/skills/team/inner/SKILL.md", "workspace/AGENTS.md"}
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

// WHAT IS LEFT OUT OF CODEX'S FOLDER IS WHAT ITS PROGRAM KEEPS THERE, no name of it the seat's and every
// other name; and nothing is left out beside it but what a run's script holds or sets aside there and
// what Python makes again.
//
// Mutations, each red: drop a name of the folder's own; add one; widen one until it holds a
// person's (`state_*`).
func TestTheNamesCodexKeepsForItselfAreItsPrograms(t *testing.T) {
	t.Parallel()
	codexs, persons := codexHomeNames(t)
	row, _ := memoryOf(CodexName)
	seats := func(rel string) bool {
		_, in := row.scopeOf(Paths{Home: "/home/crewlet"}, path.Join(codexFolder, rel))
		return in
	}
	for _, rel := range codexs {
		if seats(rel) {
			t.Errorf("%s would be kept as the seat's, which Codex keeps there for itself", rel)
		}
	}
	for _, rel := range persons {
		if !seats(rel) {
			t.Errorf("%s is left out, which is a person's own there", rel)
		}
	}
	for _, own := range codexFolderScope.Folder.Own {
		one := &memoryFolder{Own: []string{own}}
		if own != "**/__pycache__" && !strings.Contains(own, heldShared) && !strings.Contains(own, heldAside) && !slices.ContainsFunc(codexs, one.own) {
			t.Errorf("%s is left out as Codex's own, which its program does not keep there", own)
		}
	}
}

// WHERE THE DIRECTORY A CODEX RUN STARTS IN IS A REPOSITORY'S CHECKOUT, WHAT CODEX READS THERE IS THE
// REPOSITORY'S: no launch writes over, adds to or removes any of it and no take hands it back; what
// the run went without, or the repository has, is named.
//
// Mutation: have one of its scopes there say nothing of a checkout, and it goes red.
func TestWhatCodexReadsInARepositoryIsTheRepositorys(t *testing.T) {
	t.Parallel()
	r, box, home := codexFolderBox(t)
	repositoryWorkspace(t, box)
	put(t, home, "workspace/AGENTS.md", "theirs\n")
	put(t, home, "workspace/.agents/skills/lint/SKILL.md", hermesSkill("lint"))
	before := treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir))
	homes := sandbox.HarnessMemoryFile{Path: ".codex/AGENTS.md", Content: "the home's\n"}
	mem := memoryOfFiles(homes, sandbox.HarnessMemoryFile{Path: "workspace/AGENTS.md", Content: "the seat's\n"},
		sandbox.HarnessMemoryFile{Path: "workspace/AGENTS.override.md", Content: "the seat's\n"},
		sandbox.HarnessMemoryFile{Path: "workspace/.codex/skills/mine/SKILL.md", Content: hermesSkill("mine")},
		sandbox.HarnessMemoryFile{Path: "workspace/.codex/agents/mine.toml", Content: "name = \"mine\"\n"},
		sandbox.HarnessMemoryFile{Path: codexWorkConfigStored, Content: "model = \"mine\"\n"},
		sandbox.HarnessMemoryFile{Path: "workspace/.agents/skills/lint/SKILL.md", Content: hermesSkill("mine")})
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	if after := treeOf(t, filepath.Join(home, sandbox.WorkspaceSubdir)); !maps.Equal(after, before) {
		t.Errorf("the launch left the repository\n%v\nwant it as it stood\n%v", after, before)
	}
	if got := readBoxFile(home, homes.Path); got != homes.Content {
		t.Errorf("in a repository the home's own %s holds %q, want %q", homes.Path, got, homes.Content)
	}
	put(t, home, "workspace/AGENTS.md", "theirs, changed\n")
	put(t, home, "workspace/.agents/skills/lint/more.md", "theirs, added\n")
	const in = executorkeep.LeftInCheckout
	if got, left := memoryTaken(t, r, box); len(got) != 0 || !maps.Equal(left, map[string]executorkeep.LeftOutReason{
		"workspace/AGENTS.md": in, "workspace/AGENTS.override.md": in, "workspace/.codex/skills": in, "workspace/.codex": in,
		"workspace/.agents/skills": in}) {
		t.Errorf("the take hands back %v and leaves out %v, want what the repository has and what the seat has of it", got, left)
	}
}

// A SKILL LINKED FROM ONE OF CODEX'S FOLDERS INTO ANOTHER IS TAKEN ONCE, where it lies, as Codex lists it
// once (measured, 0.180.0): the link is neither the seat's nor named. ONE THE RUN MOVED there, a link left
// in its place, is taken as moved. A link that leads elsewhere in the home is taken as its files. So
// each is in the next launch of the same box, where nothing of it changes again.
//
// Mutations, each red: read the link's files too; name the link; hold what the run moved back.
func TestASkillLinkedBetweenCodexsFoldersIsTakenOnce(t *testing.T) {
	t.Parallel()
	r, box, home := codexFolderBox(t)
	moved := sandbox.HarnessMemoryFile{Path: ".codex/skills/moved/SKILL.md", Content: hermesSkill("moved")}
	last := launchMemory(t, r, box, memoryOfFiles(moved), sandbox.MemorySetup{Made: true})
	put(t, home, ".agents/skills/installed/SKILL.md", hermesSkill("installed"))
	link(t, "../../.agents/skills/installed", filepath.Join(home, ".codex/skills/installed"))
	put(t, home, "workspace/.agents/skills/here/SKILL.md", hermesSkill("here"))
	link(t, "../../.agents/skills/here", filepath.Join(home, "workspace/.codex/skills/here"))
	put(t, home, "src/far/SKILL.md", hermesSkill("far"))
	link(t, "../../src/far", filepath.Join(home, ".codex/skills/far"))
	if err := os.Rename(filepath.Join(home, ".codex/skills/moved"), filepath.Join(home, ".agents/skills/moved")); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(home, ".agents/skills/moved"), filepath.Join(home, ".codex/skills/moved"))

	got, left := taken(t, r, box)
	if want := []string{".agents/skills/installed/SKILL.md", ".agents/skills/moved/SKILL.md", ".codex/skills/far/SKILL.md",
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

// A SEAT'S SKILL UNDER A LAUNCHED SKILL'S NAME IS NOT THE SEAT'S, WHICHEVER OF CODEX'S FOLDERS EITHER IS IN: a
// text that names a skill starts the first Codex lists by the name (read, ext/skills/src/selection.rs at
// rust-v0.180.0), so one in `~/.agents` would stand before the setup's. Nor is one under a name the launch
// keeps for the seat's configured skills. The name is the header's, each run of white space one space.
//
// Mutations, each red: judge each folder by itself; reserve no name; compare the names as written.
func TestACodexSkillUnderALaunchedSkillsNameIsNotTheSeats(t *testing.T) {
	t.Parallel()
	r, box, home := codexFolderBox(t)
	put(t, home, ".codex/skills/release/SKILL.md", hermesSkill("release notes"))
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	want := map[string]executorkeep.LeftOutReason{}
	for p, name := range map[string]string{".agents/skills/a/SKILL.md": "release notes", ".codex/skills/b/SKILL.md": "release  notes",
		"workspace/.agents/skills/c/SKILL.md": "release notes", ".codex/skills/d/SKILL.md": "crewlet:deploy"} {
		put(t, home, p, hermesSkill(name))
		want[p] = executorkeep.LeftDelivered
	}
	const own = ".agents/skills/release/SKILL.md"
	put(t, home, own, hermesSkill("deploy"))
	if got, left := memoryTaken(t, r, box); !slices.Equal(got, []string{own}) || !maps.Equal(left, want) {
		t.Errorf("the take hands back %v and leaves out %v, want %s alone and %v", got, left, own, want)
	}
}

// A RULES FILE CODEX CAN'T READ IS NOT KEPT, and named: one of them costs a run every rule, its company's
// guard in the image too. The seat's stored one stays as it was. Codex is asked of each rules file the
// run changed and of no other file, those where a run starts too; one it does not answer for is kept, and
// costs no other its answer.
//
// Mutations, each red: ask of none, or of the home's alone; keep what it refuses; keep none it does not answer
// for; stop at the first it does not answer for; ask of a file it reads no rules from.
func TestARulesFileCodexCannotReadIsNotKept(t *testing.T) {
	t.Parallel()
	r, box, home := codexFolderBox(t)
	const rules = ".codex/rules/"
	mem := &sandbox.HarnessMemory{}
	for _, name := range []string{"kept.rules", "older.rules", "removed.rules"} {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: rules + name, Content: "fine\n"})
	}
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for name, content := range map[string]string{"a silent one.rules": "silent\n", "broken.rules": "broken\n",
		"it's fine.rules": "fine\n", "older.rules": "broken now\n", "README.md": "broken\n", "deep/below.rules": "broken\n"} {
		put(t, home, rules+name, content)
	}
	put(t, home, ".codex/hooks/rm.rules", "broken\n")
	put(t, home, codexWorkFolder+"/rules/here.rules", "broken\n")
	put(t, home, codexWorkFolder+"/rules/fine.rules", "fine\n")
	if err := os.Remove(filepath.Join(home, rules+"removed.rules")); err != nil {
		t.Fatal(err)
	}
	got, left := taken(t, r, box)
	if want := []string{".codex/hooks/rm.rules", rules + "README.md", rules + "a silent one.rules", rules + "deep/below.rules",
		rules + "it's fine.rules", rules + "removed.rules", codexWorkFolder + "/rules/fine.rules"}; !slices.Equal(keysOf(got), want) {
		t.Errorf("the take hands back %q, want %q", keysOf(got), want)
	}
	if want := []executorkeep.LeftOut{{Path: rules + "broken.rules", Why: executorkeep.LeftInvalid, Config: true},
		{Path: rules + "older.rules", Why: executorkeep.LeftInvalid, Config: true},
		{Path: codexWorkFolder + "/rules/here.rules", Why: executorkeep.LeftInvalid, Config: true}}; !slices.Equal(left.Files, want) || left.More != 0 {
		t.Errorf("the take leaves out %+v, want %+v", left, want)
	}
	var asked []string
	for p := range strings.Lines(readBoxFile(home, "asked")) {
		asked = append(asked, strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p), filepath.Join(home, rules)+"/"), home+"/"))
	}
	if slices.Sort(asked); !slices.Equal(asked, []string{"a silent one.rules", "broken.rules", "it's fine.rules", "older.rules",
		codexWorkFolder + "/rules/fine.rules", codexWorkFolder + "/rules/here.rules"}) {
		t.Errorf("Codex was asked of %q, want each rules file the run changed, once", asked)
	}
}

// codexWebRecorded is testdata/codex/0.180.0/web/name, what Codex wrote of a search, by its lines.
func codexWebRecorded(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "codex", "0.180.0", "web", name))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	return lines[:len(lines)-1] // the empty piece after the last line break
}

// A SUB-AGENT'S SEARCH OF THE WEB MARKS ITS CODEX RUN AS THE RUN'S OWN DOES, with the tool its
// model's provider hosts and from a program alike. The stream has an item for each of the run's and
// none for a sub-agent's (recorded, 0.180.0), so the script adds a line for one. Never for one of
// another session, for one the run made before it started the sub-agent, which its rollout opens with
// a copy of, or for a text that names a tool or quotes a search.
//
// Mutations, each red: add no line; look for any one of the three forms alone; read another session's
// rollout, or a sub-agent's from its first line; match a form without its quotes.
func TestASubAgentsSearchMarksItsCodexRun(t *testing.T) {
	t.Parallel()
	const sid = "0b5e0000-0000-4000-8000-000000000001"
	marked := func(stream ...[]byte) bool {
		return slices.ContainsFunc(harnessMemory[CodexName].WebMarks, func(mark string) bool {
			return bytes.Contains(bytes.Join(stream, nil), []byte(mark))
		})
	}
	for _, own := range []string{"own-hosted", "own-program"} {
		if !marked(codexWebRecorded(t, own+".stream.jsonl")...) {
			t.Errorf("%s: the run's own search does not mark it", own)
		}
	}
	const called, item = `"type":"web_search_call"`, `"kind":"web.search"`
	hosted, program := codexWebRecorded(t, "hosted.subagent.rollout.jsonl"), codexWebRecorded(t, "program.subagent.rollout.jsonl")
	line := func(ordinal, rest string) []byte {
		return []byte(`{"timestamp":"2026-12-31T02:45:34.665Z","ordinal":` + ordinal + `,"type":` + rest + "}\n")
	}
	search := func(ordinal string) []byte {
		return line(ordinal, `"event_msg","payload":{"type":"item_completed","item":{"type":"Extension",`+item+`,"query":"q"}}`)
	}
	for name, c := range map[string]struct {
		kind    string
		rollout [][]byte
		marked  bool
	}{
		"by the hosted tool": {"hosted", hosted, true},
		"from a program":     {"program", program, true},
		"in a thread of the older history mode": {"hosted", append(codexWithout(hosted, called), line("9",
			`"event_msg","payload":{"type":"web_search_end","call_id":"ws_1","query":"q","action":{"type":"search"}}`)), true},
		"another session's":        {"hosted", codexSaying(hosted, sid, "0b5e0000-0000-4000-8000-00000000000f"), false},
		"the run's, before it":     {"program", slices.Insert(codexWithout(program, item), 3, search("5")), false},
		"its own, past the copy":   {"program", append(codexWithout(program, item), search("16")), true},
		"named in a program alone": {"program", codexWithout(program, item), false},
		"quoted in a text": {"hosted", append(codexWithout(hosted, called), line("20",
			`"response_item","payload":{"type":"message","content":[{"type":"output_text","text":"{\"type\":\"web_search_call\"}, {\"kind\":\"web.search\"}"}]}`)), false},
	} {
		if marked(codexWebRecorded(t, c.kind+".stream.jsonl")...) {
			t.Fatalf("%s: the stream says it by itself", name)
		}
		forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
			added := codexAdded(t, awk, codexSpawnedWeb, sid, nil, c.rollout)
			if got := marked(added); got != c.marked {
				t.Errorf("%s: a sub-agent's search marks its run %v (added %q), want %v", name, got, added, c.marked)
			}
		})
	}
}
