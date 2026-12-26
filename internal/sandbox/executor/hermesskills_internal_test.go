package executor

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// writeHermesSkills writes and holds skills in box as a Hermes launch does
// ([Hermes.WriteConfig]).
func writeHermesSkills(t *testing.T, box sandbox.Sandbox, skills ...sandbox.Skill) {
	t.Helper()
	files, err := runSkillFiles(skills)
	if err != nil {
		t.Fatal(err)
	}
	p := PathsFor(box)
	if err = writeRunSkills(t.Context(), homeFiles(box), p, files, p.HermesSkills(), p.HermesSkillHeld); err != nil {
		t.Fatal(err)
	}
}

// giveUpHermesSkills gives up what box holds of its skills, as its run's end
// and the next launch's clear do.
func giveUpHermesSkills(t *testing.T, box sandbox.Sandbox) {
	t.Helper()
	p := PathsFor(box)
	if err := execOK(t.Context(), box, releaseRunSkills(p.HermesSkills(), p.HermesSkillHeld, p), "giving up the skills"); err != nil {
		t.Fatal(err)
	}
}

// neighbourOf is another box whose home's Hermes skills are those of home, a
// Hermes home inside its own box.
func neighbourOf(t *testing.T, home string) sandbox.Sandbox {
	t.Helper()
	_, box, own := hermesMemoryBox(t)
	if err := os.MkdirAll(own, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, hermesSkillsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(home, hermesSkillsDir), filepath.Join(own, hermesSkillsDir))
	return box
}

// die leaves box's holds of the skills in home as a run killed long ago does,
// its box gone.
func die(t *testing.T, box sandbox.Sandbox, home string) {
	t.Helper()
	if err := os.RemoveAll(PathsFor(box).WorkDir()); err != nil {
		t.Fatal(err)
	}
	entries, err := filepath.Glob(filepath.Join(home, hermesSkillsDir, "*", "*"+heldShared+".d", "*"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("the premise: the neighbour's entries are %q (%v)", entries, err)
	}
	long := time.Now().Add(-time.Hour)
	for _, e := range entries {
		if err = os.Chtimes(e, long, long); err != nil {
			t.Fatal(err)
		}
	}
}

// holdsLeft is each record of a hold left at the skills in home.
func holdsLeft(t *testing.T, home string) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(home, hermesSkillsDir, "*", "SKILL.md"+heldShared+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// launchHermes is a launch's clear and restore of req in box, answering the
// record its next is handed.
func launchHermes(t *testing.T, r *Runner, box sandbox.Sandbox, req sandbox.RunRequest) (sandbox.MemorySetup, memoryCleared) {
	t.Helper()
	p := PathsFor(box)
	setup, err := r.clearMemory(t.Context(), box, p, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Skills) > 0 {
		writeHermesSkills(t, box, req.Skills...)
	}
	digest, err := r.restoreMemory(t.Context(), box, p, req, setup)
	if err != nil {
		t.Fatal(err)
	}
	return sandbox.MemorySetup{From: digest}, setup
}

// memoryTaken is a take of box: its changes' paths and what it left out.
func memoryTaken(t *testing.T, r *Runner, box sandbox.Sandbox) ([]string, map[string]executorkeep.LeftOutReason) {
	t.Helper()
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	return keysOf(changesByPath(take)), leftByPath(take)
}

// deployNotes is a seat's own skill of the name another box's run brings, and
// otherDeploy that run's.
var (
	deployNotes = sandbox.HarnessMemoryFile{Path: "skills/crewlet:deploy/SKILL.md", Content: hermesSkill("crewlet:deploy")}
	otherDeploy = sandbox.Skill{Name: "deploy", Description: "How they deploy.", Body: "Run make release.\n"}
)

// A SKILL ANOTHER BOX'S LIVE RUN HOLDS IS NEITHER THE SEAT'S NOR GONE: where two
// boxes' homes share a skills directory, a take reads the file of a skill the
// other's run wrote as that run's, never as the seat's edit, new skill or
// removal: one of the seat's it stands over is named left as stored. The next
// launch's clear leaves it where it is, records and all, the restore writes
// nothing over it, and what stood there is back once that run ended. A file
// beside the held one is no skill of the seat's either, and stays.
//
// Mutations, each red: drop a held skill from what a take keeps as stored; empty
// a held skill at a clear; restore over one; take what lies beside one for Hermes's.
func TestASkillAnotherRunHoldsIsNeitherTheSeatsNorGone(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string][]sandbox.HarnessMemoryFile{"over the seat's": {deployNotes}, "at no skill's name": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			mem := &sandbox.HarnessMemory{Files: stored}
			next, _ := launchHermes(t, r, box, sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}})
			other := neighbourOf(t, home)
			writeHermesSkills(t, other, otherDeploy)
			text := readBoxFile(home, deployNotes.Path)
			if !strings.Contains(text, otherDeploy.Body) {
				t.Fatalf("the premise: the skill reads %q while the other run holds it", text)
			}
			put(t, home, "skills/crewlet:deploy/notes.md", "beside it\n")
			want := map[string]executorkeep.LeftOutReason{}
			if len(stored) > 0 {
				want["skills/crewlet:deploy"] = executorkeep.LeftUntaken
			}
			if changes, left := memoryTaken(t, r, box); len(changes) != 0 || !maps.Equal(left, want) {
				t.Errorf("beside the other run the take changes %v and leaves out %v, want nothing changed and %v left out",
					changes, left, want)
			}
			held := holdsLeft(t, home)
			launchHermes(t, r, box, sandbox.RunRequest{Memory: mem, MemorySetup: next})
			if got := readBoxFile(home, deployNotes.Path); got != text || !slices.Equal(holdsLeft(t, home), held) {
				t.Errorf("past a launch beside it the other run's skill reads %q with %v beside it, want %q with %v",
					got, holdsLeft(t, home), text, held)
			}
			if got := readBoxFile(home, "skills/crewlet:deploy/notes.md"); got != "beside it\n" {
				t.Errorf("past a launch beside it the file beside the other run's skill reads %q, want it as it was", got)
			}
			if changes, left := memoryTaken(t, r, box); len(changes) != 0 || len(left) != 0 {
				t.Errorf("a job that restored nothing there changes %v and leaves out %v, want neither", changes, left)
			}
			giveUpHermesSkills(t, other)
			was := ""
			if len(stored) > 0 {
				was = deployNotes.Content
			}
			if got := readBoxFile(home, deployNotes.Path); got != was || len(holdsLeft(t, home)) != 0 {
				t.Errorf("once the other run ended the skill reads %q with %v beside it, want %q alone", got, holdsLeft(t, home), was)
			}
		})
	}
}

// A SKILL ANOTHER RUN HOLDS OVER NOTHING IS NO FILE OF A SETUP'S: a box whose
// first launch finds one keeps nothing of it as the setup's, with nothing unseen,
// so no launch puts it back once that run ended.
//
// Mutation, red: pass no held skill over.
func TestASkillAnotherRunHoldsIsNoFileOfTheSetups(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	other := neighbourOf(t, home)
	writeHermesSkills(t, other, otherDeploy)
	src := sandbox.MemorySetup{Made: true}
	for _, when := range []string{"beside the other run", "once the other run ended"} {
		next, setup := launchHermes(t, r, box, sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: src})
		if len(setup.Files) != 0 || len(setup.Unseen) != 0 {
			t.Errorf("%s the launch keeps %v as the setup's and %v unseen, want neither", when, setup.Files, setup.Unseen)
		}
		if len(holdsLeft(t, home)) > 0 {
			giveUpHermesSkills(t, other)
		}
		if got := readBoxFile(home, deployNotes.Path); got != "" {
			t.Errorf("%s the skill reads %q, want none", when, got)
		}
		src = next
	}
}

// WHAT A DEAD RUN HELD IS BACK BEFORE A LAUNCH LISTS THE SKILLS: a text a
// killed run of another box left in the shared skills is no setup's, and what it
// stood over is. So the box's first launch puts that back, keeps it as the
// setup's, then and at its next, and leaves no record of the hold.
//
// Mutation, red: list before the dead run's hold is let go of.
func TestWhatADeadRunHeldIsBackBeforeALaunchLists(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	put(t, home, deployNotes.Path, "the setup's\n")
	other := neighbourOf(t, home)
	writeHermesSkills(t, other, otherDeploy, sandbox.Skill{Name: "review", Description: "How they review.", Body: "Read it.\n"})
	die(t, other, home)
	src := sandbox.MemorySetup{Made: true}
	for launch := 1; launch <= 2; launch++ {
		next, setup := launchHermes(t, r, box, sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySetup: src})
		if got := readBoxFile(home, deployNotes.Path); got != "the setup's\n" {
			t.Errorf("past launch %d the setup's skill reads %q", launch, got)
		}
		if _, listed := setup.Files[".hermes/"+deployNotes.Path]; !listed || len(setup.Files) != 1 || len(setup.Unseen) != 0 {
			t.Errorf("launch %d knows the setup's files as %v, unseen %v, want the one it left", launch, setup.Files, setup.Unseen)
		}
		if left, _ := os.ReadDir(filepath.Join(home, hermesSkillsDir)); len(left) != 1 || len(holdsLeft(t, home)) != 0 {
			t.Errorf("past launch %d the skills are %v with the holds %v, want the setup's alone", launch, left, holdsLeft(t, home))
		}
		src = next
	}
}

// A SETUP'S SKILL ANOTHER RUN STANDS OVER AS THE BOX IS MADE IS NEVER TAKEN FOR
// NOBODY'S: the first launch cannot read it, so the box's skills are left alone,
// named so, then and once that run gave it back. Each launch logs it, and that
// a new box gets the seat's skills again. Not parallel: it reads the log.
//
// Mutations, each red: list the setup without what a hold hides; log nothing.
func TestASetupsSkillAnotherRunStandsOverIsLeftAlone(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	r, box, home := hermesMemoryBox(t)
	put(t, home, deployNotes.Path, "the setup's\n")
	other := neighbourOf(t, home)
	writeHermesSkills(t, other, otherDeploy)
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")}}}, MemorySetup: sandbox.MemorySetup{Made: true}}
	for _, when := range []string{"beside the other run", "once the other run ended"} {
		logs.Reset()
		req.MemorySetup, _ = launchHermes(t, r, box, req)
		said := logs.String()
		if strings.Count(said, "harness_memory_left_alone") != 1 || !strings.Contains(said, `"scopes":["skills"]`) ||
			!strings.Contains(said, "a new box gets them again") {
			t.Errorf("%s the launch logged %s, want the skills left alone once and what brings the seat's back", when, said)
		}
		changes, left := memoryTaken(t, r, box)
		if len(changes) != 0 || left[hermesSkillsDir] != executorkeep.LeftSetupUnknown {
			t.Errorf("%s the take changes %v and leaves the skills out as %q, want none and %q", when, changes,
				left[hermesSkillsDir], executorkeep.LeftSetupUnknown)
		}
		if len(holdsLeft(t, home)) > 0 {
			giveUpHermesSkills(t, other)
		}
		if got := readBoxFile(home, deployNotes.Path); got != "the setup's\n" {
			t.Errorf("%s the setup's skill reads %q", when, got)
		}
	}
}

// A REPOSITORY'S SKILL ANOTHER RUN COPIED IS NO SKILL OF THE SEAT'S: where two
// boxes' homes share a skills directory, a directory with a copy's list is in no
// setup, no take and no clear, whether the other run landed it before this box's
// first launch or while its run went, and where the list is of what a copy left
// behind. A stored skill of its name stays as stored, and nothing is restored
// over the copy. However many files it has, they take nothing from the seat's
// listing.
//
// Mutations, each red: name no copied directory; restore into one; walk one.
func TestARepositorysSkillAnotherRunCopiedIsNotTheSeats(t *testing.T) {
	t.Parallel()
	const name = "repo[a]*:s"
	for harness, c := range map[string]struct {
		r    *Runner
		root func(Paths) string
	}{
		HermesName:   {NewHermes(), Paths.HermesSkills},
		QwenCodeName: {NewQwenCode(), func(p Paths) string { return p.Home + "/" + qwenSkillsDir }},
	} {
		for _, first := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/landed first %v", harness, first), func(t *testing.T) {
				t.Parallel()
				_, box, _ := memoryBox(t)
				skills := c.root(PathsFor(box))
				row := harnessMemory[harness]
				stored := func(rel string) string {
					return strings.TrimPrefix(skills, row.Root(PathsFor(box))+"/") + "/" + rel
				}
				land := func() {
					putAt(t, skills+copyLists+"/"+name, copyListOf("d docs", "f SKILL.md", hermesSkill("s"), "f docs/a", "A"))
					putAt(t, skills+"/"+name+"/SKILL.md", hermesSkill("s"))
					putAt(t, skills+"/"+name+"/docs/a", "A")
					putAt(t, skills+copyLists+"/repo:left", copyRest())
					putAt(t, skills+"/repo:left/notes.md", "a person's\n")
				}
				if err := os.MkdirAll(skills, 0o700); err != nil {
					t.Fatal(err)
				}
				if first {
					land()
				}
				mine := sandbox.HarnessMemoryFile{Path: stored("mine/SKILL.md"), Content: hermesSkill("mine")}
				same := sandbox.HarnessMemoryFile{Path: stored(name + "/SKILL.md"), Content: hermesSkill("theirs")}
				mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{mine}}
				if first {
					mem.Files = append(mem.Files, same)
				}
				next, setup := launchHermes(t, c.r, box, sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}})
				if len(setup.Files) != 0 || len(setup.Unseen) != 0 {
					t.Errorf("the first launch keeps %v as the setup's and %v unseen, want neither", setup.Files, setup.Unseen)
				}
				if !first {
					land()
				}
				others := func() (tree map[string]string, mine bool) {
					tree = treeOf(t, skills)
					_, mine = tree["/mine/SKILL.md"]
					maps.DeleteFunc(tree, func(p, _ string) bool { return within(p, "/mine") })
					return tree, mine
				}
				copied, _ := others()
				for _, when := range []string{"beside the copy", "a launch later"} {
					if got, seats := others(); !seats || !maps.Equal(got, copied) {
						t.Errorf("%s the seat's skill stands %v beside %v, want it beside the other run's %v", when, seats, got, copied)
					}
					if changes, _ := memoryTaken(t, c.r, box); len(changes) != 0 {
						t.Errorf("%s the take changes %v, want nothing", when, changes)
					}
					next, _ = launchHermes(t, c.r, box, sandbox.RunRequest{Memory: mem, MemorySetup: next})
				}
				paths := PathsFor(box)
				// Not [sharedListScopes], which leaves a directory a checkout may hold to the take.
				scopes := slices.DeleteFunc(memoryListScopes(paths, row, nil, nil), func(s memoryListScope) bool { return !s.skills })
				if len(scopes) != 1 {
					t.Fatalf("%s has %d directories runs' skills may stand in, want one", harness, len(scopes))
				}
				read, err := listScopes(t.Context(), box, paths, row, nil, scopes, memoryNameEach(), memoryBounds{files: 1, alone: 1})
				if err != nil {
					t.Fatal(err)
				}
				if len(read.unlisted) != 0 || !slices.Equal(keysOf(read.listed()), []string{mine.Path}) {
					t.Errorf("a listing of one file at most names %v and has %v unlisted, want the seat's skill alone",
						keysOf(read.listed()), read.unlisted)
				}
			})
		}
	}
}

// A NOTE MOVED INTO A SKILL OF THE RUN'S KEEPS ITS STORED COPY: once the run has
// ended the home's own stands at the skill's name, or nothing, so what the run
// wrote there is gone; the take still names each such skill the run changed or
// removed, which holds back every removal of the turn, and none it left as it
// was. A killed run's skills still stand, and are judged as they read; one whose
// put-back's list is lost counts as changed.
//
// Mutations, each red: judge by the home's own that is back; name none where no
// list is; name every one of a killed run; list a changed one as unchanged.
func TestANoteMovedIntoARunsSkillKeepsItsStoredCopy(t *testing.T) {
	t.Parallel()
	const note = "memories/MEMORY.md"
	skill := sandbox.Skill{Name: "deploy", Description: "How we deploy.", Body: "Run make deploy.\n"}
	page := "skills/" + skill.Listed() + "/SKILL.md"
	for name, c := range map[string]struct {
		edited, removed, killed, unlisted, own bool
		named                                  bool
	}{
		"left as it was":                         {},
		"left as it was, over the home's own":    {own: true},
		"changed":                                {edited: true, named: true},
		"changed, over the home's own":           {edited: true, own: true, named: true},
		"removed":                                {removed: true, named: true},
		"left as it was by a killed run":         {killed: true},
		"changed by a killed run":                {killed: true, edited: true, named: true},
		"left as it was, what says so gone":      {unlisted: true, named: true},
		"changed, what says which were not gone": {edited: true, unlisted: true, named: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			if c.own {
				put(t, home, page, "the setup's\n")
			}
			launchHermes(t, r, box, sandbox.RunRequest{Skills: []sandbox.Skill{skill}, MemorySetup: sandbox.MemorySetup{Made: true},
				Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: note, Content: "tag before deploying"}}}})
			if c.edited {
				put(t, home, page, readBoxFile(home, page)+"tag before deploying\n")
			}
			for rel, gone := range map[string]bool{note: true, page: c.removed} {
				if gone {
					if err := os.Remove(filepath.Join(home, rel)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if !c.killed {
				giveUpHermesSkills(t, box)
				giveUpHermesSkills(t, box) // a script's end may run it twice
				own := ""
				if c.own {
					own = "the setup's\n"
				}
				if got := readBoxFile(home, page); got != own {
					t.Fatalf("the premise: past the run the skill reads %q, want %q", got, own)
				}
			}
			if c.unlisted {
				if err := os.Remove(PathsFor(box).RunSkillsUnchanged()); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]executorkeep.LeftOutReason{}
			if c.named {
				want[page] = executorkeep.LeftDelivered
			}
			if got := leftByPath(take); !maps.Equal(got, want) || take.LeftOut.HoldRemovals() != c.named {
				t.Errorf("the take leaves out %v, holding removals: %v; want %v", got, take.LeftOut.HoldRemovals(), want)
			}
			if got := keysOf(changesByPath(take)); !slices.Equal(got, []string{note}) {
				t.Errorf("the take changes %v, want the note's removal alone", got)
			}
		})
	}
}

// A HOLD'S RECORDS BESIDE A SKILL ARE KNOWN BY THEIR EXACT NAMES: no memory
// carries one, and a file of the seat's that only begins like one is its own.
//
// Mutation, red: know a record by how its name begins.
func TestAHoldsRecordsAreKnownByTheirNames(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"SKILL.md.crewlet-shared": true, "SKILL.md.crewlet-shared.none": true, "SKILL.md.crewlet-shared.d": true,
		"SKILL.md.crewlet-shared.lock": true, "SKILL.md.crewlet-shared.lock.0a1b": true,
		"SKILL.md.crewlet-shared.lockn.0a1b": true, "SKILL.md.crewlet-shared.made": true,
		"SKILL.md.crewlet-shared.in.0a1b": true, "SKILL.md.crewlet-shared.dirs": true,
		"SKILL.md.crewlet-kept": true, "SKILL.md.crewlet-kept.1": true, "SKILL.md.crewlet-link": true,
		"SKILL.md.crewlet-kept.md": false, "SKILL.md.crewlet-links": false,
		"SKILL.md": false, "SKILL.md.crewlet-shared-notes.md": false, "SKILL.md.crewlet-shared.md": false,
		"notes.md.crewlet-shared": false,
	} {
		row, _ := memoryOf(HermesName)
		if got := row.neverCarried(".hermes/skills/deploy/" + name); got != want {
			t.Errorf("a file named %s is passed over: %v, want %v", name, got, want)
		}
	}
}
