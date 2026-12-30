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
