package executor

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// keptBoxLaunches is how a kept box comes to its next launch: by its job's next run, or by a
// next turn's, which has it reverted first.
var keptBoxLaunches = []string{"a job's next run", "a next turn's"}

// next is what the launch after last is told of box's setup, by one of [keptBoxLaunches].
func (s linkedStore) next(t *testing.T, box sandbox.Sandbox, last, by string) sandbox.MemorySetup {
	t.Helper()
	if by == keptBoxLaunches[0] {
		return sandbox.MemorySetup{From: last}
	}
	reverted, err := s.runner.RevertSetup(t.Context(), box, last)
	if err != nil || len(reverted.Lost)+len(reverted.Unseen) != 0 {
		t.Fatalf("the revert names %+v (%v), want nothing", reverted, err)
	}
	return sandbox.MemorySetup{Made: true, Reverted: reverted}
}

// EVERY TURN IN A KEPT BOX IS TAKEN, AND WHAT THE SEAT NO LONGER HAS IS GONE FROM IT, over
// every store: a take hands back each turn's change to a file the seat has, and a launch
// after a person deleted the file leaves none of it.
//
// Mutation, red: list no shared directory below the workspace, so that what the last run
// left there is no owner's to empty.
func TestEveryTurnInAKeptBoxIsTaken(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		for _, by := range keptBoxLaunches {
			t.Run(name+"/"+by, func(t *testing.T) {
				t.Parallel()
				box, mem := storesBox(t), s.memory()
				src := sandbox.MemorySetup{Made: true}
				for _, turn := range []string{"first", "second", "third"} {
					last := launchMemory(t, s.runner, box, mem, src)
					dir := s.dir(t, box)
					if !s.holds(dir, mem) {
						t.Errorf("the %s launch did not restore what the seat has", turn)
					}
					mem.Files[1].Content = "the " + turn + " turn's\n"
					put(t, dir, s.under(s.files[1]), mem.Files[1].Content)
					s.takes(t, box, "the "+turn+" turn", "", s.files[1])
					src = s.next(t, box, last, by)
				}
				mem.Files = mem.Files[:1]
				launchMemory(t, s.runner, box, mem, src)
				if got := readBoxFile(s.dir(t, box), s.under(s.files[1])); got != "" {
					t.Errorf("a file a person deleted reads %q in the seat's next run, want none", got)
				}
				s.takes(t, box, "once a person deleted the file", "")
			})
		}
	}
}

// WHAT STANDS IN A SHARED DIRECTORY MAY BE WORK IN THE REPOSITORY WHOSE CHECKOUT THE
// WORKSPACE IS, so no launch or revert removes or writes over a file there, one at a path
// the seat has too included, and no take hands one back. The seat's are restored beside
// them, and each turn's change to one is taken, though a run has removed the `.git`. What
// stands as the seat has it is the seat's, by its content and its executable bit; so one a
// person deleted stays in that box, and is taken no more.
//
// Mutations, each red: empty the directory; call what stands as the seat has it the
// repository's; hold it to its content alone; look for the `.git` at each launch afresh;
// have the revert empty it.
func TestARepositorysWorkspaceKeepsWhatStandsInASharedDirectory(t *testing.T) {
	t.Parallel()
	const theirs, both, script, notes = "theirs/SKILL.md", "both/SKILL.md", "both/run.sh", "deploy/notes.md"
	tried := 0
	for name, s := range linkedStores(t) {
		if !s.beside {
			continue
		}
		if tried++; s.scope.Kind != executorkeep.FileSkill {
			t.Fatalf("%s holds no skills: give it a repository's files of its kind", name)
		}
		for _, by := range keptBoxLaunches {
			t.Run(name+"/"+by, func(t *testing.T) {
				t.Parallel()
				box, scope := storesBox(t), s.scope.stored()+"/"
				repositoryWorkspace(t, box)
				dir := path.Join(s.row.Root(PathsFor(box)), s.scope.Dir)
				repos := map[string]string{theirs: hermesSkill("theirs"), both: hermesSkill("both") + "The repository's.\n",
					script: "echo both\n"}
				for f, content := range repos {
					put(t, dir, f, content)
				}
				mem := s.memory()
				mem.Files = append(mem.Files,
					sandbox.HarnessMemoryFile{Path: scope + both, Content: hermesSkill("both") + "The seat's.\n"},
					sandbox.HarnessMemoryFile{Path: scope + script, Content: repos[script], Executable: true})
				src := sandbox.MemorySetup{Made: true}
				for turn, removes := range []string{"", ".git", ""} {
					last := launchMemory(t, s.runner, box, mem, src)
					for f, want := range repos {
						if got := readBoxFile(dir, f); got != want {
							t.Errorf("launch %d left the repository's %s reading %q, want %q", turn, f, got, want)
						}
					}
					if fi, err := os.Stat(filepath.Join(dir, script)); err != nil || fi.Mode()&0o100 != 0 {
						t.Errorf("launch %d left the repository's script as %v (%v), want it not executable still", turn, fi, err)
					}
					if !s.holds(dir, mem) {
						t.Errorf("launch %d did not restore the seat's files beside the repository's", turn)
					}
					repos[theirs] += "A run's work in the repository.\n"
					put(t, dir, theirs, repos[theirs])
					mem.Files[1].Content += "one more turn's\n"
					put(t, dir, notes, mem.Files[1].Content)
					if removes != "" {
						if err := os.RemoveAll(filepath.Join(PathsFor(box).Home, sandbox.WorkspaceSubdir, removes)); err != nil {
							t.Fatal(err)
						}
					}
					s.takes(t, box, "the turn's take", "", scope+notes)
					src = s.next(t, box, last, by)
				}
				mem.Files = slices.Delete(mem.Files, 1, 2)
				before := treeOf(t, dir)
				launchMemory(t, s.runner, box, mem, src)
				if after := treeOf(t, dir); !maps.Equal(after, before) {
					t.Errorf("the launch after a person deleted a file left\n%v\nwant it as it stood\n%v", after, before)
				}
				put(t, dir, notes, "a run's, after it was deleted\n")
				s.takes(t, box, "once a person deleted the file", "")
			})
		}
	}
	if tried == 0 {
		t.Error("no harness shares a directory of the workspace with a box's setup: the case holds nothing")
	}
}

// WHAT A SETUP LEFT IN A SHARED DIRECTORY IS THE REPOSITORY'S ONCE A CHECKOUT HOLDS IT, one
// of its own or the workspace's: no launch or revert puts a file back there, calls the
// setup's lost or gives up the box, whether the checkout was there from the first launch on
// or a run made it, nor for a file there that no record of a setup's could name. In one of
// its own nothing of the seat's is restored or taken either.
//
// Mutations, each red: list the setup's files there, or judge them; call the directory
// unseen; restore into one of its own, or take from it.
func TestASharedDirectoryACheckoutHoldsIsNoSetupsToPutBack(t *testing.T) {
	t.Parallel()
	const edited, gone = "setup/SKILL.md", "setup/notes.md"
	for name, s := range linkedStores(t) {
		if !s.beside {
			continue
		}
		for _, of := range []string{"its own", "the workspace's"} {
			for _, when := range []string{"from the first launch on", "by the first run"} {
				for _, by := range keptBoxLaunches {
					t.Run(name+"/"+of+", "+when+"/"+by, func(t *testing.T) {
						t.Parallel()
						box, mem := storesBox(t), s.memory()
						dir := path.Join(s.row.Root(PathsFor(box)), s.scope.Dir)
						checkout := func() {
							if of == "its own" {
								put(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
							} else {
								repositoryWorkspace(t, box)
							}
						}
						put(t, dir, edited, hermesSkill("setup"))
						put(t, dir, gone, "the setup's\n")
						if when == "from the first launch on" {
							checkout()
							put(t, dir, "theirs/\xff.md", "the repository's\n")
						}
						last := launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
						if held := of == "its own" && when == "from the first launch on"; s.holds(dir, mem) == held {
							t.Errorf("the first launch restored the seat's files: %v", !held)
						}
						checkout()
						put(t, dir, edited, hermesSkill("setup")+"Edited in the repository.\n")
						if err := os.Remove(filepath.Join(dir, gone)); err != nil {
							t.Fatal(err)
						}
						why, before := executorkeep.LeftOutReason(""), treeOf(t, dir)
						if of == "its own" {
							why = executorkeep.LeftInCheckout
						}
						for i := range 2 {
							last = launchMemory(t, s.runner, box, mem, s.next(t, box, last, by))
							if after := treeOf(t, dir); !maps.Equal(after, before) {
								t.Fatalf("launch %d in the checkout left\n%v\nwant it as it stood\n%v", i, after, before)
							}
							s.takes(t, box, "in the checkout", why)
						}
					})
				}
			}
		}
	}
}

// WHAT A LAUNCH FOUND TO BE A REPOSITORY'S STAYS THAT FOR EVERY LATER ONE IN THE BOX, once a run has removed
// the `.git` too: where a setting keeps the harness's notes in a checkout below the workspace, and where
// another harness's launch alone saw the `.git`. ONE A RUN MADE SINCE THE LAST LAUNCH is the repository's from
// the next one on, with what it holds of the seat's by then. No launch or revert empties or fills a place
// there, and no take hands anything of it back.
//
// Mutations, each red: judge a placed directory by what stands now; keep what a launch found for its own
// harness; look above the fixed directories alone; empty the place the last launch used.
func TestWhatALaunchFoundToBeARepositorysStaysThat(t *testing.T) {
	t.Parallel()
	seats := func(scope string) *sandbox.HarnessMemory {
		return memoryOfFiles(sandbox.HarnessMemoryFile{Path: scope + "/a/mine.md", Content: "the seat's\n"})
	}
	for name, c := range map[string]struct {
		scope, repo, notes string // the scope, and the repository and its notes, each below the workspace
		first              Harness
		has                *sandbox.HarnessMemory
		since              bool // a run made the checkout after the first launch
	}{
		"a setting's place": {claudeAutoMemoryStored, "app", "app/notes", ClaudeCode{}, seats(claudeAutoMemoryStored), false},
		"another harness saw it": {claudeProjectAgentStored, "", ".claude/agent-memory", QwenCode{},
			&sandbox.HarnessMemory{}, false},
		"a run made it": {claudeProjectAgentStored, "", ".claude/agent-memory", ClaudeCode{}, seats(claudeProjectAgentStored), true},
	} {
		for _, by := range keptBoxLaunches {
			t.Run(name+"/"+by, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				paths := PathsFor(box)
				repo := filepath.Join(paths.Home, sandbox.WorkspaceSubdir, c.repo)
				notes := filepath.Join(paths.Home, sandbox.WorkspaceSubdir, c.notes)
				if c.repo != "" {
					put(t, paths.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/workspace/`+c.notes+`"}`)
				}
				clone := func() {
					put(t, repo, ".git/HEAD", "ref: refs/heads/main\n")
					put(t, notes, "a/theirs.md", "the repository's\n")
				}
				remove := func() {
					if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
						t.Fatal(err)
					}
				}
				if !c.since {
					clone()
				}
				s := linkedStore{runner: New(c.first)}
				last := launchMemory(t, s.runner, box, c.has, sandbox.MemorySetup{Made: true})
				if got := readBoxFile(notes, "a/mine.md"); (got != "") != c.since {
					t.Fatalf("the first launch left the seat's note reading %q, want it only where no repository is", got)
				}
				if c.since {
					clone()
				} else {
					remove()
				}
				src, before := s.next(t, box, last, by), treeOf(t, notes)
				s.runner = New(ClaudeCode{})
				for turn := range 3 {
					last = launchMemory(t, s.runner, box, seats(c.scope), src)
					remove()
					if after := treeOf(t, notes); !maps.Equal(after, before) {
						t.Fatalf("launch %d left the repository's notes\n%v\nwant them as they stood\n%v", turn, after, before)
					}
					if changes, left := memoryTaken(t, s.runner, box); len(changes) != 0 || left[c.scope] != executorkeep.LeftInCheckout {
						t.Errorf("the take after launch %d hands back %v and leaves out %v, want the repository's named alone", turn,
							changes, left)
					}
					src = s.next(t, box, last, by)
				}
			})
		}
	}
}

// WHAT A RUN WRITES OVER THE BOX'S NOTE OF ITS REPOSITORIES COSTS THE SEAT NOTHING ELSEWHERE: a note naming
// the home, or everything, leaves the seat's files in its next turn, and so does one that is no note at all.
//
// Mutation, red: hold any directory the note names.
func TestANoteOfItsRepositoriesARunWroteHoldsNothingOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	note := sandbox.HarnessMemoryFile{Path: claudeUserAgentStored + "/a/mine.md", Content: "the seat's\n"}
	rule := sandbox.HarnessMemoryFile{Path: claudeFolder + "/rules/r.md", Content: "the seat's\n"}
	src := sandbox.MemorySetup{Made: true}
	for _, wrote := range []string{"", `["/",""," ","` + paths.Home + `","` + paths.ClaudeConfigDir() + `"]`, `{"dirs":1}`, "[", "\x00"} {
		if wrote != "" {
			put(t, paths.WorkDir(), path.Base(paths.memoryCheckouts()), wrote)
			for _, f := range []sandbox.HarnessMemoryFile{note, rule} { // so what the next turn reads is its launch's
				put(t, paths.Home, f.Path, "the last run's\n")
			}
		}
		src = sandbox.MemorySetup{From: launchMemory(t, r, box, memoryOfFiles(note, rule), src)}
		for _, f := range []sandbox.HarnessMemoryFile{note, rule} {
			if got := readBoxFile(paths.Home, f.Path); got != f.Content {
				t.Errorf("after a run wrote %q there, %s reads %q in the next turn, want the seat's", wrote, f.Path, got)
			}
		}
	}
}
