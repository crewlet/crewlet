package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// linkParent makes the directory the store's scope stands in, in box's home, a
// link to target, what it held moved there, and answers the link. The link is
// absolute where asked or where target lies outside the home. A keyed scope's is the directory
// above its keys', which the launch empties.
func (s linkedStore) linkParent(t *testing.T, box sandbox.Sandbox, target string, absolute bool) string {
	t.Helper()
	paths, dir := PathsFor(box), s.dir(t, box)
	if err := os.MkdirAll(dir, 0o755); err != nil { // a launch with nothing to restore makes none
		t.Fatal(err)
	}
	parent := filepath.Dir(dir)
	if s.scope.Key != nil {
		parent = filepath.Dir(parent)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(parent, target); err != nil {
		t.Fatal(err)
	}
	to := target
	if !absolute && within(target, paths.Home) {
		var err error
		if to, err = filepath.Rel(filepath.Dir(parent), target); err != nil {
			t.Fatal(err)
		}
	}
	link(t, to, parent)
	return parent
}

// movedDir is the store's directory where a launch that moved the row's memory
// keeps it, and whether the row's move takes this scope along.
func (s linkedStore) movedDir(t *testing.T, box sandbox.Sandbox) (string, bool) {
	t.Helper()
	if s.row.Move == nil || s.row.Move.Scopes[s.scope.Dir] == "" {
		return "", false
	}
	rec, row := readLaunchRecord(t, box), s.row.moved()
	for _, sc := range row.Scopes {
		if sc.Dir == s.scope.Dir {
			rel, ok := sc.inBox(rec.Places)
			if !rec.Moved || !ok {
				t.Fatalf("the launch did not move %s: %+v", s.scope.stored(), rec)
			}
			return path.Join(row.Root(PathsFor(box)), rel), true
		}
	}
	return "", false
}

// A SCOPE WHOSE PARENT LIES OUTSIDE THE BOX'S HOME IS NOT THE BOX'S TO EMPTY,
// RESTORE OR TAKE: over every store but a harness's own folder, two launches,
// two takes and a revert leave every byte there as the person and the harness
// left it, and name the scope; a harness with a variable for it keeps the seat's
// memory in a directory of the box's own instead, restored and taken there. One
// inside the home, whatever link leads to it, relative or absolute, is restored
// and taken as ever, launch after launch.
//
// Mutations, each red: judge no parent at the clear, or at the take; judge by a
// link's standing above; judge private scopes alone; write by the path as it is
// spelled; list a shared scope there for the setup; restore there; move no
// memory, or tell the take nothing of it.
func TestAScopeWhoseParentLiesOutsideTheHomeIsNotTheBoxs(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		for _, lies := range []string{"outside", "inside", "inside, absolute"} {
			outside := lies == "outside"
			t.Run(name+"/"+lies, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
				at := s.dir(t, box)
				put(t, at, s.under(s.files[0]), "a person's of the same name\n")
				put(t, at, theOwnFile, theOwnText)
				target := filepath.Join(PathsFor(box).Home, "dotfiles", "theirs")
				if outside {
					target = filepath.Join(t.TempDir(), "theirs")
				}
				parent := s.linkParent(t, box, target, lies == "inside, absolute")
				if err := os.Remove(PathsFor(box).memoryLaunchRecord()); err != nil {
					t.Fatal(err)
				}
				src := sandbox.MemorySetup{Made: true}
				launches := 2
				if s.stands && !outside {
					launches = 1 // no clear empties it, so the next finds what the run left
				}
				for i := range launches {
					before := treeOf(t, target)
					src = sandbox.MemorySetup{From: launchMemory(t, s.runner, box, s.memory(), src)}
					if outside && !maps.Equal(treeOf(t, target), before) {
						t.Fatalf("launch %d changed the person's directory:\n%v\nwant\n%v", i, treeOf(t, target), before)
					}
					for _, listed := range readLaunchRecord(t, box).Setup {
						for f := range listed.Files {
							if outside && within(path.Join(PathsFor(box).Home, f), at) {
								t.Errorf("launch %d records the person's %s as the setup's", i, f)
							}
						}
					}
					kept, want := at, executorkeep.LeftOutReason("")
					moved, goes := "", false
					if outside {
						moved, goes = s.movedDir(t, box)
						want = executorkeep.LeftPlaceUnusable
					}
					if goes {
						kept, want = moved, ""
					}
					if want == "" && readBoxFile(kept, s.under(s.files[1])) != "the second note\n" {
						t.Errorf("launch %d did not restore the seat's memory at %s", i, kept)
					}
					put(t, kept, s.under(s.files[1]), "the second note, changed\n")
					before = treeOf(t, target)
					take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
					if err != nil {
						t.Fatal(err)
					}
					if got := leftByPath(take)[s.scope.stored()]; got != want {
						t.Errorf("take %d names the scope %q, want %q", i, got, want)
					}
					_, changed := changesByPath(take)[s.files[1]]
					if changed != (want == "") || slices.ContainsFunc(take.Changes, executorkeep.FileChange.Removed) {
						t.Errorf("take %d hands back %v, want the run's change of %s: %v, and no removal", i,
							takenPaths(take), s.files[1], want == "")
					}
					if s.scope.Shared && outside {
						if _, err = s.runner.RevertSetup(t.Context(), box, src.From); err != nil {
							t.Fatal(err)
						}
					}
					if !maps.Equal(treeOf(t, target), before) {
						t.Errorf("take %d changed the person's directory", i)
					}
				}
				if fi, err := os.Lstat(parent); err != nil || fi.Mode()&os.ModeSymlink == 0 {
					t.Errorf("the person's link is gone (%v)", err)
				}
			})
		}
	}
}

// TWO BOXES OVER ONE DIRECTORY OUTSIDE BOTH HOMES KEEP APART: each launch
// leaves the other's run its files, neither's take carries what the other's
// wrote there, nor calls anything removed, and what a harness with a variable
// for it wrote in a directory of its box's own is that box's alone.
//
// Mutations, each red: judge no parent at the clear, or at the take.
func TestTwoBoxesOverOneDirectoryTakeNothingOfEachOthers(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			target := filepath.Join(t.TempDir(), "theirs")
			boxes := []sandbox.Sandbox{storesBox(t), storesBox(t)}
			var dirs []string
			for i, box := range boxes {
				launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
				to := target
				if i > 0 {
					to = filepath.Join(t.TempDir(), "unused")
				}
				dir := s.dir(t, box)
				parent := s.linkParent(t, box, to, true)
				if i > 0 {
					if err := os.Remove(parent); err != nil {
						t.Fatal(err)
					}
					link(t, target, parent)
				}
				launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				if moved, goes := s.movedDir(t, box); goes {
					dir = moved
				}
				put(t, dir, s.under(s.files[1]), "changed in box "+box.ID()+"\n")
				dirs = append(dirs, dir)
			}
			before := treeOf(t, target)
			_, goes := s.movedDir(t, boxes[0])
			for i, box := range boxes {
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				var want []string
				if goes {
					want = []string{s.files[1]}
				}
				if got := takenPaths(take); !slices.Equal(got, want) {
					t.Errorf("box %d's take hands back %v, want %v", i, got, want)
				}
				if goes && !strings.Contains(*take.Changes[0].Captured, box.ID()) {
					t.Errorf("box %d's take carries %q, another box's", i, *take.Changes[0].Captured)
				}
			}
			if !maps.Equal(treeOf(t, target), before) {
				t.Errorf("a take changed the shared directory:\n%v\nwant\n%v", treeOf(t, target), before)
			}
			// By where they really lie: each box names them under its own home.
			shared, err := filepath.EvalSymlinks(target)
			if err != nil {
				t.Fatal(err)
			}
			for i, dir := range dirs {
				var really string
				if really, err = filepath.EvalSymlinks(dir); err != nil || within(really, shared) == goes {
					t.Errorf("box %d's run kept the memory at %s (%v), in the shared directory: want %v", i, really, err, !goes)
				}
			}
		})
	}
}

// A PARENT THE RUN MOVED OUT OF THE HOME IS JUDGED AT THE TAKE AGAIN: what the
// run left there is not taken, nothing the launch restored is called removed,
// and the next launch empties nothing of it.
//
// Mutation, red: judge the parent at the launch alone.
func TestAParentTheRunMovedOutsideTakesNothing(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			from := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			dir, target := s.dir(t, box), filepath.Join(t.TempDir(), "theirs")
			s.linkParent(t, box, target, true)
			if err := os.Remove(filepath.Join(dir, s.under(s.files[0]))); err != nil {
				t.Fatal(err)
			}
			put(t, dir, s.under(s.files[1]), "changed\n")
			before := treeOf(t, target)
			take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil || len(take.Changes) != 0 ||
				leftByPath(take)[s.scope.stored()] != executorkeep.LeftPlaceUnusable {
				t.Errorf("the take hands back %v and leaves out %v (%v), want nothing and the scope %q", takenPaths(take),
					take.LeftOut.Files, err, executorkeep.LeftPlaceUnusable)
			}
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: from})
			if after := treeOf(t, target); !maps.Equal(after, before) {
				t.Errorf("the next launch changed what lies outside the home:\n%v\nwant\n%v", after, before)
			}
		})
	}
}

// A HARNESS'S MEMORY MOVES ONLY WHERE THE LAUNCH HAS TO, and the variable says
// so to it once: a person's setting that names a directory stands, outside the
// home left alone and named; and once the harness's own lies in the home again,
// the launch keeps it there and empties the one it moved it to.
//
// Mutations, each red: move a directory a setting chose; hand the run no
// variable, or two; leave the moved directory's files standing.
func TestAMovedMemoryIsTheLaunchsOwnChoiceAlone(t *testing.T) {
	t.Parallel()
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
	t.Run("a setting's", func(t *testing.T) {
		t.Parallel()
		r, box, _ := memoryBox(t)
		home, theirs := PathsFor(box).Home, t.TempDir()
		put(t, home, ".claude/settings.json", `{"autoMemoryDirectory":"~/notes/memory"}`)
		put(t, theirs, "memory/own.md", theOwnText)
		link(t, theirs, filepath.Join(home, "notes"))
		before := treeOf(t, theirs)
		launchClaudeMemory(t, r, box, mem)
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil || len(take.Changes) != 0 || leftByPath(take)[claudeAutoMemoryStored] != executorkeep.LeftPlaceUnusable {
			t.Errorf("the take hands back %v and leaves out %v (%v)", takenPaths(take), take.LeftOut.Files, err)
		}
		if rec := readLaunchRecord(t, box); rec.Moved || !maps.Equal(treeOf(t, theirs), before) {
			t.Errorf("the launch moved the memory a setting placed (%v), or touched it", rec.Moved)
		}
	})
	for _, r := range []*Runner{NewClaudeCode(), NewQwenCode()} {
		t.Run(r.harness.Name(), func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			paths := PathsFor(box)
			row, _ := memoryOf(r.harness.Name())
			var files []sandbox.HarnessMemoryFile
			top := ""
			for _, sc := range row.moved().Scopes {
				if sc.At == "" {
					continue
				}
				top = filepath.Join(paths.Home, strings.Split(sc.Dir, "/")[0])
				if sc.File {
					files = append(files, sandbox.HarnessMemoryFile{Path: sc.stored(), Content: "{}\n"})
					continue
				}
				files = append(files, sandbox.HarnessMemoryFile{Path: sc.stored() + "/a.md", Content: "a\n"})
				if _, in := row.scopeOf(paths, sc.stored()+"/a.md"); !in {
					t.Fatalf("%s's scope %s takes no a.md", r.harness.Name(), sc.stored())
				}
			}
			theirs := t.TempDir()
			link(t, theirs, top)
			pinned := func(want string) {
				t.Helper()
				req := sandbox.RunRequest{Memory: memoryOfFiles(files...), MemorySetup: sandbox.MemorySetup{Made: true}}
				setup, err := r.clearMemory(t.Context(), box, paths, req, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = r.restoreMemory(t.Context(), box, paths, req, setup); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, p := range r.movedPins(setup.placing, paths, r.harness.Pins(t.Context(), req, paths)) {
					if p.Name == row.Move.Name {
						got = append(got, p.Value)
					}
				}
				if own := strings.Join(got, "|"); own != want {
					t.Errorf("the run is told %q of where to keep its memory, want %q", own, want)
				}
			}
			own := filepath.Join(paths.Home, row.Move.Value)
			pinned(own)
			held := 0
			for _, about := range treeOf(t, own) {
				if about != "directory" {
					held++
				}
			}
			if held != len(files) || len(treeOf(t, theirs)) != 1 {
				t.Errorf("the box's own directory holds %d of the seat's %d files, the person's %v", held, len(files), treeOf(t, theirs))
			}
			if err := os.Remove(top); err != nil {
				t.Fatal(err)
			}
			back := ""
			if r.harness.Name() == QwenCodeName {
				back = paths.QwenMemoryDir()
			}
			pinned(back)
			for p, about := range treeOf(t, own) {
				if about != "directory" {
					t.Errorf("the directory the launch no longer uses still holds %s", p)
				}
			}
		})
	}
}

// A LAUNCH THAT LEAVES CLAUDE CODE'S NOTES ALONE OUTSIDE THE BOX SAYS WHAT PUT THEM
// THERE: once, by the setting's name, whether it names the place or a link leads on from
// there; a link alone is said without one, its folder's apart, and notes in the home are
// not named. Not parallel: it reads the log.
//
// Mutations, each red: say none a setting names outside the home; leave the setting out.
func TestALaunchNamesTheSettingThatKeepsNotesOutsideTheBox(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	theirs := t.TempDir()
	notes := []string{claudeAutoMemoryStored}
	for name, tc := range map[string]struct {
		settings string
		scopes   []string // left alone, a line of the log each
		by       string
	}{
		"none":                     {settings: `{}`},
		"a setting, in the home":   {settings: `{"autoMemoryDirectory":"~/notes"}`},
		"a setting, by name":       {settings: `{"autoMemoryDirectory":"` + theirs + `/n"}`, scopes: notes, by: `"autoMemoryDirectory"`},
		"a setting, behind a link": {settings: `{"autoMemoryDirectory":"~/linked/n"}`, scopes: notes, by: `"autoMemoryDirectory"`},
		"a settings file's variable": {settings: `{"env":{"` + claudeMemoryOverride + `":"` + theirs + `/n"}}`, scopes: notes,
			by: `"` + claudeMemoryOverride + `"`},
		"the remote directory": {settings: `{"env":{"` + claudeRemoteMemory + `":"` + theirs + `/r"}}`,
			by: `"` + claudeRemoteMemory + `"`},
		"a link alone": {scopes: []string{claudeUserAgentStored + `","` + claudeSkillsScope.Dir, claudeFolder}},
	} {
		t.Run(name, func(t *testing.T) {
			r, box, _ := memoryBox(t)
			home := PathsFor(box).Home
			link(t, theirs, filepath.Join(home, "linked"))
			if tc.settings != "" {
				put(t, home, ".claude/settings.json", tc.settings)
			} else {
				if err := os.RemoveAll(PathsFor(box).ClaudeConfigDir()); err != nil {
					t.Fatal(err)
				}
				link(t, theirs, PathsFor(box).ClaudeConfigDir())
			}
			logs.Reset()
			launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"}))
			said, want := logs.String(), len(tc.scopes)
			if tc.by != "" {
				want = 1
			}
			if lines := strings.Count(said, "harness_memory_left_alone"); lines != want {
				t.Errorf("the launch logged %s: %d scopes left alone, want %d", said, lines, want)
			}
			for _, scope := range tc.scopes {
				if !strings.Contains(said, `"scopes":["`+scope+`"]`) {
					t.Errorf("the launch logged %s, want %s left alone", said, scope)
				}
			}
			if named := strings.Contains(said, `"settings":[`+tc.by+`]`); named != (tc.by != "") || !named && strings.Contains(said, `"settings"`) {
				t.Errorf("the launch logged %s, want the setting named %q", said, tc.by)
			}
		})
	}
}

// A SHARED SCOPE WHOSE SETUP NO LAUNCH SAW IS LEFT ALONE FOR AS LONG AS ITS BOX
// IS KEPT: what stands there once it lies in the home may be the setup's or the
// person's, so no launch, take or revert after it removes a file there, restores
// one beside it or takes one: not those a listing leaves out as the seat's
// (the curator's records), nor one added since.
//
// Mutations, each red: record it as a scope the setup left nothing in; record no
// hidden one; carry it to no later launch; empty it at a launch, or at a revert;
// have the revert name nothing; list it at the next turn's launch.
func TestAScopeWhoseSetupNoLaunchSawIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]func(t *testing.T, at string){
		"outside the home": func(t *testing.T, at string) {
			theirs := t.TempDir()
			put(t, theirs, "skills/own/SKILL.md", hermesSkill("own"))
			link(t, theirs, at)
		},
		"behind a link that leads nowhere": func(t *testing.T, at string) { link(t, "dotfiles/hermes", at) },
		"below a file":                     func(t *testing.T, at string) { put(t, filepath.Dir(at), filepath.Base(at), "no directory\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")})
			if err := os.RemoveAll(home); err != nil {
				t.Fatal(err)
			}
			hide(t, home)
			last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			if err := os.RemoveAll(home); err != nil { // the link or the file, never what it led to
				t.Fatal(err)
			}
			put(t, home, "skills/own/SKILL.md", hermesSkill("own"))
			put(t, home, "skills/own/notes.md", "a person's own\n")
			put(t, home, "skills/.archive/old/SKILL.md", hermesSkill("old"))
			put(t, home, "skills/.usage.json", `{"own":{"use_count":1}}`)
			skills := filepath.Join(home, "skills")
			before := treeOf(t, skills)
			stands := func(after string) {
				t.Helper()
				if got := treeOf(t, skills); !maps.Equal(got, before) {
					t.Fatalf("after %s the skills are\n%v\nwant them as they stood\n%v", after, got, before)
				}
			}
			for _, launch := range []string{"the next launch", "the one after it"} {
				last = launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
				stands(launch)
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if why := leftByPath(take)[hermesSkillsDir]; err != nil || len(take.Changes) != 0 || why != executorkeep.LeftSetupUnknown {
					t.Errorf("%s: the take hands back %v and names the scope %q (%v), want nothing and %q", launch, takenPaths(take),
						why, err, executorkeep.LeftSetupUnknown)
				}
			}
			for _, turn := range []string{"the next turn", "the one after it"} {
				reverted, err := r.RevertSetup(t.Context(), box, last)
				if err != nil || len(reverted.Lost) != 0 || !slices.Equal(reverted.Unseen, []string{hermesSkillsDir}) {
					t.Errorf("%s: the revert names %+v (%v), want %s unseen", turn, reverted, err, hermesSkillsDir)
				}
				stands(turn + "'s revert")
				last = launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true, Reverted: reverted})
				stands(turn + "'s launch")
				put(t, home, "skills/own/added in "+turn+".md", "a person's own\n")
				before = treeOf(t, skills)
				last = launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
				stands(turn + "'s second launch")
			}
		})
	}
}

// A SHARED SCOPE NO LAUNCH LISTS IS THE SEAT'S AGAIN ONCE IT LIES IN THE HOME:
// in the workspace, a repository's, its files were never told apart, so a launch
// or a revert that found it outside costs the seat nothing after.
//
// Mutation, red: name such a scope unseen.
func TestASharedScopeNoLaunchListsComesBackWithItsHome(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		if !s.stands {
			continue
		}
		for _, turn := range []string{"the job's next launch", "the next turn's"} {
			t.Run(name+"/"+turn, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
				at, target := s.dir(t, box), filepath.Join(t.TempDir(), "theirs")
				parent := s.linkParent(t, box, target, true)
				last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				src := sandbox.MemorySetup{From: last}
				if turn == "the next turn's" {
					reverted, err := s.runner.RevertSetup(t.Context(), box, last)
					if err != nil || len(reverted.Lost)+len(reverted.Unseen) != 0 {
						t.Errorf("the revert names %+v (%v), want nothing", reverted, err)
					}
					src = sandbox.MemorySetup{Made: true, Reverted: reverted}
				}
				if err := errors.Join(os.Remove(parent), os.Rename(target, parent)); err != nil {
					t.Fatal(err)
				}
				launchMemory(t, s.runner, box, s.memory(), src)
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
				if why := leftByPath(take)[s.scope.stored()]; err != nil || why != "" || !s.holds(at, s.memory()) {
					t.Errorf("back in the home the scope is left out as %q (%v), its files restored: %v", why, err,
						s.holds(at, s.memory()))
				}
			})
		}
	}
}

// WHAT A REVERT COULD NOT REACH IS NOT THE SETUP'S LATER: the seat's restored
// files stand in it, so once the steps bring the scope back into the home no
// launch lists them as the setup's.
//
// Mutations, each red: have the revert name nothing it passed over as outside, or
// as hidden.
func TestAScopeTheRevertCouldNotReachIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]func(t *testing.T, at, moved string){
		"outside the home": func(t *testing.T, at, moved string) { link(t, moved, at) },
		"below a file":     func(t *testing.T, at, _ string) { put(t, filepath.Dir(at), filepath.Base(at), "no directory\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: "skills/mine/SKILL.md", Content: hermesSkill("mine")})
			put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
			last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			skills, moved := filepath.Join(home, "skills"), filepath.Join(t.TempDir(), "hermes")
			before := treeOf(t, skills)
			if err := os.Rename(home, moved); err != nil {
				t.Fatal(err)
			}
			hide(t, home, moved)
			reverted, err := r.RevertSetup(t.Context(), box, last)
			if err != nil || len(reverted.Lost) != 0 || !slices.Equal(reverted.Unseen, []string{hermesSkillsDir}) {
				t.Errorf("the revert names %+v (%v), want %s unseen", reverted, err, hermesSkillsDir)
			}
			if err := errors.Join(os.Remove(home), os.Rename(moved, home)); err != nil { // a step's doing
				t.Fatal(err)
			}
			last = launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true, Reverted: reverted})
			if rec := readLaunchRecord(t, box); len(rec.Setup) != 0 {
				t.Errorf("the launch calls %v the setup's", slices.Sorted(maps.Keys(rec.Setup)))
			}
			launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
			if got := treeOf(t, skills); !maps.Equal(got, before) {
				t.Errorf("after the next turn's launches the skills are\n%v\nwant them as they stood\n%v", got, before)
			}
		})
	}
}

// A SETUP FILE A REVERT COULD NOT PUT BACK COSTS THE SEAT ONE JOB'S SKILLS: the
// next launch lists the scope afresh, and the one after it restores and takes.
//
// Mutation, red: carry a lost scope from the record to the launch after it.
func TestALostSetupFileCostsOneJob(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	const setup, mine = "skills/from-setup/SKILL.md", "skills/mine/SKILL.md"
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: mine, Content: hermesSkill("mine")})
	put(t, home, setup, hermesSkill("from-setup"))
	last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
	put(t, home, setup, "a run's rewrite\n")
	if err := os.RemoveAll(PathsFor(box).memorySetupCopy()); err != nil {
		t.Fatal(err)
	}
	reverted, err := r.RevertSetup(t.Context(), box, last)
	if err != nil || len(reverted.Unseen) != 0 || !slices.Equal(reverted.Lost, []string{hermesSkillsDir}) {
		t.Fatalf("the premise: the revert names %+v (%v), want %s lost", reverted, err, hermesSkillsDir)
	}
	put(t, home, setup, hermesSkill("from-setup")) // the step run again
	src := sandbox.MemorySetup{Made: true, Reverted: reverted}
	for _, want := range []executorkeep.LeftOutReason{executorkeep.LeftSetupUnknown, ""} {
		last = launchMemory(t, r, box, mem, src)
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if err != nil || leftByPath(take)[hermesSkillsDir] != want || (readBoxFile(home, mine) != "") != (want == "") {
			t.Errorf("a take names the scope %q (%v) with the seat's skill reading %q, want %q", leftByPath(take)[hermesSkillsDir], err,
				readBoxFile(home, mine), want)
		}
		src = sandbox.MemorySetup{From: last}
	}
}

// A STORE IS RESTORED BEHIND AN ABSOLUTE LINK THAT STAYS IN THE HOME, where its
// directory really lies.
//
// Mutation, red: stream it to the path as it is spelled.
func TestAStoreIsRestoredBehindAnAbsoluteLinkInTheHome(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	home := PathsFor(box).Home
	row := databaseRow
	row.Root = func(p Paths) string { return path.Join(p.Home, "state") }
	really := filepath.Join(home, "dotfiles", "state")
	if err := os.MkdirAll(really, 0o755); err != nil {
		t.Fatal(err)
	}
	link(t, really, filepath.Join(home, "state"))
	want := storeFixture(t, "wal-only.store")
	if _, err := r.restoreRow(t.Context(), box, PathsFor(box), sandbox.RunRequest{Memory: &sandbox.HarnessMemory{
		Files: []sandbox.HarnessMemoryFile{{Path: declaredAt, Store: heldStore([]byte(want))}}}}, noSetup, row); err != nil {
		t.Fatal(err)
	}
	if got := readBoxFile(really, declaredAt); got != want || len(readLaunchRecord(t, box).NotRestored) != 0 {
		t.Errorf("the store holds %d bytes, want %d, and the launch names %v not restored", len(got), len(want),
			readLaunchRecord(t, box).NotRestored)
	}
}

// A LAUNCH SAYS IN ITS LOG WHICH SCOPES IT LEFT ALONE, AND WHY: the take's one
// reason reads alike for a person's directory elsewhere and for one the box
// failed at.
//
// NOT PARALLEL: it reads the process's log, which parallel cases write to.
//
// Mutations, each red: log nothing; name every scope as outside the home; log no
// link a launch found at a shared scope, or say the setup's of none.
func TestALaunchLogsWhyItLeftAScopeAlone(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	leftAlone := func(t *testing.T) (scopes, said []string) {
		t.Helper()
		for line := range strings.Lines(logs.String()) {
			var l struct {
				Detail string
				Scopes []string
			}
			if err := json.Unmarshal([]byte(line), &l); err != nil {
				t.Fatal(err)
			}
			if len(l.Scopes) > 0 {
				scopes, said = append(scopes, l.Scopes...), append(said, l.Detail)
			}
		}
		return scopes, said
	}
	for name, s := range linkedStores(t) {
		if !s.stands {
			continue
		}
		t.Run("a link at "+name, func(t *testing.T) {
			box := storesBox(t)
			first := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			at := path.Join(s.row.Root(PathsFor(box)), s.scope.Dir)
			if err := os.RemoveAll(at); err != nil {
				t.Fatal(err)
			}
			link(t, leadTarget(t, box, leadsHome), at)
			logs.Reset()
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: first})
			if scopes, said := leftAlone(t); len(said) != 1 || !strings.Contains(said[0], "a link stands") ||
				!slices.Equal(scopes, []string{s.scope.stored()}) {
				t.Errorf("the launch says %q of %v, want the run's link once", said, scopes)
			}
		})
	}
	t.Run("a link the setup left", func(t *testing.T) {
		r, box, home := hermesMemoryBox(t)
		for _, dir := range []string{"memories", hermesSkillsDir} {
			if err := os.RemoveAll(filepath.Join(home, dir)); err != nil {
				t.Fatal(err)
			}
			link(t, t.TempDir(), filepath.Join(home, dir))
		}
		logs.Reset()
		launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
		if scopes, said := leftAlone(t); len(said) != 1 || !strings.Contains(said[0], "a link the box's setup made") ||
			!slices.Equal(slices.Sorted(slices.Values(scopes)), []string{"memories", hermesSkillsDir}) {
			t.Errorf("the launch says %q of %v, want the setup's two links once", said, scopes)
		}
	})
	t.Run("a shared directory whose setup nothing lists", func(t *testing.T) {
		r, box, _ := hermesMemoryBox(t)
		logs.Reset()
		launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{})
		if scopes, said := leftAlone(t); len(said) != 1 || !strings.Contains(said[0], "could not be listed") ||
			!slices.Equal(scopes, []string{hermesSkillsDir}) {
			t.Errorf("the launch says %q of %v, want the skills once", said, scopes)
		}
	})
	const memories = "memories"
	for name, tc := range map[string]struct {
		at     func(t *testing.T, home string)
		says   string
		shared bool // the skills as well
	}{
		"outside the home": {says: "really lies outside the box's home", shared: true, at: func(t *testing.T, home string) {
			link(t, t.TempDir(), home)
		}},
		"behind a link that leads nowhere": {says: "leads nowhere", shared: true, at: func(t *testing.T, home string) {
			link(t, "nowhere", home)
		}},
		"holding a closed directory": {says: "could not empty", at: func(t *testing.T, home string) {
			put(t, home, memories+"/closed/a.md", "")
			closeDir(t, filepath.Join(home, memories, "closed"))
		}},
		"as ever": {at: func(t *testing.T, home string) { put(t, home, memories+"/a.md", "") }},
	} {
		t.Run(name, func(t *testing.T) {
			r, box, home := hermesMemoryBox(t)
			if err := os.RemoveAll(home); err != nil {
				t.Fatal(err)
			}
			tc.at(t, home)
			logs.Reset()
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			scopes, said := leftAlone(t)
			if tc.says == "" {
				if len(said) != 0 {
					t.Errorf("the launch says %q of %v, want nothing", said, scopes)
				}
				return
			}
			if len(said) != 1 || !strings.Contains(said[0], tc.says) || !slices.Contains(scopes, memories) ||
				slices.Contains(scopes, hermesSkillsDir) != tc.shared {
				t.Errorf("the launch says %q of %v, want %q once", said, scopes, tc.says)
			}
		})
	}
}
