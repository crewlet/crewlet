package executor

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// placedAt is a seat's set of Claude Code memory whose harness last said it
// kept the auto memory at place, under the box's home.
func placedAt(place string, files ...sandbox.HarnessMemoryFile) *sandbox.HarnessMemory {
	return &sandbox.HarnessMemory{Placed: map[string]string{claudeAutoMemoryStored: place}, Files: files}
}

// saidAt writes the run's stream as Claude Code's init line naming auto, the
// memory's directory as the harness prints it.
func saidAt(t *testing.T, box sandbox.Sandbox, auto string) {
	t.Helper()
	line := claudeInitLine + `"memory_paths":{"auto":"` + auto + `"}}` + "\n"
	if err := box.WriteFile(t.Context(), PathsFor(box).Stream(), []byte(line)); err != nil {
		t.Fatal(err)
	}
}

// takenPaths is a take's changes' paths, each removal's after a "-", sorted.
func takenPaths(take sandbox.MemoryTake) []string {
	var got []string
	for _, ch := range take.Changes {
		if ch.Removed() {
			got = append(got, "-"+ch.Path)
		} else {
			got = append(got, ch.Path)
		}
	}
	slices.Sort(got)
	return got
}

// A SEAT'S MEMORY IS RESTORED WHERE ITS HARNESS LAST KEPT IT, AND TAKEN FROM
// THERE: a place the set records (a box's managed setting the launch could not
// read moved it) gets the scope's markdown notes beside the launch's own place,
// never a file a runner loads by its name or from its directory, an executable
// one or another kind; the run's script is told both places; and a take there
// carries back only notes, judging removals only among the files restored
// there, so a stored file the place never held is not deleted.
//
// Mutations, each red: restore every file at the place; drop the name, the
// loaded-directory or the executable check; judge removals among every file;
// take a file of another kind; announce one place.
func TestAStatedPlaceIsRestoredAndTakenThere(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	launchClaudeMemory(t, r, box, placedAt("notes",
		sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: "- [A](a.md) — a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "t.json", Content: "{}\n"},
		sandbox.HarnessMemoryFile{Path: cm + "run.md", Content: "echo\n", Executable: true},
		sandbox.HarnessMemoryFile{Path: cm + "claude.md", Content: "c\n"},
		sandbox.HarnessMemoryFile{Path: cm + "x/.claude/y.md", Content: "y\n"}))
	for rel, want := range map[string]string{"notes/" + claudeMemoryIndex: "- [A](a.md) — a\n", "notes/a.md": "a\n",
		"notes/t.json": "", "notes/run.md": "", "notes/claude.md": "", "notes/x/.claude/y.md": ""} {
		if got := readBoxFile(paths.Home, rel); got != want {
			t.Errorf("the place holds %q at %s, want %q", got, rel, want)
		}
	}
	for _, rel := range []string{"a.md", "t.json", "run.md", "claude.md", "x/.claude/y.md"} {
		if readBoxFile(dir, rel) == "" {
			t.Errorf("the launch's own place lacks %s", rel)
		}
	}
	if got, want := readBoxFile("/", paths.memoryAnnounced()), dir+"\n"+paths.Home+"/notes\n"; got != want {
		t.Errorf("the run's script is told %q, want %q", got, want)
	}
	if err := os.Remove(filepath.Join(paths.Home, "notes/a.md")); err != nil {
		t.Fatal(err)
	}
	put(t, paths.Home, "notes/n.md", "new\n")
	put(t, paths.Home, "notes/e.txt", "another kind\n")
	put(t, paths.Home, "notes/s.md", "a script\n")
	if err := os.Chmod(filepath.Join(paths.Home, "notes/s.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	saidAt(t, box, "~/notes/")
	take, err := r.TakeMemory(t.Context(), box, nil)
	if err != nil {
		t.Fatal(err)
	}
	left := leftByPath(take)
	switch got, want := takenPaths(take), []string{"-" + cm + "a.md", cm + "n.md"}; {
	case !slices.Equal(got, want):
		t.Errorf("the take carried %v, want %v", got, want)
	case left[cm+"e.txt"] != executorkeep.LeftNeverCarried || left[cm+"s.md"] != executorkeep.LeftNeverCarried:
		t.Errorf("the files of another kind are named %v, want %q", take.LeftOut, executorkeep.LeftNeverCarried)
	case take.Placed != nil:
		t.Errorf("a take where the set records the place records it again: %v", take.Placed)
	}
}

// A STATED PLACE A LAUNCH MAY NOT USE IS REFUSED, and the scope restored
// where the launch places it alone: one in the workspace, which every harness
// reads instructions from; one holding or lying in a directory any runner
// loads its configuration from, at any depth; one through a link, or below a
// file; one in a checkout; one holding files this box never placed there. The
// record names why, a take where the harness kept it says so, and nothing at
// the place is written or removed.
//
// Mutations, each red: skip each check; resolve the place logically; look for
// `.git` only at the place; let a box clear a place it never used.
func TestAStatedPlaceALaunchMayNotUseIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, place string
		plant       func(t *testing.T, home string)
		why         executorkeep.LeftOutReason
	}{
		{name: "in the workspace", place: sandbox.WorkspaceSubdir + "/notes", why: executorkeep.LeftInCheckout},
		{name: "in a runner's configuration", place: ".claude/notes", why: executorkeep.LeftHoldsHarnessFiles},
		{name: "holding a runner's configuration", place: ".config", why: executorkeep.LeftHoldsHarnessFiles},
		{name: "in a directory a runner loads at any depth", place: "a/.agents/notes",
			why: executorkeep.LeftHoldsHarnessFiles},
		{name: "through a link", place: "lk", why: executorkeep.LeftPlaceHoldsOtherFiles,
			plant: func(t *testing.T, home string) { link(t, t.TempDir(), filepath.Join(home, "lk")) }},
		{name: "below a link", place: "lk/notes", why: executorkeep.LeftPlaceHoldsOtherFiles,
			plant: func(t *testing.T, home string) { link(t, t.TempDir(), filepath.Join(home, "lk")) }},
		{name: "below a dangling link", place: "lk/notes", why: executorkeep.LeftPlaceHoldsOtherFiles,
			plant: func(t *testing.T, home string) { link(t, filepath.Join(home, "none"), filepath.Join(home, "lk")) }},
		{name: "below a file", place: "f/notes", why: executorkeep.LeftPlaceHoldsOtherFiles,
			plant: func(t *testing.T, home string) { put(t, home, "f", "a file\n") }},
		{name: "in a checkout", place: "repo/deep/notes", why: executorkeep.LeftInCheckout,
			plant: func(t *testing.T, home string) { put(t, home, "repo/.git/HEAD", "ref: refs/heads/main\n") }},
		{name: "holding another's files", place: "notes", why: executorkeep.LeftPlaceHoldsOtherFiles,
			plant: func(t *testing.T, home string) { put(t, home, "notes/theirs.md", "not the seat's\n") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			paths := PathsFor(box)
			if c.plant != nil {
				c.plant(t, paths.Home)
			}
			launchClaudeMemory(t, r, box, placedAt(c.place, sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
			rec := readLaunchRecord(t, box)
			switch {
			case readBoxFile(dir, "a.md") != "a\n":
				t.Errorf("the scope is not restored where the launch places it")
			case readBoxFile(paths.Home, filepath.Join(c.place, "a.md")) != "":
				t.Errorf("the refused place was restored to")
			case rec.AlsoRefused[claudeAutoMemoryStored] != alsoRefused{Place: c.place, Why: c.why}:
				t.Errorf("the record names %v, want %q refused as %q", rec.AlsoRefused, c.place, c.why)
			case c.name == "holding another's files" && readBoxFile(paths.Home, "notes/theirs.md") == "":
				t.Errorf("the launch removed a file it never placed")
			}
			saidAt(t, box, filepath.Join(paths.Home, c.place)+"/")
			take, err := r.TakeMemory(t.Context(), box, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := leftByPath(take)[claudeAutoMemoryStored]; got != c.why || len(take.Changes) != 0 {
				t.Errorf("the take named the scope %q and carried %v; want %q and nothing", got, takenPaths(take), c.why)
			}
		})
	}
}

// A STATED PLACE IS CLEARED ONLY THROUGH THE BOX'S OWN USE OF IT: one its last
// launch restored to is emptied whole, whatever its harness left there, as a
// launch empties its own; one only its last run's harness named is emptied
// where it holds only notes, and refused where it holds anything else; and one
// a launch no longer restores to is emptied, so no copy of the seat's memory
// is left where the next run's harness might read it as current.
//
// Mutations, each red: refuse a place the record names; clear a named place
// whatever it holds, or test fewer execute bits; leave a dropped place.
func TestAStatedPlaceIsClearedOnlyThroughTheBoxsOwnUseOfIt(t *testing.T) {
	t.Parallel()
	a := sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}
	t.Run("restored here before", func(t *testing.T) {
		t.Parallel()
		r, box, _ := memoryBox(t)
		home := PathsFor(box).Home
		launchClaudeMemory(t, r, box, placedAt("notes", a))
		put(t, home, "notes/cache.bin", "the harness's\n")
		launchClaudeMemory(t, r, box, placedAt("notes", a))
		if readBoxFile(home, "notes/cache.bin") != "" || readBoxFile(home, "notes/a.md") != "a\n" {
			t.Errorf("a place the box restored to was not emptied and restored")
		}
	})
	for _, c := range []struct {
		name  string
		plant map[string]os.FileMode
		taken bool
	}{
		{name: "notes alone", plant: map[string]os.FileMode{"b.md": 0o600, "d/c.md": 0o644}, taken: true},
		{name: "a file of another kind", plant: map[string]os.FileMode{"b.md": 0o600, "c.txt": 0o600}},
		{name: "an owner-executable note", plant: map[string]os.FileMode{"b.md": 0o700}},
		{name: "a group-executable note", plant: map[string]os.FileMode{"b.md": 0o610}},
		{name: "an other-executable note", plant: map[string]os.FileMode{"b.md": 0o601}},
	} {
		t.Run("named by its harness, "+c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			for rel, mode := range c.plant {
				put(t, home, "notes/"+rel, "the run's\n")
				if err := os.Chmod(filepath.Join(home, "notes", rel), mode); err != nil {
					t.Fatal(err)
				}
			}
			saidAt(t, box, home+"/notes/")
			launchClaudeMemory(t, r, box, placedAt("notes", a))
			rec := readLaunchRecord(t, box)
			restored, gone := readBoxFile(home, "notes/a.md") == "a\n", readBoxFile(home, "notes/b.md") == ""
			if restored != c.taken || gone != c.taken {
				t.Errorf("restored at the place %v, its earlier files gone %v; want %v (record %+v)", restored,
					gone, c.taken, rec.AlsoRefused)
			}
		})
	}
	t.Run("no longer restored to", func(t *testing.T) {
		t.Parallel()
		r, box, _ := memoryBox(t)
		home := PathsFor(box).Home
		launchClaudeMemory(t, r, box, placedAt("notes", a))
		launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{a}})
		if _, err := os.Stat(filepath.Join(home, "notes/a.md")); !os.IsNotExist(err) {
			t.Errorf("a place no launch restores to still holds the seat's memory: %v", err)
		}
	})
}

// A TAKE RECORDS A PLACE ITS HARNESS KEPT THE MEMORY AT ONLY WHERE A LAUNCH
// MAY USE IT: a place under the home that passes every check on its name is
// recorded for the next launch, beside the scope left out this once; one
// outside the home, at the home, or one a launch refuses by its name is not.
//
// Mutations, each red: record every stated place; record none.
func TestATakeRecordsOnlyAPlaceALaunchMayUse(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, auto string
		want       map[string]string
	}{
		{name: "under the home", auto: "~/moved/", want: map[string]string{claudeAutoMemoryStored: "moved"}},
		{name: "outside the home", auto: "/srv/memory/"},
		{name: "in a runner's configuration", auto: "~/.codex/memory/"},
		{name: "in the workspace", auto: "~/" + sandbox.WorkspaceSubdir + "/memory/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
				{Path: cm + "a.md", Content: "a\n"}}})
			saidAt(t, box, c.auto)
			take, err := r.TakeMemory(t.Context(), box, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(take.Placed, c.want) {
				t.Errorf("the take records %v, want %v", take.Placed, c.want)
			}
		})
	}
}

// EVERY RUNNER DECLARES WHAT IT LOADS OF A HOME, so a stated place holds no
// file any harness of a seat's chain would load as its own configuration or
// instructions: a runner added without its declaration fails here.
func TestEveryRunnerDeclaresWhatItLoadsOfAHome(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/agent"}
	for _, h := range Registered() {
		l, ok := h.(homeLoader)
		if !ok {
			t.Errorf("%s declares nothing it loads of a home", h.Name())
			continue
		}
		got := l.homeLoads(paths)
		if len(got.Dirs) == 0 || len(got.Names) == 0 {
			t.Errorf("%s declares directories %v and names %v; want some of each", h.Name(), got.Dirs, got.Names)
		}
		for _, d := range got.Dirs {
			if !executorkeep.ValidHarnessPath(d) {
				t.Errorf("%s declares %q, no path under a home", h.Name(), d)
			}
		}
	}
	all := allHomeLoads(paths)
	for _, name := range []string{"agents.md", "CLAUDE.md", "QWEN.md", "GEMINI.md", "copilot-instructions.md",
		executorkeep.SkillFile, "HERMES.md"} {
		if !all.loadedName(name) {
			t.Errorf("no runner declares %s", name)
		}
	}
	for _, rel := range []string{".claude", ".codex/x", ".gemini", "a/b/.agents", "a/b/_agent", ".copilot/n",
		".grok", ".qwen", ".config/opencode", ".kimi-code", ".hermes", ".pi"} {
		if !all.holds(rel) {
			t.Errorf("no runner declares %s", rel)
		}
	}
}

// readLaunchRecord is the box's record of its last memory restore.
func readLaunchRecord(t *testing.T, box sandbox.Sandbox) memoryLaunch {
	t.Helper()
	raw, err := box.ReadFile(t.Context(), PathsFor(box).memoryLaunchRecord())
	if err != nil {
		t.Fatal(err)
	}
	var rec memoryLaunch
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// link makes a symbolic link at at naming to.
func link(t *testing.T, to, at string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, at); err != nil {
		t.Fatal(err)
	}
}
