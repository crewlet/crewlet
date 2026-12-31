package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// folderBox is a real box on the engine host, Claude Code's folder in it, and a Claude
// Code runner.
func folderBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	r, box, _ := memoryBox(t)
	return r, box, PathsFor(box).ClaudeConfigDir()
}

// inFolder is rel, a path below Claude Code's folder, as a stored set names it.
func inFolder(rel string) string { return path.Join(claudeFolder, rel) }

// folderOf is a stored set of files, by their paths below Claude Code's folder.
func folderOf(files map[string]string) *sandbox.HarnessMemory {
	mem := &sandbox.HarnessMemory{}
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: inFolder(rel), Content: files[rel]})
	}
	return mem
}

// taken is what a take of box's last launch hands back: its changes and what it left out.
func taken(t *testing.T, r *Runner, box sandbox.Sandbox, secrets ...string) (map[string]executorkeep.FileChange,
	executorkeep.LeftOuts) {
	t.Helper()
	take, err := r.TakeMemory(t.Context(), box, secrets, nil, true)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	return changesByPath(take), take.LeftOut
}

// claudeSeeded is testdata/claude/2.1.358/folder/seeded.json: what of a host's folder
// Claude Code's own cloud runner seeds its sessions with, and what it leaves out.
type claudeSeeded struct {
	LeftOut []string `json:"left_out"`
	Copied  []string `json:"copied"`
}

func readClaudeSeeded(t *testing.T) claudeSeeded {
	t.Helper()
	raw, err := os.ReadFile("testdata/claude/2.1.358/folder/seeded.json")
	var s claudeSeeded
	if err = errors.Join(err, json.Unmarshal(raw, &s)); err != nil || len(s.LeftOut) == 0 || len(s.Copied) == 0 {
		t.Fatalf("seeded.json reads as %d names left out and %d copied (%v)", len(s.LeftOut), len(s.Copied), err)
	}
	return s
}

// WHAT A RUN WRITES IN CLAUDE CODE'S FOLDER IS IN THE SEAT'S NEXT BOX, a file of any name,
// each by its kind and with its executable bit, and one the run deletes is gone from it.
// NEVER WHAT CLAUDE CODE'S OWN CLOUD RUNNER LEAVES OUT of the folder it seeds a session
// with, which no take names either, a closed directory of theirs among them: every run
// leaves its sessions, its caches and its sign-in there. Nor is a skill of a repository's,
// which the run's script copied there and a killed run left.
//
// Mutations, each red: drop the folder's scope, or its skills'; keep every file of it as
// configuration; drop a name from either's own; walk its own directories, which the closed one
// fails; take a copied skill for the seat's.
func TestWhatARunWritesInClaudeCodesFolderIsInItsNextBox(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	config, words, skill := executorkeep.FileConfig, executorkeep.FileInstructions, executorkeep.FileSkill
	seats := map[string]executorkeep.FileKind{"CLAUDE.md": words, "rules/go/tests.md": words, "agents/reviewer.md": config,
		"commands/ship.md": config, "output-styles/short.md": config, "workflows/check.js": config, "hooks/format.sh": config,
		"statusline.sh": config, "keybindings.json": config, "extra/deep/imported.md": config, "SKILL.md": config,
		"hooks/.lib/common.sh": config, "hooks/cache/seen.txt": config, "skills/mine/SKILL.md": skill,
		"skills/mine/scripts/run.sh": skill, "skills/.quiet one/SKILL.md": skill, "skills/lint/SKILL.md": skill,
		"skills/lint/.trash/seen": skill}
	for rel := range seats {
		put(t, dir, rel, "of "+rel+"\n")
	}
	for _, rel := range slices.Concat(readClaudeSeeded(t).LeftOut, []string{"settings.local.json",
		"plugins/cache/m/p/1/plugin.json", "rm-guard/0a1b2c/rm", "hooks/__pycache__/format.pyc", "skills/mine/__pycache__/x.pyc",
		"skills/repo:lint/SKILL.md", "skills" + heldShared + ".d/0a1b", "skills" + heldShared + ".lock"}) {
		put(t, dir, rel, "{}\n")
	}
	put(t, dir, "skills"+copyLists+"/repo:lint", copyListOf("f SKILL.md", "{}\n"))
	runs := []string{"hooks/format.sh", "skills/mine/scripts/run.sh"}
	for _, rel := range runs {
		if err := os.Chmod(filepath.Join(dir, rel), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	put(t, dir, "sessions/closed/f", "x")
	opened := closeDir(t, filepath.Join(dir, "sessions/closed"))
	got, left := taken(t, r, box)
	opened()
	delete(got, claudeUserAgentStored+"/a/MEMORY.md") // a memory, by its own scope
	for rel, kind := range seats {
		c, ok := got[inFolder(rel)]
		if delete(got, inFolder(rel)); !ok || c.Kind != kind || c.Executable != slices.Contains(runs, rel) {
			t.Errorf("%s came back %v, as %q, executable %v; want it as %q", rel, ok, c.Kind, c.Executable, kind)
		}
	}
	if len(got) != 0 || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v beside the run's own files, want neither", keysOf(got), left)
	}

	mem := &sandbox.HarnessMemory{}
	for rel := range seats {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: inFolder(rel), Content: "of " + rel + "\n",
			Executable: slices.Contains(runs, rel)})
	}
	r, box, dir = folderBox(t)
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	for rel := range seats {
		info, err := os.Stat(filepath.Join(dir, rel))
		if err != nil || readBoxFile(dir, rel) != "of "+rel+"\n" || info.Mode()&0o100 != 0 != slices.Contains(runs, rel) {
			t.Errorf("in the next box %s holds %q (%v)", rel, readBoxFile(dir, rel), err)
		}
	}
	gone := map[string]executorkeep.FileKind{"agents/reviewer.md": config, "skills/lint/SKILL.md": skill, "skills/lint/.trash/seen": skill}
	if err := errors.Join(os.Remove(filepath.Join(dir, "agents/reviewer.md")), os.RemoveAll(filepath.Join(dir, "skills/lint"))); err != nil {
		t.Fatal(err)
	}
	got, left = taken(t, r, box)
	for rel, kind := range gone {
		if c := got[inFolder(rel)]; !c.Removed() || c.Kind != kind {
			t.Errorf("%s, which the run deleted, came back as %+v, want its removal", rel, c)
		}
	}
	if len(got) != len(gone) || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v, want the removals alone", keysOf(got), left)
	}
}

// THE FOLDER'S OWN NAMES ARE THE CLOUD RUNNER'S: everything its session is seeded with is
// the seat's here, but the local settings Claude Code reads in no home, the plugins its
// settings have it fetch, the guard each session writes anew, and what a program fetches or
// makes again; and nothing it leaves out is.
//
// Mutations, each red: drop a name from the scope's own; add one the runner copies; give the
// folder what is its skills' own; let a `*` stand inside one, which find reads past a directory.
func TestTheFoldersOwnNamesAreTheCloudRunners(t *testing.T) {
	t.Parallel()
	seeded := readClaudeSeeded(t)
	row, _ := memoryOf(ClaudeCodeName)
	paths := Paths{Home: "/home/crewlet"}
	apart := []string{"settings.local.json", "plugins", "rm-guard", "node_modules", "notes/venv", "hooks/.git",
		"hooks/__pycache__"}
	seats := func(rel string) bool {
		s, in := row.scopeOf(paths, inFolder(rel))
		return in && s.Folder != nil // a memory below the folder is one by its own scope
	}
	for _, rel := range seeded.LeftOut {
		if seats(rel) {
			t.Errorf("%s would be kept as the seat's, which Claude Code's own cloud runner seeds no session with", rel)
		}
	}
	for _, rel := range seeded.Copied {
		if held := slices.ContainsFunc(apart, func(a string) bool { return within(rel, a) }); seats(rel) == held {
			t.Errorf("%s is the seat's: %v; want %v, as Claude Code's own cloud runner seeds a session with it", rel, held, !held)
		}
	}
	for _, own := range slices.Concat(claudeFolderScope.Folder.Own, claudeSkillsScope.Folder.Own) {
		if name, anywhere := strings.CutPrefix(own, "**/"); strings.Contains(strings.TrimSuffix(name, "*"), "*") ||
			anywhere && strings.Contains(name, "/") {
			t.Errorf("%s is no name find and the engine read alike", own)
		}
	}
}

// A MEMORY KEPT INSIDE THE FOLDER IS THE MEMORY'S ALONE, wherever a setting has it: what the
// box's setup left there goes, as from any memory directory; the run's notes are taken once,
// as notes, also where its harness says it keeps them elsewhere since; a directory beside it
// that a pattern of its name would match is the folder's still; a stored file of the folder's
// that lies there is not written, and stands; and once the setting is gone, the notes it left
// are no file of the box's setup, and cost the folder nothing where they will not go.
//
// Mutations, each red: walk the folder around no other scope's directory; hand find the name
// as a pattern; restore a file whatever scope its place is; list for the setup, revert, clear
// or take without the last launch's places.
func TestAMemoryInsideTheFolderIsTheMemorysAlone(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	const at = "my*notes"
	put(t, dir, "settings.json", `{"autoMemoryDirectory":"~/.claude/`+at+`"}`)
	put(t, dir, at+"/setups.md", "the setup's\n")
	mem := folderOf(map[string]string{at + "/older.md": "a file of the folder's\n", "agents/a.md": "an agent\n"})
	mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a note\n"})
	last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	if got := readBoxFile(dir, at+"/a.md"); got != "a note\n" {
		t.Fatalf("the launch left %q where the setting keeps the memory", got)
	}
	for rel, whose := range map[string]string{"older.md": "a stored file of the folder's", "setups.md": "the setup's file"} {
		if got := readBoxFile(dir, at+"/"+rel); got != "" {
			t.Errorf("after the launch %s stands among the notes: %q", whose, got)
		}
	}
	put(t, dir, at+"/b.md", "the run's note\n")
	put(t, dir, "myXnotes/keep.txt", "beside it\n")
	got, left := taken(t, r, box)
	if note, file := got[cm+"b.md"], got[inFolder("myXnotes/keep.txt")]; len(got) != 2 || note.Kind != executorkeep.FileMemory ||
		file.Kind != executorkeep.FileConfig || !left.Empty() {
		t.Errorf("the take hands back %v and leaves out %+v; want the run's note once, and the file beside it", keysOf(got), left)
	}
	saidAt(t, box, "~/notes/")
	put(t, PathsFor(box).Home, "notes/c.md", "a note elsewhere\n")
	if got, left = taken(t, r, box); !slices.Equal(keysOf(got), []string{inFolder("myXnotes/keep.txt"), cm + "c.md"}) || !left.Empty() {
		t.Errorf("a take where the harness keeps the memory since hands back %v and leaves out %+v; want the note there, "+
			"and none of those in the folder", keysOf(got), left)
	}

	put(t, dir, at+"/locked/d.md", "will not go\n")
	locked := filepath.Join(dir, at, "locked")
	if err := os.Chmod(locked, 0o500); err != nil { //nolint:gosec // a directory nothing can be removed from
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // the test's own directory
	reverted, err := r.RevertSetup(t.Context(), box, last)
	if err = errors.Join(err, os.Remove(PathsFor(box).Stream())); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "settings.json", `{}`)
	launchMemory(t, r, box, folderOf(map[string]string{"agents/next.md": "next\n"}), sandbox.MemorySetup{Made: true, Reverted: reverted})
	if setup := readLaunchRecord(t, box).Setup[claudeFolder]; !slices.Equal(keysOf(setup.Files), []string{inFolder("settings.json")}) {
		t.Errorf("the box's setup left %v, want its settings alone and none of the notes of the last launch's place", keysOf(setup.Files))
	}
	if got := readBoxFile(dir, at+"/a.md"); got != "" {
		t.Errorf("the last launch's place still holds %q", got)
	}
	if got := readBoxFile(dir, "agents/next.md"); got != "next\n" {
		t.Errorf("a last place that will not empty cost the folder its files: the seat's agent holds %q", got)
	}
}

// WHAT OF THE FOLDER A SET CANNOT KEEP IS NAMED AND COSTS NOTHING ELSE: a picture, a file
// past a file's bound, a link and a fetched tree the run left there hold back no note it
// deleted, where the same of a CLAUDE.md does, since a note's text may have gone into it. A
// tree is named once, and one the box's setup left not at all.
//
// Mutations, each red: name one with no mark of its kind; mark the instructions too; walk a
// tree; name a tree the launch found standing.
func TestWhatTheFolderCannotKeepHoldsNoNoteBack(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	put(t, dir, "setups/node_modules/x/index.js", "x\n")
	mem := folderOf(map[string]string{"agents/a.md": "an agent\n"})
	mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a note\n"})
	launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	put(t, dir, "logo.png", "\x89PNG\r\n\x1a\n")
	put(t, dir, "server.log", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
	put(t, dir, "server/index.js", "serve()\n")
	put(t, dir, "server/node_modules/x/index.js", "x\n")
	put(t, dir, "server/node_modules/y/index.js", "y\n")
	link(t, "/etc/passwd", filepath.Join(dir, "users"))
	for _, gone := range []string{"agents/a.md", "projects/" + claudeProjectDir + "/memory/a.md"} {
		if err := os.Remove(filepath.Join(dir, gone)); err != nil {
			t.Fatal(err)
		}
	}
	got, left := taken(t, r, box)
	if want := []string{inFolder("agents/a.md"), cm + "a.md", inFolder("server/index.js")}; !slices.Equal(keysOf(got), want) {
		t.Errorf("the take hands back %v, want %v", keysOf(got), want)
	}
	named := map[string]executorkeep.LeftOutReason{}
	for _, f := range left.Files {
		if named[f.Path] = f.Why; !f.Config || f.Holds() {
			t.Errorf("%s is left out as %+v, which holds back what the run deleted", f.Path, f)
		}
	}
	if want := map[string]executorkeep.LeftOutReason{inFolder("logo.png"): executorkeep.LeftNotText,
		inFolder("server.log"): executorkeep.LeftTooLarge, inFolder("users"): executorkeep.LeftBadPath,
		inFolder("server/node_modules"): executorkeep.LeftNeverCarried}; !maps.Equal(named, want) || left.More != 0 {
		t.Errorf("left out are %v and %d more, want %v", named, left.More, want)
	}
	put(t, dir, "CLAUDE.md", "caf\xe9\n")
	if _, left = taken(t, r, box); !left.HoldRemovals() {
		t.Errorf("a CLAUDE.md that is not text holds nothing back: %+v", left)
	}
}

// A FILE OF THE HARNESS'S CONFIGURATION WITH A SECRET IN IT IS KEPT NOWHERE, never with the
// secret taken out, which would fail in every later run; words a model reads are kept
// without it, as a note is: an instruction file, a subagent's below its header. A script
// that names the variable holds none.
//
// Mutations, each red: keep a configuration file redacted; leave an instruction file out, or
// every subagent; keep one whose header held the secret.
func TestAConfigurationFileWithASecretIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	const secret = "sk-test-handed-to-the-job-0123456789"
	named := "#!/bin/sh\ncurl -H \"Authorization: Bearer $REPORT_TOKEN\" -u \"bot:${REPORT_PASSWORD}\" https://example.com\n" +
		"export API_KEY=\"$(cat \"$HOME/.report-key\")\" PASSWORD=$REPORT_PASSWORD\n"
	put(t, dir, "hooks/named.sh", named)
	put(t, dir, "hooks/handed.sh", "#!/bin/sh\ncurl -H \"X-Key: "+secret+"\" https://example.com\n")
	put(t, dir, "hooks/shaped.sh", "#!/bin/sh\nTOKEN=ghp_"+strings.Repeat("A1b2", 9)+" report\n")
	put(t, dir, "CLAUDE.md", "The report's key is "+secret+".\n")
	const header = "---\nname: report\ndescription: d\nmcpServers:\n  - report:\n      command: report\n      args: [%s]\n---\n"
	agent := fmt.Sprintf(header, "--now") + "Its key is " + secret + ".\n\n---\n"
	put(t, dir, "agents/words.md", agent)
	put(t, dir, "agents/header.md", fmt.Sprintf(header, secret)+"Report.\n")
	put(t, dir, "commands/open.md", "---\ndescription: "+secret+"\n")
	got, left := taken(t, r, box, secret)
	if c := got[inFolder("hooks/named.sh")]; c.Captured == nil || *c.Captured != named {
		t.Errorf("a script naming its variables came back as %+v", c)
	}
	if c := got[inFolder("CLAUDE.md")]; c.Captured == nil || strings.Contains(*c.Captured, secret) ||
		!strings.HasPrefix(*c.Captured, "The report's key is ") {
		t.Errorf("CLAUDE.md came back as %+v, want it without the secret", c)
	}
	if c := got[inFolder("agents/words.md")]; c.Captured == nil || *c.Captured != strings.ReplaceAll(agent, secret, scrubMarker) {
		t.Errorf("a subagent came back as %+v, want its words without the secret", c)
	}
	var want []executorkeep.LeftOut
	for _, rel := range []string{"agents/header.md", "commands/open.md", "hooks/handed.sh", "hooks/shaped.sh"} {
		want = append(want, executorkeep.LeftOut{Path: inFolder(rel), Why: executorkeep.LeftHoldsSecret, Config: true})
	}
	if len(got) != 3 || !slices.Equal(left.Files, want) || left.More != 0 {
		t.Errorf("the take hands back %v and leaves out %+v, want %+v", keysOf(got), left, want)
	}
}

// A CLEAR LEAVES THE FOLDER AS ITS HARNESS WORKS IN IT: what the last run left goes, with
// the directories that held nothing else, and the setup's files, Claude Code's own, an
// empty directory of its and the engine's records of the skills it copies there stay: with
// those gone, a copy would be taken for a person's. A SKILL.MD STRAIGHT IN THE FOLDER is one
// file of the run's, never a skill whose directory goes whole: that is the folder, with the
// sign-in in it, where the setup left none of its own there.
//
// Mutations, each red: remove a SKILL.md's directory in a scope of any kind; remove every
// empty directory; leave the directories it empties; keep what no owner names; take the
// engine's records for a run's.
func TestAClearLeavesTheFolderAsItsHarnessWorksInIt(t *testing.T) {
	t.Parallel()
	for name, setups := range map[string]map[string]string{"nothing of the setup's": {}, "files of the setup's": {
		"CLAUDE.md": "the setup's\n", "agents/team.md": "the setup's agent\n", "settings.json": `{"model":"opus"}`,
		"assets/large.txt": strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1)}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clearLeavesTheFolder(t, setups)
		})
	}
}

// clearLeavesTheFolder holds a launch in a kept box whose setup left setups in the folder to
// what [TestAClearLeavesTheFolderAsItsHarnessWorksInIt] says.
func clearLeavesTheFolder(t *testing.T, setups map[string]string) {
	t.Helper()
	r, box, dir := folderBox(t)
	for rel, content := range setups {
		put(t, dir, rel, content)
	}
	last := launchMemory(t, r, box, folderOf(map[string]string{"agents/mine.md": "mine\n"}), sandbox.MemorySetup{Made: true})
	theirs := map[string]string{".credentials.json": "{}", "projects/" + claudeProjectDir + "/s.jsonl": "{}",
		"sessions/1.json": "{}", "skills/.trash/x/SKILL.md": "x", "plugins/store/p.json": "{}",
		"skills" + copyLists + "/repo:s": copyListOf("f SKILL.md", "x"), "skills" + heldShared + ".d/another-run": "a host\n",
		"skills/repo:s/SKILL.md": "x"}
	for rel, content := range theirs {
		put(t, dir, rel, content)
	}
	if err := os.MkdirAll(filepath.Join(dir, "themes"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "SKILL.md", hermesSkill("loose"))
	put(t, dir, "deep/er/left.txt", "left\n")
	put(t, dir, "agents/left.md", "left\n")
	put(t, dir, "settings.json", `{"env":{"LEFT":"1"}}`)
	put(t, dir, "skills/left/SKILL.md", "left\n")
	put(t, dir, "skills/left/node_modules/x/index.js", "left\n")
	launchMemory(t, r, box, folderOf(map[string]string{"agents/next.md": "next\n"}), sandbox.MemorySetup{From: last})
	for rel, content := range theirs {
		if got := readBoxFile(dir, rel); got != content {
			t.Errorf("Claude Code's own %s holds %q after the launch, want %q", rel, got, content)
		}
	}
	for rel, content := range setups {
		if got := readBoxFile(dir, rel); got != content {
			t.Errorf("the setup's %s holds %d bytes after the launch, want its %d", rel, len(got), len(content))
		}
	}
	for _, rel := range []string{"SKILL.md", "deep", "agents/left.md", "agents/mine.md", "skills/left", "settings.json"} {
		if _, err := os.Lstat(filepath.Join(dir, rel)); !os.IsNotExist(err) && setups[rel] == "" {
			t.Errorf("the launch left the last run's %s (%v)", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "themes")); err != nil {
		t.Errorf("the launch removed an empty directory of Claude Code's: %v", err)
	}
	if got := readBoxFile(dir, "agents/next.md"); got != "next\n" {
		t.Errorf("the seat's stored agent holds %q after the launch", got)
	}
}

// A FOLDER THAT IS A LINK IS LEFT ALONE, wherever it leads and whoever made it, and named:
// Claude Code's sign-in and sessions are behind it. One the run itself moved behind a link
// deletes none of the seat's files in it. THE NOTES BELOW IT ARE CARRIED as ever, where the
// link leads inside the home.
//
// Mutations, each red: judge the folder by where it stands; drop a link of the run's there
// as one at a memory directory; take what is behind it; leave the notes out with it.
func TestAFolderThatIsALinkIsLeftAloneAndItsNotesAreNot(t *testing.T) {
	t.Parallel()
	for _, who := range []string{"the setup", "the last run", "the run"} {
		t.Run(who, func(t *testing.T) {
			t.Parallel()
			r, box, dir := folderBox(t)
			mem := folderOf(map[string]string{"agents/mine.md": "mine\n"})
			mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a note\n"})
			src := sandbox.MemorySetup{Made: true}
			theirs := filepath.Join(PathsFor(box).Home, "dotfiles/claude")
			if who == "the last run" {
				last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, src)
				reverted, err := r.RevertSetup(t.Context(), box, last)
				if err != nil {
					t.Fatal(err)
				}
				src.Reverted = reverted
			}
			var agents map[string]string
			moves := func() {
				if err := errors.Join(os.MkdirAll(filepath.Dir(theirs), 0o700), os.MkdirAll(dir, 0o700), os.Rename(dir, theirs)); err != nil {
					t.Fatal(err)
				}
				link(t, "dotfiles/claude", dir)
				put(t, theirs, "agents/theirs.md", "theirs\n")
				agents = treeOf(t, filepath.Join(theirs, "agents"))
			}
			if who != "the run" {
				moves()
			}
			last := launchMemory(t, r, box, mem, src)
			if who == "the run" {
				moves()
			}
			if got := readBoxFile(dir, "projects/"+claudeProjectDir+"/memory/a.md"); got != "a note\n" {
				t.Errorf("behind the link the seat's note holds %q", got)
			}
			put(t, dir, "projects/"+claudeProjectDir+"/memory/b.md", "the run's\n")
			got, left := taken(t, r, box)
			want := executorkeep.LeftOut{Path: claudeFolder, Why: executorkeep.LeftPlaceUnusable, Config: true}
			if !slices.Equal(keysOf(got), []string{cm + "b.md"}) || !slices.Equal(left.Files, []executorkeep.LeftOut{want}) {
				t.Errorf("the take hands back %v and leaves out %+v, want the run's note and the folder named", keysOf(got), left)
			}
			if _, err := r.RevertSetup(t.Context(), box, last); err != nil {
				t.Errorf("the box is not taken again: %v", err)
			}
			leads(t, "after a launch, a take and a revert", dir, "dotfiles/claude")
			if tree := treeOf(t, filepath.Join(theirs, "agents")); !maps.Equal(tree, agents) {
				t.Errorf("behind the link the folder's agents are %v, want %v", tree, agents)
			}
		})
	}
}

// A FOLDER PAST WHAT A LISTING READS COSTS NOTHING BUT ITSELF, Claude Code's own or its skills':
// where the setup's is, it is left alone and named, the notes are kept as ever and the box is
// taken again. WHERE THE LAST RUN FILLED IT, no launch fails by it, but the box is not taken
// again, since what a revert cannot list it cannot empty.
//
// Mutations, each red: call such a setup unknown; fail the launch; take the box again.
func TestAFolderPastAListingCostsItselfAlone(t *testing.T) {
	t.Parallel()
	for at, stored := range map[string]string{"": "agents/mine.md", "skills": "skills/mine/SKILL.md"} {
		mem := folderOf(map[string]string{stored: "mine\n"})
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a note\n"})
		folder := inFolder(at)
		unknown := executorkeep.LeftOut{Path: folder, Why: executorkeep.LeftSetupUnknown, Config: at == ""}
		keepsTheNotes := func(t *testing.T, r *Runner, box sandbox.Sandbox, dir string) {
			t.Helper()
			if note, file := readBoxFile(dir, "projects/"+claudeProjectDir+"/memory/a.md"), readBoxFile(dir, stored); note != "a note\n" || file != "" {
				t.Errorf("the launch restored the note as %q and %s as %q, want the note alone", note, stored, file)
			}
			put(t, dir, "projects/"+claudeProjectDir+"/memory/b.md", "the run's\n")
			if got, left := taken(t, r, box); !slices.Equal(keysOf(got), []string{cm + "b.md"}) ||
				!slices.Equal(left.Files, []executorkeep.LeftOut{unknown}) {
				t.Errorf("the take hands back %v and leaves out %+v, want the run's note and the folder named", keysOf(got), left)
			}
		}
		t.Run(folder+", the setup's", func(t *testing.T) {
			t.Parallel()
			r, box, dir := folderBox(t)
			fillMemory(t, filepath.Join(dir, at, "assets"), 9)
			last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			keepsTheNotes(t, r, box, dir)
			reverted, err := r.RevertSetup(t.Context(), box, last)
			if err != nil || !slices.Equal(reverted.Unseen, []string{folder}) || len(reverted.Lost) != 0 {
				t.Fatalf("the revert answers %+v (%v), want the folder unseen and nothing lost", reverted, err)
			}
			launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true, Reverted: reverted})
			if readBoxFile(dir, stored) != "" || readBoxFile(dir, filepath.Join(at, "assets/ref-8.md")) == "" {
				t.Error("the next launch in the kept box did not leave the folder alone")
			}
		})
		t.Run(folder+", a run's", func(t *testing.T) {
			t.Parallel()
			r, box, dir := folderBox(t)
			last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			many := filepath.Join(dir, at, "many")
			if err := os.MkdirAll(many, 0o700); err != nil {
				t.Fatal(err)
			}
			for i := range memoryListingMaxFiles + 1 {
				if err := os.WriteFile(filepath.Join(many, strconv.Itoa(i)), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.RevertSetup(t.Context(), box, last); !errors.Is(err, sandbox.ErrSetupUnknown) {
				t.Errorf("the revert of a folder it could not empty answers %v, want %v", err, sandbox.ErrSetupUnknown)
			}
			launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
			keepsTheNotes(t, r, box, dir)
		})
	}
}

// A STORED FILE NO LAUNCH CAN WRITE FAILS NONE, and stands: one whose path is a directory of
// another stored file or of a file the setup left, one below a file the setup left, and one
// where a directory stands that no listing names, the setup's fetched tree in it. Each other
// file is restored, and the take calls none of them deleted.
//
// Mutations, each red: write at a path other files lie below; below a file that stands; at
// a directory that stands.
func TestAStoredFileNoLaunchCanWriteFailsNone(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	put(t, dir, "setups/file.txt", "the setup's\n")
	put(t, dir, "tools", "the setup's file\n")
	put(t, dir, "fetched/node_modules/x/index.js", "x\n")
	stored := folderOf(map[string]string{"both": "a file\n", "both/below.txt": "below it\n", "setups": "a file\n",
		"tools/mine.sh": "mine\n", "fetched": "a file\n", "agents/a.md": "an agent\n"})
	stored.Files = append(stored.Files, sandbox.HarnessMemoryFile{Path: cm + "b", Content: "a note\n"},
		sandbox.HarnessMemoryFile{Path: cm + "b/c.md", Content: "a note below it\n"})
	launchMemory(t, r, box, stored, sandbox.MemorySetup{Made: true})
	for rel, want := range map[string]string{"both/below.txt": "below it\n", "setups/file.txt": "the setup's\n",
		"tools": "the setup's file\n", "agents/a.md": "an agent\n", "projects/" + claudeProjectDir + "/memory/b/c.md": "a note below it\n"} {
		if got := readBoxFile(dir, rel); got != want {
			t.Errorf("after the launch %s holds %q, want %q", rel, got, want)
		}
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a take of an untouched box hands back %v and leaves out %+v, want neither", keysOf(got), left)
	}
}

// A FOLDER AROUND OTHERS COMES AFTER EACH OF THEM: a path is the first scope's that holds it, so
// one before another would take the other's files. And every folder is shared, a directory, and
// placed nowhere else.
//
// Mutation: put it first in its row.
func TestAScopeAroundOthersComesLast(t *testing.T) {
	t.Parallel()
	around := 0
	for name, row := range harnessMemory {
		for i, s := range row.Scopes {
			if s.Folder == nil {
				if s.Around {
					t.Errorf("%s's scope %s is around others and no folder", name, s.stored())
				}
				continue
			}
			if !s.Shared || s.placed() || s.File {
				t.Errorf("%s's folder %s is not a shared directory where its harness is told: %+v", name, s.stored(), s)
			}
			if !s.Around {
				continue
			}
			around++
			for _, later := range row.Scopes[i+1:] {
				if within(later.at(), s.at()) || later.placed() {
					t.Errorf("%s's folder %s comes before %s, which may lie in it", name, s.stored(), later.stored())
				}
			}
		}
	}
	if around == 0 {
		t.Fatal("no row has a folder around others: the sweep reads nothing")
	}
}
