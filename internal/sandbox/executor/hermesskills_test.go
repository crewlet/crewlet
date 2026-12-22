package executor_test

import (
	"path/filepath"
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
	take, err := runner.TakeMemory(t.Context(), box, nil, nil)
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
