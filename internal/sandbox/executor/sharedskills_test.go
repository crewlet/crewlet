package executor_test

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// skillSharer is a runner writing a run's own skills into a directory of the
// box home's: a box of it whose harness works until `$HOME/.go` stands
// ([waitGo]), and that directory.
type skillSharer struct {
	name   string
	box    func(*testing.T) (*executor.Runner, sandbox.Sandbox)
	skills func(executor.Paths) string
}

// skillSharers is each harness whose runs' skills go into the home's own.
func skillSharers() []skillSharer {
	of := map[string]func(executor.Paths) string{"grok": executor.Paths.GrokSkills, "muse": executor.Paths.MuseSkills}
	sharers := []skillSharer{{"codex", waitingCodexBox, executor.Paths.CodexSkills},
		{"hermes", func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
			return standInBox(t, executor.NewHermes(), map[string]string{
				"hermes": strings.Replace(hermesLoadsStandIn, observedRun, cutOnce+waitGo+observedRun, 1)})
		}, executor.Paths.HermesSkills}}
	for _, h := range sharedHolders {
		if skills, ok := of[h.name]; ok {
			sharers = append(sharers, skillSharer{h.name, func(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
				return standInBox(t, h.runner(), h.standIns)
			}, skills})
		}
	}
	return sharers
}

// waitingCodexBox is [codexBox] whose app-server listens once `$HOME/.go`
// stands, so its run works until then, and is cut by [cutOnce].
func waitingCodexBox(t *testing.T) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	runner, box, _ := codexBox(t, "0.171.0")
	bin := executor.PathsFor(box).BinDir()
	if err := os.Rename(bin+"/codex", bin+"/codex-stand-in"); err != nil {
		t.Fatal(err)
	}
	writeBoxStandIn(t, box, bin+"/codex", "#!/bin/sh\ncase \"$1 $2\" in 'app-server --listen') "+cutOnce+waitGo+
		";; esac\nexec '"+bin+"/codex-stand-in' \"$@\"\n")
	return runner, box
}

// sharing is two boxes of h whose homes link their skills directory to
// shared.
func (h skillSharer) sharing(t *testing.T, shared string) ([2]*executor.Runner, [2]sandbox.Sandbox) {
	t.Helper()
	var runners [2]*executor.Runner
	var boxes [2]sandbox.Sandbox
	for i := range boxes {
		runners[i], boxes[i] = h.box(t)
		at := h.skills(executor.PathsFor(boxes[i]))
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(shared, at); err != nil {
			t.Fatal(err)
		}
	}
	return runners, boxes
}

// startSkills starts a run handed skills.
func startSkills(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, skills ...sandbox.Skill) (sandbox.RunHandle, error) {
	t.Helper()
	return runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", Skills: skills, SkillLoads: loadsSkillLoads})
}

// endWaiting lets a run waiting on `$HOME/.go` ([waitGo]) end, and waits for it.
func endWaiting(t *testing.T, runner *executor.Runner, box sandbox.Sandbox, handle sandbox.RunHandle) {
	t.Helper()
	plantFile(t, filepath.Join(box.Home(), ".go"), "")
	awaitOver(t, runner, box, handle, time.Minute, "the released run is stuck")
}

// treeOf is every entry below dir, by its path: a file's text, a directory's
// "/".
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil || at == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, at)
		if tree[rel] = "/"; !d.IsDir() {
			tree[rel] = hostFile(t, at)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// asItWas holds dir to tree, as [treeOf] read it.
func asItWas(t *testing.T, when, dir string, tree map[string]string) {
	t.Helper()
	if got := treeOf(t, dir); !maps.Equal(got, tree) {
		t.Errorf("%s the skills directory holds %q, want it as it was, %q", when, got, tree)
	}
}

// deploySkill, and the same name under another text.
var (
	deploySkill  = sandbox.Skill{Name: "deploy", Description: "How we deploy.", Body: "Run make deploy."}
	releaseSkill = sandbox.Skill{Name: "deploy", Description: "How we deploy.", Body: "Run make release."}
	reviewSkill  = sandbox.Skill{Name: "review", Description: "How we review.", Body: "Read it twice."}
)

// A LAUNCH REMOVES ONLY THE SKILLS ITS OWN BOX WROTE: two boxes' homes link
// their harness's skills directory to one directory, and the first box's run
// works while the second's starts and ends. Handed another skill, the second
// writes and takes out its own; handed the same one, it writes nothing and
// whichever ends last takes it out; handed the first's name for another text,
// it is refused before anything of it is written or held, naming the file, and
// starts once the first run has ended. The first run's skill stands as written
// throughout, and the directory is as it was once both ended.
//
// Mutations, each red: clear every `crewlet:` skill at a launch; write a
// skill another run uses; take one out at the first holder's end; judge a
// skill after writing the one before it.
func TestALaunchRemovesOnlyTheSkillsItsOwnBoxWrote(t *testing.T) {
	t.Parallel()
	for _, h := range skillSharers() {
		for _, tc := range []struct {
			name      string
			second    []sandbox.Skill
			refused   bool
			firstEnds bool // before the second does
		}{
			{name: "another skill", second: []sandbox.Skill{reviewSkill}},
			{name: "the same skill", second: []sandbox.Skill{deploySkill}},
			{name: "the same skill, the first run ending first", second: []sandbox.Skill{deploySkill}, firstEnds: true},
			{name: "the same name for another text", second: []sandbox.Skill{reviewSkill, releaseSkill}, refused: true},
		} {
			t.Run(h.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				shared := filepath.Join(t.TempDir(), "dotfiles", "skills")
				plantFile(t, filepath.Join(shared, "kept", "SKILL.md"), "a person's\n")
				before := treeOf(t, shared)
				runners, boxes := h.sharing(t, shared)
				file := filepath.Join(shared, "crewlet:deploy", "SKILL.md")
				first, err := startSkills(t, runners[0], boxes[0], deploySkill)
				if err != nil {
					t.Fatalf("the first run's launch: %v", err)
				}
				wrote, err := os.Stat(file)
				if err != nil || !strings.Contains(hostFile(t, file), deploySkill.Body) {
					t.Fatalf("the first run's skill is not in the shared directory (%v), so this case shows nothing", err)
				}
				stands := func(when string) {
					t.Helper()
					if now, err := os.Stat(file); err != nil || !os.SameFile(wrote, now) || !now.ModTime().Equal(wrote.ModTime()) {
						t.Errorf("%s the first run's skill is not the file it wrote (%v)", when, err)
					}
				}
				// ONCE ITS HARNESS IS AT WORK: the run's script looks for its hold under the
				// hold's lock until then, and the lock is a file in the directory.
				waitForFile(t, filepath.Join(boxes[0].Home(), ".up"), "the first run's harness to start")
				working := treeOf(t, shared)
				second, err := startSkills(t, runners[1], boxes[1], tc.second...)
				stands("after the second launch")
				if tc.refused {
					if err == nil {
						t.Fatal("a launch started whose skill another run uses for another text")
					}
					for _, want := range []string{"crewlet:deploy/SKILL.md is in use by another run with another text",
						"launch it again once that run has ended, or 3 minutes after it was killed"} {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("the refusal does not say %q:\n%v", want, err)
						}
					}
					asItWas(t, "after the refused launch", shared, working)
					endWaiting(t, runners[0], boxes[0], first)
					asItWas(t, "once the first run ended", shared, before)
					if second, err = startSkills(t, runners[1], boxes[1], tc.second...); err != nil {
						t.Fatalf("the refused launch, tried again once the first run ended: %v", err)
					}
					if got := hostFile(t, file); !strings.Contains(got, releaseSkill.Body) {
						t.Errorf("the second run's skill holds %q", got)
					}
					endWaiting(t, runners[1], boxes[1], second)
					asItWas(t, "once both runs ended", shared, before)
					return
				}
				if err != nil {
					t.Fatalf("the second run's launch: %v", err)
				}
				at := filepath.Join(shared, tc.second[0].Listed(), "SKILL.md")
				if got := hostFile(t, at); !strings.Contains(got, tc.second[0].Body) {
					t.Errorf("the second run's skill holds %q", got)
				}
				order := []int{1, 0}
				if tc.firstEnds {
					order = []int{0, 1}
				}
				handles := []sandbox.RunHandle{first, second}
				for n, i := range order {
					endWaiting(t, runners[i], boxes[i], handles[i])
					if n == 0 {
						stands("after one run ended")
					}
				}
				asItWas(t, "once both runs ended", shared, before)
			})
		}
	}
}

// A RUN'S SKILLS LEAVE THE HOME'S SKILLS AS THEY WERE: where the home holds
// nothing at a skill's name, the person's own text, a file of theirs beside
// none, or their empty directory, the run's text stands there while it works,
// and each is as it was once it ends, or, cut before its script put anything
// back, once its box's next launch, handed no skill, has cleared it.
//
// Mutations, each red: drop the skills from a runner's put-back; remove a
// skill's directory whole, or one the run found; never remove one it made.
func TestARunsSkillsLeaveTheHomesAsTheyWere(t *testing.T) {
	t.Parallel()
	for _, h := range skillSharers() {
		for _, cut := range []bool{false, true} {
			name := h.name
			if cut {
				name += ", cut"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runner, box := h.box(t)
				dir := h.skills(executor.PathsFor(box))
				plantFile(t, filepath.Join(dir, "crewlet:review", "SKILL.md"), "a person's own\n")
				plantFile(t, filepath.Join(dir, "crewlet:notes", "notes.md"), "a person's notes\n")
				plantFile(t, filepath.Join(dir, "crewlet:unnamed", "SKILL.md"), "another box's\n")
				if err := os.MkdirAll(filepath.Join(dir, "crewlet:empty"), 0o700); err != nil {
					t.Fatal(err)
				}
				before := treeOf(t, dir)
				if cut {
					plantFile(t, filepath.Join(box.Home(), ".cut"), "")
				}
				skills := []sandbox.Skill{deploySkill, reviewSkill,
					{Name: "notes", Description: "How we take notes.", Body: "Write it down."},
					{Name: "empty", Description: "What we leave.", Body: "Leave nothing."}}
				handle, err := startSkills(t, runner, box, skills...)
				if err != nil {
					t.Fatalf("the launch: %v", err)
				}
				for _, s := range skills {
					if got := hostFile(t, filepath.Join(dir, s.Listed(), "SKILL.md")); !strings.Contains(got, s.Body) {
						t.Errorf("the run's %s holds %q", s.Listed(), got)
					}
				}
				if !cut {
					endWaiting(t, runner, box, handle)
					asItWas(t, "once the run ended", dir, before)
					return
				}
				awaitOver(t, runner, box, handle, time.Minute, "the cut run is stuck")
				if got := hostFile(t, filepath.Join(dir, "crewlet:deploy", "SKILL.md")); got == "" {
					t.Fatal("the cut run took its skills out itself, so this case shows nothing")
				}
				plantFile(t, filepath.Join(box.Home(), ".go"), "")
				if err = launched(t, runner, box); err != nil {
					t.Fatalf("the next launch: %v", err)
				}
				asItWas(t, "past the next launch", dir, before)
			})
		}
	}
}

// A DEAD RUN'S SKILL IS NEVER KEPT AS THE PERSON'S OWN: a run cut while it
// held a skill, its lease lapsed and its box gone or still kept, neither
// refuses another box's launch with another text nor leaves its own text to be
// put back: the launch puts back or removes what the dead run held first, so
// once it ends the directory holds what the person had there, their own text or
// nothing, and the kept box's next launch changes nothing of it. Until the lease
// has lapsed the launch is refused.
//
// Mutations, each red: hold the file as it stands where only a dead holder is
// left; let no lease count.
func TestADeadRunsSkillIsNeverKeptAsThePersonsOwn(t *testing.T) {
	t.Parallel()
	for _, h := range skillSharers() {
		for _, tc := range []struct {
			name, own string
			kept      bool // the dead run's box
		}{
			{name: "their own text there", own: "a person's own\n"},
			{name: "nothing there"},
			{name: "their own text there, the box kept", own: "a person's own\n", kept: true},
			{name: "nothing there, the box kept", kept: true},
		} {
			t.Run(h.name+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				shared := t.TempDir()
				file := filepath.Join(shared, "crewlet:deploy", "SKILL.md")
				if tc.own != "" {
					plantFile(t, file, tc.own)
				}
				before := treeOf(t, shared)
				runners, boxes := h.sharing(t, shared)
				plantFile(t, filepath.Join(boxes[0].Home(), ".cut"), "")
				dead, err := startSkills(t, runners[0], boxes[0], deploySkill)
				if err != nil {
					t.Fatalf("the dead run's launch: %v", err)
				}
				awaitOver(t, runners[0], boxes[0], dead, time.Minute, "the cut run is stuck")
				if !tc.kept {
					boxes[0].Close(context.WithoutCancel(t.Context()))
					if err = os.RemoveAll(executor.PathsFor(boxes[0]).WorkDir()); err != nil {
						t.Fatal(err)
					}
				}
				left := treeOf(t, shared)
				if _, err = startSkills(t, runners[1], boxes[1], releaseSkill); err == nil ||
					!strings.Contains(err.Error(), "is in use by another run with another text") {
					t.Fatalf("a launch within the dead run's lease answered %v, want it refused", err)
				}
				asItWas(t, "after the refused launch", shared, left)
				entries, err := filepath.Glob(file + ".crewlet-shared.d/*")
				if err != nil || len(entries) != 1 {
					t.Fatalf("the dead run left the entries %q (%v), want its one", entries, err)
				}
				lapsed := time.Now().Add(-time.Hour)
				if err = os.Chtimes(entries[0], lapsed, lapsed); err != nil {
					t.Fatal(err)
				}
				handle, err := startSkills(t, runners[1], boxes[1], releaseSkill)
				if err != nil {
					t.Fatalf("the launch beside a dead run's skill: %v", err)
				}
				if got := hostFile(t, file); !strings.Contains(got, releaseSkill.Body) {
					t.Errorf("the run's skill holds %q", got)
				}
				endWaiting(t, runners[1], boxes[1], handle)
				asItWas(t, "once the run ended", shared, before)
				if tc.kept {
					plantFile(t, filepath.Join(boxes[0].Home(), ".go"), "")
					if err = launched(t, runners[0], boxes[0]); err != nil {
						t.Fatalf("the kept box's next launch: %v", err)
					}
					asItWas(t, "past the kept box's next launch", shared, before)
				}
			})
		}
	}
}

// A DEAD RUN'S SKILL GOES AT THE NEXT LAUNCH OF ANY BOX THAT READS IT: a box
// whose run was cut never launches again, so its skill stays in the shared
// directory, listed to every run and to the person; once its lease has lapsed,
// another box's launch, handed no skill of its own, puts the directory back as
// it was.
//
// Mutation: look for dead runs' skills only at a launch handed some.
func TestADeadBoxesSkillGoesAtAnyLaunch(t *testing.T) {
	t.Parallel()
	for _, h := range skillSharers() {
		t.Run(h.name, func(t *testing.T) {
			t.Parallel()
			shared := t.TempDir()
			plantFile(t, filepath.Join(shared, "crewlet:review", "SKILL.md"), "a person's own\n")
			before := treeOf(t, shared)
			runners, boxes := h.sharing(t, shared)
			plantFile(t, filepath.Join(boxes[0].Home(), ".cut"), "")
			dead, err := startSkills(t, runners[0], boxes[0], deploySkill, reviewSkill)
			if err != nil {
				t.Fatalf("the dead run's launch: %v", err)
			}
			awaitOver(t, runners[0], boxes[0], dead, time.Minute, "the cut run is stuck")
			boxes[0].Close(context.WithoutCancel(t.Context()))
			entries, err := filepath.Glob(filepath.Join(shared, "*", "SKILL.md.crewlet-shared.d", "*"))
			if err != nil || len(entries) != 2 {
				t.Fatalf("the dead run left the entries %q (%v), want one a skill", entries, err)
			}
			lapsed := time.Now().Add(-time.Hour)
			for _, e := range entries {
				if err = os.Chtimes(e, lapsed, lapsed); err != nil {
					t.Fatal(err)
				}
			}
			plantFile(t, filepath.Join(boxes[1].Home(), ".go"), "")
			if err = launched(t, runners[1], boxes[1]); err != nil {
				t.Fatalf("the launch beside the dead run's skills: %v", err)
			}
			asItWas(t, "past the launch", shared, before)
		})
	}
}
