package executor

import (
	"bufio"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// claudeMemoryCase is one case of testdata/claudememorydir/measured.jsonl:
// a launch's environment beyond the run's pins, and any pin it unset, its
// settings files, its start directory and the checkout above it, and the
// directory Claude Code's init line named (nil where it named none).
type claudeMemoryCase struct {
	Case    string            `json:"case"`
	Release string            `json:"release"`
	Home    string            `json:"home"`
	Start   string            `json:"start"`
	GitRoot string            `json:"git_root"`
	Env     map[string]string `json:"env"`
	Unset   []string          `json:"unset"`
	Files   map[string]string `json:"files"`
	Auto    *string           `json:"auto"`
	Agent   []string          `json:"agent_dirs"`
}

// facts is c as a launch reads it, under the run's pins.
func (c claudeMemoryCase) facts() memoryFacts {
	f := memoryFacts{Paths: Paths{Home: c.Home}, Realpath: c.Start, GitRoot: c.GitRoot, Release: c.Release,
		Env: map[string]string{"HOME": c.Home, claudeConfigDirName: c.Home + "/.claude",
			claudeProjectDirName: claudeProjectDir}, Settings: map[string][]byte{}}
	for k, v := range c.Env {
		f.Env[k] = v
	}
	for _, k := range c.Unset {
		delete(f.Env, k)
	}
	for p, raw := range c.Files {
		f.Settings[p] = []byte(raw)
	}
	return f
}

// claudeMemoryCases reads the measured cases.
func claudeMemoryCases(t *testing.T) []claudeMemoryCase {
	t.Helper()
	file, err := os.Open("testdata/claudememorydir/measured.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var out []claudeMemoryCase
	sc := bufio.NewScanner(file)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if line := sc.Text(); line != "" && !strings.HasPrefix(line, "#") {
			var c claudeMemoryCase
			if err := json.Unmarshal([]byte(line), &c); err != nil {
				t.Fatalf("measured case %q: %v", line, err)
			}
			out = append(out, c)
		}
	}
	if err := sc.Err(); err != nil || len(out) == 0 {
		t.Fatalf("read %d measured cases: %v", len(out), err)
	}
	return out
}

// CLAUDE CODE'S MEMORY IS PLACED WHERE IT SAID IT WAS, in every measured case:
// the auto memory where its init line said (the absolute override; the first
// source setting autoMemoryDirectory, managed (a later drop-in first), local,
// project, home, a null or another type passed over and an invalid string
// deciding the default; the default under the remote or configuration
// directory, keyed or named by the pinned name; `env` from the managed and home
// settings only), and each agent memory where a subagent was told it is.
//
// Mutations, each red: reorder the override or the sources or the drop-ins;
// pass an invalid value or stop at a null; `~/` in the override; key past the
// checkout; the pinned name under the remote; a refused name; the start's
// `env`; no hash cut; the local agent memory under the start with a remote.
func TestClaudesMemoryIsWhereEveryMeasuredCaseSaidItWas(t *testing.T) {
	t.Parallel()
	agents := map[string]string{"agent_user": claudeUserAgentStored, "agent_project": claudeProjectAgentStored,
		"agent_local": claudeLocalAgentStored}
	placedAgents := 0
	for _, c := range claudeMemoryCases(t) {
		if c.Auto == nil {
			continue // memory off: no directory to place
		}
		want := strings.TrimSuffix(*c.Auto, "/")
		if rest, ok := strings.CutPrefix(want, "~/"); ok {
			want = path.Join(c.Home, rest)
		}
		if got, _ := claudeAutoMemoryDir(c.facts()); got != want {
			t.Errorf("%s (%s): placed at %s, Claude Code said %s", c.Case, c.Release, got, want)
		}
		for _, told := range c.Agent {
			scope := ""
			for prefix, dir := range agents {
				if strings.HasPrefix(c.Case, prefix) {
					scope = dir
				}
			}
			at := slices.IndexFunc(claudeMemoryScopes, func(s memoryScope) bool { return s.Dir == scope })
			if at < 0 {
				t.Fatalf("%s: no agent scope for the case", c.Case)
			}
			placedAgents++
			if got, want := claudeMemoryScopes[at].Place(c.facts()).Abs, path.Dir(strings.TrimSuffix(told, "/")); got != want {
				t.Errorf("%s: agent memory placed at %s, its subagent was told %s", c.Case, got, want)
			}
		}
	}
	if placedAgents < 3 {
		t.Errorf("held %d agent memories to a measured place", placedAgents)
	}
}

// A CLAUDE CODE MEMORY DIRECTORY AT OR AROUND THE HARNESS'S OWN FILES IS NEVER
// CARRIED, nor one outside the home, holding the workspace or in the start
// directory's checkout: each is left out for its reason, so no take carries
// the configuration, sessions, credentials or a repository's files as the
// seat's memory. One beside them under the configuration directory is placed.
//
// Mutations, each red: drop a harness file from the refusals; refuse a
// directory lying in the configuration directory; let one lie in a carried
// file; skip the checkout or the home test.
func TestAClaudeMemoryDirectoryAroundTheHarnessesOwnFilesIsNeverCarried(t *testing.T) {
	t.Parallel()
	home := "/home/crewlet"
	for _, c := range []struct {
		dir, gitRoot string
		place        string
		left         executorkeep.LeftOutReason
	}{
		{dir: home + "/.claude/projects/crewlet/memory", place: claudeAutoMemoryStored},
		{dir: home + "/.claude/projects/crewlet/notes", place: ".claude/projects/crewlet/notes"},
		{dir: home + "/notes", place: "notes"},
		{dir: home + "/workspace/notes", place: "workspace/notes"},
		{dir: home, left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude/projects", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude/projects/crewlet", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude.json", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/" + workDirName, left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/" + workDirName + "/x", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude/skills", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude/agents/notes", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/.claude/notes", place: ".claude/notes"},
		{dir: home + "/workspace/.claude", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/workspace/.claude/rules/notes", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/workspace/.claude/skills", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/workspace/AGENTS.md", left: executorkeep.LeftHoldsHarnessFiles},
		{dir: home + "/workspace/.claude/notes", place: "workspace/.claude/notes"},
		{dir: home + "/workspace", left: executorkeep.LeftInCheckout},
		{dir: home + "/workspace/repo/notes", gitRoot: home + "/workspace/repo", left: executorkeep.LeftInCheckout},
		{dir: home + "/notes", gitRoot: home, place: "notes"},
		{dir: "/srv/memory", left: executorkeep.LeftOutsideHome},
		{dir: home + "-other/memory", left: executorkeep.LeftOutsideHome},
	} {
		f := memoryFacts{Paths: Paths{Home: home}, Realpath: home + "/workspace", GitRoot: c.gitRoot,
			Release: "2.1.330", Env: map[string]string{"HOME": home, claudeConfigDirName: home + "/.claude",
				claudeMemoryOverride: c.dir}}
		places, left := harnessMemory[ClaudeCodeName].memoryPlaces(f)
		if got := places[claudeAutoMemoryStored]; got != c.place || left[claudeAutoMemoryStored] != c.left {
			t.Errorf("auto memory at %s: placed %q, left %q; want %q, %q", c.dir, got,
				left[claudeAutoMemoryStored], c.place, c.left)
		}
	}
}

// EVERY DIRECTORY HOLDING ONE OF CLAUDE CODE'S OWN FILES IS REFUSED, the home
// and each directory above the file: a scope there would carry the file as
// the seat's memory, and its clear would empty it. claudeRefuses checks only
// that a directory is or lies in a file, so this holds for a listed file that
// lies in .claude or in the home itself, and no other.
//
// Mutation: list a file under another directory of the home; red.
func TestEveryDirectoryHoldingAClaudeHarnessFileIsRefused(t *testing.T) {
	t.Parallel()
	for _, f := range claudeHarnessFiles {
		for dir := path.Dir(f); ; dir = path.Dir(dir) {
			at := dir
			if at == "." {
				at = "" // the home
			}
			if claudeRefuses(at) == "" {
				t.Errorf("a memory directory at %q holds %s and is not refused", at, f)
			}
			if dir == "." {
				break
			}
		}
	}
}

// TWO SCOPES NEVER SHARE A DIRECTORY: Claude Code's auto memory moved onto its
// agent memory keeps the first scope of the row and leaves the other out, so
// no file is restored or taken twice.
//
// Mutation: skip settle's overlap test, and both scopes place one directory.
func TestTwoClaudeMemoryScopesNeverShareADirectory(t *testing.T) {
	t.Parallel()
	home := "/home/crewlet"
	f := memoryFacts{Paths: Paths{Home: home}, Realpath: home + "/workspace", Release: "2.1.330",
		Env: map[string]string{"HOME": home, claudeConfigDirName: home + "/.claude",
			claudeMemoryOverride: home + "/" + claudeUserAgentStored}}
	places, left := harnessMemory[ClaudeCodeName].memoryPlaces(f)
	if places[claudeAutoMemoryStored] != claudeUserAgentStored || places[claudeUserAgentStored] != "" ||
		left[claudeUserAgentStored] != executorkeep.LeftHoldsHarnessFiles {
		t.Errorf("placed %v, left %v: want the auto memory alone at %s", places, left, claudeUserAgentStored)
	}
}

// A RECORDED PLACE IS HELD AS A LAUNCH'S OWN IS: the box's record is the box's
// to rewrite, so a place it names at the harness's files or outside its scope's
// rule is left out for its reason, a placed scope it names nothing for keeps the
// reason it recorded, and a reason this build does not know reads as unkeyed.
//
// Mutation: take a recorded place unchecked, and the configuration directory
// is emptied by the next clear and carried by the take.
func TestARecordedMemoryPlaceIsHeldAsALaunchsOwn(t *testing.T) {
	t.Parallel()
	row := harnessMemory[ClaudeCodeName]
	places, left := row.recordedPlaces(map[string]string{claudeAutoMemoryStored: ".claude",
		claudeUserAgentStored: "../elsewhere", claudeProjectAgentStored: claudeProjectAgentStored},
		map[string]executorkeep.LeftOutReason{claudeLocalAgentStored: "a-newer-reason"})
	want := map[string]executorkeep.LeftOutReason{claudeAutoMemoryStored: executorkeep.LeftHoldsHarnessFiles,
		claudeUserAgentStored: executorkeep.LeftBadPath, claudeLocalAgentStored: executorkeep.LeftUnkeyed}
	if len(places) != 1 || places[claudeProjectAgentStored] != claudeProjectAgentStored {
		t.Errorf("held places %v, want the project agent memory's alone", places)
	}
	for dir, why := range want {
		if left[dir] != why {
			t.Errorf("recorded scope %s left %q, want %q", dir, left[dir], why)
		}
	}

	grok := harnessMemory[GrokName]
	if places, left := grok.recordedPlaces(map[string]string{"workspaces": "workspaces/a/b"}, nil); len(places) != 0 ||
		left["workspaces"] != executorkeep.LeftBadPath {
		t.Errorf("a keyed scope's recorded place two names deep held as %v, left %v", places, left)
	}
}

// AN AGENT'S MEMORY INDEX IS MERGED AS AN INDEX: a Formats glob names each
// agent's MEMORY.md, one name deep, and nothing else.
//
// Mutation: match the glob's names against a path of another depth.
func TestAClaudeAgentsMemoryIndexIsMergedAsAnIndex(t *testing.T) {
	t.Parallel()
	row := harnessMemory[ClaudeCodeName]
	index := executorkeep.ClaudeMemoryIndex.Name()
	for p, want := range map[string]string{
		claudeAutoMemoryStored + "/MEMORY.md":            index,
		claudeUserAgentStored + "/reviewer/MEMORY.md":    index,
		claudeProjectAgentStored + "/reviewer/MEMORY.md": index,
		claudeLocalAgentStored + "/reviewer/MEMORY.md":   index,
		claudeUserAgentStored + "/reviewer/notes.md":     executorkeep.WholeFile.Name(),
		claudeUserAgentStored + "/a/b/MEMORY.md":         executorkeep.WholeFile.Name(),
		claudeUserAgentStored + "/MEMORY.md":             executorkeep.WholeFile.Name(),
	} {
		if got := row.formatOf(p); got != want {
			t.Errorf("%s merged as %q, want %q", p, got, want)
		}
	}
}

// launchClaudeMemory clears and restores mem in box, as a launch does, the
// last run's stream read first, and answers the record's digest.
func launchClaudeMemory(t *testing.T, r *Runner, box sandbox.Sandbox, mem *sandbox.HarnessMemory) string {
	t.Helper()
	ctx, paths := t.Context(), PathsFor(box)
	stated, err := r.lastStated(ctx, box, paths)
	if err != nil {
		t.Fatalf("lastStated: %v", err)
	}
	req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	if raw, err := os.ReadFile(paths.memoryLaunchRecord()); err == nil {
		req.MemorySetup = sandbox.MemorySetup{From: memoryLaunchDigest(raw)} // A LATER JOB OF THE BOX
	}
	cleared, err := r.clearMemory(ctx, box, paths, req, stated)
	if err != nil {
		t.Fatalf("clearMemory: %v", err)
	}
	digest, err := r.restoreMemory(ctx, box, paths, req, cleared)
	if err != nil {
		t.Fatalf("restoreMemory: %v", err)
	}
	return digest
}

// readBoxFile is the file at rel under dir, "" where there is none.
func readBoxFile(dir, rel string) string {
	raw, _ := os.ReadFile(filepath.Join(dir, rel))
	return string(raw)
}

// A SEAT'S CLAUDE CODE MEMORY FOLLOWS IT WHERE THE BOX'S SETTING KEEPS IT: a
// home setting moving the auto memory has the launch restore it there, name it
// to the run's script and take it from there, by the paths the set keeps it at
// in every box; the agent memories, the user's and the start directory's,
// restore where Claude Code reads them.
//
// Mutations, each red: restore at the stored directory; announce nothing; list
// the scope where the set keeps it.
func TestASeatsClaudeMemoryFollowsItWhereTheBoxsSettingKeepsIt(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	ctx, paths := t.Context(), PathsFor(box)
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/notes"}`)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: cm + claudeMemoryIndex, Content: "- [A](a.md) — a\n"},
		{Path: cm + "a.md", Content: "a\n"},
		{Path: claudeUserAgentStored + "/reviewer/" + claudeMemoryIndex, Content: "- [R](r.md) — r\n"},
		{Path: claudeProjectAgentStored + "/reviewer/p.md", Content: "p\n"},
	}}
	launchClaudeMemory(t, r, box, mem)
	for rel, want := range map[string]string{"notes/a.md": "a\n", claudeAutoMemoryStored + "/a.md": "",
		claudeUserAgentStored + "/reviewer/" + claudeMemoryIndex: "- [R](r.md) — r\n",
		claudeProjectAgentStored + "/reviewer/p.md":              "p\n"} {
		if got := readBoxFile(paths.Home, rel); got != want {
			t.Errorf("the box holds %q at %s, want %q", got, rel, want)
		}
	}
	if got := readBoxFile("/", paths.memoryAnnounced()); got != paths.Home+"/notes\n" {
		t.Errorf("the run's script is told the memory lies at %q, want the setting's", got)
	}
	put(t, paths.Home, "notes/a.md", "a, edited\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := changesByPath(take)[cm+"a.md"]; !ok || c.Base == nil || *c.Captured != "a, edited\n" {
		t.Errorf("the edit where the setting keeps the memory came back as %+v (all: %+v)", c, take)
	}
}

// A CLAUDE CODE MEMORY A SETTING MOVED BETWEEN LAUNCHES IS RESTORED WHERE IT
// NOW LIES, and the next clear empties it where the last launch kept it as
// well as where this one does: neither copy is left to be taken as the seat's.
// One a setting keeps outside the home is neither restored nor taken, and is
// named so; the script is still told where it lies.
//
// Mutations, each red: empty only this launch's place, or only the last's;
// restore a scope placed outside the home.
func TestAClaudeMemoryMovedBetweenLaunchesIsEmptiedWhereItWas(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	ctx, paths := t.Context(), PathsFor(box)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: cm + "a.md", Content: "a\n"}}}
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/notes"}`)
	launchClaudeMemory(t, r, box, mem)
	put(t, paths.Home, "elsewhere/stale.md", "an earlier job's\n")
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/elsewhere"}`)
	launchClaudeMemory(t, r, box, mem)
	for rel, want := range map[string]string{"notes/a.md": "", "elsewhere/a.md": "a\n", "elsewhere/stale.md": ""} {
		if got := readBoxFile(paths.Home, rel); got != want {
			t.Errorf("after the move the box holds %q at %s, want %q", got, rel, want)
		}
	}

	outside := t.TempDir()
	put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"`+outside+`"}`)
	launchClaudeMemory(t, r, box, mem)
	put(t, outside, "b.md", "b\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	switch {
	case err != nil:
		t.Fatal(err)
	case readBoxFile(outside, "a.md") != "" || len(take.Changes) != 0:
		t.Errorf("a scope outside the home was restored or taken: %+v", take)
	case leftByPath(take)[claudeAutoMemoryStored] != executorkeep.LeftOutsideHome:
		t.Errorf("the scope outside the home is named %v, want %q", take.LeftOut, executorkeep.LeftOutsideHome)
	case readBoxFile("/", paths.memoryAnnounced()) != outside+"\n":
		t.Errorf("the run's script is not told the memory lies outside the home")
	}
}

// A CLAUDE CODE TAKE HOLDS ITS PLACE TO WHERE THE HARNESS SAID IT KEPT ITS
// MEMORY, its stream's init line as Claude Code prints it (absolute, a slash
// at its end; `~/` too): outside the home, the scope is left out, the stored
// copy standing, and so again after a relaunch. A line naming no memory
// (memory off) names nothing; no line names the scope unchecked and takes it
// where the launch placed it. A place elsewhere under the home is
// [TestABoxsFirstRunAtAStatedPlaceAddsAndLosesNothing]'s.
//
// Mutations, each red: skip the check; compare the printed form uncleaned;
// take a scope outside the home; name an unchecked take nothing.
func TestAClaudeTakeHoldsItsPlaceToWhereTheHarnessSaidItKeptIt(t *testing.T) {
	t.Parallel()
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: cm + "a.md", Content: "a\n"},
		{Path: cm + "b.md", Content: "b\n"}}}
	init := func(auto string) string { return claudeInitLine + `"memory_paths":{"auto":"` + auto + `"}}` + "\n" }
	for _, c := range []struct {
		name    string
		stream  func(home string) string
		left    executorkeep.LeftOutReason
		changes []string // each change's path, and "-" before a removal's
	}{
		{name: "moved outside the home", stream: func(string) string { return init("/srv/memory/") },
			left: executorkeep.LeftOutsideHome},
		{name: "where the launch placed it",
			stream:  func(h string) string { return init(h + "/.claude/projects/crewlet/memory/") },
			changes: []string{"-" + cm + "b.md"}},
		{name: "where the launch placed it, from the home",
			stream:  func(string) string { return init("~/.claude/projects/crewlet/memory/") },
			changes: []string{"-" + cm + "b.md"}},
		{name: "memory off", stream: func(string) string { return claudeInitLine + `"cwd":"/w"}` + "\n" },
			changes: []string{"-" + cm + "b.md"}},
		{name: "no init line", stream: func(string) string { return `{"type":"assistant"}` + "\n" },
			left: executorkeep.LeftPlaceUnchecked, changes: []string{"-" + cm + "b.md"}},
		{name: "a harness that printed nothing, beside the run's own lines", stream: func(string) string {
			return `{"type":"crewlet.claude_plugins","on":[]}` + "\n\n" + `{"type":"crewlet.claude_unreviewed","why":"release"}` + "\n"
		}, changes: []string{"-" + cm + "b.md"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			paths := PathsFor(box)
			for _, round := range []string{"first", "relaunched"} {
				launchClaudeMemory(t, r, box, mem)
				if err := os.Remove(filepath.Join(dir, "b.md")); err != nil {
					t.Fatal(err)
				}
				put(t, paths.Home, "moved/a.md", "a, as another box had it\n")
				put(t, paths.Home, "moved/b.md", "b, which a person deleted\n")
				put(t, paths.Home, "moved/n.md", "new\n")
				if err := box.WriteFile(t.Context(), paths.Stream(), []byte(c.stream(paths.Home))); err != nil {
					t.Fatal(err)
				}
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, ch := range take.Changes {
					if ch.Removed() {
						got = append(got, "-"+ch.Path)
					} else {
						got = append(got, ch.Path)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, c.changes) || leftByPath(take)[claudeAutoMemoryStored] != c.left {
					t.Errorf("%s take: took %v, left %v; want %v and the scope %q", round, got, take.LeftOut,
						c.changes, c.left)
				}
			}
		})
	}
}

// A CLAUDE CODE MEMORY ITS HARNESS KEPT INSIDE ANOTHER CARRIED SCOPE IS CARRIED
// BY NEITHER: the auto memory, said kept in the home's agent memory, would
// otherwise be taken as that scope's files under its name. Both are named
// holding harness files. Mutation, red: skip the overlap check, and the agent
// memory takes the auto memory's file.
func TestAClaudeMemoryKeptInsideAnotherScopeIsCarriedByNeither(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: cm + "a.md", Content: "a\n"}, {Path: claudeUserAgentStored + "/r/MEMORY.md", Content: "r\n"}}})
	put(t, paths.Home, ".claude/agent-memory/auto/x.md", "the auto memory's\n")
	stream := claudeInitLine + `"memory_paths":{"auto":"` + paths.Home + `/.claude/agent-memory/auto/"}}` + "\n"
	if err := box.WriteFile(t.Context(), paths.Stream(), []byte(stream)); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range take.Changes {
		t.Errorf("the take carried %s", ch.Path)
	}
	left := leftByPath(take)
	for _, scope := range []string{claudeAutoMemoryStored, claudeUserAgentStored} {
		if left[scope] != executorkeep.LeftHoldsHarnessFiles {
			t.Errorf("%s is left out %q; want %q", scope, left[scope], executorkeep.LeftHoldsHarnessFiles)
		}
	}
}

// A LAUNCH READS WHAT IT PLACES MEMORY BY AS THE RUN'S HARNESS STARTS: the
// realpath of the start directory and the checkout holding it, the release's
// first line, each variable the run's environment sets (an empty one too,
// which a harness reads as set), and each settings file, a glob's every match
// and a file under the start directory by its realpath; a missing one is none.
//
// Mutations, each red: read the variables without the request's environment;
// quote a glob; read a start file under the path as written.
func TestALaunchReadsWhatItPlacesMemoryByAsTheHarnessStarts(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	put(t, paths.Home, "managed.d/10-a.json", `{"a":1}`)
	put(t, paths.Home, "managed.d/20-b.json", `{"b":2}`)
	put(t, paths.Home, "repo/.git/HEAD", "ref: refs/heads/main\n")
	put(t, paths.Home, "repo/sub/.claude/settings.json", `{"s":3}`)
	writeHostProgram(t, filepath.Join(paths.BinDir(), "fake-version"),
		[]byte("#!/bin/sh\nprintf '9.8.7 (Fake)\\nsecond line\\n'\n"), 0o700)
	if err := os.Symlink("repo/sub", filepath.Join(paths.Home, "start")); err != nil { // the start, by a link
		t.Fatal(err)
	}
	row := memoryStore{StartsIn: func(p Paths) string { return p.Home + "/start" },
		Reads: &memoryReads{Version: "fake-version", Env: []string{"SET_HERE", "SET_EMPTY", "NOT_SET"},
			Settings: func(p Paths) []memorySettingsFile {
				return []memorySettingsFile{{Path: p.Home + "/managed.d/*.json"},
					{Path: ".claude/settings.json", InStart: true}, {Path: p.Home + "/missing.json"}}
			}}}
	env := map[string]string{"SET_HERE": "a value", "SET_EMPTY": ""}
	f, err := readMemoryFacts(t.Context(), box, paths, row, env, "")
	if err != nil {
		t.Fatal(err)
	}
	start := f.Realpath
	want := map[string][]byte{paths.Home + "/managed.d/10-a.json": []byte(`{"a":1}`),
		paths.Home + "/managed.d/20-b.json": []byte(`{"b":2}`), start + "/.claude/settings.json": []byte(`{"s":3}`)}
	switch {
	case !strings.HasSuffix(start, "/repo/sub") || f.GitRoot != strings.TrimSuffix(start, "/sub"):
		t.Errorf("start %q in checkout %q, want repo/sub in repo", start, f.GitRoot)
	case f.Release != "9.8.7":
		t.Errorf("release read as %q", f.Release)
	case len(f.Env) != 2 || f.Env["SET_HERE"] != "a value" || f.Env["SET_EMPTY"] != "":
		t.Errorf("variables read as %v", f.Env)
	case len(f.Settings) != len(want):
		t.Errorf("settings read %v, want %v", f.Settings, want)
	}
	for p, raw := range want {
		if string(f.Settings[p]) != string(raw) {
			t.Errorf("settings %s read as %q, want %q", p, f.Settings[p], raw)
		}
	}
}

// A SETTINGS FILE LARGER THAN A COMMAND'S OUTPUT HOLDS IS READ WHOLE, and costs the launch none of what it
// reads beside it: a run may leave one of a thousand rules, and the next launch in its box reads it before
// anything there is cleared.
//
// Mutation: print the files with the launch's other facts, and no start directory is read.
func TestALaunchReadsSettingsPastACommandsOutput(t *testing.T) {
	t.Parallel()
	r, box, dir := folderBox(t)
	paths := PathsFor(box)
	const start = sandbox.WorkspaceSubdir + "/.claude/settings.json"
	rules := `{"permissions":{"allow":["Bash(` + strings.Repeat("a", 600<<10) + `)"]}}`
	put(t, dir, "settings.json", rules)
	put(t, paths.Home, start, rules)
	row, _ := memoryOf(ClaudeCodeName)
	f, err := r.memoryFacts(t.Context(), box, paths, row, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{paths.ClaudeConfigDir() + "/settings.json", f.Realpath + "/.claude/settings.json"} {
		if string(f.Settings[p]) != rules {
			t.Errorf("%s is read as %d bytes, want its %d", p, len(f.Settings[p]), len(rules))
		}
	}
}

// A COPY OF THE SETTINGS FILES THAT IS GONE OR CUT SHORT IS NO BOX WITHOUT SETTINGS: a launch that took it
// for one would place its notes, and judge the seat's settings, by files it never read.
//
// Mutations, each red: read a copy that ends without its mark as whole, an empty one alone or any.
func TestACopyOfTheSettingsCutShortIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, staged string
		want         map[string]string // nil where the copy is refused
	}{
		{"no file stands", ".", map[string]string{}},
		{"two files, one empty", "/a.json\x00{}\x00/b.json\x00\x00.", map[string]string{"/a.json": "{}", "/b.json": ""}},
		{"one that says a full stop", "/a.json\x00.\x00.", map[string]string{"/a.json": "."}},
		{"gone", "", nil},
		{"cut after a file", "/a.json\x00{}\x00", nil},
		{"cut in a file", "/a.json\x00{", nil},
		{"cut in a name", "/a.js", nil},
	} {
		files, err := parseMemorySettings([]byte(tc.staged))
		if (err != nil) != (tc.want == nil) || len(files) != len(tc.want) {
			t.Errorf("%s: read as %q, %v; want %q", tc.name, files, err, tc.want)
			continue
		}
		for p, want := range tc.want {
			if string(files[p]) != want {
				t.Errorf("%s: %s is read as %q, want %q", tc.name, p, files[p], want)
			}
		}
	}
}
