package executor

import (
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
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// setupLinked is a box whose setup, a person's, left a link to target at the store's
// directory, which it answers: where a launch places the scope is learned from one in the
// same box, emptied after it, a placed scope's directory being named after the box's path.
func (s linkedStore) setupLinked(t *testing.T, target string) (box sandbox.Sandbox, dir string) {
	t.Helper()
	box = storesBox(t)
	launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	dir = s.dir(t, box)
	for _, gone := range []string{dir, PathsFor(box).memoryLaunchRecord()} {
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
	}
	link(t, target, dir)
	return box, dir
}

// person is a directory of a person's own with notes named as the seat's files are.
func (s linkedStore) person(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "theirs")
	put(t, dir, theOwnFile, theOwnText)
	put(t, dir, s.under(s.files[0]), "a person's of the same name\n")
	return dir
}

// takes is a take of box's last launch, which must change the stored files changed alone,
// remove none, and name the scope why, or count it among those past the most a take names.
func (s linkedStore) takes(t *testing.T, box sandbox.Sandbox, when string, why executorkeep.LeftOutReason,
	changed ...string) sandbox.MemoryTake {

	t.Helper()
	take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(changesByPath(take)))
	left, named := leftByPath(take)[s.scope.stored()]
	if !named && take.LeftOut.More > 0 {
		left = why
	}
	if left != why || !slices.Equal(got, changed) || slices.ContainsFunc(take.Changes, executorkeep.FileChange.Removed) {
		t.Errorf("%s: the take changes %v and names the scope %q, want %v, no removal, and %q", when, got, left, changed, why)
	}
	return take
}

// leads fails the test unless dir is a link to target still.
func leads(t *testing.T, when, dir, target string) {
	t.Helper()
	if got, err := os.Readlink(dir); err != nil || got != target {
		t.Errorf("%s the memory directory leads to %q (%v), want %q still", when, got, err, target)
	}
}

// A LINK THE BOX'S SETUP LEFT AT A MEMORY DIRECTORY STAYS, WHEREVER IT LEADS, AND COSTS
// NOBODY A FILE: over every store of the harness memory table, two launches leave it and
// what it leads to as they were, and a take reads nothing there and calls nothing
// removed, so the seat's stored files stand and a box without the link gets them whole. A
// harness with a variable for the directory keeps the seat's in one of the box's own.
//
// Mutations, each red: empty the scope at the link; close no scope to the restore, which
// writes behind it; note nothing; carry the note to no later launch; move no memory.
func TestALinkTheSetupLeftAtAMemoryDirectoryStays(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		for _, lead := range linkLeads {
			t.Run(name+"/"+lead, func(t *testing.T) {
				t.Parallel()
				target := filepath.Join(t.TempDir(), "mem")
				box, dir := s.setupLinked(t, target)
				if lead == leadsHome {
					target = leadTarget(t, box, lead)
					if err := os.Remove(dir); err != nil {
						t.Fatal(err)
					}
					link(t, target, dir)
				}
				if lead != leadsNowhere {
					put(t, target, theOwnFile, theOwnText)
					put(t, target, s.under(s.files[0]), "a person's of the same name\n")
				}
				before, open := treeOf(t, target), func() {}
				if lead == leadsClosed {
					open = closeDir(t, target)
				}
				src := sandbox.MemorySetup{Made: true}
				for i := range 2 {
					src = sandbox.MemorySetup{From: launchMemory(t, s.runner, box, s.memory(), src)}
					leads(t, "after a launch", dir, target)
					why, changed := executorkeep.LeftPlaceUnusable, []string(nil)
					if moved, goes := s.movedDir(t, box); goes {
						if why = ""; i == 0 && !s.holds(moved, s.memory()) {
							t.Error("the launch did not restore the seat's files in the box's own directory")
						}
						put(t, moved, s.under(s.files[1]), "the second note, changed\n")
						changed = []string{s.files[1]}
					}
					s.takes(t, box, "with the link", why, changed...)
				}
				open()
				if after := treeOf(t, target); !maps.Equal(after, before) {
					t.Errorf("behind the link two launches and takes left\n%v\nwant\n%v", after, before)
				}
				box = storesBox(t)
				launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				if !s.holds(s.dir(t, box), s.memory()) {
					t.Error("a box without the link did not get the seat's files whole")
				}
			})
		}
	}
}

// THE NOTE SAYS THAT THE SETUP MADE A LINK HERE, NEVER WHERE IT LED: one a run points
// elsewhere is read no more than the setup's own, and a directory a run puts in its place
// is an ordinary one of the box's from the next launch on, restored and taken, until a
// link stands there again.
//
// Mutations, each red: hold the link to where it led; keep leaving out a scope whose
// link is gone; judge the take by the launch alone; list a shared scope there for the
// setup, which leaves it unknown.
func TestARunMayChangeWhatStandsWhereTheSetupLeftALink(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			theirs, others := s.person(t), s.person(t)
			before := treeOf(t, theirs)
			box, dir := s.setupLinked(t, theirs)
			relink := func(target string) {
				t.Helper()
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if target != "" {
					link(t, target, dir)
				}
			}
			leftOut := func() executorkeep.LeftOutReason {
				if _, goes := s.movedDir(t, box); goes {
					return ""
				}
				return executorkeep.LeftPlaceUnusable
			}
			last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			relink(others)
			s.takes(t, box, "with the link led elsewhere", leftOut())
			last = launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: last})
			leads(t, "after the next launch", dir, others)
			s.takes(t, box, "after the next launch", leftOut())

			relink("")
			put(t, dir, s.under(s.files[1]), "a run's\n")
			// Whole, as Hermes Agent is taken to have left a file in no skill's directory.
			put(t, dir, s.under(s.files[0]), s.memory().Files[0].Content+"a run's\n")
			launched := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: last})
			if !s.holds(dir, s.memory()) {
				t.Error("the seat's files were not restored in the directory the run made")
			}
			put(t, dir, s.under(s.files[1]), "the second note, changed\n")
			s.takes(t, box, "with a directory there", "", s.files[1])

			relink(theirs)
			s.takes(t, box, "with a link put back as the run worked", executorkeep.LeftPlaceUnusable)
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: launched})
			leads(t, "after the launch that found it back", dir, theirs)
			for _, person := range []string{theirs, others} {
				if after := treeOf(t, person); !maps.Equal(after, before) {
					t.Errorf("a person's directory holds\n%v\nwant\n%v", after, before)
				}
			}
		})
	}
}

// A TAKEN BOX KEEPS THE LINK ITS SETUP LEFT AND NONE A RUN DID: before the steps run
// again a revert removes a run's, whose files the run moved are the box's no more, so the
// launch after it notes the setup's alone, for a harness that shares no memory with the
// setup too.
//
// Mutations, each red: drop no link; drop the noted one.
func TestATakenBoxKeepsItsSetupsLinkAlone(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			revert := func(box sandbox.Sandbox, from string) sandbox.MemorySetup {
				t.Helper()
				reverted, err := s.runner.RevertSetup(t.Context(), box, from)
				if err != nil || len(reverted.Lost)+len(reverted.Unseen) != 0 {
					t.Fatalf("the revert names %+v (%v), want nothing", reverted, err)
				}
				return sandbox.MemorySetup{Made: true, Reverted: reverted}
			}
			theirs := s.person(t)
			before := treeOf(t, theirs)
			box, dir := s.setupLinked(t, theirs)
			src := revert(box, launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true}))
			leads(t, "after the revert", dir, theirs)
			launchMemory(t, s.runner, box, s.memory(), src)
			leads(t, "after the taken box's launch", dir, theirs)
			if after := treeOf(t, theirs); !maps.Equal(after, before) {
				t.Errorf("the person's directory holds\n%v\nwant\n%v", after, before)
			}

			box = storesBox(t)
			last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			dir = s.dir(t, box)
			moveBehindLink(t, dir, leadTarget(t, box, leadsHome))
			launchMemory(t, s.runner, box, s.memory(), revert(box, last))
			if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || !s.holds(dir, s.memory()) {
				t.Errorf("where a run left a link the next turn's launch left %v (%v), want a directory with the seat's files", fi, err)
			}
			s.takes(t, box, "in the taken box", "")
		})
	}
}

// A BOX WHOSE LINKS NOBODY CAN VOUCH FOR IS NOT TAKEN, whatever its harness shares with
// the setup: a run's link, taken for the setup's, would keep the seat's memory out for as
// long as the box lives. So where the record that tells them apart is gone, was never
// had or was a guess, and where the run's link can't be removed or looked for.
//
// Mutations, each red: judge a harness that shares memory alone; pass a link that stays;
// pass a directory that can't be entered; pass a record that notes no links; trust a note
// of links no record spoke for.
func TestABoxWhoseLinksNobodyCanVouchForIsNotTaken(t *testing.T) {
	t.Parallel()
	for name, s := range storesButFolders(t) {
		for what, spoil := range map[string]func(t *testing.T, box sandbox.Sandbox, dir, last string) string{
			"its record gone": func(t *testing.T, box sandbox.Sandbox, dir, last string) string {
				moveBehindLink(t, dir, leadTarget(t, box, leadsHome))
				remove(t, PathsFor(box).memoryLaunchRecord())
				return last
			},
			"naming no record": func(*testing.T, sandbox.Sandbox, string, string) string { return "" },
			"its links not known": func(t *testing.T, box sandbox.Sandbox, _, _ string) string {
				rec := readLaunchRecord(t, box)
				rec.SetupLinks = nil
				last, err := writeMemoryLaunch(t.Context(), box, PathsFor(box), nil, rec)
				if err != nil {
					t.Fatal(err)
				}
				return last
			},
			"its links a guess": func(t *testing.T, box sandbox.Sandbox, dir, _ string) string {
				moveBehindLink(t, dir, leadTarget(t, box, leadsHome))
				return launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{})
			},
			"a link that stays": func(t *testing.T, box sandbox.Sandbox, dir, last string) string {
				moveBehindLink(t, dir, leadTarget(t, box, leadsHome))
				if err := os.Chmod(filepath.Dir(dir), 0o500); err != nil { //nolint:gosec // a directory, its write mode the case's
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(dir), 0o700) }) //nolint:gosec // as above
				return last
			},
			"a link that can't be seen": func(t *testing.T, box sandbox.Sandbox, dir, last string) string {
				moveBehindLink(t, dir, leadTarget(t, box, leadsHome))
				closeDir(t, filepath.Dir(dir))
				return last
			},
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				t.Parallel()
				box := storesBox(t)
				last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				last = spoil(t, box, s.dir(t, box), last)
				if _, err := s.runner.RevertSetup(t.Context(), box, last); !errors.Is(err, sandbox.ErrSetupUnknown) {
					t.Errorf("the revert answered %v, want the box not taken (%v)", err, sandbox.ErrSetupUnknown)
				}
				if !s.runner.RevertsSetup() {
					t.Error("the runner says no box of its needs a record, so one naming none is taken")
				}
			})
		}
	}
}

// A LAUNCH THAT ENDS BETWEEN ITS CLEAR AND ITS OWN RECORD COSTS NO BOX, however often: the
// box is brought back by the record it was taken by, and the next turn's launch restores
// the seat's memory there. Nor is what the clear emptied named as a run's removal.
//
// Mutations, each red: remove the record in the clear; leave it where a take reads it; read
// the one set aside alone.
func TestALaunchCutBeforeItsRecordLeavesTheBoxItsLast(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			paths, last := PathsFor(box), launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			revert := func(when, from string) sandbox.MemorySetup {
				t.Helper()
				reverted, err := s.runner.RevertSetup(t.Context(), box, from)
				if err != nil || len(reverted.Lost)+len(reverted.Unseen) != 0 {
					t.Fatalf("%s the revert names %+v (%v), want nothing", when, reverted, err)
				}
				return sandbox.MemorySetup{Made: true, Reverted: reverted}
			}
			src := revert("before any failure", last)
			for _, when := range []string{"after one cut launch", "after two"} {
				req := sandbox.RunRequest{Memory: s.memory(), MemorySetup: src}
				if _, err := s.runner.clearMemory(t.Context(), box, paths, req, ""); err != nil {
					t.Fatal(err)
				}
				if take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true); err != nil || len(take.Changes) != 0 {
					t.Errorf("%s a take changes %v (%v), want nothing", when, takenPaths(take), err)
				}
				src = revert(when, last)
			}
			if last = launchMemory(t, s.runner, box, s.memory(), src); !s.holds(s.dir(t, box), s.memory()) {
				t.Errorf("the launch after them left %s without the seat's files", s.dir(t, box))
			}
			next := launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, revert("after a whole launch", last))
			if _, err := s.runner.RevertSetup(t.Context(), box, last); !errors.Is(err, sandbox.ErrSetupUnknown) {
				t.Errorf("held to the record a launch has replaced, the revert answered %v, want %v", err, sandbox.ErrSetupUnknown)
			}
			revert("held to the box's own record", next)
		})
	}
}

// WHAT STANDS BEHIND THE SETUP'S LINK IS A PERSON'S, a link there too, however late they
// made it: a revert looks for the run's own no deeper than the setup's.
//
// Mutation, red: spare the setup's link itself alone.
func TestARevertRemovesNoLinkBehindTheSetupsLink(t *testing.T) {
	t.Parallel()
	checked := 0
	for name, s := range linkedStores(t) {
		if s.scope.Key == nil {
			continue // its directory is the link itself, with no name of its own below
		}
		checked++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			launchMemory(t, s.runner, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			dir := s.dir(t, box)
			for _, gone := range []string{filepath.Dir(dir), PathsFor(box).memoryLaunchRecord()} {
				if err := os.RemoveAll(gone); err != nil {
					t.Fatal(err)
				}
			}
			theirs, further := filepath.Join(PathsFor(box).Home, "dotfiles", "keys"), s.person(t)
			put(t, theirs, "readme", "x")
			link(t, theirs, filepath.Dir(dir))
			last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
			if len(readLaunchRecord(t, box).SetupLinks) == 0 {
				t.Fatal("the launch noted no link of the setup's: the case holds nothing")
			}
			at := filepath.Join(theirs, filepath.Base(dir))
			link(t, further, at)
			if _, err := s.runner.RevertSetup(t.Context(), box, last); err != nil {
				t.Fatal(err)
			}
			leads(t, "after the revert", at, further)
		})
	}
	if checked == 0 {
		t.Error("no store names its directory by a key: the case holds nothing")
	}
}

// A LINK A REVERT REMOVES IS LOGGED, as one a launch replaces is: a person who misses it
// finds which box lost it and that nothing behind it went.
//
// Mutation, red: remove it in silence. Not parallel: the logger is the process's.
func TestARevertLogsTheLinkItRemoves(t *testing.T) {
	r, box, dir := memoryBox(t)
	last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	link(t, t.TempDir(), dir)
	var out strings.Builder
	logging.Configure(slog.LevelInfo, logging.FormatText, &out)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	if _, err := r.RevertSetup(t.Context(), box, last); err != nil {
		t.Fatal(err)
	}
	if said := out.String(); strings.Count(said, "harness_memory_link_replaced") != 1 || !strings.Contains(said, "link="+dir) {
		t.Errorf("the revert logged %q, want the one link at %s", said, dir)
	}
}

// WHAT THE SETUP LEFT IS NOTED BY THE BOX'S FIRST JOB THOUGH IT READ NO MEMORY, so the
// next one tells the setup's link from a run's; and where no record says whose a link is,
// it is left alone.
//
// Mutations, each red: record no job that read no memory; note nothing in one; take a
// link of no record for a run's.
func TestALinkIsToldFromARunsWithoutTheFirstJobsMemory(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			theirs := s.person(t)
			box, dir := s.setupLinked(t, theirs)
			last := launchMemory(t, s.runner, box, nil, sandbox.MemorySetup{Made: true})
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: last})
			leads(t, "after the first launch with the seat's memory", dir, theirs)

			box, dir = s.setupLinked(t, theirs)
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			last = launchMemory(t, s.runner, box, nil, sandbox.MemorySetup{Made: true})
			link(t, theirs, dir) // the run's
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{From: last})
			if fi, err := os.Lstat(dir); !s.scope.Shared && (err != nil || !fi.IsDir()) {
				t.Errorf("a run's link is %v (%v) after the next launch, want a directory", fi, err)
			}

			box, dir = s.setupLinked(t, theirs)
			launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{})
			leads(t, "after a launch no record speaks to", dir, theirs)
			if got := readBoxFile(theirs, s.under(s.files[0])); got != "a person's of the same name\n" {
				t.Errorf("the person's note reads %q", got)
			}
		})
	}
}

// runEnds waits for the box's run to end.
func runEnds(t *testing.T, paths Paths) {
	t.Helper()
	giveUp := time.After(30 * time.Second) //fixedwait:liveness
	for {
		if done, err := os.ReadFile(paths.Done()); err == nil && isDone(done) {
			return
		}
		select {
		case <-giveUp:
			t.Fatal("the run did not end")
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// CLAUDE CODE'S NOTES GO ON IN THE BOX'S OWN DIRECTORY WHERE A PERSON LINKED ITS OWN,
// through a whole launch, its take, a save as it works and the next launch: the run is
// told where, and the person's MEMORY.md is byte for byte what it was.
//
// Mutations, each red: move only for a parent outside the home; save what a run reads
// through a link put back at the directory.
func TestClaudeCodesNotesGoOnBesideAPersonsLinkedMemory(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths, theirs := PathsFor(box), t.TempDir()
	const index = "- [Theirs](theirs.md) — a person's own\n"
	put(t, theirs, "MEMORY.md", index)
	put(t, theirs, "theirs.md", theOwnText)
	link(t, theirs, dir)
	// The run writes a note where it is told to keep them, as Claude Code does.
	writeHostProgram(t, filepath.Join(paths.BinDir(), "claude"), []byte(`#!/bin/sh
[ "$1" != --version ] || { echo '2.1.330 (Claude Code)'; exit 0; }
echo b > "${`+claudeMemoryOverride+`:-`+dir+`}/b.md"
`), 0o700)
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "MEMORY.md", Content: "- [A](a.md) — a\n"},
		sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "a\n"})
	own := filepath.Join(paths.Home, claudeMovedMemory)
	src := sandbox.MemorySetup{Made: true}
	for i := range 2 {
		handle, err := r.Start(t.Context(), box, sandbox.RunRequest{Brief: "x", Memory: mem, MemorySetup: src})
		if err != nil {
			t.Fatal(err)
		}
		src = sandbox.MemorySetup{From: handle.MemoryLaunch}
		runEnds(t, paths)
		if readBoxFile(own, "a.md") != "a\n" || readBoxFile(own, "b.md") != "b\n" {
			t.Fatalf("launch %d: the run found and left %v in the box's own directory", i, treeOf(t, own))
		}
		saved, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: []sandbox.MemorySent{{Path: cm + "b.md", Content: "b\n"}}})
		if err != nil || len(saved.Changes) != 1 {
			t.Errorf("launch %d: the note a run saves as it works comes to %v (%v)", i, saved.Changes, err)
		}
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if got := takenPaths(take); err != nil || !slices.Equal(got, []string{cm + "b.md"}) || leftByPath(take)[claudeAutoMemoryStored] != "" {
			t.Errorf("take %d hands back %v and leaves out %v (%v), want the run's note", i, got, take.LeftOut.Files, err)
		}
		if readBoxFile(theirs, "MEMORY.md") != index || len(treeOf(t, theirs)) != 3 {
			t.Fatalf("launch %d changed the person's directory: %v", i, treeOf(t, theirs))
		}
		leads(t, "after a launch", dir, theirs)
	}

	// THE RUN PUTS A DIRECTORY THERE, and then the link back: nothing saved as it works.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	launchMemory(t, r, box, mem, src)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	link(t, theirs, dir)
	saved, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: []sandbox.MemorySent{{Path: cm + "theirs.md", Content: theOwnText}}})
	if !errors.Is(err, sandbox.ErrMemoryNotSaved) || len(saved.Changes) != 0 {
		t.Errorf("behind a link put back a save takes %v (%v), want it declined", saved.Changes, err)
	}
}

// A REVERT REMOVES NO LINK THAT IS NOT THE BOX'S TO REMOVE: one in a directory outside
// the home is a person's, whoever made it there, and one in a checkout the repository's.
//
// Mutations, each red: judge no parent; judge no checkout.
func TestARevertRemovesNoLinkOutsideTheHomeOrInACheckout(t *testing.T) {
	t.Parallel()
	checked := 0
	for name, s := range linkedStores(t) {
		for _, in := range []string{"outside the home", "in a checkout"} {
			if in == "in a checkout" && !s.scope.WorkspaceRepo && !s.beside {
				continue
			}
			if in != "in a checkout" && path.Dir(s.scope.stored()) == sandbox.WorkspaceSubdir {
				continue // its parent is where every run starts, and none does outside the home
			}
			checked++
			t.Run(name+"/"+in, func(t *testing.T) {
				t.Parallel()
				theirs := s.person(t)
				box := storesBox(t)
				last := launchMemory(t, s.runner, box, s.memory(), sandbox.MemorySetup{Made: true})
				dir := s.dir(t, box)
				if in == "in a checkout" {
					put(t, filepath.Join(PathsFor(box).Home, sandbox.WorkspaceSubdir), ".git/HEAD", "ref: refs/heads/main\n")
				} else {
					s.linkParent(t, box, filepath.Join(t.TempDir(), "outside"), true)
				}
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				link(t, theirs, dir)
				if _, err := s.runner.RevertSetup(t.Context(), box, last); err != nil {
					t.Fatal(err)
				}
				leads(t, "after the revert", dir, theirs)
			})
		}
	}
	if checked <= len(linkedStores(t)) {
		t.Error("no store lies in the workspace's checkout: the case holds nothing of one")
	}
}

// ANOTHER BOX'S DEAD RUN KEEPS ITS SKILL BEHIND THE SETUP'S LINK, as in a directory
// outside the home: a launch before its listing gives nothing there back.
//
// Mutation, red: let go of dead runs' skills behind the link.
func TestADeadRunsHoldBehindTheSetupsLinkIsLetBe(t *testing.T) {
	t.Parallel()
	const name = "crewlet:deploy"
	theirs := t.TempDir()
	var boxes [2]sandbox.Sandbox
	for i := range boxes {
		_, box, home := hermesMemoryBox(t)
		link(t, theirs, filepath.Join(home, hermesSkillsDir))
		boxes[i] = homeFiles(box)
	}
	p := PathsFor(boxes[0])
	if err := writeRunSkills(t.Context(), boxes[0], p, []runSkill{{name, []byte(hermesSkill("deploy"))}}, p.HermesSkills(), p.HermesSkillHeld); err != nil {
		t.Fatal(err)
	}
	lapse(t, filepath.Join(theirs, name, "SKILL.md"+heldShared+".d", "*"))
	before := treeOf(t, theirs)
	launchMemory(t, NewHermes(), boxes[1], &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	if after := treeOf(t, theirs); !maps.Equal(after, before) {
		t.Errorf("the launch left\n%v\nbehind the setup's link, want\n%v", after, before)
	}
}

// QWEN CODE'S OTHER KEYS BEHIND THE SETUP'S LINK ARE NOT READ: where its run kept its
// notes is not looked for in a person's directory, so no name of one there is kept as the
// box's own place, and the scope is left out.
//
// Mutation, red: look behind the link.
func TestQwensOtherKeysBehindTheSetupsLinkAreNotRead(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, paths, theirs := NewQwenCode(), PathsFor(box), t.TempDir()
	setQwenRelease(t, paths, qwenKeyUnread)
	put(t, theirs, "-elsewhere/memory/first.md", theOwnText)
	projects := filepath.Join(paths.Home, qwenProjects)
	link(t, theirs, projects)
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}}
	qwenLaunch(t, r, box, paths, req)
	if err := os.Remove(projects); err != nil {
		t.Fatal(err)
	}
	qwenLaunch(t, r, box, paths, req) // the run's own directory, or none, so the notes are not moved
	if err := os.RemoveAll(projects); err != nil {
		t.Fatal(err)
	}
	link(t, theirs, projects)
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	stored := qwenProjects + "/" + memoryKeyToken
	if left := leftByPath(take); len(take.Changes) != 0 || left[stored] != executorkeep.LeftPlaceUnusable || len(left) != 1 {
		t.Errorf("the take changes %v and leaves out %v, want nothing and %s alone", takenPaths(take), left, stored)
	}
	if kept := readBoxFile("/", paths.memoryStated(QwenCodeName)); kept != "" {
		t.Errorf("the take kept %q as where the box's Qwen Code keeps its notes", kept)
	}
}

// A SINGLE LINK INSIDE A MEMORY DIRECTORY COSTS NOTHING BESIDE IT, to a file or to a
// directory: where the harness shares the directory with no setup, a launch takes the link
// out with all else in it, never what it leads to; where it shares it, the link is the
// setup's and stands at every launch. The seat's files are there either way, and a take
// names neither the link nor its directory.
//
// Mutations, each red: remove through the link; leave a shared directory out for it; list
// none of it as the setup's.
func TestASingleLinkInAMemoryDirectoryCostsNothingBesideIt(t *testing.T) {
	t.Parallel()
	for name, s := range linkedStores(t) {
		for _, to := range []string{"a file", "a directory"} {
			t.Run(name+"/"+to, func(t *testing.T) {
				t.Parallel()
				theirs := s.person(t)
				before, target := treeOf(t, theirs), theirs
				if to == "a file" {
					target = filepath.Join(theirs, theOwnFile)
				}
				box, dir := s.setupLinked(t, theirs)
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				at := filepath.Join(dir, "theirs")
				link(t, target, at)
				src := sandbox.MemorySetup{Made: true}
				for range 2 {
					src = sandbox.MemorySetup{From: launchMemory(t, s.runner, box, s.memory(), src)}
					_, err := os.Lstat(at)
					if stays := err == nil; stays != s.scope.Shared || !s.holds(dir, s.memory()) {
						t.Errorf("the link stays: %t, the seat's files are there: %t; want the files, and the link in a shared directory alone",
							stays, s.holds(dir, s.memory()))
					}
					take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
					if err != nil || len(take.Changes) != 0 || !take.LeftOut.Empty() {
						t.Errorf("the take changes %v and leaves out %+v (%v), want nothing", takenPaths(take), take.LeftOut, err)
					}
				}
				if after := treeOf(t, theirs); !maps.Equal(after, before) {
					t.Errorf("two launches and takes left a person's directory as\n%v\nwant\n%v", after, before)
				}
			})
		}
	}
}

// sharedPairs is each two directories one harness shares with a box's setup, by name.
func sharedPairs(t *testing.T) map[string][2]linkedStore {
	t.Helper()
	out := map[string][2]linkedStore{}
	for name, s := range linkedStores(t) {
		for _, o := range linkedStores(t) {
			if s.runner.harness.Name() == o.runner.harness.Name() && s.scope.Shared && o.scope.Shared &&
				s.scope.stored() != o.scope.stored() {
				out[name+" beside "+o.scope.stored()] = [2]linkedStore{s, o}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no harness shares two directories with a box's setup: the case holds nothing")
	}
	return out
}

// longName is a file a setup may leave at a path past what a set holds, under own.
var longName = "own/" + strings.Repeat("d", 200) + "/" + strings.Repeat("e", 100) + ".md"

// unreadIn leaves in dir the setup's own skill and, in it, one of each that no digest is had
// of, a link to theirs, a pipe and a file past the per-file bound, answering each's mode.
func unreadIn(t *testing.T, dir, theirs string) map[string]string {
	t.Helper()
	put(t, dir, "own/SKILL.md", hermesSkill("own"))
	link(t, theirs, filepath.Join(dir, "own", "theirs"))
	put(t, dir, "own/big.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
	if err := syscall.Mkfifo(filepath.Join(dir, "own", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	return unreadStill(t, dir)
}

// unreadStill is the mode of each of [unreadIn]'s, "" for one that is gone.
func unreadStill(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range []string{"own/theirs", "own/big.md", "own/pipe"} {
		out[name] = ""
		if fi, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			out[name] = fi.Mode().String()
		}
	}
	return out
}

// WHAT NO DIGEST IS HAD OF COSTS ITS DIRECTORY NOTHING, NOR THE BOX: over every directory a
// harness shares with a setup, a link, a pipe and a file past the per-file bound each stand
// through a turn's two jobs, the revert after them and the next turn's launch, and so does a
// file at a path no set holds, with the setup's content whatever a run wrote there. The
// seat's files are restored and taken beside them, no take names them, and what a run left
// is gone once the box is taken again.
//
// Mutations, each red: leave the directory out for one; list none of them, so the next
// launch removes each; read no content at such a path; refuse the box at the revert.
func TestWhatNoDigestIsHadOfCostsItsDirectoryNothing(t *testing.T) {
	t.Parallel()
	tried := 0
	for name, s := range linkedStores(t) {
		if !s.scope.Shared {
			continue
		}
		tried++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			theirs, box := s.person(t), storesBox(t)
			dir, before := filepath.Join(s.row.Root(PathsFor(box)), s.scope.Dir), treeOf(t, theirs)
			want, src := unreadIn(t, dir, theirs), sandbox.MemorySetup{Made: true}
			put(t, dir, longName, "the setup's\n")
			stand := func(when string) {
				t.Helper()
				if got := unreadStill(t, dir); !maps.Equal(got, want) {
					t.Errorf("after %s the setup's are %v, want %v", when, got, want)
				}
				if got := readBoxFile(dir, longName); got != "the setup's\n" {
					t.Errorf("after %s the setup's file of a long path holds %q", when, got)
				}
			}
			for _, job := range []string{"the turn's first job", "its second", "the next turn's"} {
				last := launchMemory(t, s.runner, box, s.memory(), src)
				stand(job)
				if !s.holds(dir, s.memory()) {
					t.Errorf("%s holds %v, want the seat's files beside the setup's", job, slices.Sorted(maps.Keys(treeOf(t, dir))))
				}
				put(t, dir, s.under(s.files[1]), "the run's\n")
				put(t, dir, longName, "the run's\n")
				take, err := s.runner.TakeMemory(t.Context(), box, nil, nil, true)
				if got := takenPaths(take); err != nil || !slices.Equal(got, s.files[1:]) || !take.LeftOut.Empty() {
					t.Errorf("%s: the take changes %v and leaves out %+v (%v), want %s changed and nothing named", job, got,
						take.LeftOut, err, s.files[1])
				}
				src = sandbox.MemorySetup{From: last}
				if job != "its second" {
					continue
				}
				reverted, err := s.runner.RevertSetup(t.Context(), box, last)
				if err != nil || len(reverted.Lost)+len(reverted.Unseen) != 0 {
					t.Errorf("the revert answered %+v (%v), want the box taken and its setup whole", reverted, err)
				}
				stand("the revert")
				if left := readBoxFile(dir, s.under(s.files[1])); left != "" {
					t.Errorf("the revert left the run's %q", left)
				}
				src = sandbox.MemorySetup{Made: true, Reverted: reverted}
			}
			if after := treeOf(t, theirs); !maps.Equal(after, before) {
				t.Errorf("what the link leads to is\n%v\nwant it untouched\n%v", after, before)
			}
		})
	}
	if tried == 0 {
		t.Fatal("no harness shares a directory with a box's setup: the case holds nothing")
	}
}

// WHAT A RUN PUT WHERE THE SETUP LEFT A LINK, A PIPE OR A FILE TOO LARGE IS NOBODY'S: the
// take names it as the box's own and hands none of it to the seat, the next launch removes
// it, and the directory is the seat's as ever: nothing of the setup's was lost that a copy
// could have brought back.
//
// Mutations, each red: keep it by its path alone; call the directory's setup lost.
func TestWhatARunPutInPlaceOfAnUnreadSetupFileGoes(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ at, puts string }{
		"a skill for the link":         {"own/theirs", "own/theirs/SKILL.md"},
		"a file for the link":          {"own/theirs", "own/theirs"},
		"a file for the pipe":          {"own/pipe", "own/pipe"},
		"a small file for a large one": {"own/big.md", "own/big.md"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			skills := filepath.Join(home, hermesSkillsDir)
			want := unreadIn(t, skills, t.TempDir())
			mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: hermesSkillsDir + "/mine/SKILL.md", Content: hermesSkill("mine")})
			last := launchMemory(t, r, box, mem, sandbox.MemorySetup{Made: true})
			if err := os.Remove(filepath.Join(skills, tc.at)); err != nil {
				t.Fatal(err)
			}
			put(t, skills, tc.puts, hermesSkill("the-runs"))
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if got := leftByPath(take); err != nil || len(take.Changes) != 0 ||
				!maps.Equal(got, map[string]executorkeep.LeftOutReason{hermesSkillsDir + "/" + tc.puts: executorkeep.LeftDelivered}) {
				t.Errorf("the take changes %v and leaves out %v (%v), want the run's named alone", takenPaths(take), got, err)
			}
			launchMemory(t, r, box, mem, sandbox.MemorySetup{From: last})
			want[tc.at] = ""
			if got, mine := unreadStill(t, skills), readBoxFile(skills, "mine/SKILL.md"); !maps.Equal(got, want) || mine != hermesSkill("mine") {
				t.Errorf("the next launch leaves %v and the seat's skill as %q, want %v and the skill there", got, mine, want)
			}
			if take, err = r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || !take.LeftOut.Empty() {
				t.Errorf("the take after it leaves out %+v (%v), want nothing", take.LeftOut, err)
			}
		})
	}
}

// A NAME NO RECORD CAN HOLD, ONE THAT IS NOT UTF-8, LEAVES ITS DIRECTORY ALONE: read back
// from the record it would be another's, and the setup's file nobody's. So nothing there is
// removed, restored or taken, and a next turn starts in a new box.
//
// Mutation, red: list it with the rest.
func TestASetupFileNoRecordCanNameLeavesItsDirectoryAlone(t *testing.T) {
	t.Parallel()
	r, box, home := hermesMemoryBox(t)
	skills := filepath.Join(home, hermesSkillsDir)
	put(t, skills, "own/a\xff.md", "the setup's\n")
	before := treeOf(t, skills)
	mem := memoryOfFiles(sandbox.HarnessMemoryFile{Path: hermesSkillsDir + "/mine/SKILL.md", Content: hermesSkill("mine")})
	src := sandbox.MemorySetup{Made: true}
	for range 2 {
		src = sandbox.MemorySetup{From: launchMemory(t, r, box, mem, src)}
		if got := treeOf(t, skills); !maps.Equal(got, before) {
			t.Errorf("a launch left\n%q\nwant all as the setup left it\n%q", got, before)
		}
		take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
		if why := leftByPath(take)[hermesSkillsDir]; err != nil || why != executorkeep.LeftSetupUnknown || len(take.LeftOut.Files) != 1 {
			t.Errorf("the take leaves out %+v (%v), want the skills alone, %q", take.LeftOut, err, executorkeep.LeftSetupUnknown)
		}
	}
	if _, err := r.RevertSetup(t.Context(), box, src.From); !errors.Is(err, sandbox.ErrSetupUnknown) ||
		!strings.Contains(err.Error(), hermesSkillsDir) {
		t.Errorf("the revert answered %v, want the box not taken for its skills", err)
	}
}

// A RECORD WITHOUT A DIRECTORY'S LISTING SAYS NOTHING OF IT, NEVER THAT ITS SETUP LEFT IT
// EMPTY: a record of a build that kept one listing for all, or one that holds none for a
// single directory, has a launch empty and restore nothing there and a take change
// nothing there, each such directory named or counted, and the box is not taken.
//
// Mutation, red: read a missing listing as an empty one.
func TestARecordWithoutADirectorysListingDoesNoHarm(t *testing.T) {
	t.Parallel()
	for name, pair := range sharedPairs(t) {
		for shape, rewrite := range map[string]func(rec map[string]any, scope string){
			"another build's": func(rec map[string]any, _ string) {
				delete(rec, "setup_scopes")
				rec["setup"] = map[string]any{}
			},
			"one missing": func(rec map[string]any, scope string) {
				delete(rec["setup_scopes"].(map[string]any), scope)
			},
		} {
			t.Run(name+"/"+shape, func(t *testing.T) {
				t.Parallel()
				s, other := pair[0], pair[1]
				box := storesBox(t)
				paths := PathsFor(box)
				dir := filepath.Join(s.row.Root(paths), s.scope.Dir)
				mem := memoryOfFiles(slices.Concat(s.memory().Files, other.memory().Files)...)
				launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{Made: true})
				put(t, dir, s.under(s.files[1]), "the run's\n")
				var rec map[string]any
				if err := json.Unmarshal([]byte(readBoxFile("/", paths.memoryLaunchRecord())), &rec); err != nil {
					t.Fatal(err)
				}
				rewrite(rec, s.scope.stored())
				raw, err := json.Marshal(rec)
				if err != nil {
					t.Fatal(err)
				}
				put(t, "/", paths.memoryLaunchRecord(), string(raw))
				before, last := treeOf(t, dir), memoryLaunchDigest(raw)
				unknown := 1
				if shape == "another build's" {
					unknown = len(slices.DeleteFunc(slices.Clone(s.row.Scopes), func(s memoryScope) bool { return !s.Shared }))
				}
				left := s.takes(t, box, "by that record", executorkeep.LeftSetupUnknown).LeftOut
				if n := len(left.Files) + left.More; n != unknown {
					t.Errorf("the take leaves out %d (%v), want %d", n, left.Files, unknown)
				}
				if _, err := s.runner.RevertSetup(t.Context(), box, last); !errors.Is(err, sandbox.ErrSetupUnknown) {
					t.Errorf("the revert answered %v, want the box not taken", err)
				}
				launchMemory(t, s.runner, box, mem, sandbox.MemorySetup{From: last})
				if after := treeOf(t, dir); !maps.Equal(after, before) {
					t.Errorf("the launch left\n%v\nwant all as it stood\n%v", after, before)
				}
				s.takes(t, box, "after the next launch", executorkeep.LeftSetupUnknown)
			})
		}
	}
}
