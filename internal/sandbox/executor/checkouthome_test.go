package executor_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// clonedRepo is a finished clone's files under rel: its git directory and each
// of files.
func clonedRepo(rel string, files map[string]string) map[string]string {
	out := map[string]string{rel + "/.git/HEAD": "ref: refs/heads/main\n", rel + "/.git/index": "DIRC",
		rel + "/.git/refs/heads/main": strings.Repeat("0", 40) + "\n"}
	for name, body := range files {
		out[rel+"/"+name] = body
	}
	return out
}

// seenBy is what a stand-in recorded under name, decoded into v.
func seenBy(t *testing.T, box sandbox.Sandbox, name string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(boxFile(t, box, box.Home()+"/seen/"+name)), v); err != nil {
		t.Fatalf("the stand-in's %s: %v", name, err)
	}
}

// EVERY RUNNER FINDS THE REPOSITORY IN ITS BOX'S WORKSPACE, wherever its script
// stands: each registered runner's whole run in a real box whose workspace holds
// one checkout, where every clone goes, its harness a stand-in recording which
// files of the home, the workspace apart, name that checkout as the harness
// starts: the run's own, or its harness's instruction file. A runner that
// looked elsewhere would hand its model none of a repository's instructions and
// say nothing, as Grok Build's and Antigravity CLI's did from the home.
//
// Mutation: name the home in the launch config, or drop the gate from any
// runner's script, and that runner is named.
func TestEveryRunnerFindsTheRepositoryInItsWorkspace(t *testing.T) {
	t.Parallel()
	for _, name := range executor.Names() {
		boxed, ok := creditBoxes[name]
		if !ok {
			t.Errorf("runner %s has no box in creditBoxes, so nothing shows it finds its repositories", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner, box := boxed(t)
			root := sandbox.WorkspaceSubdir + "/repo"
			plant(t, box, clonedRepo(root, map[string]string{"AGENTS.md": "REPO\n", "CLAUDE.md": "REPO\n"}))
			plant(t, box, map[string]string{"scenario.sh": `root=$(cd "$HOME/` + root + `" && pwd -P) &&
grep -rlF --exclude-dir=` + sandbox.WorkspaceSubdir + ` "$root" "$HOME"` + "\n"})
			handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go"})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			awaitOver(t, runner, box, handle, time.Minute, "the stand-in reads a few files and ends")
			if boxFile(t, box, box.Home()+"/observed") == "" {
				t.Errorf("no file of the home names the checkout %s as its harness starts, so it was never found:\n%s", root,
					boxFile(t, box, executor.PathsFor(box).Err()))
			}
		})
	}
}

// THE CLEAR DROPS A SKIP LOG NO SCRIPT PRINTED: a run killed before its
// script printed what its firings left out leaves the log in its checkout
// state, and the clear before the next run, whichever harness it drives,
// removes every checkout-handing runner's alike, so a script ended before its
// gate prints no line of another run's as its own.
//
// Mutation: leave the runs' checkout state out of the clear
// ([Runner.launchClears]), and a row goes red.
func TestTheClearDropsASkipLogNoScriptPrinted(t *testing.T) {
	t.Parallel()
	_, box := standInBox(t, executor.NewGrok(), nil)
	logs := executor.CheckoutSkipLogs(executor.PathsFor(box))
	if len(logs) == 0 {
		t.Fatal("no runner hands its checkouts, so no skip log was held")
	}
	for _, log := range logs {
		plantFile(t, log, "notehelper: a killed run's line\n")
	}
	if _, err := executor.NewClaudeCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("the clear: %v", err)
	}
	for name, log := range logs {
		if _, err := os.Lstat(log); err == nil {
			t.Errorf("%s: the clear left the killed run's skip log %s", name, log)
		}
	}
}
