package executor_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN THAT MOVES ITS MEMORY BEHIND A LINK KEEPS THE SEAT'S FILES, from a
// real launch to the next: Hermes's private memories and the skills it shares
// with the box's setup are read through the links its run left once the job is
// over, nothing called removed, and the box's next launch restores both beside
// what the links led to, untouched.
//
// Mutations, each red: list a take's scope with no -H; let the clear's listing
// enter the link.
func TestARunThatMovesItsMemoryBehindALinkKeepsTheSeatsFiles(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewHermes(), nil)
	home := executor.PathsFor(box).HermesHome()
	kept := filepath.Join(box.Home(), "dotfiles")
	q := shellword.Quote
	// The run moves each directory once; its second start finds them moved.
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/hermes", `#!/bin/sh
case "$1" in --version) echo 'Hermes Agent v0.23.3 (2026.9.24)'; exit 0;; chat) ;;
--run-module) shift 4; case "$2" in
	gate) echo '{}' > "$4"; echo 'crewlet-carry ok';;
	plugon) echo 'crewlet-carry ok';;
	overlay) mkdir -p "$4" && cp "$3" "$4/config.yaml" && echo 'crewlet-carry ok';;
	dump) cp "$3" "$6" && echo 'crewlet-carry ok';;
	esac; exit 0;;
*) exit 0;; esac
[ ! -d `+q(kept)+` ] || exit 0
mkdir -p `+q(kept)+`
for d in memories skills; do mv `+q(home)+`/$d `+q(kept)+`/$d && ln -s `+q(kept)+`/$d `+q(home)+`/$d; done
echo 'learned by the run' > `+q(kept)+`/memories/USER.md
echo 'learned by the run' > `+q(kept)+`/skills/deploy/notes.md
`)
	skill := "---\nname: deploy\ndescription: d\n---\nRun it.\n"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: "memories/MEMORY.md", Content: "deploys on Thursday\n"}, {Path: "memories/USER.md", Content: "likes tea\n"},
		{Path: "skills/deploy/SKILL.md", Content: skill}, {Path: "skills/deploy/notes.md", Content: "make deploy\n"}}}
	launch := func(setup sandbox.MemorySetup) sandbox.RunHandle {
		t.Helper()
		handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "work", Memory: mem, MemorySetup: setup})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		awaitOver(t, runner, box, handle, time.Minute, "a stand-in that answers at once takes a second")
		return handle
	}

	first := launch(sandbox.MemorySetup{Made: true})
	if to, err := os.Readlink(home + "/skills"); err != nil || to != kept+"/skills" {
		t.Fatalf("the run left its skills a link to %q (%v), so nothing below is the case", to, err)
	}
	take, err := runner.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	changed := map[string]executorkeep.FileChange{}
	for _, c := range take.Changes {
		changed[c.Path] = c
	}
	for _, p := range []string{"memories/USER.md", "skills/deploy/notes.md"} {
		if c := changed[p]; c.Captured == nil || *c.Captured != "learned by the run\n" {
			t.Errorf("the take hands back %s as %+v, want what the run wrote behind its link", p, c)
		}
	}
	if len(changed) != 2 || len(take.LeftOut.Files) != 0 || take.Launch != first.MemoryLaunch {
		t.Errorf("the take hands back %d changes and leaves out %v, want the run's two and none", len(changed), take.LeftOut.Files)
	}

	launch(sandbox.MemorySetup{From: first.MemoryLaunch})
	for _, f := range mem.Files {
		if raw, err := os.ReadFile(filepath.Join(home, f.Path)); err != nil || string(raw) != f.Content {
			t.Errorf("the next launch left %s reading %q (%v), want the seat's", f.Path, raw, err)
		}
	}
	for rel, want := range map[string]string{"memories/MEMORY.md": "deploys on Thursday\n",
		"memories/USER.md": "learned by the run\n", "skills/deploy/SKILL.md": skill, "skills/deploy/notes.md": "learned by the run\n"} {
		if raw, err := os.ReadFile(filepath.Join(kept, rel)); err != nil || string(raw) != want {
			t.Errorf("behind the links, %s reads %q after the next launch (%v), want %q", rel, raw, err, want)
		}
	}
}
