package executor_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A HERMES RUN KEEPS THE SEAT'S SKILL ITS LAUNCH RESTORED: a box's first run
// brings a skill; its next brings none and restores the seat's own of that
// listed name, which stands as the seat has it once the run ended, and the
// take calls nothing of it removed.
//
// Mutation, red: remove by name, at a launch, what the box's last run wrote.
func TestAHermesRunKeepsTheSeatsSkillItsLaunchRestored(t *testing.T) {
	t.Parallel()
	const stored = "skills/crewlet:deploy/SKILL.md"
	seats := "---\nname: crewlet:deploy\ndescription: The seat's.\n---\nThe seat's own way.\n"
	runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": hermesLoadsStandIn})
	first := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Skills: loadsSkills, SkillLoads: loadsSkillLoads,
		Memory: &sandbox.HarnessMemory{}, MemorySetup: sandbox.MemorySetup{Made: true}}
	handle, err := runner.Start(t.Context(), box, first)
	if err != nil {
		t.Fatal(err)
	}
	awaitOver(t, runner, box, handle, time.Minute, "a stand-in that records and answers takes a second")
	runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge,
		Memory:      &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: stored, Content: seats}}},
		MemorySetup: sandbox.MemorySetup{From: handle.MemoryLaunch}})
	if got := hostFile(t, filepath.Join(executor.PathsFor(box).HermesHome(), stored)); got != seats {
		t.Errorf("after the run the seat's skill reads %q, want it as the launch restored it %q", got, seats)
	}
	take, err := runner.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range take.Changes {
		if c.Path == stored {
			t.Errorf("the take holds a change of the seat's skill the run never touched (its text there: %v)",
				c.Captured != nil)
		}
	}
}

// A HERMES RUN REFUSED FOR ITS RELEASE LEAVES NO SKILL OF ITS OWN: the launch
// has written the run's skills by the time its script reads the release, so the
// script that ends there gives them up. A skill the person keeps under that
// name is back with the file beside it, and no hold is left.
//
// Mutation, red: set the script's give-up on exit only once the release passed.
func TestAHermesRunRefusedForItsReleaseLeavesNoSkillOfItsOwn(t *testing.T) {
	t.Parallel()
	const tooOld = "#!/bin/sh\n[ \"$1\" != chat ] || echo chat >> \"$HOME/observed.chat\"\n" +
		"cat \"$HOME/.hermes/skills/crewlet:deploy/SKILL.md\" >> \"$HOME/observed.skill\" 2> /dev/null\n" +
		"echo 'Hermes Agent v0.1.0 (2025.1.1)'\n"
	for name, own := range map[string]map[string]string{
		"the person keeps one of that name": {"crewlet:deploy/SKILL.md": "the person's own way\n",
			"crewlet:deploy/notes.md": "the person's notes\n", "kept/SKILL.md": "another\n"},
		"the person keeps none of that name": {"kept/SKILL.md": "another\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := standInBox(t, executor.NewHermes(), map[string]string{"hermes": tooOld})
			skills := executor.PathsFor(box).HermesSkills()
			for rel, text := range own {
				plantFile(t, filepath.Join(skills, rel), text)
			}
			before := treeOf(t, skills)
			runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge, Skills: loadsSkills,
				SkillLoads: loadsSkillLoads})
			if said := boxFile(t, box, executor.PathsFor(box).Err()); !strings.Contains(said, "the hermes runner drives") {
				t.Fatalf("the run was not refused for its release:\n%s", said)
			}
			if seen := hostFile(t, filepath.Join(box.Home(), "observed.skill")); !strings.Contains(seen, "Run make deploy.") {
				t.Fatalf("the premise: as the release was read the run's skill was %q, want it written", seen)
			}
			if chat := hostFile(t, filepath.Join(box.Home(), "observed.chat")); chat != "" {
				t.Errorf("the refused run asked Hermes for a turn: %q", chat)
			}
			asItWas(t, "after the refused run", skills, before)
		})
	}
}
